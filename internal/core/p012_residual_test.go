package core

// P02 §4.4 residual-risk probes for the P01.2 credential-hold design.
// These tests VERIFY current behavior — they do not change production
// code. Each test documents whether the risk reproduces as inert
// (safe), data-loss, or wrong-authority.
//
//   LOW-3: TOCTOU between pruneRemovedInstances' filter/scan and
//          removeFile — a connect-callback AuthSave (off-worker) lands
//          a credential for an instance deleted mid-flight.
//   LOW-1: syncGen.Add + syncw.enqueue are not atomic — generation
//          inversion between concurrent enqueuers.
//   LOW-2: restart before the cleanup pass runs — orphan files of a
//          durably deleted instance.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
)

// ---------------------------------------------------------------------------
// LOW-3 — connect callback AuthSave racing a delete's prune pass.
// ---------------------------------------------------------------------------

// TestP012Residual_ConnectCallbackAfterDelete_orphanInert: the connect
// callback path (ccSaveCredential → host.AuthSave) runs on the HTTP
// handler goroutine — OUTSIDE the sync worker. A credential saved for
// an instance whose delete already committed lands on disk AFTER
// pruneRemovedInstances scanned: it is not in the scan's entries, so
// removeFile never sees it — an ORPHAN file. The question §4.4 asks:
// is the orphan inert (cannot serve, cannot resurrect authority) or a
// data-loss/wrong-authority bug?
//
// Expected (verified): the file persists but is INERT — ParseAuth
// rejects it (TrustUnknownInstance: instance absent from effective
// config), CheckBinding refuses execution, and no worker path ever
// re-registers it. It is dead weight on disk, not a live credential.
func TestP012Residual_ConnectCallbackAfterDelete_orphanInert(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	spec := ovregManagedInstanceSpec("res-del")
	spec.Models = []string{"m1"}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	atregDrain(t, s)

	// Capture the instance pointer the way the HTTP handler does at
	// ConnectInstance time — it stays valid (Go GC) even after the
	// instance leaves the effective config.
	inst := s.current().Config.Instances["res-del"]
	if inst == nil {
		t.Fatal("setup: res-del missing")
	}

	// Durable delete — its pass prunes every provider-hub file.
	if err := s.DeleteInstance("res-del"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	swregDrainSync(t, s)
	if got := authFilesFor(host, "res-del"); len(got) != 0 {
		t.Fatalf("setup: files remain after durable delete: %v", got)
	}

	// The in-flight callback lands NOW — after the delete committed and
	// its prune pass already scanned. ccSaveCredential uses the stale
	// inst pointer captured before the delete (exactly what the HTTP
	// handler holds).
	cb := ccCallbackBody{
		APIKey:   "user_residual_key_1",
		UserID:   "u-1",
		UserName: "Residual",
		KeyName:  "late",
	}
	if err := s.ccSaveCredential(context.Background(), inst, cb); err != nil {
		t.Fatalf("ccSaveCredential: %v", err)
	}
	swregDrainSync(t, s)

	// The file exists — the delete pass could not have seen it (scan
	// happened before the save). This is the orphan.
	orphanName := auth.FileName("res-del", "user_residual_key_1")
	orphanPath := filepath.Join(host.authDir, orphanName)
	if _, err := os.Stat(orphanPath); err != nil {
		t.Fatalf("orphan credential missing — expected the late save to land: %v", err)
	}

	// INERT assertions — the orphan must not serve:
	raw, err := os.ReadFile(orphanPath)
	if err != nil {
		t.Fatalf("read orphan: %v", err)
	}
	if _, handled, perr := s.ParseAuth("provider-hub", orphanName, raw); perr != nil || handled {
		t.Fatalf("orphan ParseAuth: handled=%v err=%v — must be rejected", handled, perr)
	}
	if _, _, err := s.exec.CheckBinding(executor.ExecRequest{
		AuthID:      "residual",
		StorageJSON: raw,
	}); err == nil {
		t.Fatal("orphan executed — WRONG-AUTHORITY: credential of a deleted instance served a request")
	}
	if s.Classify("res-del", "user_residual_key_1", "").Accepted() {
		t.Fatal("orphan classified accepted")
	}

	// Restart leg: a fresh service on the same auth-dir must also
	// refuse the orphan — no resurrection of revoked authority.
	s.Stop(2 * time.Second)
	s2 := newManagedService(t, host)
	if _, handled, perr := s2.ParseAuth("provider-hub", orphanName, raw); perr != nil || handled {
		t.Fatalf("post-restart orphan ParseAuth: handled=%v err=%v", handled, perr)
	}
	if s2.current().Config.Instances["res-del"] != nil {
		t.Fatal("res-del resurrected in config after restart")
	}
	// The orphan file itself is still on disk (nothing prunes unsigned
	// foreign files) — document it as inert disk residue, not a leak
	// of authority.
	if _, err := os.Stat(orphanPath); err != nil {
		t.Logf("note: orphan file was pruned by restart reconcile (also safe): %v", err)
	}
}

// ---------------------------------------------------------------------------
// LOW-1 — generation/enqueue inversion.
// ---------------------------------------------------------------------------

// TestP012Residual_GenerationInversion_oldestStateNeverWins: the
// syncGen.Add(1) → syncw.enqueue sequence in enqueueFullSync /
// enqueueCatalogPush / enqueueAdHocRemove is not atomic — two
// concurrent enqueuers can invert (gen N minted first, enqueued last).
// The worker's generation guard must ensure the NEWEST state always
// wins: an inverted-older job is covered/dropped, never run after the
// newer one.
//
// White-box: drive syncw.enqueue directly with out-of-order
// generations (the exact shape an inversion produces) and assert the
// pending slot always keeps the HIGHEST generation. This tests the
// guard that makes the non-atomic mint safe.
func TestP012Residual_GenerationInversion_oldestStateNeverWins(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	atregDrain(t, s)
	w := s.syncw
	if w == nil {
		t.Fatal("sync worker not running")
	}

	// Simulate the inversion: job A mints gen=100 but enqueues AFTER
	// job B (gen=101). enqueue must cover A by B (A is older).
	cfg := s.current().Config
	doneA := make(chan struct{})
	doneB := make(chan struct{})
	// Enqueue B first (newer), then A (older) — pending keeps B.
	w.enqueue(&syncDesired{generation: 101, kind: syncKindFull, cfg: cfg, done: doneB})
	w.enqueue(&syncDesired{generation: 100, kind: syncKindFull, cfg: cfg, done: doneA})
	w.mu.Lock()
	pendingGen := w.pending.generation
	coveredA := false
	for _, ch := range w.pending.covered {
		if ch == doneA {
			coveredA = true
		}
	}
	w.mu.Unlock()
	if pendingGen != 101 {
		t.Fatalf("pending generation = %d, want 101 (newest must win)", pendingGen)
	}
	if !coveredA {
		t.Fatal("older job A was not covered by newer pending job — inversion would run stale state")
	}

	// The covering pass completes BOTH waiters — A's waiter closes
	// even though A's desired-state never ran separately.
	swregDrainSync(t, s)
	select {
	case <-doneA:
	case <-time.After(10 * time.Second):
		t.Fatal("covered waiter A never closed")
	}
	select {
	case <-doneB:
	case <-time.After(10 * time.Second):
		t.Fatal("waiter B never closed")
	}
}

// ---------------------------------------------------------------------------
// LOW-2 — restart before the cleanup pass runs.
// ---------------------------------------------------------------------------

// TestP012Residual_RestartBeforeCleanup_orphanSignedPrunedAdhocInert:
// delete an instance (clean commit) but restart BEFORE the worker's
// cleanup pass prunes its files. The new service must converge:
// signed minted files are reconcile-pruned (TrustUnknownInstance +
// valid sig), while unsigned ad-hoc files survive as INERT orphans —
// present on disk, rejected by ParseAuth/CheckBinding, never serving.
//
// This distinguishes "orphan inert" (safe residue) from "revoked
// authority resurrected" (the bug class §4.4 forbids).
func TestP012Residual_RestartBeforeCleanup_orphanSignedPrunedAdhocInert(t *testing.T) {
	host := newFakeHost(t)
	s := unregSetupInstance(t, host, "res-rst")

	// Durable delete — commit clean, but simulate the case where the
	// dirent SURVIVES despite persist_unconfirmed (fsync actually
	// landed). Restart then reads the NEW overlay (instance gone)
	// while the held credential files are still on disk.
	unregSetDirsyncFault(s, true)
	// Power loss variant A — dirent LOST: overlay reverts to pre-delete.
	// Instance resurrects, credentials intact (P01.2 hold did its job).
	// Capture the pre-delete overlay BEFORE the unconfirmed delete.
	preDeleteOverlay := atregOverlayBytes(t, host)
	if preDeleteOverlay == nil {
		t.Fatal("setup: overlay missing")
	}
	if err := s.DeleteInstance("res-rst"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("delete: %v", err)
	}
	swregDrainSync(t, s)
	// Files held (unconfirmed) — byte-identical.
	before := unregMintedDocs(t, host, "res-rst")
	if len(before) == 0 {
		t.Fatal("setup: no credentials held")
	}

	// Power loss variant A — dirent LOST: overlay reverts to pre-delete.
	// Instance resurrects, credentials intact (P01.2 hold did its job).
	if err := os.WriteFile(overlayPathOf(host), preDeleteOverlay, 0o600); err != nil {
		t.Fatalf("restore overlay: %v", err)
	}
	s.Stop(2 * time.Second)
	s2 := newManagedService(t, host)
	if s2.current().Config.Instances["res-rst"] == nil {
		t.Fatal("variant A: res-rst missing — resurrected overlay not adopted")
	}
	for name := range before {
		if _, err := os.Stat(filepath.Join(host.authDir, name)); err != nil {
			t.Fatalf("variant A: credential %s gone — instance alive, credential dead", name)
		}
	}
	s2.Stop(2 * time.Second)

	// Power loss variant B — dirent SURVIVED (fsync actually landed
	// despite the error): restart reads the NEW overlay (instance
	// gone). The held files are now orphans: signed ones get
	// reconcile-pruned, ad-hoc ones stay inert.
	// s3 adopts the REVERTED overlay (instance back) — a plain
	// newManagedService, NOT unregSetupInstance (the instance already
	// exists; CreateInstance would 409).
	s3 := newManagedService(t, host)
	if s3.current().Config.Instances["res-rst"] == nil {
		t.Fatal("variant B setup: res-rst missing after revert")
	}
	// Re-delete unconfirmed on s3 — the overlay on disk NOW carries the
	// delete (rename landed).
	unregSetDirsyncFault(s3, true)
	if err := s3.DeleteInstance("res-rst"); mgmtErrCode(err) != "persist_unconfirmed" {
		t.Fatalf("s3 delete: %v", err)
	}
	swregDrainSync(t, s3)
	// Restart WITHOUT reverting — s4 adopts "instance gone".
	s3.Stop(2 * time.Second)
	s4 := newManagedService(t, host)
	if s4.current().Config.Instances["res-rst"] != nil {
		t.Fatal("variant B: res-rst still in config — delete dirent not adopted")
	}
	// Drain s4's first pass so reconcile has run.
	swregDrainSync(t, s4)

	// Signed minted files: reconcile prunes TrustUnknownInstance+sig.
	// Ad-hoc unsigned: survives inert (ParseAuth rejects, CheckBinding
	// refuses). Verify BOTH classifications.
	var signedLeft, adhocLeft []string
	for _, name := range authFilesFor(host, "res-rst") {
		raw, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			continue
		}
		if auth.SigOf(raw) != "" {
			signedLeft = append(signedLeft, name)
		} else {
			adhocLeft = append(adhocLeft, name)
		}
	}
	if len(signedLeft) != 0 {
		t.Fatalf("variant B: signed orphans survived restart reconcile: %v", signedLeft)
	}
	for _, name := range adhocLeft {
		raw, err := os.ReadFile(filepath.Join(host.authDir, name))
		if err != nil {
			t.Fatalf("read adhoc orphan %s: %v", name, err)
		}
		if _, handled, perr := s4.ParseAuth("provider-hub", name, raw); perr != nil || handled {
			t.Fatalf("variant B: ad-hoc orphan %s ParseAuth handled=%v err=%v — must reject", name, handled, perr)
		}
		if _, _, err := s4.exec.CheckBinding(executor.ExecRequest{
			AuthID:      "residual",
			StorageJSON: raw,
		}); err == nil {
			t.Fatalf("variant B: ad-hoc orphan %s executed — WRONG-AUTHORITY", name)
		}
	}
	// Document: ad-hoc orphans are inert disk residue. Count them so the
	// report can state the residue size.
	t.Logf("variant B: %d ad-hoc orphan(s) remain inert on disk: %v", len(adhocLeft), adhocLeft)
}
