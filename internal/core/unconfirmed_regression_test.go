package core

// P01.2 regression tests — credential preservation while an overlay
// commit's durability is UNCONFIRMED (post-rename dirsync failure).
//
// The P01.1 bug these tests pin down: confirmOverlayCommit reports
// committed=true + persist_unconfirmed when the rename landed but the
// directory fsync failed (verify MATCH or verify UNREADABLE). The
// mutation is then re-applied in RAM and the sync worker's ordinary
// reconcile prunes the "removed" instance's credentials — but the
// overlay dirent was never fsynced, so a power loss can resurrect the
// OLD overlay (instance back) while its credentials are already gone:
// "instance sống credential chết".
//
// Contract under test (docs/INDEPENDENT_SMART_ROUTING_P01_2.md):
//   - revocation (in-memory) is separated from physical deletion:
//     the deleted/disabled/dropped-key instance must stop serving
//     immediately, but its credential FILES stay byte-identical until
//     the commit is re-confirmed durable (dirsync success) or
//     superseded by a clean commit.
//   - re-confirmation is bounded and generation-safe: a later clean
//     commit confirms every earlier pending mutation; a re-created
//     instance with the same ID is never touched by a stale hold.
//   - /status surfaces the pending holds.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// unregSetDirsyncFault arms a post-rename dirsync failure. Unlike
// atregSetDirsyncFault (act-inside-hook), this variant is a plain
// always-fail hook for tests that keep dirsync broken across several
// mutations.
func unregSetDirsyncFault(s *Service, fail bool) {
	if fail {
		s.ovDirSyncHook = func(dir string) error {
			return errors.New("unreg: injected dirsync failure")
		}
	} else {
		s.ovDirSyncHook = nil
	}
}

// unregFailNthRead hooks ovReadHook so the Nth readOverlayFile call
// after arming returns an error — used to make the post-rename VERIFY
// read (confirmOverlayCommit's third read: refresh, precondition,
// verify) fail while every earlier read succeeds. armed is a pointer
// to the test's flag: the hook consults it on every read so the test
// can disarm without racing the mutation's own reads.
func unregFailNthRead(s *Service, armed *atomic.Bool, n int32) {
	var reads atomic.Int32
	s.ovReadHook = func(path string) ([]byte, error) {
		if armed.Load() && reads.Add(1) == n {
			return nil, errors.New("unreg: injected verify-read failure")
		}
		return os.ReadFile(path)
	}
}

// unregMintedDocs snapshots the raw bytes of every provider-hub auth
// file for instance — the "credential data must not be overwritten"
// assertion compares bytes, not just names.
func unregMintedDocs(t *testing.T, host *fakeHost, instance string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, name := range authFilesFor(host, instance) {
		raw, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		out[name] = raw
	}
	return out
}

// unregAssertDocsIntact verifies every snapshotted credential file is
// still present AND byte-identical — the physical-deletion hold.
func unregAssertDocsIntact(t *testing.T, host *fakeHost, instance string, want map[string][]byte) {
	t.Helper()
	for name, raw := range want {
		got, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("credential %s removed/rewritten while commit unconfirmed: %v", name, err)
		}
		if string(got) != string(raw) {
			t.Fatalf("credential %s content changed while commit unconfirmed", name)
		}
	}
}

// unregAssertDocsContentIntact is the key-drop variant: a holdKeyDrop
// hold protects the DROPPED key's signed files from prune, but it does
// NOT block the instance-wide catalog push (holdBlocksInstanceFiles only
// covers holdDelete/holdDisable). The surviving key's file therefore
// legitimately gets its catalog_rev re-stamped while the commit is
// unconfirmed — a push stamp, not a commit mutation. This helper asserts
// every field EXCEPT catalog_rev stays identical; the dropped key's own
// file is still covered because a push never targets it (classifyCfg
// rejects TrustKeyDropped) so its catalog_rev cannot move either.
func unregAssertDocsContentIntact(t *testing.T, host *fakeHost, instance string, want map[string][]byte) {
	t.Helper()
	for name, raw := range want {
		got, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("credential %s removed/rewritten while commit unconfirmed: %v", name, err)
		}
		if !unregDocEqualModuloCatalogRev(raw, got) {
			t.Fatalf("credential %s content changed (beyond catalog_rev) while commit unconfirmed", name)
		}
	}
}

// unregDocEqualModuloCatalogRev compares two auth docs field-by-field,
// ignoring only the volatile catalog_rev push stamp.
func unregDocEqualModuloCatalogRev(a, b []byte) bool {
	var da, db map[string]json.RawMessage
	if json.Unmarshal(a, &da) != nil || json.Unmarshal(b, &db) != nil {
		return false
	}
	delete(da, "catalog_rev")
	delete(db, "catalog_rev")
	return reflect.DeepEqual(da, db)
}

// unregSetupInstance creates a UI-managed instance (Models:["m1"] so the
// publish surface has a concrete id), lets the worker mint its signed
// credential, and adds an unsigned ad-hoc credential — the full file
// set a delete/key-drop must preserve while unconfirmed.
func unregSetupInstance(t *testing.T, host *fakeHost, id string) *Service {
	t.Helper()
	s := newManagedService(t, host)
	spec := ovregManagedInstanceSpec(id)
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
	atregAdhocCred(t, host, id)
	atregDrain(t, s)
	if got := authFilesFor(host, id); len(got) == 0 {
		t.Fatalf("setup: %s minted no credentials", id)
	}
	return s
}

// ---------------------------------------------------------------------------
// 1. DELETE under unconfirmed commit — both verify outcomes.
// ---------------------------------------------------------------------------

// TestUnconfirmedDelete_holdsCredentials_match: rename landed, verify
// re-read MATCHED the candidate → persist_unconfirmed. The deletion is
// live on disk (presumed), RAM revoked it — but the dirent was never
// fsynced. The worker must NOT prune the credentials; they stay
// byte-identical until the commit is re-confirmed.
func TestUnconfirmedDelete_holdsCredentials_match(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-del")
	before := unregMintedDocs(t, host, "unreg-del")
	if len(before) < 2 {
		t.Fatalf("setup: want minted + ad-hoc files, got %v", before)
	}
	savesBefore := ovregSaveCount(host)

	unregSetDirsyncFault(s, true)
	err := s.DeleteInstance("unreg-del")
	if mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("DeleteInstance err = %v, want persist_unconfirmed", err)
	}
	// Revocation is immediate: the instance is gone from the effective
	// config and publishes nothing — the delete DID land in RAM.
	if s.current().Config.Instances["unreg-del"] != nil {
		t.Fatal("unreg-del still in effective config after committed delete")
	}
	if forAuthHas(s, "unreg-del", "unreg-del/m1") {
		t.Fatal("unreg-del/m1 still published after delete")
	}

	// Worker runs its full pass — under P01.1 this pruned every
	// credential of the deleted instance.
	swregDrainSync(t, s)

	// THE BUG (P01.1): files are gone here. The fix must keep them.
	unregAssertDocsIntact(t, host, "unreg-del", before)
	if got := ovregSaveCount(host); got != savesBefore {
		t.Fatalf("worker re-saved %d auth files while delete unconfirmed", got-savesBefore)
	}

	// Re-confirmation: dirsync works again → the pending hold resolves
	// and the REAL prune runs exactly once.
	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	if got := authFilesFor(host, "unreg-del"); len(got) != 0 {
		t.Fatalf("credentials not pruned after re-confirmation: %v", got)
	}
}

// TestUnconfirmedDelete_holdsCredentials_unreadableVerify: same delete,
// but the post-rename verify read FAILS (confirmOverlayCommit's
// unreadable branch — presumed live, persist_unconfirmed). Identical
// hold contract.
func TestUnconfirmedDelete_holdsCredentials_unreadableVerify(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-uv")
	before := unregMintedDocs(t, host, "unreg-uv")

	var armed atomic.Bool
	unregFailNthRead(s, &armed, 3) // refresh(1) precondition(2) verify(3)
	armed.Store(true)
	unregSetDirsyncFault(s, true)
	err := s.DeleteInstance("unreg-uv")
	armed.Store(false) // later reads (refresh/precondition of next commits) succeed
	if mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("DeleteInstance err = %v, want persist_unconfirmed", err)
	}
	if s.current().Config.Instances["unreg-uv"] != nil {
		t.Fatal("unreg-uv still in effective config after committed delete")
	}
	swregDrainSync(t, s)
	unregAssertDocsIntact(t, host, "unreg-uv", before)

	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	if got := authFilesFor(host, "unreg-uv"); len(got) != 0 {
		t.Fatalf("credentials not pruned after re-confirmation: %v", got)
	}
}

// TestUnconfirmedDelete_holdSurvivesFurtherPasses: while the delete is
// unconfirmed, ANOTHER full pass (a second mutation's commit + reapply)
// must not leak the prune — the hold is keyed to the pending commit,
// not to the pass that carried it.
func TestUnconfirmedDelete_holdSurvivesFurtherPasses(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-hold")
	before := unregMintedDocs(t, host, "unreg-hold")

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-hold"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	// A second, unrelated mutation commits unconfirmed too — its pass
	// must not prune unreg-hold's credentials either.
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("unreg-other")); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("create other: %v", err)
	}
	swregDrainSync(t, s)
	unregAssertDocsIntact(t, host, "unreg-hold", before)
	// The other instance's own credentials are fine (its commit is
	// equally unconfirmed but nothing revokes it).
	if got := authFilesFor(host, "unreg-other"); len(got) == 0 {
		t.Fatal("unreg-other minted no credentials")
	}

	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	if got := authFilesFor(host, "unreg-hold"); len(got) != 0 {
		t.Fatalf("unreg-hold credentials not pruned after re-confirmation: %v", got)
	}
}

// ---------------------------------------------------------------------------
// 2. Key removal under unconfirmed commit.
// ---------------------------------------------------------------------------

// TestUnconfirmedKeyDrop_holdsSignedCredential: RemoveInstanceKey's
// commit is unconfirmed → the dropped key's SIGNED credential file must
// survive byte-identical (reconcile would otherwise prune it as a
// dropped-key signed file). The instance itself keeps serving.
func TestUnconfirmedKeyDrop_holdsSignedCredential(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	spec := ovregManagedInstanceSpec("unreg-key")
	spec.Keys = []string{"unreg-key-a", "unreg-key-b"}
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	atregDrain(t, s)
	before := unregMintedDocs(t, host, "unreg-key")
	if len(before) != 2 {
		t.Fatalf("setup: want 2 minted files, got %v", before)
	}

	unregSetDirsyncFault(s, true)
	// keys[0] = "unreg-key-a" (view ordering = spec order).
	if _, err := s.RemoveInstanceKey("unreg-key", 0); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("RemoveInstanceKey err = %v, want persist_unconfirmed", err)
	}
	swregDrainSync(t, s)
	// Key-drop holds do NOT block the instance-wide catalog push: the
	// surviving key's file gets a catalog_rev re-stamp (push stamp, not a
	// commit mutation). Assert content identity modulo catalog_rev.
	unregAssertDocsContentIntact(t, host, "unreg-key", before)

	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	// After confirmation the dropped key's signed file IS pruned —
	// exactly one file remains (the surviving key).
	got := authFilesFor(host, "unreg-key")
	if len(got) != 1 {
		t.Fatalf("post-confirm files = %v, want exactly the surviving key", got)
	}
	// The surviving credential still serves.
	if !forAuthHas(s, "unreg-key", "unreg-key/m1") {
		t.Fatal("unreg-key/m1 not published after key-drop confirmation")
	}
}

// ---------------------------------------------------------------------------
// 3. Disable under unconfirmed commit — flag write held, revoke live.
// ---------------------------------------------------------------------------

// TestUnconfirmedDisable_holdsFlagWrite: SetInstanceDisabled(true) with
// an unconfirmed commit must NOT rewrite the credential files (the
// disabled flag write is a file mutation — held until confirmed), while
// the in-memory revocation (ModelsForAuth publishes nothing) is
// immediate.
func TestUnconfirmedDisable_holdsFlagWrite(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-dis")
	before := unregMintedDocs(t, host, "unreg-dis")

	unregSetDirsyncFault(s, true)
	if _, err := s.SetInstanceDisabled("unreg-dis", true); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("SetInstanceDisabled err = %v, want persist_unconfirmed", err)
	}
	// In-memory revocation is immediate.
	if forAuthHas(s, "unreg-dis", "unreg-dis/m1") {
		t.Fatal("unreg-dis/m1 still published while disable unconfirmed")
	}
	swregDrainSync(t, s)
	// Files byte-identical — no disabled:true rewrite landed.
	unregAssertDocsIntact(t, host, "unreg-dis", before)

	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	// After confirmation the flag write lands: files now carry
	// disabled:true (content legitimately changed — assert the flag,
	// not byte-equality).
	files := authFilesFor(host, "unreg-dis")
	if len(files) == 0 {
		t.Fatal("credentials vanished after disable confirmation")
	}
	for _, name := range files {
		raw, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(raw), `"disabled":true`) {
			t.Fatalf("%s missing disabled flag after confirmed disable: %s", name, raw)
		}
	}
}

// TestUnconfirmedUpdateKeyShrink_holdsSignedCredential: UpdateInstance
// (PUT) shrinking the keyset is the same hazard as RemoveInstanceKey —
// the diff-based hold must catch dropped keys regardless of which
// mutation produced them.
func TestUnconfirmedUpdateKeyShrink_holdsSignedCredential(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	spec := ovregManagedInstanceSpec("unreg-upd")
	spec.Keys = []string{"unreg-upd-a", "unreg-upd-b"}
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	atregDrain(t, s)
	before := unregMintedDocs(t, host, "unreg-upd")
	if len(before) != 2 {
		t.Fatalf("setup: want 2 minted files, got %v", before)
	}

	unregSetDirsyncFault(s, true)
	one := []string{"unreg-upd-b"} // drop key-a via PUT
	if _, err := s.UpdateInstance("unreg-upd", management.InstancePatch{Keys: &one}); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("UpdateInstance err = %v, want persist_unconfirmed", err)
	}
	swregDrainSync(t, s)
	// Same key-drop hold semantics as RemoveInstanceKey: the surviving
	// key's catalog_rev may be re-stamped by the catalog push.
	unregAssertDocsContentIntact(t, host, "unreg-upd", before)

	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	got := authFilesFor(host, "unreg-upd")
	if len(got) != 1 {
		t.Fatalf("post-confirm files = %v, want exactly the surviving key", got)
	}
}

// TestUnconfirmedDisableEnable_roundtrip: disable then re-enable while
// dirsync stays broken — two unconfirmed commits, two holds. Neither
// flag write may land early; after re-confirmation the NET state
// (enabled) is what the files converge to.
func TestUnconfirmedDisableEnable_roundtrip(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-de")
	before := unregMintedDocs(t, host, "unreg-de")

	unregSetDirsyncFault(s, true)
	if _, err := s.SetInstanceDisabled("unreg-de", true); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("disable: %v", err)
	}
	if _, err := s.SetInstanceDisabled("unreg-de", false); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("enable: %v", err)
	}
	swregDrainSync(t, s)
	// Net committed state = enabled → files must remain byte-identical
	// (no disabled:true ever written during the held window).
	unregAssertDocsIntact(t, host, "unreg-de", before)

	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	// Confirmed enabled → files stay enabled (no disabled flag).
	for _, name := range authFilesFor(host, "unreg-de") {
		raw, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(raw), `"disabled":true`) {
			t.Fatalf("%s carries stale disabled flag after confirmed enable: %s", name, raw)
		}
	}
	if !forAuthHas(s, "unreg-de", "unreg-de/m1") {
		t.Fatal("unreg-de/m1 not published after confirmed enable")
	}
}

// ---------------------------------------------------------------------------
// 4. Supersede + re-create safety.
// ---------------------------------------------------------------------------

// TestUnconfirmedDelete_recreateSameID_safe: an unconfirmed delete is
// superseded by a clean re-create of the SAME id. The stale hold must
// not prune the new instance's credentials — holds are keyed to the
// committed state, and the clean commit both confirms the old dirent
// and replaces the overlay content.
func TestUnconfirmedDelete_recreateSameID_safe(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-re")

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-re"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	// Re-create the same id while dirsync is STILL broken — also
	// unconfirmed (its own hold), and it must not be pruned by the
	// stale delete hold either. CreateInstance's waitSync already
	// covered the mint pass, but drain again so the snapshot below is
	// complete.
	if _, err := s.CreateInstance(ovregManagedInstanceSpec("unreg-re")); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("re-create: %v", err)
	}
	swregDrainSync(t, s)
	// The re-created instance's credentials must exist AND stay
	// byte-identical — a stale delete-hold keyed only by instance ID
	// would prune them here.
	recreated := unregMintedDocs(t, host, "unreg-re")
	if len(recreated) == 0 {
		t.Fatal("re-created instance minted no credentials")
	}
	unregAssertDocsIntact(t, host, "unreg-re", recreated)
	if s.current().Config.Instances["unreg-re"] == nil {
		t.Fatal("re-created instance missing from effective config")
	}

	// Clean commit on top confirms everything: holds resolve and the
	// live instance keeps its credentials (names may be re-saved by
	// catalog pushes — assert presence, not bytes).
	unregSetDirsyncFault(s, false)
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("clean commit: %v", err)
	}
	swregDrainSync(t, s)
	if got := authFilesFor(host, "unreg-re"); len(got) == 0 {
		t.Fatal("re-created instance credentials lost after clean commit")
	}
}

// TestUnconfirmedDelete_statusSurface: /status.overlay reports the
// pending credential hold so operators can see WHY files are retained.
func TestUnconfirmedDelete_statusSurface(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-st")

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-st"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	ov := ovregOverlayState(t, s)
	holds, ok := ov["pending_holds"].([]map[string]any)
	if !ok || len(holds) == 0 {
		t.Fatalf("status.overlay.pending_holds = %v, want non-empty", ov["pending_holds"])
	}
	found := false
	for _, m := range holds {
		if m["instance"] == "unreg-st" && m["kind"] == "delete" {
			found = true
		}
	}
	if !found {
		t.Fatalf("pending_holds missing unreg-st delete entry: %v", holds)
	}
	unregSetDirsyncFault(s, false)
	s.reconfirmUnconfirmed()
	swregDrainSync(t, s)
	if holds, _ := ovregOverlayState(t, s)["pending_holds"].([]map[string]any); len(holds) != 0 {
		t.Fatalf("pending_holds not cleared after re-confirmation: %v", holds)
	}
}

// TestUnconfirmedDelete_restartOldOverlay: the power-loss leg — the
// unconfirmed delete's dirent is LOST, so a restarted service reads the
// OLD overlay (instance still declared) and must find its credentials
// INTACT (they were held, never pruned). This is the exact resurrection
// scenario the lane exists for: "instance sống credential chết" becomes
// "instance sống credential sống".
func TestUnconfirmedDelete_restartOldOverlay(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "unreg-boot")

	// The pre-delete overlay bytes — what a lost dirent resurrects.
	preDeleteOverlay := atregOverlayBytes(t, host)
	if preDeleteOverlay == nil {
		t.Fatal("setup: overlay missing")
	}

	unregSetDirsyncFault(s, true)
	if err := s.DeleteInstance("unreg-boot"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	before := unregMintedDocs(t, host, "unreg-boot")
	swregDrainSync(t, s)
	// The hold must have kept every credential byte-identical — if the
	// prune already ran, the restart leg below would be vacuous.
	unregAssertDocsIntact(t, host, "unreg-boot", before)
	if len(before) == 0 {
		t.Fatal("setup: no credentials to preserve")
	}

	// Power loss: the unconfirmed dirent never became durable — the
	// overlay file reverts to its pre-delete content.
	if err := os.WriteFile(overlayPathOf(host), preDeleteOverlay, 0o600); err != nil {
		t.Fatalf("restore pre-delete overlay: %v", err)
	}

	// Restart: a NEW service on the same auth-dir adopts the resurrected
	// overlay — the instance is back AND its credentials must still be
	// there (the whole point of the hold).
	s2 := newManagedService(t, host)
	if s2.current().Config.Instances["unreg-boot"] == nil {
		t.Fatal("restart: unreg-boot missing — resurrected overlay not adopted")
	}
	if !forAuthHas(s2, "unreg-boot", "unreg-boot/m1") {
		t.Fatal("restart: unreg-boot/m1 not published — credential lost?")
	}
	for name := range before {
		if _, err := os.Stat(filepath.Join(host.authDir, name)); err != nil {
			t.Fatalf("restart: credential %s gone — instance alive, credential dead", name)
		}
	}

	// Control on the SAME service that owns the resurrected state: with
	// dirsync healthy the delete commits durably and the prune runs.
	unregSetDirsyncFault(s2, false)
	if err := s2.DeleteInstance("unreg-boot"); err != nil {
		t.Fatalf("control delete: %v", err)
	}
	swregDrainSync(t, s2)
	if got := authFilesFor(host, "unreg-boot"); len(got) != 0 {
		t.Fatalf("control: credentials remain after durable delete: %v", got)
	}
}
