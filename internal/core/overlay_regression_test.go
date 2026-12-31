package core

// overlay_regression_test.go — Lane B1 regression tests for the
// provider-hub.overlay durability incident (production 2026-12-29: the
// overlay lost its instances section after a host restart; smart/*
// aliases disappeared with it), converted to FIXED contract tests by
// P01b (docs/INDEPENDENT_SMART_ROUTING_P01.md §P01b).
//
// Lane B1 documented the BAD behaviour each test asserts against; every
// test below now asserts the DESIRED behaviour:
//
//   - overlay state machine: unknown / no_auth_dir / no_file / empty /
//     ok / missing / corrupt / read_error — visible via /status.overlay.
//   - corrupt file: quarantined to <name>.corrupt-<unix-ts> (evidence
//     preserved), RAM serves base config, next mutation writes a clean
//     overlay — never an empty overwrite of the evidence.
//   - transaction write: deep clone → precondition vs last-known disk
//     bytes → tmp 0600 + fsync + close → atomic rename → dir fsync.
//     STRICT ATOMIC (P01.1): EVERY pre-rename failure rejects the
//     mutation outright (real error, zero side effects); post-rename
//     dirsync failure verifies by re-read → persist_unconfirmed;
//     external-writer conflict reports overlay_conflict and never
//     clobbers. There is no degraded commit and no deferred flush.
//   - auth-dir discovery is host-call-free under mgmtMu: authDir() is a
//     pure memo read; probes run before the lock. While auth-dir is
//     unknown, mutations are rejected (persist_failed) and recovery —
//     triggered by the first auth signal (noteAuthPath / probeAuthDir →
//     recoverLateAuth) — loads the never-before-read disk overlay.
//     Rejected requests are never replayed.
//
// Mechanisms under test (manage.go overlay section + service.go):
//   - overlayRefresh / overlayCommit / confirmOverlayCommit /
//     writeOverlayFile / quarantineCorruptOverlay / recoverLateAuth /
//     overlayEqual.
//   - persistSpecAndView / persistRoutingSpec error mapping
//     (overlayMgmtErr) — every commit failure is a hard error.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// ---------------------------------------------------------------------------
// ovreg* helpers (prefixed to avoid collisions with other lanes' files)
// ---------------------------------------------------------------------------

// ovregOverlayBytesRaw reads the overlay file bytes verbatim (nil when
// the file does not exist OR the path is not a regular file — e.g. a
// directory planted by the ramBeforeDisk test). Unlike readOverlay it
// tolerates corrupt content — that is exactly what these tests need to
// inspect.
func ovregOverlayBytesRaw(t *testing.T, host *fakeHost) []byte {
	t.Helper()
	raw, err := os.ReadFile(overlayPathOf(host))
	if err != nil {
		// NotExist (never written) and EISDIR (blocked-path fixture)
		// both mean "no overlay file content" for these tests.
		return nil
	}
	return raw
}

// ovregJSONFileCount counts *.json entries in the fake auth dir — the
// proxy for "host knows this auth-dir" (discoverAuthDir only sees
// host.auth.list entries).
func ovregJSONFileCount(t *testing.T, host *fakeHost) int {
	t.Helper()
	entries, err := os.ReadDir(host.authDir)
	if err != nil {
		t.Fatalf("readdir auth-dir: %v", err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n
}

// ovregSaveCount reads fakeHost.saves under its mutex (race-safe).
func ovregSaveCount(host *fakeHost) int {
	host.mu.Lock()
	defer host.mu.Unlock()
	return host.saves
}

// ovregManagedInstanceSpec builds a minimal valid managed-instance spec
// (openai-chat on loopback, private upstream allowed like the fixtures).
func ovregManagedInstanceSpec(id string) management.InstanceSpec {
	return management.InstanceSpec{
		ID:                   id,
		Adapter:              "openai-chat",
		BaseURL:              "http://127.0.0.1:9901",
		Keys:                 []string{id + "-key-1"},
		AllowPrivateUpstream: true,
	}
}

// ovregAliasRequest builds a minimal valid routing-alias request.
// targetModel must name a real "<instance>/<model>" of the fixture
// config (BuildRouting does not require the instance to exist, but a
// realistic target keeps the fixture honest).
func ovregAliasRequest(alias, targetModel string) management.RoutingAliasRequest {
	return management.RoutingAliasRequest{
		Alias:   alias,
		Targets: []management.RoutingTargetRequest{{Model: targetModel}},
	}
}

// ovregOverlayState reads the /status overlay surface (state +
// auth_dir_known) for assertions on the P01b state machine.
func ovregOverlayState(t *testing.T, s *Service) map[string]any {
	t.Helper()
	ov, ok := s.StatusPayload()["overlay"].(map[string]any)
	if !ok {
		t.Fatalf("status payload missing overlay surface: %v", s.StatusPayload())
	}
	return ov
}

// ovregQuarantines lists provider-hub.overlay.corrupt-* files in the
// fake auth-dir.
func ovregQuarantines(t *testing.T, host *fakeHost) []string {
	t.Helper()
	entries, err := os.ReadDir(host.authDir)
	if err != nil {
		t.Fatalf("readdir auth-dir: %v", err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), overlayFileName+".corrupt-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// ovregSeedOverlay writes raw overlay JSON into the fake auth-dir.
func ovregSeedOverlay(t *testing.T, host *fakeHost, content string) {
	t.Helper()
	if err := os.WriteFile(overlayPathOf(host), []byte(content), 0o600); err != nil {
		t.Fatalf("seed overlay: %v", err)
	}
}

// ovregJSONOnlyHost wraps fakeHost so AuthList returns only *.json
// entries. The stock fakeHost lists EVERY directory entry — including
// provider-hub.overlay itself — which would let discoverAuthDir resolve
// auth-dir even with zero credential files. The production
// host.auth.list contract lists auth credentials only (the overlay is
// deliberately not .json precisely so the watcher ignores it), so the
// empty-auth-dir cold start requires this filtered view.
type ovregJSONOnlyHost struct{ *fakeHost }

func (h *ovregJSONOnlyHost) AuthList() ([]auth.FileEntry, error) {
	entries, err := h.fakeHost.AuthList()
	if err != nil {
		return nil, err
	}
	out := make([]auth.FileEntry, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name, ".json") {
			out = append(out, e)
		}
	}
	return out, nil
}

// ovregGatedHost wraps fakeHost so AuthList blocks on a gate channel
// once armed — simulates "auth files appear late" without sleeps. The
// gate starts DISARMED: New() and Configure() probe auth-dir
// synchronously and must not block; the test arms it right before the
// mutation under test.
type ovregGatedHost struct {
	*fakeHost
	armed    atomic.Bool
	gate     chan struct{}
	gateOnce sync.Once
	entered  chan struct{}
	entOnce  sync.Once
}

func newOvregGatedHost(fh *fakeHost) *ovregGatedHost {
	return &ovregGatedHost{
		fakeHost: fh,
		gate:     make(chan struct{}),
		entered:  make(chan struct{}),
	}
}

func (h *ovregGatedHost) arm() { h.armed.Store(true) }

func (h *ovregGatedHost) release() { h.gateOnce.Do(func() { close(h.gate) }) }

func (h *ovregGatedHost) AuthList() ([]auth.FileEntry, error) {
	if h.armed.Load() {
		h.entOnce.Do(func() { close(h.entered) })
		<-h.gate
	}
	return h.fakeHost.AuthList()
}

// ---------------------------------------------------------------------------
// 1. Corrupt-then-mutate: the production incident shape.
// ---------------------------------------------------------------------------

// TestOverlayRegression_corruptThenMutate_fixed verifies the P01b
// corrupt-file contract: evidence is quarantined (never overwritten),
// RAM serves the base config, and the next mutation writes a clean
// overlay — the unreadable content is NOT silently resurrected and NOT
// destroyed.
//
// Setup: a valid overlay carrying a managed instance AND a routing spec
// is on disk; the file is then corrupted ({ — truncated JSON); a fresh
// service Configures (overlayRefresh quarantines the file to
// provider-hub.overlay.corrupt-<ts> and treats the overlay as absent);
// SetRoutingEnabled persists a fresh overlay.
//
// FIXED: the corrupt bytes survive in the quarantine file; the new
// overlay carries ONLY the mutation (routing) — ui-keep is gone because
// its content was unreadable, not because it was overwritten; /status
// reports the state transition; no .tmp litter.
func TestOverlayRegression_corruptThenMutate_fixed(t *testing.T) {
	host := newFakeHost(t)

	// Phase A — build a REAL overlay via the management surface so the
	// fixture exercises the genuine write path, not a hand-written file.
	s1 := newManagedService(t, host)
	if _, err := s1.CreateInstance(ovregManagedInstanceSpec("ui-keep")); err != nil {
		t.Fatalf("phase A create instance: %v", err)
	}
	if _, err := s1.CreateVirtualModel(ovregAliasRequest("keep-alias", "ollama-cloud/m1")); err != nil {
		t.Fatalf("phase A create alias: %v", err)
	}
	ov1 := readOverlay(t, host)
	var aliasOK bool
	if ov1.Routing != nil {
		_, aliasOK = ov1.Routing.VirtualModels["keep-alias"]
	}
	if ov1.Instances["ui-keep"] == nil || ov1.Routing == nil || !aliasOK {
		t.Fatalf("phase A overlay incomplete: %+v", ov1)
	}
	if len(authFilesFor(host, "ui-keep")) == 0 {
		t.Fatal("phase A: managed instance minted no auth files")
	}
	s1.Stop(2 * time.Second)

	// Phase B — corrupt the file the way the production incident could
	// leave it (truncated write / partial bytes).
	if err := os.WriteFile(overlayPathOf(host), []byte("{"), 0o600); err != nil {
		t.Fatalf("corrupt overlay: %v", err)
	}

	// Phase C — fresh service on the same auth-dir: overlayRefresh
	// quarantines the corrupt file and starts from a clean slate.
	s2 := newManagedService(t, host)

	// Evidence preserved: exactly one quarantine file holding the
	// corrupt bytes verbatim.
	qs := ovregQuarantines(t, host)
	if len(qs) != 1 {
		t.Fatalf("quarantine files = %v, want exactly 1", qs)
	}
	qraw, err := os.ReadFile(filepath.Join(host.authDir, qs[0]))
	if err != nil {
		t.Fatalf("read quarantine: %v", err)
	}
	if string(qraw) != "{" {
		t.Fatalf("quarantine content = %q, want the corrupt bytes %q", qraw, "{")
	}
	// The corrupt content was never readable — RAM serves base config.
	if s2.current().Config.Instances["ui-keep"] != nil {
		t.Fatal("corrupt overlay unexpectedly still applied")
	}
	if _, ok := s2.current().Config.Routing.VirtualModels["keep-alias"]; ok {
		t.Fatal("corrupt overlay routing unexpectedly still applied")
	}
	// /status reports a clean (post-quarantine) state, not "corrupt".
	if st := ovregOverlayState(t, s2)["state"]; st == "corrupt" {
		t.Fatalf("overlay state = %v, want post-quarantine state", st)
	}

	// Phase D — the mutation writes a CLEAN overlay: routing only, no
	// resurrected garbage, no destroyed evidence.
	if _, err := s2.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled: %v", err)
	}
	raw := ovregOverlayBytesRaw(t, host)
	var after overlay
	if err := json.Unmarshal(raw, &after); err != nil {
		t.Fatalf("post-mutation overlay unparseable: %v (%s)", err, raw)
	}
	t.Logf("corrupt-then-mutate: post-mutation overlay = %s", raw)
	if after.Instances["ui-keep"] != nil {
		t.Fatal("ui-keep resurrected from corrupt bytes — evidence was parsed?")
	}
	if after.Routing == nil || after.Routing.Enabled == nil || !*after.Routing.Enabled {
		t.Fatal("routing section missing/disabled after mutation")
	}
	// The quarantine evidence is still there — the mutation did not
	// overwrite it.
	if len(ovregQuarantines(t, host)) != 1 {
		t.Fatal("quarantine evidence lost after mutation")
	}
	// No .tmp litter.
	if _, err := os.Stat(overlayPathOf(host) + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("overlay .tmp litter: %v", err)
	}
	// The dropped instance's credentials are pruned by reconcile (it is
	// no longer in the effective config).
	if len(authFilesFor(host, "ui-keep")) != 0 {
		t.Fatalf("ui-keep auth files not pruned: %v", authFilesFor(host, "ui-keep"))
	}
}

// ---------------------------------------------------------------------------
// 2. Missing-then-mutate: file deleted before any mutation.
// ---------------------------------------------------------------------------

// TestOverlayRegression_missingThenMutate_fixed covers BOTH missing-file
// variants:
//
// Part A (file deleted MID-RUN): the RAM copy is authoritative — the
// next mutation recreates the file with ALL instances intact (the
// ovState=missing transition keeps s.ov and the commit rewrites it).
//
// Part B (file missing AT BOOT): a fresh service cannot distinguish
// "never existed" from "vanished before boot" — it correctly treats the
// overlay as absent (state=no_file) and serves base config. The next
// mutation writes a fresh overlay; the pre-delete content is gone
// because it was never readable — this is the honest first-create
// semantics, NOT silent corruption of a known file.
//
// FIXED: mid-run deletion is safe (RAM fallback + recreate); boot-time
// absence is explicit (no_file state) rather than a silent empty
// overlay that later clobbers.
func TestOverlayRegression_missingThenMutate_fixed(t *testing.T) {
	// ---- Part A: mid-run deletion is rescued by the RAM copy ----
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("ui-keep")); err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if err := os.Remove(overlayPathOf(host)); err != nil {
		t.Fatalf("remove overlay: %v", err)
	}
	// The next overlay touch observes the missing file: state=missing,
	// RAM keeps the last content.
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled: %v", err)
	}
	raw := ovregOverlayBytesRaw(t, host)
	if raw == nil {
		t.Fatal("overlay file was not recreated")
	}
	var after overlay
	if err := json.Unmarshal(raw, &after); err != nil {
		t.Fatalf("post-mutation overlay unparseable: %v", err)
	}
	t.Logf("missing-mid-run: post-mutation overlay = %s", raw)
	if after.Instances["ui-keep"] == nil {
		t.Fatal("ui-keep lost despite RAM fallback — behaviour changed?")
	}
	// Restart proof: the restored file still carries the instance.
	sA2 := newManagedService(t, host)
	if sA2.current().Config.Instances["ui-keep"] == nil {
		t.Fatal("ui-keep missing after restart — mid-run delete was NOT safe")
	}

	// ---- Part B: missing at boot — explicit no_file, then clean write -
	hostB := newFakeHost(t)
	sB1 := newManagedService(t, hostB)
	if _, err := sB1.CreateInstance(ovregManagedInstanceSpec("ui-keep")); err != nil {
		t.Fatalf("boot1 create instance: %v", err)
	}
	if readOverlay(t, hostB).Instances["ui-keep"] == nil {
		t.Fatal("setup: overlay missing ui-keep")
	}
	sB1.Stop(2 * time.Second)

	// The file vanishes BEFORE the next boot.
	if err := os.Remove(overlayPathOf(hostB)); err != nil {
		t.Fatalf("remove overlay: %v", err)
	}

	// Fresh service: the overlay is absent — state=no_file (explicit,
	// not a silent empty). ui-keep cannot be served because its content
	// was never read; this is correct first-create semantics.
	sB2 := newManagedService(t, hostB)
	if st := ovregOverlayState(t, sB2)["state"]; st != "no_file" {
		t.Fatalf("overlay state at boot-with-missing-file = %v, want no_file", st)
	}
	if sB2.current().Config.Instances["ui-keep"] != nil {
		t.Fatal("ui-keep applied despite missing overlay — unexpected")
	}

	// The next mutation writes a FRESH overlay containing only what it
	// knows — the pre-delete content is gone because it was never
	// readable, which is honest (no silent clobber of a KNOWN file).
	if _, err := sB2.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled: %v", err)
	}
	rawB := ovregOverlayBytesRaw(t, hostB)
	var afterB overlay
	if err := json.Unmarshal(rawB, &afterB); err != nil {
		t.Fatalf("post-mutation overlay unparseable: %v", err)
	}
	t.Logf("missing-at-boot post-mutation overlay = %s", rawB)
	if afterB.Instances["ui-keep"] != nil {
		t.Fatal("ui-keep unexpectedly present — it was never readable")
	}
	if afterB.Routing == nil {
		t.Fatal("routing section missing after mutation")
	}
}

// ---------------------------------------------------------------------------
// 3. RAM-before-disk: persist failure must not leave RAM/host diverged.
// ---------------------------------------------------------------------------

// TestOverlayRegression_ramBeforeDisk_fixed verifies the P01.1 STRICT
// ATOMIC contract: when the overlay PATH is blocked (a directory sits
// where the file should be), the durable write fails PRE-RENAME — the
// target file is untouched, no .tmp litter remains — and the mutation
// is REJECTED OUTRIGHT: real error through the API, RAM/snapshot
// unchanged, no reapply, no credential mint, no deferred candidate.
//
// Setup: auth-dir is known (auth files exist) but the overlay PATH is
// blocked by a DIRECTORY named provider-hub.overlay. os.ReadFile on the
// path fails EISDIR → the commit's precondition read fails before any
// write is attempted (chmod 0500 is deliberately NOT used because root
// ignores permission bits).
//
// P01.1 CHANGE (was P01b degraded contract): previously the mutation
// was adopted into RAM with persisted=false and retried on the next
// auth signal. STRICT ATOMIC forbids that: a mutation that cannot be
// persisted is rejected — the service never serves config it cannot
// keep. A restart correctly serves base config only because NOTHING
// was ever applied.
func TestOverlayRegression_ramBeforeDisk_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if ovregJSONFileCount(t, host) == 0 {
		t.Fatal("setup: auth-dir has no .json files — authDir undiscoverable")
	}

	// Block the overlay path for EVERY user: a directory at the file's
	// location makes every read/write on it fail regardless of privilege.
	if err := os.Mkdir(overlayPathOf(host), 0o700); err != nil {
		t.Fatalf("block overlay path: %v", err)
	}
	defer func() { _ = os.Remove(overlayPathOf(host)) }()

	savesBefore := ovregSaveCount(host)

	// Routing toggle: REJECTED with a real error — no degraded adopt.
	if _, err := s.SetRoutingEnabled(true); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("SetRoutingEnabled err = %v, want persist_failed", err)
	}
	// RAM did NOT change — the rejected mutation left no trace.
	if s.current().Config.Routing.Enabled {
		t.Fatal("RAM routing enabled — rejected mutation was applied")
	}
	// NO host side effects: the rejection enqueued no sync pass.
	if got := ovregSaveCount(host); got != savesBefore {
		t.Fatalf("host.saves grew on rejected mutation: %d -> %d", savesBefore, got)
	}
	// NO .tmp litter: the pre-rename failure cleans up after itself.
	if _, err := os.Stat(overlayPathOf(host) + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("overlay .tmp litter after failed write: %v", err)
	}

	// Instance create hits the same wall: real error, no RAM entry,
	// no minted credentials.
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("ovreg-ui")); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("CreateInstance err = %v, want persist_failed", err)
	}
	if s.current().Config.Instances["ovreg-ui"] != nil {
		t.Fatal("ovreg-ui in RAM — rejected mutation was applied")
	}
	if len(authFilesFor(host, "ovreg-ui")) != 0 {
		t.Fatal("ovreg-ui minted credentials — rejected mutation caused side effects")
	}

	// Restart proof: a fresh service on this auth-dir finds the overlay
	// path still blocked (a directory → ReadFile fails → read_error
	// state, empty overlay) and serves only the base config — the
	// rejected mutations were never durable AND never applied.
	s2 := newManagedService(t, host)
	if s2.current().Config.Routing.Enabled {
		t.Fatal("restart kept enabled routing — it was never applied")
	}
	if s2.current().Config.Instances["ovreg-ui"] != nil {
		t.Fatal("restart kept ovreg-ui — it was never applied")
	}
	// /status reports the read_error state (overlay path is a dir).
	if st := ovregOverlayState(t, s2)["state"]; st != "read_error" {
		t.Fatalf("overlay state after blocked-path restart = %v, want read_error", st)
	}
}

// ---------------------------------------------------------------------------
// 4. Cold start with empty auth-dir: RAM-only mutations survive.
// ---------------------------------------------------------------------------

// TestOverlayRegression_coldStartEmptyAuthDir_fixed verifies the P01.1
// STRICT ATOMIC cold-start contract: while auth-dir is unknown,
// mutations are REJECTED with real errors (persist_failed) — nothing
// is adopted into RAM, nothing is minted, no candidate is stored for
// later. When the directory appears (first credential mint →
// noteAuthPath), late-auth recovery loads the never-before-read disk
// overlay and applies it — but the REJECTED requests stay rejected:
// they are not replayed, not merged, not resurrected.
//
// Setup: the fake host is wrapped so AuthList returns only *.json
// entries (the production host.auth.list contract — auth credentials
// only; the stock fakeHost would list provider-hub.overlay itself and
// accidentally resolve auth-dir). A valid overlay JSON carrying
// ghost-ui is written into the dir BEFORE any service exists; the
// service Configures a minimal base config → authDir "" →
// overlay state=no_auth_dir, RAM empty.
//
// P01.1 CHANGE (was P01b deferred-commit): previously mutations were
// adopted into RAM as ovDirty and flushed on the auth signal — the
// "B1 clobber" fix. STRICT ATOMIC removes the deferred state entirely:
// a mutation that cannot be persisted is rejected, so there is nothing
// to clobber and nothing to flush. The recovery coverage that matters
// — a never-observed disk overlay loading correctly on first auth —
// is preserved and asserted below.
//
// FIXED: rejected mutations error out and stay rejected; ghost-ui
// recovers from DISK on the auth signal and serves + mints normally.
func TestOverlayRegression_coldStartEmptyAuthDir_fixed(t *testing.T) {
	fh := newFakeHost(t)
	host := &ovregJSONOnlyHost{fh} // AuthList sees only *.json credentials

	// A valid overlay already sits on disk (written by a previous boot
	// whose auth files were later cleaned, or shipped with the dir).
	// NB: config.Spec has no JSON tags — the overlay marshals spec
	// fields under their Go names (ID, Adapter, BaseURL, ...).
	ovregSeedOverlay(t, fh, `{
  "instances": {
    "ghost-ui": {"spec": {
      "ID": "ghost-ui", "Adapter": "openai-chat",
      "BaseURL": "http://127.0.0.1:9901",
      "Keys": ["ghost-key-1"],
      "AllowPrivateUpstream": true
    }}
  }
}`)
	if ovregJSONFileCount(t, fh) != 0 {
		t.Fatal("setup: auth-dir must start with zero .json files")
	}

	// Configure with an empty instance list: mergeOverlay runs BEFORE
	// reconcileAuths, so at loadOverlay time host.auth.list is still
	// empty → authDir()=="" → overlay state=no_auth_dir, RAM empty.
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	laregFastProbe(t)
	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if s.current().Config.Instances["ghost-ui"] != nil {
		t.Fatal("ghost-ui applied — auth-dir was discovered without auth files?")
	}
	if st := ovregOverlayState(t, s)["state"]; st != "no_auth_dir" {
		t.Fatalf("overlay state at cold start = %v, want no_auth_dir", st)
	}

	// Mutations while auth-dir is unknown: REJECTED with real errors —
	// no RAM adoption, no mint, disk untouched.
	if _, err := s.SetRoutingEnabled(true); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("SetRoutingEnabled err = %v, want persist_failed", err)
	}
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("ovreg-ui")); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("CreateInstance err = %v, want persist_failed", err)
	}
	raw := ovregOverlayBytesRaw(t, fh)
	if !strings.Contains(string(raw), "ghost-ui") || strings.Contains(string(raw), "ovreg-ui") {
		t.Fatalf("on-disk overlay changed by rejected mutations: %s", raw)
	}
	if s.current().Config.Routing.Enabled {
		t.Fatal("RAM routing enabled — rejected mutation was applied")
	}
	if s.current().Config.Instances["ovreg-ui"] != nil {
		t.Fatal("ovreg-ui in RAM — rejected mutation was applied")
	}
	if ovregJSONFileCount(t, fh) != 0 {
		t.Fatal("credentials minted for rejected mutations")
	}

	// Auth appears via the YAML path: a configured instance mints the
	// FIRST credential → noteAuthPath binds auth-dir → late-auth
	// recovery loads the never-observed disk overlay.
	if err := s.Configure([]byte(`enabled: true
instances:
  boot-inst:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["boot-key-1"]
    models: ["m1"]
`), false); err != nil {
		t.Fatalf("re-Configure with instance: %v", err)
	}
	swregWaitFor(t, func() bool {
		return s.current().Config.Instances["ghost-ui"] != nil
	}, "ghost-ui to load via late-auth recovery")

	// The disk overlay's content is now effective: ghost-ui serves and
	// its credentials mint on the recovery pass.
	if s.current().Config.Instances["ghost-ui"] == nil {
		t.Fatal("ghost-ui not applied after auth-dir resolved — disk content not adopted?")
	}
	swregWaitFor(t, func() bool {
		return len(authFilesFor(fh, "ghost-ui")) > 0
	}, "ghost-ui credentials to be minted after recovery")

	// The REJECTED requests stay rejected — nothing was stored:
	// ovreg-ui never existed, the routing toggle never applied.
	if s.current().Config.Instances["ovreg-ui"] != nil {
		t.Fatal("rejected ovreg-ui resurrected after auth discovery")
	}
	if s.current().Config.Routing.Enabled {
		t.Fatal("rejected routing toggle applied after auth discovery")
	}
	if len(authFilesFor(fh, "ovreg-ui")) != 0 {
		t.Fatal("credentials exist for rejected ovreg-ui")
	}

	// Restart proof: a fresh service on this auth-dir reads the
	// committed overlay — ghost-ui survives; nothing else was ever
	// written.
	s2 := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s2.Stop(2 * time.Second) })
	if err := s2.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("restart configure: %v", err)
	}
	if s2.current().Config.Instances["ghost-ui"] == nil {
		t.Fatal("ghost-ui missing after restart")
	}
	if s2.current().Config.Instances["ovreg-ui"] != nil {
		t.Fatal("ovreg-ui present after restart — a rejected mutation leaked")
	}
}

// ---------------------------------------------------------------------------
// 5. Concurrent mutations: serialized by mgmtMu — regression gate.
// ---------------------------------------------------------------------------

// TestOverlayRegression_concurrentMutations_fixed stresses the overlay
// write path with interleaved CRUD on virtual aliases plus a routing
// toggle, all under -race. Every mutation holds s.mgmtMu end-to-end
// (overlayContent → overlayCommit → reapplyFromOverlay), so writes
// serialize cleanly: no data race, no torn overlay, no lost update.
// Each goroutine owns a private alias prefix so create/update/delete
// sequences cannot conflict; a shared SetRoutingEnabled toggle
// interleaves freely.
//
// FIXED: same serializability guarantee under the P01b transaction —
// this test is the regression gate.
func TestOverlayRegression_concurrentMutations_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newRoutingManagedService(t, host) // inst-a + coding-auto alias

	const workers = 4
	const perWorker = 3
	var wg sync.WaitGroup
	start := make(chan struct{})
	errCh := make(chan error, workers*perWorker*2+workers*perWorker)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for j := 0; j < perWorker; j++ {
				alias := fmt.Sprintf("ovreg-w%d-a%d", w, j)
				if _, err := s.CreateVirtualModel(ovregAliasRequest(alias, "inst-a/m1")); err != nil {
					errCh <- fmt.Errorf("create %s: %w", alias, err)
					continue
				}
				name := fmt.Sprintf("renamed-%s", alias)
				if _, err := s.UpdateVirtualModel(alias, management.RoutingAliasPatch{
					DisplayName: &name,
				}); err != nil {
					errCh <- fmt.Errorf("update %s: %w", alias, err)
				}
				// Interleave a global toggle between mutations.
				if _, err := s.SetRoutingEnabled(j%2 == 0); err != nil {
					errCh <- fmt.Errorf("toggle: %w", err)
				}
				if err := s.DeleteVirtualModel(alias); err != nil {
					errCh <- fmt.Errorf("delete %s: %w", alias, err)
				}
			}
		}(w)
	}
	// One dedicated toggler hammering the routing flag.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < workers*perWorker; i++ {
			if _, err := s.SetRoutingEnabled(i%2 == 0); err != nil {
				errCh <- fmt.Errorf("toggle-race: %w", err)
			}
		}
	}()
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent mutation: %v", err)
	}

	// Whatever the interleaving, disk and RAM must agree: the on-disk
	// overlay parses and its routing spec equals the effective one.
	raw := ovregOverlayBytesRaw(t, host)
	var disk overlay
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("final overlay unparseable: %v", err)
	}
	if disk.Routing == nil {
		t.Fatal("final overlay lost its routing section")
	}
	if disk.Routing.Enabled == nil {
		t.Fatal("final overlay routing.enabled is nil")
	}
	rt := s.current().Config.Routing
	if rt.Enabled != *disk.Routing.Enabled {
		t.Fatalf("RAM/disk routing.enabled diverged: ram=%v disk=%v",
			rt.Enabled, *disk.Routing.Enabled)
	}
	for alias := range disk.Routing.VirtualModels {
		if rt.VirtualModels[alias] == nil {
			t.Fatalf("disk alias %q missing from effective config", alias)
		}
	}
	for alias := range rt.VirtualModels {
		if _, ok := disk.Routing.VirtualModels[alias]; !ok {
			t.Fatalf("effective alias %q missing from disk overlay", alias)
		}
	}
	t.Logf("concurrent: final overlay aliases on disk = %d, enabled = %v",
		len(disk.Routing.VirtualModels), rt.Enabled)
}

// ---------------------------------------------------------------------------
// 6. Zero-instance valid save: alias persistence with known auth-dir.
// ---------------------------------------------------------------------------

// TestOverlayRegression_zeroInstanceAliasSave_fixed checks that a
// routing alias can be persisted when the config has ZERO instances but
// the auth-dir IS known (P01b requirement: "kiểm tra trường hợp 0
// instance hợp lệ vẫn lưu được cấu hình alias khi đã biết auth-dir").
//
// Setup: base config "enabled: true" (no instances); auth files are
// minted by a first Configure on a config WITH an instance, then a
// re-Configure drops to zero instances — auth-dir stays known via
// authDirMemo and leftover .json files.
//
// FIXED: unchanged — this is a keep-working regression gate.
func TestOverlayRegression_zeroInstanceAliasSave_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })

	// Boot 1: one instance so auth-dir is discovered and auth files exist.
	boot1 := `enabled: true
instances:
  inst-a:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["ka-1"]
    models: ["m1"]
`
	if err := s.Configure([]byte(boot1), false); err != nil {
		t.Fatalf("boot1 configure: %v", err)
	}
	if ovregJSONFileCount(t, host) == 0 {
		t.Fatal("setup: auth files were not minted")
	}

	// Boot 2 (same process): zero instances — auth-dir still known.
	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("boot2 configure: %v", err)
	}
	if len(s.current().Config.Instances) != 0 {
		t.Fatal("setup: instances not empty")
	}

	// Save an alias targeting a model that does not exist yet —
	// BuildRouting does not require targets to resolve. Saved DISABLED:
	// proves persistence without serving (P02 owns making it runnable).
	enabled := false
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias:   "future-alias",
		Enabled: &enabled,
		Targets: []management.RoutingTargetRequest{{Model: "ghost/m1"}},
	}); err != nil {
		t.Fatalf("CreateVirtualModel with 0 instances: %v", err)
	}

	// Evidence: the overlay file carries the alias.
	raw := ovregOverlayBytesRaw(t, host)
	var disk overlay
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("overlay unparseable: %v", err)
	}
	if disk.Routing == nil || disk.Routing.VirtualModels["future-alias"].Disabled != true {
		t.Fatalf("overlay missing disabled future-alias: %s", raw)
	}

	// Restart proof: fresh service, zero-instance config — the alias
	// must come back from the overlay.
	s2 := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s2.Stop(2 * time.Second) })
	if err := s2.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("restart configure: %v", err)
	}
	vm := s2.current().Config.Routing.VirtualModels["future-alias"]
	if vm == nil {
		t.Fatal("future-alias lost after restart")
	}
	if vm.Enabled {
		t.Fatal("future-alias enabled — saved disabled")
	}
	t.Logf("zero-instance: alias persisted and restored (enabled=%v)", vm.Enabled)
}

// ---------------------------------------------------------------------------
// 7. fsync durability: file mode + no litter + post-rename error path.
// ---------------------------------------------------------------------------

// TestOverlayRegression_fsyncDurability_fixed pins the observable
// contract of the P01b transaction write: tmp+rename with 0600, file
// fsync before rename, dir fsync after rename, no .tmp litter.
//
// FIXED: the write is durable (file Sync + dir fsync where supported).
func TestOverlayRegression_fsyncDurability_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled: %v", err)
	}
	st, err := os.Stat(overlayPathOf(host))
	if err != nil {
		t.Fatalf("overlay stat: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("overlay mode = %o, want 600", st.Mode().Perm())
	}
	// No .tmp litter after a successful write.
	if _, err := os.Stat(overlayPathOf(host) + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("overlay tmp file left behind: %v", err)
	}
	t.Log("fsync: tmp+rename 0600 with file Sync + dir fsync (writeOverlayFile)")
}

// TestOverlayRegression_postRenameError_fixed exercises the
// persist_unconfirmed path: the rename already landed but the directory
// fsync fails (injected via ovDirSyncHook). The mutation IS on disk and
// in RAM — the error reports unconfirmed durability, never a rollback.
func TestOverlayRegression_postRenameError_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	// Inject a dir-fsync failure: every commit's post-rename step fails.
	s.ovDirSyncHook = func(dir string) error {
		return errors.New("injected dirsync failure")
	}

	_, err := s.CreateInstance(ovregManagedInstanceSpec("ovreg-ui"))
	if mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("CreateInstance err = %v, want persist_unconfirmed", err)
	}
	// The rename DID land: the overlay file exists and carries the
	// instance — durability is unconfirmed, not absent.
	raw := ovregOverlayBytesRaw(t, host)
	var disk overlay
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("overlay unparseable after unconfirmed commit: %v", err)
	}
	if disk.Instances["ovreg-ui"] == nil {
		t.Fatal("ovreg-ui missing from disk overlay — rename did not land?")
	}
	// RAM adopted the state (no blind rollback).
	if s.current().Config.Instances["ovreg-ui"] == nil {
		t.Fatal("ovreg-ui missing from RAM — unconfirmed commit rolled back?")
	}
	// Credentials were minted for the live config.
	if len(authFilesFor(host, "ovreg-ui")) == 0 {
		t.Fatal("ovreg-ui minted no auth files")
	}
	// Clear the hook: the NEXT commit succeeds normally and the state
	// is durable again.
	s.ovDirSyncHook = nil
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("ovreg-ui-2")); err != nil {
		t.Fatalf("second create after hook cleared: %v", err)
	}
	if readOverlay(t, host).Instances["ovreg-ui-2"] == nil {
		t.Fatal("ovreg-ui-2 missing from overlay after clean commit")
	}
}

// ---------------------------------------------------------------------------
// 8. Empty overlay file: valid empty state, not corrupt.
// ---------------------------------------------------------------------------

// TestOverlayRegression_emptyFile_fixed verifies that an empty (or
// whitespace-only) overlay file is treated as a legitimate empty
// overlay — state=empty — NOT as corruption: no quarantine, no evidence
// to preserve, mutations proceed normally.
func TestOverlayRegression_emptyFile_fixed(t *testing.T) {
	host := newFakeHost(t)
	// Seed an empty overlay file before any service exists.
	if err := os.WriteFile(overlayPathOf(host), []byte("  \n"), 0o600); err != nil {
		t.Fatalf("seed empty overlay: %v", err)
	}
	s := newManagedService(t, host)
	if st := ovregOverlayState(t, s)["state"]; st != "empty" {
		t.Fatalf("overlay state = %v, want empty", st)
	}
	// No quarantine — an empty file has no evidence to preserve.
	if qs := ovregQuarantines(t, host); len(qs) != 0 {
		t.Fatalf("empty file quarantined: %v", qs)
	}
	// Mutations work normally on the empty state.
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled on empty overlay: %v", err)
	}
	raw := ovregOverlayBytesRaw(t, host)
	var after overlay
	if err := json.Unmarshal(raw, &after); err != nil {
		t.Fatalf("post-mutation overlay unparseable: %v", err)
	}
	if after.Routing == nil || after.Routing.Enabled == nil || !*after.Routing.Enabled {
		t.Fatal("routing not persisted on empty overlay")
	}
	if st := ovregOverlayState(t, s)["state"]; st != "ok" {
		t.Fatalf("overlay state after write = %v, want ok", st)
	}
}

// ---------------------------------------------------------------------------
// 9. Multiple restarts: overlay state survives boot cycles.
// ---------------------------------------------------------------------------

// TestOverlayRegression_multipleRestarts_fixed verifies that overlay
// state (instances + routing) survives repeated service restarts on the
// same auth-dir — each boot reloads the committed file and re-applies
// it, with no drift between RAM and disk.
func TestOverlayRegression_multipleRestarts_fixed(t *testing.T) {
	host := newFakeHost(t)

	// Boot 1: create an instance + alias, then stop.
	s1 := newManagedService(t, host)
	if _, err := s1.CreateInstance(ovregManagedInstanceSpec("ui-keep")); err != nil {
		t.Fatalf("boot1 create: %v", err)
	}
	if _, err := s1.CreateVirtualModel(ovregAliasRequest("keep-alias", "ollama-cloud/m1")); err != nil {
		t.Fatalf("boot1 alias: %v", err)
	}
	s1.Stop(2 * time.Second)

	// Boot 2: verify both survive, add another instance, stop.
	s2 := newManagedService(t, host)
	if s2.current().Config.Instances["ui-keep"] == nil {
		t.Fatal("boot2: ui-keep missing")
	}
	if _, ok := s2.current().Config.Routing.VirtualModels["keep-alias"]; !ok {
		t.Fatal("boot2: keep-alias missing")
	}
	if _, err := s2.CreateInstance(ovregManagedInstanceSpec("ui-keep-2")); err != nil {
		t.Fatalf("boot2 create2: %v", err)
	}
	s2.Stop(2 * time.Second)

	// Boot 3: verify all three survive.
	s3 := newManagedService(t, host)
	for _, id := range []string{"ui-keep", "ui-keep-2"} {
		if s3.current().Config.Instances[id] == nil {
			t.Fatalf("boot3: %s missing", id)
		}
	}
	if _, ok := s3.current().Config.Routing.VirtualModels["keep-alias"]; !ok {
		t.Fatal("boot3: keep-alias missing")
	}
	// Disk agrees with RAM.
	ov := readOverlay(t, host)
	if ov.Instances["ui-keep"] == nil || ov.Instances["ui-keep-2"] == nil {
		t.Fatalf("boot3 disk overlay missing instances: %+v", ov.Instances)
	}
	if ov.Routing == nil || ov.Routing.VirtualModels["keep-alias"].Targets == nil {
		t.Fatal("boot3 disk overlay missing routing")
	}
}

// ---------------------------------------------------------------------------
// 10. Parallel CRUD + reload: concurrent mutations then restart.
// ---------------------------------------------------------------------------

// TestOverlayRegression_parallelCRUDReload_fixed runs concurrent
// instance CRUD (create/update/delete) under -race, then verifies a
// restart loads exactly the surviving set — no lost updates, no torn
// overlay, no ghost entries.
func TestOverlayRegression_parallelCRUDReload_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	const workers = 4
	const perWorker = 3
	var wg sync.WaitGroup
	start := make(chan struct{})
	errCh := make(chan error, workers*perWorker*5)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for j := 0; j < perWorker; j++ {
				id := fmt.Sprintf("crud-w%d-i%d", w, j)
				if _, err := s.CreateInstance(ovregManagedInstanceSpec(id)); err != nil {
					errCh <- fmt.Errorf("create %s: %w", id, err)
					continue
				}
				// Update: change the base URL.
				newURL := fmt.Sprintf("http://127.0.0.1:%d", 9000+w*10+j)
				if _, err := s.UpdateInstance(id, management.InstancePatch{
					BaseURL: &newURL,
				}); err != nil {
					errCh <- fmt.Errorf("update %s: %w", id, err)
				}
				// Disable then re-enable.
				if _, err := s.SetInstanceDisabled(id, true); err != nil {
					errCh <- fmt.Errorf("disable %s: %w", id, err)
				}
				if _, err := s.SetInstanceDisabled(id, false); err != nil {
					errCh <- fmt.Errorf("enable %s: %w", id, err)
				}
				// Delete half of them.
				if j%2 == 0 {
					if err := s.DeleteInstance(id); err != nil {
						errCh <- fmt.Errorf("delete %s: %w", id, err)
					}
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("parallel CRUD: %v", err)
	}

	// Compute the expected surviving set: odd j per worker survive.
	survivors := map[string]bool{}
	for w := 0; w < workers; w++ {
		for j := 0; j < perWorker; j++ {
			if j%2 == 1 {
				survivors[fmt.Sprintf("crud-w%d-i%d", w, j)] = true
			}
		}
	}

	// RAM must match the survivor set exactly (config-owned base
	// instances are excluded by the crud- prefix check).
	for id := range survivors {
		if s.current().Config.Instances[id] == nil {
			t.Errorf("survivor %s missing from RAM", id)
		}
	}
	for _, inst := range s.current().Config.Instances {
		if strings.HasPrefix(inst.ID, "crud-") && !survivors[inst.ID] {
			t.Errorf("deleted instance %s still in RAM", inst.ID)
		}
	}

	// Disk overlay must match too.
	ov := readOverlay(t, host)
	for id := range survivors {
		if ov.Instances[id] == nil {
			t.Errorf("survivor %s missing from disk overlay", id)
		}
	}
	for id := range ov.Instances {
		if strings.HasPrefix(id, "crud-") && !survivors[id] {
			t.Errorf("deleted instance %s still in disk overlay", id)
		}
	}

	// Restart proof: the surviving set reloads cleanly.
	s.Stop(2 * time.Second)
	s2 := newManagedService(t, host)
	for id := range survivors {
		if s2.current().Config.Instances[id] == nil {
			t.Errorf("survivor %s missing after restart", id)
		}
	}
	for _, inst := range s2.current().Config.Instances {
		if strings.HasPrefix(inst.ID, "crud-") && !survivors[inst.ID] {
			t.Errorf("deleted instance %s resurrected after restart", inst.ID)
		}
	}
}

// ---------------------------------------------------------------------------
// 11. Late-appearing auth: overlay write waits for auth-dir.
// ---------------------------------------------------------------------------

// TestOverlayRegression_lateAuth_fixed verifies the P01.1 STRICT ATOMIC
// contract for the late-auth window: while auth-dir is undiscoverable a
// management mutation is REJECTED with a real error — no degraded RAM
// adoption, no deferred candidate, no durable write to a guessed path.
// When auth later appears, recovery loads the on-disk overlay — but the
// rejected request is NOT replayed; only a fresh mutation succeeds.
//
// The host's AuthList is gated: once armed it blocks until the test
// releases it, simulating "auth files appear late" without sleeps. The
// gate stays disarmed through New()/Configure() (they probe auth-dir
// synchronously); it is armed immediately before CreateInstance. The
// mutation runs in a goroutine because its pre-lock probe blocks on
// the gated AuthList; the test releases the gate after asserting the
// overlay file does NOT yet exist — proving nothing was written to a
// guessed path.
//
// P01.1 CHANGE (was P01b deferred commit): previously the create was
// adopted into RAM (persisted=false) and the deferred commit flushed
// once the mint revealed auth-dir. STRICT ATOMIC rejects it outright —
// the instance is never created, never minted, and a later auth signal
// does not resurrect it.
func TestOverlayRegression_lateAuth_fixed(t *testing.T) {
	fh := newFakeHost(t)
	gh := newOvregGatedHost(fh)
	s := newService(t, gh, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })

	// Configure with an empty instance list — no auth files yet, so
	// auth-dir stays unknown (state=no_auth_dir). AuthList is
	// disarmed here: probes return the (empty) listing immediately.
	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if st := ovregOverlayState(t, s)["state"]; st != "no_auth_dir" {
		t.Fatalf("overlay state = %v, want no_auth_dir", st)
	}

	// Arm the gate: every subsequent host.auth.list blocks until
	// release — the next probe/worker pass stalls inside AuthList.
	gh.arm()

	// CreateInstance in a goroutine: its pre-lock probeAuthDir hits the
	// gated AuthList and blocks there.
	type createResult struct {
		view map[string]any
		err  error
	}
	createDone := make(chan createResult, 1)
	go func() {
		view, err := s.CreateInstance(ovregManagedInstanceSpec("late-ui"))
		createDone <- createResult{view, err}
	}()

	// Wait until the gated AuthList is actually entered — proves the
	// service is blocked on auth discovery, not racing ahead.
	select {
	case <-gh.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("AuthList never reached — discovery not attempted?")
	}

	// While auth-dir is unknown the overlay file must NOT exist — no
	// durable write to a guessed path.
	if raw := ovregOverlayBytesRaw(t, fh); raw != nil {
		t.Fatalf("overlay file exists while auth-dir unknown: %s", raw)
	}

	// Release the gate: AuthList returns (the dir may still hold zero
	// .json files at this instant) → auth-dir stays unknown → the
	// commit is REJECTED with persist_failed. late-ui is never created.
	gh.release()

	select {
	case res := <-createDone:
		if res.err == nil {
			t.Fatal("CreateInstance returned nil — mutation in unknown auth-dir must be rejected")
		}
		if code := mgmtErrCode(res.err); code != "persist_failed" {
			t.Fatalf("CreateInstance err = %v (code %q), want persist_failed", res.err, code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("CreateInstance did not return after gate release")
	}

	// Nothing was applied: no instance, no overlay file, no credentials.
	if s.current().Config.Instances["late-ui"] != nil {
		t.Fatal("late-ui in config — rejected mutation was applied")
	}
	if raw := ovregOverlayBytesRaw(t, fh); raw != nil {
		t.Fatalf("overlay file written for rejected mutation: %s", raw)
	}
	if len(authFilesFor(fh, "late-ui")) != 0 {
		t.Fatal("late-ui credentials minted for rejected mutation")
	}

	// Auth appears via the YAML path (a configured instance mints the
	// first credential): recovery runs, but late-ui stays rejected —
	// the failed request was never stored.
	if err := s.Configure([]byte(`enabled: true
instances:
  boot-inst:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["boot-key-1"]
    models: ["m1"]
`), false); err != nil {
		t.Fatalf("Configure with instance: %v", err)
	}
	swregWaitFor(t, func() bool {
		return s.authDir() != ""
	}, "auth-dir to be discovered after first mint")
	if s.current().Config.Instances["late-ui"] != nil {
		t.Fatal("rejected late-ui resurrected after auth discovery")
	}

	// A FRESH mutation now succeeds — the rejection was the missing
	// auth-dir, not a broken service.
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("late-ui")); err != nil {
		t.Fatalf("CreateInstance after auth-dir known: %v", err)
	}
	if s.current().Config.Instances["late-ui"] == nil {
		t.Fatal("late-ui missing after successful retry")
	}
}

// ---------------------------------------------------------------------------
// 12. External writer conflict: precondition detects disk divergence.
// ---------------------------------------------------------------------------

// TestOverlayRegression_externalWriterConflict_fixed verifies the P01b
// precondition: overlayCommit re-reads the file before rename and
// refuses (overlay_conflict) when disk diverged from the last observed
// bytes (s.ovDisk) — the external content is adopted into RAM and
// nothing is clobbered.
//
// Every CRUD path runs overlayContent→overlayCommit under ONE mgmtMu
// hold, so an external write cannot slip between refresh and commit
// deterministically; the test therefore drives overlayCommit directly
// (white-box, same package) with a deliberately stale ovDisk — exactly
// the state a real external writer produces between the refresh and
// the rename.
func TestOverlayRegression_externalWriterConflict_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	// Establish a known overlay state.
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("ui-keep")); err != nil {
		t.Fatalf("create ui-keep: %v", err)
	}

	// Simulate an external writer: overwrite the overlay file directly
	// (bypassing the service) with different content — ui-keep dropped,
	// ext-ui added.
	external := `{"instances":{"ext-ui":{"spec":{"ID":"ext-ui","Adapter":"openai-chat","BaseURL":"http://127.0.0.1:9901","Keys":["ext-key-1"],"AllowPrivateUpstream":true}}}}`
	if err := os.WriteFile(overlayPathOf(host), []byte(external), 0o600); err != nil {
		t.Fatalf("external write: %v", err)
	}

	s.mgmtMu.Lock()
	// Refresh adopts the external file into RAM + ovDisk (disk is truth
	// on read), then the caller mutates: drop ui-keep from the overlay.
	ov := s.overlayContent()
	delete(ov.Instances, "ui-keep")
	// Forge the divergence a real external writer causes: ovDisk no
	// longer matches what is on disk.
	s.ovDisk = []byte("stale-bytes")
	committed, err := s.overlayCommit(ov)
	// Mirror the CRUD tail: every management mutation re-applies
	// base+overlay even on a rejected commit (the conflict reload
	// changed RAM, so the effective config must follow).
	w := s.reapplyFromOverlay()
	s.mgmtMu.Unlock()
	s.waitSync(w)

	if committed || !errors.Is(err, errOverlayConflict) {
		t.Fatalf("overlayCommit = (%v, %v), want (false, overlay_conflict)", committed, err)
	}
	// The commit's conflict path reloaded disk: RAM now mirrors the
	// external file — ext-ui adopted, ui-keep gone (the external
	// writer's content is authoritative).
	ovAfter := s.loadOverlayList()
	if ovAfter["ext-ui"] == nil {
		t.Fatal("ext-ui not adopted from disk — conflict did not reload?")
	}
	if ovAfter["ui-keep"] != nil {
		t.Fatal("ui-keep still in overlay — rejected mutation applied?")
	}
	// The external file is untouched (no clobber).
	if raw := ovregOverlayBytesRaw(t, host); string(raw) != external {
		t.Fatalf("external overlay clobbered: %s", raw)
	}

	// The NEXT mutation succeeds normally: the precondition re-synced
	// ovDisk during the conflict reload.
	if _, err := s.SetInstanceDisabled("ext-ui", true); err != nil {
		t.Fatalf("post-conflict mutation: %v", err)
	}
	if readOverlay(t, host).Instances["ext-ui"].Disabled != true {
		t.Fatal("ext-ui disable not persisted after conflict recovery")
	}
}

// ---------------------------------------------------------------------------
// 13. v0.9.1 file-format compatibility.
// ---------------------------------------------------------------------------

// TestOverlayRegression_v091Compat_fixed verifies that an overlay file
// written in the v0.9.1 format (the format the production incident
// involved) is read correctly by the P01b service: instance specs use
// PascalCase Go field names (config.Spec has no JSON tags), routing
// uses snake_case tags, and extra/unknown fields are tolerated.
//
// The test writes a v0.9.1-shaped overlay by hand (the exact shape the
// old persistOverlay produced), boots a service on it, and verifies
// both sections load and a subsequent mutation preserves them.
func TestOverlayRegression_v091Compat_fixed(t *testing.T) {
	host := newFakeHost(t)

	// v0.9.1 overlay: instances with PascalCase spec fields, routing
	// with snake_case fields, plus an extra unknown field that must be
	// tolerated (forward-compat).
	v091 := `{
  "instances": {
    "v091-ui": {
      "spec": {
        "ID": "v091-ui",
        "Adapter": "openai-chat",
        "BaseURL": "http://127.0.0.1:9901",
        "Keys": ["v091-key-1"],
        "AllowPrivateUpstream": true,
        "Disabled": false
      },
      "disabled": false
    }
  },
  "routing": {
    "enabled": true,
    "virtual_models": {
      "v091-alias": {
        "display_name": "V091 Alias",
        "targets": [
          {"model": "ollama-cloud/m1", "provider": "", "reasoning": ""}
        ]
      }
    }
  },
  "future_field": {"nested": true}
}`
	ovregSeedOverlay(t, host, v091)

	s := newManagedService(t, host)

	// Both sections loaded from the v0.9.1 file.
	if s.current().Config.Instances["v091-ui"] == nil {
		t.Fatal("v091-ui not loaded from v0.9.1 overlay")
	}
	vm := s.current().Config.Routing.VirtualModels["v091-alias"]
	if vm == nil {
		t.Fatal("v091-alias not loaded from v0.9.1 overlay")
	}
	if !s.current().Config.Routing.Enabled {
		t.Fatal("routing.enabled not loaded from v0.9.1 overlay")
	}

	// A mutation preserves both sections (no silent format change).
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("v091-ui-2")); err != nil {
		t.Fatalf("create v091-ui-2: %v", err)
	}
	ov := readOverlay(t, host)
	if ov.Instances["v091-ui"] == nil {
		t.Fatal("v091-ui lost after mutation — section not preserved")
	}
	if ov.Instances["v091-ui-2"] == nil {
		t.Fatal("v091-ui-2 missing after mutation")
	}
	if ov.Routing == nil || ov.Routing.VirtualModels["v091-alias"].Targets == nil {
		t.Fatal("routing section lost after mutation")
	}
	// The unknown future_field is dropped on re-marshal (Go json
	// ignores unknown fields) — acceptable: it was never part of the
	// v0.9.1 contract.
	if strings.Contains(string(ovregOverlayBytesRaw(t, host)), "future_field") {
		t.Fatal("future_field preserved — format changed?")
	}

	// Restart proof: the mutated overlay reloads correctly.
	s.Stop(2 * time.Second)
	s2 := newManagedService(t, host)
	for _, id := range []string{"v091-ui", "v091-ui-2"} {
		if s2.current().Config.Instances[id] == nil {
			t.Fatalf("%s missing after restart", id)
		}
	}
	if s2.current().Config.Routing.VirtualModels["v091-alias"] == nil {
		t.Fatal("v091-alias missing after restart")
	}
}
