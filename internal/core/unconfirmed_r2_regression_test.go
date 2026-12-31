package core

// P01.2-R regression tests — remediation of the independent-review
// findings against the P01.2 credential-hold design.
//
//   F1: a CLEAN commit that releases pending holds must run the real
//       cleanup (held deletes → pruneRemovedInstances, held flag
//       transitions → rewriteDisabledFlags) — the original mutation's
//       pass already ran with the holds in place, and the releasing
//       commit's own pass carries ITS prevCfg/pruneIDs, not the held
//       ones. Without a dedicated cleanup pass, held ad-hoc files leak
//       forever and held flag transitions never fire.
//   F2: same root cause for enable: disable(clean, flag written) →
//       enable(unconfirmed, flag write held) → clean commit release
//       must still clear disabled:true (holdBaseCfg as prevCfg).
//   F3: a signed credential whose key left the effective keyset must
//       NOT execute — revocation is immediate for EVERY commit, not
//       only while unconfirmed. New trust class TrustKeyDropped.
//   F5: re-create with a DIFFERENT keyset + explicit Stop before
//       restart (flake guard).
//   F6: a managed spec whose keyset is a SUBSET of the effective
//       before-state (config-owned → managed conversion, or a managed
//       entry removed so base keys return is the EXPAND direction —
//       the shrink direction is what needs holds) drops keys exactly
//       like RemoveInstanceKey; the hold diff must compare EFFECTIVE
//       keys, not just overlay spec keys.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// unregAdhocCred writes an unsigned ad-hoc credential for instance with
// a UNIQUE key+filename per call — unlike atregAdhocCred (fixed name,
// would overwrite), this supports several ad-hoc credentials per
// instance and lets a re-created instance carry different material.
func unregAdhocCred(t *testing.T, host *fakeHost, instance, key string) string {
	t.Helper()
	name := "provider-hub-adhoc-" + instance + "-" + auth.MaskKey(key) + ".json"
	doc := fmt.Sprintf(`{"type":"provider-hub","kind":"provider-hub","instance":%q,"upstream_key":%q,"name":"adhoc"}`, instance, key)
	if err := os.WriteFile(filepath.Join(host.authDir, name), []byte(doc), 0o600); err != nil {
		t.Fatalf("seed ad-hoc cred: %v", err)
	}
	return name
}

func unregFileNameFor(t *testing.T, host *fakeHost, instance, key string) string {
	t.Helper()
	entries, err := os.ReadDir(host.authDir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(host.authDir, e.Name()))
		if err != nil {
			continue
		}
		var doc struct {
			Instance    string `json:"instance"`
			UpstreamKey string `json:"upstream_key"`
		}
		if json.Unmarshal(raw, &doc) == nil && doc.Instance == instance && doc.UpstreamKey == key {
			return e.Name()
		}
	}
	t.Fatalf("no auth file for %s/%s", instance, key)
	return ""
}

func unregSigOfFile(t *testing.T, host *fakeHost, instance, key string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(host.authDir, unregFileNameFor(t, host, instance, key)))
	if err != nil {
		t.Fatalf("read cred: %v", err)
	}
	return auth.SigOf(raw)
}

func unregStorageOfFile(t *testing.T, host *fakeHost, instance, key string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(host.authDir, unregFileNameFor(t, host, instance, key)))
	if err != nil {
		t.Fatalf("read cred: %v", err)
	}
	return raw
}

// ---------------------------------------------------------------------------
// F1 — clean-commit release must run the held cleanup.
// ---------------------------------------------------------------------------

// TestUnconfirmedCleanRelease_prunesHeldDelete: delete X unconfirmed
// (its own pass ran WITH the hold — nothing pruned), then an unrelated
// CLEAN commit releases the holds. The release must enqueue a cleanup
// pass carrying the held delete IDs — otherwise the unsigned ad-hoc
// file (which only pruneRemovedInstances removes) leaks forever.
func TestUnconfirmedCleanRelease_prunesHeldDelete(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-cr")

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-cr"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	swregDrainSync(t, s)
	// Held: nothing pruned yet.
	if got := authFilesFor(host, "unreg-cr"); len(got) == 0 {
		t.Fatal("setup: credentials pruned while delete still unconfirmed")
	}

	// Unrelated CLEAN commit — releases every pending hold.
	unregSetDirsyncFault(s, false)
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("clean commit: %v", err)
	}
	swregDrainSync(t, s)

	if got := authFilesFor(host, "unreg-cr"); len(got) != 0 {
		t.Fatalf("F1: credentials leaked after clean-commit release: %v", got)
	}
}

// TestUnconfirmedCleanRelease_enableClearsFlag: confirmed disable
// writes disabled:true; then an UNCONFIRMED enable (flag write held);
// then an unrelated CLEAN commit releases the hold. The release must
// clear the flag using the pre-hold baseline as prevCfg — the
// committing mutation's own pass sees prevCfg=enabled and would never
// fire needClear.
func TestUnconfirmedCleanRelease_enableClearsFlag(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-fl")

	// Clean disable → files durably carry disabled:true.
	if _, err := s.SetInstanceDisabled("unreg-fl", true); err != nil {
		t.Fatalf("clean disable: %v", err)
	}
	swregDrainSync(t, s)
	for _, name := range authFilesFor(host, "unreg-fl") {
		raw, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(raw), `"disabled":true`) {
			t.Fatalf("setup: %s missing disabled flag after clean disable", name)
		}
	}

	// Unconfirmed enable — flag write held, files stay disabled:true.
	unregSetDirsyncFault(s, true)
	if _, err := s.SetInstanceDisabled("unreg-fl", false); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("unconfirmed enable: %v", err)
	}
	swregDrainSync(t, s)

	// Unrelated CLEAN commit releases the hold.
	unregSetDirsyncFault(s, false)
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("clean commit: %v", err)
	}
	swregDrainSync(t, s)

	// Enabled in config → files must lose disabled:true.
	for _, name := range authFilesFor(host, "unreg-fl") {
		raw, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(raw), `"disabled":true`) {
			t.Fatalf("F2: %s stuck disabled:true after clean-commit release — credential bricked", name)
		}
	}
}

// ---------------------------------------------------------------------------
// F3 — dropped signed key must not execute, held or clean.
// ---------------------------------------------------------------------------

// TestUnconfirmedKeyDrop_blocksExecution: while the key-drop commit is
// unconfirmed the dropped key's SIGNED credential must already be
// revoked in memory (not Accepted — ParseAuth/CheckBinding reject).
// File preservation and execution revocation are independent.
func TestUnconfirmedKeyDrop_blocksExecution(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	spec := ovregManagedInstanceSpec("unreg-kx")
	spec.Keys = []string{"unreg-kx-a", "unreg-kx-b"}
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	atregDrain(t, s)

	unregSetDirsyncFault(s, true)
	if _, err := s.RemoveInstanceKey("unreg-kx", 0); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("RemoveInstanceKey: %v", err)
	}
	// Snapshot the dropped key's credential BEFORE any pass can prune
	// it — post-confirmation the file is legitimately gone.
	droppedSig := unregSigOfFile(t, host, "unreg-kx", "unreg-kx-a")
	droppedStorage := unregStorageOfFile(t, host, "unreg-kx", "unreg-kx-a")
	survivingSig := unregSigOfFile(t, host, "unreg-kx", "unreg-kx-b")
	swregDrainSync(t, s)

	trust := s.Classify("unreg-kx", "unreg-kx-a", droppedSig)
	if trust.Accepted() {
		t.Fatalf("F3: dropped key still trusted during hold: %s", trust)
	}
	if _, _, err := s.exec.CheckBinding(executor.ExecRequest{
		AuthID:      "probe",
		StorageJSON: droppedStorage,
	}); err == nil {
		t.Fatal("F3: dropped key executed during unconfirmed window")
	}
	// The surviving key still serves.
	if s.Classify("unreg-kx", "unreg-kx-b", survivingSig) != auth.TrustSigned {
		t.Fatal("surviving key lost signed trust")
	}

	// Clean commit + re-confirmation: revocation stays (durable drop).
	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	if _, _, err := s.exec.CheckBinding(executor.ExecRequest{
		AuthID:      "probe",
		StorageJSON: droppedStorage,
	}); err == nil {
		t.Fatal("F3: dropped key executed after durable drop")
	}
	if got := authFilesFor(host, "unreg-kx"); len(got) != 1 {
		t.Fatalf("post-confirm files = %v, want only surviving key", got)
	}
}

// ---------------------------------------------------------------------------
// F5 — re-create with a DIFFERENT keyset; restart leg stops old service.
// ---------------------------------------------------------------------------

// TestUnconfirmedRecreateDifferentKeyset_safe: delete unconfirmed →
// re-create the same id with a DIFFERENT key (file-name collision
// coverage) — the stale delete hold must not prune ANY of the new
// instance's files.
func TestUnconfirmedRecreateDifferentKeyset_safe(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-rk")
	unregAdhocCred(t, host, "unreg-rk", "adhoc-old")

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-rk"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	// Re-create with a different key — also unconfirmed.
	spec := ovregManagedInstanceSpec("unreg-rk")
	spec.Keys = []string{"unreg-rk-newkey"}
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("re-create: %v", err)
	}
	swregDrainSync(t, s)

	// The new instance's minted file + both ad-hoc files must be intact
	// (the stale delete hold self-invalidates on re-create).
	before := unregMintedDocs(t, host, "unreg-rk")
	if len(before) == 0 {
		t.Fatal("re-created instance minted no credentials")
	}
	unregAssertDocsIntact(t, host, "unreg-rk", before)

	// Clean commit releases everything; the live instance keeps serving.
	unregSetDirsyncFault(s, false)
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("clean commit: %v", err)
	}
	swregDrainSync(t, s)
	if got := authFilesFor(host, "unreg-rk"); len(got) == 0 {
		t.Fatal("re-created instance credentials lost after clean commit")
	}
}

// TestUnconfirmedRestart_stopsOldService: the restart leg of
// restartOldOverlay, hardened — the OLD service is stopped BEFORE the
// new one boots the same auth-dir (two live services would race the
// overlay reads/writes and flake).
func TestUnconfirmedRestart_stopsOldService(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-rs")
	preDeleteOverlay := atregOverlayBytes(t, host)
	if preDeleteOverlay == nil {
		t.Fatal("setup: overlay missing")
	}

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-rs"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	before := unregMintedDocs(t, host, "unreg-rs")
	swregDrainSync(t, s)
	unregAssertDocsIntact(t, host, "unreg-rs", before)

	// Power loss: the unconfirmed dirent is lost — overlay reverts.
	if err := os.WriteFile(overlayPathOf(host), preDeleteOverlay, 0o600); err != nil {
		t.Fatalf("restore overlay: %v", err)
	}
	// Stop the old service BEFORE booting the new one on the same dir.
	s.Stop(2 * time.Second)

	s2 := newManagedService(t, host)
	if s2.current().Config.Instances["unreg-rs"] == nil {
		t.Fatal("restart: unreg-rs missing — resurrected overlay not adopted")
	}
	for name := range before {
		if _, err := os.Stat(filepath.Join(host.authDir, name)); err != nil {
			t.Fatalf("restart: credential %s gone — instance alive, credential dead", name)
		}
	}
}

// ---------------------------------------------------------------------------
// F6 — effective-key diff: config-owned → managed conversion with a
// SUBSET keyset drops the base-only keys exactly like RemoveInstanceKey.
// ---------------------------------------------------------------------------

// TestUnconfirmedBaseToManagedKeyShrink_holdsDroppedKey: the base
// instance ollama-cloud has keys oc-key-1 + oc-key-2. UpdateInstance
// converts it to a managed spec carrying ONLY oc-key-1 — the effective
// keyset shrinks and oc-key-2's signed credential must be held while
// the commit is unconfirmed. The hold diff must compare EFFECTIVE
// before-keys (base keys for a config-owned instance), not just the
// overlay spec's keys — the pre-fix diff saw "no before spec" and
// recorded nothing.
func TestUnconfirmedBaseToManagedKeyShrink_holdsDroppedKey(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	atregDrain(t, s)

	// Base instance minted its signed credentials already.
	before := unregMintedDocs(t, host, "ollama-cloud")
	if len(before) < 2 {
		t.Fatalf("setup: want ≥2 minted files for ollama-cloud, got %v", before)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, unregFileNameFor(t, host, "ollama-cloud", "oc-key-2"))); err != nil {
		t.Fatalf("setup: oc-key-2 credential missing: %v", err)
	}

	unregSetDirsyncFault(s, true)
	one := []string{"oc-key-1"}
	if _, err := s.UpdateInstance("ollama-cloud", management.InstancePatch{Keys: &one}); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("UpdateInstance: %v", err)
	}
	swregDrainSync(t, s)

	// Held: oc-key-2's file survives; the surviving key's file may carry
	// a catalog_rev push stamp (key-drop holds don't block catalog push).
	unregAssertDocsContentIntact(t, host, "ollama-cloud", before)
	// Revoked in memory immediately (F3 semantics apply to every
	// committed keyset).
	if s.Classify("ollama-cloud", "oc-key-2", unregSigOfFile(t, host, "ollama-cloud", "oc-key-2")).Accepted() {
		t.Fatal("F6/F3: dropped base key still trusted after managed conversion")
	}

	// Re-confirm → the dropped key's file is pruned for real.
	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	entries, err := os.ReadDir(host.authDir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(host.authDir, e.Name()))
		var doc struct {
			Instance    string `json:"instance"`
			UpstreamKey string `json:"upstream_key"`
		}
		if json.Unmarshal(raw, &doc) == nil && doc.Instance == "ollama-cloud" && doc.UpstreamKey == "oc-key-2" {
			t.Fatalf("F6: oc-key-2 credential %s survived confirmed key drop", e.Name())
		}
	}
}

// ---------------------------------------------------------------------------
// Probe D — stale pruneIDs must not kill a re-created instance.
// ---------------------------------------------------------------------------

// TestUnconfirmedStalePruneSkipsRecreated: the ORIGINAL delete's pass
// carries pruneIDs=[X] captured at enqueue time. If it lands AFTER X
// was re-created (concurrent delete+create — DeleteInstance's waitSync
// does not block an independent Create), the stale sweep must NOT
// remove the NEW instance's credentials: pruneIDs are validated
// against the CURRENT effective config at run time, not just holds.
func TestUnconfirmedStalePruneSkipsRecreated(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-sd")

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-sd"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("unreg-sd")); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("re-create: %v", err)
	}
	swregDrainSync(t, s)
	adhoc := "provider-hub-adhoc-unreg-sd.json"
	if _, err := os.Stat(filepath.Join(host.authDir, adhoc)); err != nil {
		t.Fatalf("setup: ad-hoc file already gone: %v", err)
	}

	// The STALE prune pass lands — the original delete pass's pruneIDs
	// replayed after the re-create (the production race the oracle
	// probe simulated).
	w := s.enqueueFullSync(s.current().Config, config.Config{Instances: map[string]*config.Instance{}}, "unreg-sd")
	s.waitSync(w)
	swregDrainSync(t, s)

	if _, err := os.Stat(filepath.Join(host.authDir, adhoc)); err != nil {
		t.Fatalf("probe-D: stale delete prune removed the RE-CREATED instance's ad-hoc credential: %v", err)
	}
}

// TestSyncCoalesce_mergesPruneIDs: a newer full pass that coalesces-
// subsumes a pending full pass must MERGE pruneInstances — otherwise
// the pending delete's ad-hoc sweep is silently dropped (the covering
// pass has no record of it). Generation-safe because
// pruneRemovedInstances re-validates IDs against the live config.
func TestSyncCoalesce_mergesPruneIDs(t *testing.T) {
	s := &Service{}
	w := &syncWorker{svc: s}
	w.enqueue(&syncDesired{generation: 1, kind: syncKindFull, pruneInstances: []string{"x-del", "y-del"}})
	w.enqueue(&syncDesired{generation: 2, kind: syncKindFull})
	w.mu.Lock()
	got := append([]string{}, w.pending.pruneInstances...)
	w.mu.Unlock()
	if len(got) != 2 || got[0] != "x-del" || got[1] != "y-del" {
		t.Fatalf("coalesced pending pruneInstances = %v, want [x-del y-del]", got)
	}
	// A third push must NOT disturb the merged full job.
	w.enqueue(&syncDesired{generation: 3, kind: syncKindPush, pushInstanceIDs: []string{"z"}})
	w.mu.Lock()
	got = append([]string{}, w.pending.pruneInstances...)
	kind := w.pending.kind
	w.mu.Unlock()
	if kind != syncKindFull || len(got) != 2 {
		t.Fatalf("after push enqueue: kind=%v pruneIDs=%v", kind, got)
	}
}
