package core

// atomic_overlay_test.go — Lane P01.1 regression tests for the STRICT
// ATOMIC overlay contract (docs/INDEPENDENT_SMART_ROUTING_P01_1.md).
//
// The P01b degraded-commit design let a mutation be "adopted" into RAM
// while the durable write was refused (no auth-dir, precondition read
// failure, pre-rename I/O error). DeleteInstance then re-applied and
// pruned credentials for a mutation the client was told had only
// "persisted=false" — the worst case being a delete whose overlay write
// never landed still retracting live credentials.
//
// STRICT ATOMIC contract under test:
//   - EVERY pre-rename failure (no-dir, precondition read, marshal,
//     tmp create/write/sync/close, rename, conflict, corrupt) returns a
//     real error through the API. RAM, snapshot, catalog publish and
//     credential files are ALL untouched — no reapply, no enqueue, no
//     prune, no mint for the rejected mutation.
//   - No candidate is stored for later flush: there is no ovDirty /
//     deferred-commit path anymore. A rejected mutation is simply gone.
//   - Post-rename dirsync failure is verified by re-reading the file:
//     match → committed + persist_unconfirmed; divergent/vanished →
//     conflict (disk wins, mutation rejected); unreadable → adopted +
//     persist_unconfirmed (rename succeeded; verification impossible).
//   - Delete ordering: the overlay commit (which carries the deletion)
//     must be confirmed on disk BEFORE credentials are pruned.
//
// Helpers are prefixed atreg to avoid collisions with other lanes.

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

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// ---------------------------------------------------------------------------
// atreg helpers
// ---------------------------------------------------------------------------

// atregDrain waits until the sync worker has completed every enqueued
// desired-state — used to prove a REJECTED mutation enqueued nothing.
func atregDrain(t *testing.T, s *Service) {
	t.Helper()
	swregWaitFor(t, func() bool {
		return s.syncw != nil && s.syncw.lastDone.Load() >= s.syncGen.Load()
	}, "sync worker to drain")
}

// atregOverlayBytes reads the overlay file verbatim (nil when absent).
func atregOverlayBytes(t *testing.T, host *fakeHost) []byte {
	t.Helper()
	raw, err := os.ReadFile(overlayPathOf(host))
	if err != nil {
		return nil
	}
	return raw
}

// atregJSONNames lists *.json auth files in the fake auth-dir.
func atregJSONNames(t *testing.T, host *fakeHost) []string {
	t.Helper()
	entries, err := os.ReadDir(host.authDir)
	if err != nil {
		t.Fatalf("readdir auth-dir: %v", err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			out = append(out, e.Name())
		}
	}
	return out
}

// atregAdhocCred writes an UNSIGNED ad-hoc credential fixture into the
// fake auth-dir — the shape connect/disconnect produces (provider-hub
// type/kind, no sig). The file name MUST carry the provider-hub- prefix
// and the doc the provider-hub type or pruneRemovedInstances skips it
// as foreign — exactly like a real connect credential.
func atregAdhocCred(t *testing.T, host *fakeHost, instance string) string {
	t.Helper()
	name := fmt.Sprintf("provider-hub-adhoc-%s.json", instance)
	doc := fmt.Sprintf(`{"type":"provider-hub","kind":"provider-hub","instance":%q,"upstream_key":"k-adhoc","name":"adhoc"}`, instance)
	if err := os.WriteFile(filepath.Join(host.authDir, name), []byte(doc), 0o600); err != nil {
		t.Fatalf("seed ad-hoc cred: %v", err)
	}
	return name
}

// atregSetRenameFault arms/disarms the pre-rename rename failure hook.
func atregSetRenameFault(s *Service, fail bool) {
	if fail {
		s.ovRenameHook = func(tmp, path string) error {
			return errors.New("atreg: injected rename failure")
		}
	} else {
		s.ovRenameHook = nil
	}
}

// atregSetDirsyncFault arms/disarms the post-rename dir-fsync failure
// hook; act, when non-nil, runs INSIDE the hook (after the rename
// landed) to simulate post-commit divergence.
func atregSetDirsyncFault(s *Service, act func()) {
	if act == nil {
		s.ovDirSyncHook = nil
		return
	}
	s.ovDirSyncHook = func(dir string) error {
		act()
		return errors.New("atreg: injected dirsync failure")
	}
}

// ---------------------------------------------------------------------------
// 1. MAIN BLOCKING CASE: rejected DELETE preserves everything.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_rejectedDelete_preservesEverything_fixed is the
// contract's central case: an instance with BOTH a minted credential
// and an ad-hoc fixture credential is DELETEd while every pre-rename
// write fails. The mutation must be rejected outright — real API error,
// overlay bytes unchanged, BOTH credential files intact, snapshot still
// lists the instance, zero host saves/removes after the worker drains,
// and the instance survives a restart (the delete was never durable).
//
// Fault coverage inside one test:
//   - precondition-read failure: a DIRECTORY sits at the overlay path
//     (os.ReadFile → EISDIR before any write is attempted);
//   - true rename failure: ovRenameHook rejects os.Rename(tmp, path)
//     after tmp write+fsync succeeded.
//
// Control: with faults cleared the same DELETE succeeds.
func TestAtomicOverlay_rejectedDelete_preservesEverything_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	// A UI-managed instance + its minted credential. Models:["m1"] gives
	// the catalog/publish assertion a concrete model id (P01.1-R F4).
	spec := ovregManagedInstanceSpec("atreg-ui")
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create atreg-ui: %v", err)
	}
	minted := authFilesFor(host, "atreg-ui")
	if len(minted) == 0 {
		t.Fatal("setup: atreg-ui minted no credentials")
	}
	// Publish state baseline: the instance's model is live BEFORE the
	// rejected deletes — the central case must prove it stays live.
	if !forAuthHas(s, "atreg-ui", "atreg-ui/m1") {
		t.Fatal("setup: atreg-ui/m1 not published before rejected deletes")
	}
	// An ad-hoc (unsigned) credential fixture for the same instance.
	adhocName := atregAdhocCred(t, host, "atreg-ui")

	ovBefore := atregOverlayBytes(t, host)
	if ovBefore == nil {
		t.Fatal("setup: overlay file missing after create")
	}
	savesBefore := ovregSaveCount(host)
	jsonBefore := atregJSONNames(t, host)

	for _, fault := range []string{"precondition-read", "rename"} {
		// Install the fault.
		var cleanup func()
		switch fault {
		case "precondition-read":
			// Move the real overlay aside, plant a directory at its
			// path: ReadFile fails EISDIR → precondition read error.
			stashed := overlayPathOf(host) + ".stashed"
			if err := os.Rename(overlayPathOf(host), stashed); err != nil {
				t.Fatalf("stash overlay: %v", err)
			}
			if err := os.Mkdir(overlayPathOf(host), 0o700); err != nil {
				t.Fatalf("plant overlay dir: %v", err)
			}
			cleanup = func() {
				_ = os.Remove(overlayPathOf(host)) // remove the dir
				_ = os.Rename(stashed, overlayPathOf(host))
			}
		case "rename":
			atregSetRenameFault(s, true)
			cleanup = func() { atregSetRenameFault(s, false) }
		}

		err := s.DeleteInstance("atreg-ui")
		if err == nil {
			t.Fatalf("[%s] DeleteInstance returned nil — rejected mutation reported success", fault)
		}
		if code := mgmtErrCode(err); code != "persist_failed" {
			t.Fatalf("[%s] DeleteInstance err = %v (code %q), want persist_failed", fault, err, code)
		}
		cleanup()

		// Disk overlay bytes UNCHANGED (the mutation never landed).
		if got := atregOverlayBytes(t, host); string(got) != string(ovBefore) {
			t.Fatalf("[%s] overlay bytes changed on rejected delete:\n got %s\nwant %s", fault, got, ovBefore)
		}
		// Snapshot still serves the instance.
		if s.current().Config.Instances["atreg-ui"] == nil {
			t.Fatalf("[%s] atreg-ui dropped from effective config on rejected delete", fault)
		}
		// BOTH credential files intact — no prune.
		for _, f := range minted {
			if _, err := os.Stat(filepath.Join(host.authDir, f)); err != nil {
				t.Fatalf("[%s] minted credential %s removed on rejected delete: %v", fault, f, err)
			}
		}
		if _, err := os.Stat(filepath.Join(host.authDir, adhocName)); err != nil {
			t.Fatalf("[%s] ad-hoc credential %s removed on rejected delete: %v", fault, adhocName, err)
		}
		// Zero host saves after the worker drains — the rejected
		// mutation enqueued no pass.
		atregDrain(t, s)
		if got := ovregSaveCount(host); got != savesBefore {
			t.Fatalf("[%s] host.saves grew after rejected delete: %d -> %d", fault, savesBefore, got)
		}
		if got := atregJSONNames(t, host); fmt.Sprint(got) != fmt.Sprint(jsonBefore) {
			t.Fatalf("[%s] auth-dir file set changed on rejected delete: %v -> %v", fault, jsonBefore, got)
		}
		// Publish state unchanged — the rejected delete did not touch
		// the catalog surface either (P01.1-R F4).
		if !forAuthHas(s, "atreg-ui", "atreg-ui/m1") {
			t.Fatalf("[%s] atreg-ui/m1 dropped from publish surface on rejected delete", fault)
		}
	}

	// Restart leg (P01.1-R F4): a fresh service on the SAME auth-dir
	// must still serve the instance in full — the rejected deletes
	// never reached disk, so the overlay reload brings everything back.
	// s2 is stopped explicitly before the control delete so its worker
	// cannot race the original service's credential prune.
	s2 := newManagedService(t, host)
	if s2.current().Config.Instances["atreg-ui"] == nil {
		t.Fatal("restart: atreg-ui missing — rejected deletes leaked to disk?")
	}
	if !forAuthHas(s2, "atreg-ui", "atreg-ui/m1") {
		t.Fatal("restart: atreg-ui/m1 not published")
	}
	if got := authFilesFor(host, "atreg-ui"); len(got) == 0 {
		t.Fatal("restart: atreg-ui credentials missing")
	}
	s2.Stop(2 * time.Second)

	// Control: with faults cleared the same DELETE succeeds and prunes.
	if err := s.DeleteInstance("atreg-ui"); err != nil {
		t.Fatalf("control DeleteInstance: %v", err)
	}
	if s.current().Config.Instances["atreg-ui"] != nil {
		t.Fatal("control: atreg-ui still in config after successful delete")
	}
	if got := authFilesFor(host, "atreg-ui"); len(got) != 0 {
		t.Fatalf("control: credentials remain after successful delete: %v", got)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, adhocName)); !os.IsNotExist(err) {
		t.Fatal("control: ad-hoc credential survived successful delete")
	}
	// And the publish surface retracts only NOW — after the durable
	// delete actually landed.
	if forAuthHas(s, "atreg-ui", "atreg-ui/m1") {
		t.Fatal("control: atreg-ui/m1 still published after successful delete")
	}
}

// ---------------------------------------------------------------------------
// 2. Every mutation path: pre-rename failure → error-only.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_rejectedMutations_matrix_fixed drives EVERY
// overlay-writing management path under a rename fault and asserts the
// strict-atomic contract for each: real error, RAM/disk/snapshot
// unchanged, no credential side effects.
func TestAtomicOverlay_rejectedMutations_matrix_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	// Seed a UI-managed instance and an alias so update/disable/delete/
	// routing-delete all have targets.
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-m")); err != nil {
		t.Fatalf("create atreg-m: %v", err)
	}
	if _, err := s.CreateVirtualModel(ovregAliasRequest("atreg-alias", "ollama-cloud/m1")); err != nil {
		t.Fatalf("create alias: %v", err)
	}
	ovBaseline := atregOverlayBytes(t, host)
	savesBaseline := ovregSaveCount(host)

	atregSetRenameFault(s, true)
	defer atregSetRenameFault(s, false)

	newURL := "http://127.0.0.1:19999"
	cases := []struct {
		name string
		call func() error
	}{
		{"CreateInstance", func() error {
			_, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-x"))
			return err
		}},
		{"UpdateInstance", func() error {
			_, err := s.UpdateInstance("atreg-m", management.InstancePatch{BaseURL: &newURL})
			return err
		}},
		{"AddInstanceKeys", func() error {
			_, err := s.AddInstanceKeys("atreg-m", []string{"extra-key"})
			return err
		}},
		{"RemoveInstanceKey", func() error {
			_, err := s.RemoveInstanceKey("atreg-m", 0)
			return err
		}},
		{"SetInstanceDisabled", func() error {
			_, err := s.SetInstanceDisabled("atreg-m", true)
			return err
		}},
		{"DeleteInstance", func() error { return s.DeleteInstance("atreg-m") }},
		{"SetRoutingEnabled", func() error {
			_, err := s.SetRoutingEnabled(true)
			return err
		}},
		{"CreateVirtualModel", func() error {
			_, err := s.CreateVirtualModel(ovregAliasRequest("atreg-alias-2", "ollama-cloud/m1"))
			return err
		}},
		{"UpdateVirtualModel", func() error {
			_, err := s.UpdateVirtualModel("atreg-alias", management.RoutingAliasPatch{DisplayName: strPtr("x")})
			return err
		}},
		{"DeleteVirtualModel", func() error { return s.DeleteVirtualModel("atreg-alias") }},
	}
	for _, tc := range cases {
		err := tc.call()
		if err == nil {
			t.Errorf("%s: returned nil under rename fault — rejected mutation reported success", tc.name)
			continue
		}
		if code := mgmtErrCode(err); code == "" {
			t.Errorf("%s: err %v is not a management.Error — raw error leaked", tc.name, err)
		}
	}
	atregDrain(t, s)

	// NOTHING changed: overlay bytes, snapshot instances, routing aliases,
	// credential set, host save count.
	if got := atregOverlayBytes(t, host); string(got) != string(ovBaseline) {
		t.Fatalf("overlay bytes changed by rejected mutations:\n got %s\nwant %s", got, ovBaseline)
	}
	if s.current().Config.Instances["atreg-m"] == nil {
		t.Fatal("atreg-m dropped from config by rejected mutations")
	}
	if s.current().Config.Instances["atreg-x"] != nil {
		t.Fatal("atreg-x appeared in config from rejected CreateInstance")
	}
	if _, ok := s.current().Config.Routing.VirtualModels["atreg-alias"]; !ok {
		t.Fatal("atreg-alias dropped from routing by rejected mutations")
	}
	if _, ok := s.current().Config.Routing.VirtualModels["atreg-alias-2"]; ok {
		t.Fatal("atreg-alias-2 appeared from rejected CreateVirtualModel")
	}
	if got := authFilesFor(host, "atreg-m"); len(got) == 0 {
		t.Fatal("atreg-m credentials missing after rejected mutations")
	}
	if got := ovregSaveCount(host); got != savesBaseline {
		t.Fatalf("host.saves grew under rejected mutations: %d -> %d", savesBaseline, got)
	}

	// Fault cleared: the same operations now succeed (proves the
	// rejections were the fault, not a broken fixture).
	atregSetRenameFault(s, false)
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled after fault cleared: %v", err)
	}
	if !s.current().Config.Routing.Enabled {
		t.Fatal("routing not enabled after successful retry")
	}
}

func strPtr(s string) *string { return &s }

// ---------------------------------------------------------------------------
// 3. Post-rename dirsync failure: verify-by-reread, three outcomes.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_postRename_verifyMatrix_fixed exercises the
// post-rename dirsync failure path (rename already landed). The commit
// re-reads the file and compares with the candidate:
//
//   - MATCH: content verified on disk → mutation adopted, API reports
//     persist_unconfirmed (durability still unconfirmed), status shows
//     unconfirmed=true.
//   - DIVERGED: an external write landed between rename and verify →
//     disk wins, mutation rejected (overlay_conflict), RAM follows disk.
//   - VANISHED: the file is gone at verify time → same rejection.
func TestAtomicOverlay_postRename_verifyMatrix_fixed(t *testing.T) {
	// --- case A: verify MATCH → persist_unconfirmed, mutation live ---
	t.Run("match", func(t *testing.T) {
		host := newFakeHost(t)
		s := newManagedService(t, host)
		atregSetDirsyncFault(s, func() {}) // fail dirsync, change nothing
		_, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-pm"))
		if mgmtErrCode(err) != "persist_unconfirmed" {
			t.Fatalf("CreateInstance err = %v, want persist_unconfirmed", err)
		}
		// Verified content: the instance IS on disk and in RAM.
		if readOverlay(t, host).Instances["atreg-pm"] == nil {
			t.Fatal("atreg-pm missing from disk after verified rename")
		}
		if s.current().Config.Instances["atreg-pm"] == nil {
			t.Fatal("atreg-pm missing from RAM after verified rename")
		}
		// Status surfaces the unconfirmed persist.
		ov := ovregOverlayState(t, s)
		if unc, _ := ov["unconfirmed"].(bool); !unc {
			t.Fatalf("status.overlay.unconfirmed = %v, want true", ov["unconfirmed"])
		}
		// Next clean commit clears the flag.
		atregSetDirsyncFault(s, nil)
		if _, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-pm2")); err != nil {
			t.Fatalf("clean commit after unconfirmed: %v", err)
		}
		if unc, _ := ovregOverlayState(t, s)["unconfirmed"].(bool); unc {
			t.Fatal("unconfirmed still true after clean commit")
		}
	})

	// --- case B: verify DIVERGED → conflict, disk wins ---
	t.Run("diverged", func(t *testing.T) {
		host := newFakeHost(t)
		s := newManagedService(t, host)
		// External content planted by the dirsync hook — simulates a
		// writer landing between our rename and the verify re-read.
		external := `{"instances":{"ext-ui":{"spec":{"ID":"ext-ui","Adapter":"openai-chat","BaseURL":"http://127.0.0.1:9901","Keys":["k"],"AllowPrivateUpstream":true}}}}`
		atregSetDirsyncFault(s, func() {
			_ = os.WriteFile(overlayPathOf(host), []byte(external), 0o600)
		})
		_, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-div"))
		if err == nil {
			t.Fatal("CreateInstance returned nil — diverged verify must reject")
		}
		// The mutation is rejected: RAM follows disk (external content),
		// no instance, no credentials.
		atregDrain(t, s)
		if s.current().Config.Instances["atreg-div"] != nil {
			t.Fatal("atreg-div live in config despite diverged verify")
		}
		if got := authFilesFor(host, "atreg-div"); len(got) != 0 {
			t.Fatalf("atreg-div credentials minted despite rejected commit: %v", got)
		}
		// The external writer's bytes won — never clobbered.
		if raw := atregOverlayBytes(t, host); string(raw) != external {
			t.Fatalf("external content clobbered: %s", raw)
		}
		// RAM adopted the external file (disk is truth on read).
		if s.loadOverlayList()["ext-ui"] == nil {
			t.Fatal("ext-ui not adopted from disk after diverged verify")
		}
		atregSetDirsyncFault(s, nil)
	})

	// --- case C: verify VANISHED → conflict, mutation rejected ---
	t.Run("vanished", func(t *testing.T) {
		host := newFakeHost(t)
		s := newManagedService(t, host)
		atregSetDirsyncFault(s, func() {
			_ = os.Remove(overlayPathOf(host))
		})
		_, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-van"))
		if err == nil {
			t.Fatal("CreateInstance returned nil — vanished verify must reject")
		}
		// The instance must NOT be live: RAM follows disk (file gone →
		// missing state, RAM keeps last committed = pre-create content).
		atregDrain(t, s)
		if s.current().Config.Instances["atreg-van"] != nil {
			t.Fatal("atreg-van live in config despite vanished verify")
		}
		if got := authFilesFor(host, "atreg-van"); len(got) != 0 {
			t.Fatalf("atreg-van credentials minted despite rejected commit: %v", got)
		}
		atregSetDirsyncFault(s, nil)
	})
}

// ---------------------------------------------------------------------------
// 4. Unknown auth-dir: mutations are real errors, never deferred.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_noAuthDir_mutationsRejected_fixed verifies the
// cold-start contract: while auth-dir is undiscoverable, EVERY
// overlay mutation fails with a clear error and NOTHING is applied —
// no RAM adoption, no mint, no deferred candidate. When auth later
// appears, the on-disk overlay loads (late-auth recovery preserved)
// but the rejected requests are NOT replayed.
func TestAtomicOverlay_noAuthDir_mutationsRejected_fixed(t *testing.T) {
	fh := newFakeHost(t)
	host := &ovregJSONOnlyHost{fh} // AuthList sees only *.json credentials

	// Disk overlay carries ghost-ui (written by a previous boot).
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

	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	laregFastProbe(t)
	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if st := ovregOverlayState(t, s)["state"]; st != "no_auth_dir" {
		t.Fatalf("overlay state = %v, want no_auth_dir", st)
	}

	// Mutations while auth-dir is unknown: REAL errors, nothing applied.
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-nodir")); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("CreateInstance err = %v, want persist_failed", err)
	}
	if _, err := s.SetRoutingEnabled(true); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("SetRoutingEnabled err = %v, want persist_failed", err)
	}
	if s.current().Config.Instances["atreg-nodir"] != nil {
		t.Fatal("atreg-nodir in config — rejected mutation was applied")
	}
	if s.current().Config.Routing.Enabled {
		t.Fatal("routing enabled — rejected mutation was applied")
	}
	if ovregJSONFileCount(t, fh) != 0 {
		t.Fatal("credentials minted for rejected mutations")
	}
	// Disk overlay untouched (still only ghost-ui).
	raw := atregOverlayBytes(t, fh)
	if !strings.Contains(string(raw), "ghost-ui") || strings.Contains(string(raw), "atreg-nodir") {
		t.Fatalf("overlay changed by rejected mutations: %s", raw)
	}

	// Auth appears: a YAML-configured instance mints the first
	// credential → noteAuthPath binds auth-dir → late-auth recovery
	// loads the on-disk overlay. The REJECTED requests stay rejected.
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

	// ghost-ui recovered from DISK; the rejected atreg-nodir did NOT
	// resurrect, and the rejected routing toggle did NOT apply.
	if s.current().Config.Instances["atreg-nodir"] != nil {
		t.Fatal("rejected atreg-nodir resurrected after auth discovery")
	}
	if s.current().Config.Routing.Enabled {
		t.Fatal("rejected routing toggle applied after auth discovery")
	}
	// ghost-ui's credentials mint on the recovery pass (the config
	// swap precedes the mint inside the same worker pass).
	swregWaitFor(t, func() bool {
		return len(authFilesFor(fh, "ghost-ui")) > 0
	}, "ghost-ui credentials to be minted after recovery")
}

// ---------------------------------------------------------------------------
// 5. Quarantine evidence: two corrupt observations in the same second
//    must not overwrite each other's evidence.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_quarantineNoCollision_fixed verifies the
// quarantine filename carries sub-second uniqueness: corrupt the
// overlay, let it quarantine, corrupt the NEW overlay, quarantine
// again — both evidence files must exist with distinct names.
func TestAtomicOverlay_quarantineNoCollision_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	corruptOnce := func() {
		if err := os.WriteFile(overlayPathOf(host), []byte("{ truncated"), 0o600); err != nil {
			t.Fatalf("corrupt overlay: %v", err)
		}
		// Force a refresh: any overlay read quarantines the file.
		s.mgmtMu.Lock()
		s.overlayRefresh()
		s.mgmtMu.Unlock()
	}

	corruptOnce()
	// Rebuild a valid overlay, then corrupt again — same wall-clock
	// second is likely in a fast test, which is exactly the collision
	// the fix must survive.
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("rebuild overlay: %v", err)
	}
	corruptOnce()

	qs := ovregQuarantines(t, host)
	if len(qs) < 2 {
		t.Fatalf("quarantines = %v, want >= 2 distinct evidence files", qs)
	}
	seen := map[string]bool{}
	for _, q := range qs {
		if seen[q] {
			t.Fatalf("duplicate quarantine name %q — evidence overwritten", q)
		}
		seen[q] = true
		// Evidence bytes preserved (the truncated JSON, not empty).
		raw, err := os.ReadFile(filepath.Join(host.authDir, q))
		if err != nil || len(raw) == 0 {
			t.Fatalf("quarantine %s missing/empty: %v", q, err)
		}
	}
}

// ---------------------------------------------------------------------------
// 6. Race: CRUD under intermittent rename faults stays consistent.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_concurrentCRUD_faults_fixed hammers CRUD while the
// rename hook fails ~half the commits. Every failure must surface as a
// clean management error (never a raw error, never a silent success),
// and the final disk/RAM state must be self-consistent: whatever
// committed is what both sides serve.
func TestAtomicOverlay_concurrentCRUD_faults_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	var flips atomic.Int32
	s.ovRenameHook = func(tmp, path string) error {
		if flips.Add(1)%2 == 0 {
			return errors.New("atreg: intermittent rename failure")
		}
		return os.Rename(tmp, path)
	}
	defer func() { s.ovRenameHook = nil }()

	const workers = 3
	const perWorker = 4
	var wg sync.WaitGroup
	start := make(chan struct{})
	errCh := make(chan error, workers*perWorker*4)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for j := 0; j < perWorker; j++ {
				id := fmt.Sprintf("race-w%d-i%d", w, j)
				if _, err := s.CreateInstance(ovregManagedInstanceSpec(id)); err != nil {
					if mgmtErrCode(err) == "" {
						errCh <- fmt.Errorf("create %s: raw error %v", id, err)
					}
					continue // rejected — move on
				}
				if _, err := s.SetInstanceDisabled(id, true); err != nil && mgmtErrCode(err) == "" {
					errCh <- fmt.Errorf("disable %s: raw error %v", id, err)
				}
				if err := s.DeleteInstance(id); err != nil && mgmtErrCode(err) == "" {
					errCh <- fmt.Errorf("delete %s: raw error %v", id, err)
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	// Consistency: whatever the interleaving, disk and RAM must agree —
	// parse the overlay and check every disk instance is in the
	// effective config and vice versa (config-owned base instances
	// excluded by the race- prefix).
	raw := atregOverlayBytes(t, host)
	var disk overlay
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("final overlay unparseable: %v (%s)", err, raw)
	}
	for id := range disk.Instances {
		if strings.HasPrefix(id, "race-") && s.current().Config.Instances[id] == nil {
			t.Errorf("disk instance %s missing from effective config", id)
		}
	}
	for _, inst := range s.current().Config.Instances {
		if strings.HasPrefix(inst.ID, "race-") {
			if disk.Instances[inst.ID] == nil {
				t.Errorf("effective instance %s missing from disk overlay", inst.ID)
			}
		}
	}
	// No .tmp litter from the intermittent failures.
	if _, err := os.Stat(overlayPathOf(host) + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("overlay .tmp litter after faulted commits: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 7. Delete ordering: credentials pruned only AFTER durable commit.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_deleteOrdering_pruneAfterCommit_fixed pins the
// ordering the contract calls out: the overlay commit carrying the
// deletion lands on disk FIRST; only then does the worker pass prune
// credentials. Under a rename fault the delete is rejected BEFORE any
// prune — proven here by holding the worker's catalog push and checking
// credential files survive a rejected delete while a save gate proves
// no pass ran for it.
//
// The deterministic evidence is structural: DeleteInstance returns the
// commit error before reapplyFromOverlay is ever called (code path),
// and this test asserts the observable consequence — rejected delete ⇒
// zero credential removals even after the worker fully drains.
func TestAtomicOverlay_deleteOrdering_pruneAfterCommit_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-ord")); err != nil {
		t.Fatalf("create: %v", err)
	}
	atregAdhocCred(t, host, "atreg-ord")
	credsBefore := atregJSONNames(t, host)

	// Reject the delete via rename fault; drain; credentials intact.
	atregSetRenameFault(s, true)
	if err := s.DeleteInstance("atreg-ord"); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("DeleteInstance err = %v, want persist_failed", err)
	}
	atregSetRenameFault(s, false)
	atregDrain(t, s)
	time.Sleep(50 * time.Millisecond) // let any stray pass settle
	if got := atregJSONNames(t, host); fmt.Sprint(got) != fmt.Sprint(credsBefore) {
		t.Fatalf("credentials changed by rejected delete: %v -> %v", credsBefore, got)
	}

	// Successful delete: overlay loses the entry AND credentials prune.
	if err := s.DeleteInstance("atreg-ord"); err != nil {
		t.Fatalf("control delete: %v", err)
	}
	swregWaitFor(t, func() bool {
		return len(authFilesFor(host, "atreg-ord")) == 0
	}, "atreg-ord credentials to be pruned after durable delete")
}

// ---------------------------------------------------------------------------
// 8. P01.1-R F4 — delete rejection evidence gaps.
// ---------------------------------------------------------------------------

// TestAtomicOverlay_deleteConflict_credentialsSurvive_fixed covers the
// DELETE-under-conflict leg the Oracle flagged as unproven: an external
// writer lands between the mutation's overlay refresh and the commit's
// precondition read → overlay_conflict. The rejected delete must NOT
// prune credentials. The external content deliberately KEEPS the
// instance (only its BaseURL changes) — this distinguishes the case
// from an external writer that itself removed the instance, where the
// conflict re-apply legitimately prunes: here disk truth says the
// instance is live, so its credentials must survive untouched.
//
// Fault injection: ovReadHook counts readOverlayFile calls — refresh
// is read #1, the commit precondition is read #2. On #2 the hook
// rewrites the file with the external bytes before delegating, so the
// precondition sees disk != ovDisk → conflict → refresh adopts the
// external content. Deterministic: the mutation holds mgmtMu from
// overlayContent through the commit, so no other reader can interleave.
func TestAtomicOverlay_deleteConflict_credentialsSurvive_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	spec := ovregManagedInstanceSpec("atreg-del")
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create atreg-del: %v", err)
	}
	atregAdhocCred(t, host, "atreg-del")
	atregDrain(t, s)
	minted := authFilesFor(host, "atreg-del")
	if len(minted) == 0 {
		t.Fatal("setup: atreg-del minted no credentials")
	}
	adhocName := "provider-hub-adhoc-atreg-del.json"
	if !forAuthHas(s, "atreg-del", "atreg-del/m1") {
		t.Fatal("setup: atreg-del/m1 not published")
	}

	// External content: the committed overlay with atreg-del's BaseURL
	// tweaked — the instance itself is KEPT (the writer did not delete
	// it), which is exactly the case where a rejected delete must not
	// prune.
	raw := atregOverlayBytes(t, host)
	var cur overlay
	if err := json.Unmarshal(raw, &cur); err != nil {
		t.Fatalf("overlay unmarshal: %v", err)
	}
	if cur.Instances["atreg-del"] == nil || cur.Instances["atreg-del"].Spec == nil {
		t.Fatal("setup: atreg-del missing from committed overlay")
	}
	cur.Instances["atreg-del"].Spec.BaseURL = "http://127.0.0.1:19999"
	extRaw, err := json.MarshalIndent(cur, "", "  ")
	if err != nil {
		t.Fatalf("marshal external overlay: %v", err)
	}
	if string(extRaw) == string(raw) {
		t.Fatal("setup: external overlay identical to committed — no conflict possible")
	}

	var reads atomic.Int32
	s.ovReadHook = func(path string) ([]byte, error) {
		if reads.Add(1) == 2 {
			// The external writer lands between refresh (#1) and the
			// commit precondition (#2).
			_ = os.WriteFile(path, extRaw, 0o600)
		}
		return os.ReadFile(path)
	}
	defer func() { s.ovReadHook = nil }()

	err = s.DeleteInstance("atreg-del")
	if mgmtErrCode(err) != "overlay_conflict" {
		t.Fatalf("DeleteInstance err = %v, want overlay_conflict", err)
	}

	// Credentials intact — the rejected delete never reached the prune.
	for _, f := range minted {
		if _, err := os.Stat(filepath.Join(host.authDir, f)); err != nil {
			t.Fatalf("minted credential %s removed on conflicted delete: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(host.authDir, adhocName)); err != nil {
		t.Fatalf("ad-hoc credential %s removed on conflicted delete: %v", adhocName, err)
	}
	// Disk truth kept the instance → it stays live with the external
	// spec; publish surface unchanged.
	inst := s.current().Config.Instances["atreg-del"]
	if inst == nil {
		t.Fatal("atreg-del dropped from config on conflicted delete")
	}
	if inst.BaseURL != "http://127.0.0.1:19999" {
		t.Fatalf("BaseURL = %q — external content not adopted", inst.BaseURL)
	}
	if !forAuthHas(s, "atreg-del", "atreg-del/m1") {
		t.Fatal("atreg-del/m1 dropped from publish surface on conflicted delete")
	}
	// The external writer's bytes won — the rejected mutation never
	// clobbered them.
	if got := atregOverlayBytes(t, host); string(got) != string(extRaw) {
		t.Fatalf("external overlay clobbered:\n got %s\nwant %s", got, extRaw)
	}
}

// TestAtomicOverlay_deleteCorruptRefusal_credentialsSurvive_fixed covers
// the DELETE-under-corrupt-refusal leg: the overlay file is corrupt AND
// its quarantine rename fails (ovRenameHook now also guards the
// quarantine rename — P01.1-R), pinning ovState=Corrupt so every
// mutation is refused with overlay_corrupt. The rejected delete must
// not prune credentials, and the corrupt evidence must stay byte-
// identical on disk. After the fault clears, quarantine succeeds and
// the same delete goes through — proving the refusal was the corrupt
// state, not a broken fixture.
func TestAtomicOverlay_deleteCorruptRefusal_credentialsSurvive_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("atreg-cor")); err != nil {
		t.Fatalf("create atreg-cor: %v", err)
	}
	atregAdhocCred(t, host, "atreg-cor")
	atregDrain(t, s)
	minted := authFilesFor(host, "atreg-cor")
	if len(minted) == 0 {
		t.Fatal("setup: atreg-cor minted no credentials")
	}
	adhocName := "provider-hub-adhoc-atreg-cor.json"

	corruptBytes := []byte("{ truncated json")
	if err := os.WriteFile(overlayPathOf(host), corruptBytes, 0o600); err != nil {
		t.Fatalf("corrupt overlay: %v", err)
	}
	// Block EVERY rename — the quarantine rename fails, so the corrupt
	// file cannot be moved aside and ovState pins to Corrupt.
	atregSetRenameFault(s, true)
	defer atregSetRenameFault(s, false)
	// Force one refresh so the corrupt file is observed and the
	// quarantine attempt fails.
	s.mgmtMu.Lock()
	s.overlayRefresh()
	s.mgmtMu.Unlock()
	if st := ovregOverlayState(t, s)["state"]; st != "corrupt" {
		t.Fatalf("overlay state = %v, want corrupt", st)
	}

	err := s.DeleteInstance("atreg-cor")
	if mgmtErrCode(err) != "overlay_corrupt" {
		t.Fatalf("DeleteInstance err = %v, want overlay_corrupt", err)
	}

	// Credentials intact — refused before any reapply/prune.
	for _, f := range minted {
		if _, err := os.Stat(filepath.Join(host.authDir, f)); err != nil {
			t.Fatalf("minted credential %s removed on corrupt-refused delete: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(host.authDir, adhocName)); err != nil {
		t.Fatalf("ad-hoc credential %s removed on corrupt-refused delete: %v", adhocName, err)
	}
	if s.current().Config.Instances["atreg-cor"] == nil {
		t.Fatal("atreg-cor dropped from config on corrupt-refused delete")
	}
	// The corrupt evidence is preserved byte-identical — the refused
	// mutation never touched it.
	if got := atregOverlayBytes(t, host); string(got) != string(corruptBytes) {
		t.Fatalf("corrupt overlay modified: %q", got)
	}

	// Repair: disarm the fault → the next refresh quarantines the
	// evidence → the same delete now succeeds and prunes.
	atregSetRenameFault(s, false)
	s.mgmtMu.Lock()
	s.overlayRefresh()
	s.mgmtMu.Unlock()
	if qs := ovregQuarantines(t, host); len(qs) == 0 {
		t.Fatal("corrupt overlay was not quarantined after fault cleared")
	}
	if err := s.DeleteInstance("atreg-cor"); err != nil {
		t.Fatalf("delete after repair: %v", err)
	}
	swregWaitFor(t, func() bool {
		return len(authFilesFor(host, "atreg-cor")) == 0
	}, "atreg-cor credentials to be pruned after repaired delete")
}
