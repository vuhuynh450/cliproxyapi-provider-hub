package core

// Contract tests for P01a (docs/P01A_LOCK_AUDIT.md §6, implementation
// internal/core/syncworker.go): every host.auth.* call and auth-file
// mutation driven by config changes runs on ONE sequential sync worker.
// mgmtMu covers only overlay read-modify-write + snapshot swap + enqueue;
// callers wait on a per-job syncWaiter AFTER releasing mgmtMu, preserving
// the "mutation returns after its auth files are reconciled" contract
// without holding the management lock across host I/O.
//
// All interleavings are driven by channels and atomic gates — no fixed
// sleeps on the coordination path (the only tolerated delay is the
// production pushCatalogModelsFor 150ms sweep pause, which waitFor-style
// polling absorbs).
//
// Lane B1 owns overlay_regression_test.go in this package: every helper
// here is prefixed swreg to avoid collisions.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// ---------------------------------------------------------------------------
// swregHost: fakeHost + coordination gates for the sync paths.
//
// saveGate (atomic.Bool) + saveFilter(doc) + saveRelease (chan, closed once
// by swregReleaseSave): while the gate is armed, every AuthSave whose doc
// passes saveFilter signals saveEntered (once per arm) and blocks on
// saveRelease BEFORE delegating to the embedded fakeHost write — i.e. the
// block happens pre-write, so releasing after a concurrent prune lets the
// stale write land afterwards (the resurrection interleave).
//
// saveErrAfterWrite: AuthSave performs the real write, then returns this
// error — mirrors the production host (disk write before the upsert that
// can fail; plan §1).
//
// listTotal/saveTotal count host.auth.list / host.auth.save calls;
// savePlainTotal counts saves whose doc carries NO catalog_rev — i.e.
// credential mints (push sweeps and disabled-flag rewrites always stamp
// catalog_rev, mintedAuthDoc never does), so it isolates mint traffic
// from catalog-push traffic.
// ---------------------------------------------------------------------------

type swregHost struct {
	*fakeHost

	saveGate      atomic.Bool
	saveFilter    func(doc json.RawMessage) bool
	saveRelease   chan struct{}
	saveRelOnce   sync.Once
	saveEntered   chan struct{}
	saveEntOnce   sync.Once
	saveErrAfterW error
	// failSaveTimes/failListTimes make the NEXT N host.auth.save /
	// host.auth.list calls fail BEFORE any write/list (transient host
	// outage simulation for the bounded-retry contract, P01a A3).
	failSaveTimes atomic.Int32
	failListTimes atomic.Int32

	listTotal      atomic.Int32
	saveTotal      atomic.Int32
	savePlainTotal atomic.Int32
}

func newSwregHost(t *testing.T) *swregHost {
	t.Helper()
	return &swregHost{fakeHost: newFakeHost(t)}
}

// swregArmSaveGate arms the save gate: saves matching filter (nil = all)
// block until swregReleaseSave. saveEntered is closed on the first
// gated save of this arm.
func (h *swregHost) swregArmSaveGate(filter func(json.RawMessage) bool) {
	h.saveFilter = filter
	h.saveRelease = make(chan struct{})
	h.saveEntered = make(chan struct{})
	h.saveEntOnce = sync.Once{}
	h.saveRelOnce = sync.Once{}
	h.saveGate.Store(true)
}

func (h *swregHost) swregReleaseSave() {
	h.saveRelOnce.Do(func() { close(h.saveRelease) })
	h.saveGate.Store(false)
}

func (h *swregHost) AuthList() ([]auth.FileEntry, error) {
	h.listTotal.Add(1)
	if h.failListTimes.Add(-1) >= 0 {
		return nil, errors.New("swregHost: injected auth.list failure")
	}
	return h.fakeHost.AuthList()
}

func (h *swregHost) AuthSave(name string, doc json.RawMessage) (string, error) {
	h.saveTotal.Add(1)
	if !swregHasCatalogRev(doc) {
		h.savePlainTotal.Add(1)
	}
	if h.failSaveTimes.Add(-1) >= 0 {
		// Fail BEFORE the write — the file never lands, so the retry's
		// keeper-scan must mint it (unlike saveErrAfterW's write-then-
		// error, which the next pass finds already on disk).
		return "", errors.New("swregHost: injected auth.save failure")
	}
	if h.saveGate.Load() && (h.saveFilter == nil || h.saveFilter(doc)) {
		h.saveEntOnce.Do(func() { close(h.saveEntered) })
		select {
		case <-h.saveRelease:
		case <-time.After(10 * time.Second):
			return "", errors.New("swregHost: saveRelease timeout")
		}
	}
	path, err := h.fakeHost.AuthSave(name, doc)
	if h.saveErrAfterW != nil {
		// The file IS on disk (fakeHost wrote it); report failure anyway —
		// exactly the host behavior the audit flags (write before upsert).
		return path, h.saveErrAfterW
	}
	return path, err
}

// swregWaitFor polls cond until the deadline; absorbs the production
// pushCatalogModelsFor 150ms sweep pause without fixed sleeps in tests.
func swregWaitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// swregDrainSync waits until the worker has completed every enqueued
// desired-state (lastDone reaches the highest assigned generation —
// covered/coalesced jobs complete inside their covering pass).
func swregDrainSync(t *testing.T, s *Service) {
	t.Helper()
	swregWaitFor(t, func() bool {
		return s.syncw != nil && s.syncw.lastDone.Load() >= s.syncGen.Load()
	}, "sync worker to drain")
}

// swregNewService builds a Service on swregHost; src may be nil to keep
// the dynamic catalog (needed for OnChange-driven pushes).
func swregNewService(t *testing.T, host *swregHost, up upstream.Upstream, src catalog.Source) *Service {
	t.Helper()
	opts := Options{Upstream: up}
	if src != nil {
		opts.Catalog = src
	}
	s := New(host, "test", opts)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	return s
}

func swregFileExists(host *swregHost, name string) bool {
	_, err := os.Stat(filepath.Join(host.authDir, name))
	return err == nil
}

func swregReadFile(t *testing.T, host *swregHost, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(host.authDir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return raw
}

// swregDocsFor returns parsed provider-hub credential docs claiming
// instance from files currently on disk.
func swregDocsFor(t *testing.T, host *swregHost, instance string) []auth.Credential {
	t.Helper()
	var out []auth.Credential
	entries, err := os.ReadDir(host.authDir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		doc, err := auth.ParseFile(swregReadFile(t, host, e.Name()))
		if err != nil || doc == nil || doc.Instance != instance {
			continue
		}
		out = append(out, *doc)
	}
	return out
}

// swregHasCatalogRev reports whether doc carries the push-stamp field.
func swregHasCatalogRev(doc json.RawMessage) bool {
	var m map[string]any
	if json.Unmarshal(doc, &m) != nil {
		return false
	}
	_, ok := m["catalog_rev"]
	return ok
}

const swregConfigA = `enabled: true
instances:
  a:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["k1"]
`

// swregConfigA2 is swregConfigA plus a second key: the publish
// fingerprint differs, so a full pass over it MUST push catalogs (the
// coalescing test needs a pass that performs an AuthSave to park on).
const swregConfigA2 = `enabled: true
instances:
  a:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["k1", "k2"]
`

const swregConfigB = `enabled: true
instances:
  b:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9902"
    allow-private-upstream: true
    keys: ["k1"]
`

// swregConfigEmpty is a VALID empty config: the instances key is absent
// (nil map), which config.Parse accepts — `instances: {}` would be a
// fatal "no valid instance configured" under strict Configure.
const swregConfigEmpty = `enabled: true
`

// ---------------------------------------------------------------------------
// 1. Re-entry: host.AuthSave synchronously calls back into plugin entrypoints
//    while the caller holds mgmtMu.
// ---------------------------------------------------------------------------

// TestRegression_Reentry_AuthSave_calls_ParseAuth_fixed verifies the P01a
// contract: a host callback re-entering auth.parse while host.auth.save is
// in flight does not deadlock AND mgmtMu is NOT held for the duration of
// the host call — the save runs on the sync worker, so TryLock succeeds.
// Read paths must never wait on sync.
func TestRegression_Reentry_AuthSave_calls_ParseAuth_fixed(t *testing.T) {
	host := newSwregHost(t)
	host.swregArmSaveGate(nil) // gate the mint save itself

	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	// Re-entrant auth.parse on another goroutine while AuthSave is
	// blocked — the shape of host auth.save → parse dispatch.
	var reentered atomic.Bool
	var reenterHandled atomic.Bool
	var reenterErr atomic.Value
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-host.saveEntered:
		case <-time.After(10 * time.Second):
			return
		}
		// Synthesize the credential doc the mint is writing (the file is
		// not on disk yet — the gate blocks pre-write).
		raw, err := json.Marshal(auth.Credential{
			Type:        auth.ProviderID,
			Kind:        auth.ProviderID,
			Instance:    "a",
			UpstreamKey: "k1",
			Sig:         s.sec.SignActive("a", "k1"),
		})
		if err != nil {
			reenterErr.Store(err)
			return
		}
		parsed, handled, err := s.ParseAuth("provider-hub", "reentrant.json", raw)
		if err != nil {
			reenterErr.Store(err)
			return
		}
		reenterHandled.Store(handled)
		if handled && parsed != nil {
			reentered.Store(true)
		}
	}()

	cfgDone := make(chan error, 1)
	go func() { cfgDone <- s.Configure([]byte(swregConfigA), false) }()

	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("AuthSave never reached")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("re-entrant ParseAuth blocked >10s — read path serialized behind mgmtMu")
	}
	if !reentered.Load() {
		if e, ok := reenterErr.Load().(error); ok {
			t.Fatalf("re-entrant ParseAuth failed: %v", e)
		}
		t.Fatalf("re-entrant ParseAuth handled=%v parsed=nil", reenterHandled.Load())
	}
	// FIXED: mgmtMu is NOT held while the worker is inside host.AuthSave —
	// the management lock only covers overlay RMW + snapshot swap +
	// enqueue, all of which completed before the worker started the pass.
	if !s.mgmtMu.TryLock() {
		t.Fatal("mgmtMu held while host.AuthSave in flight on the sync worker")
	}
	s.mgmtMu.Unlock()
	host.swregReleaseSave()
	select {
	case err := <-cfgDone:
		if err != nil {
			t.Fatalf("Configure: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Configure did not finish after release")
	}
}

// TestRegression_Reentry_ManagementCall_blocks_on_mgmtMu_fixed verifies
// the split the worker introduces: while a host call is in flight on the
// worker, (a) mgmtMu is free so read-only views complete immediately and
// (b) a concurrent mutation still serializes — it waits on the WORKER
// (its own pass queues behind the in-flight one), not on mgmtMu, and
// returns only after its files are reconciled.
func TestRegression_Reentry_ManagementCall_blocks_on_mgmtMu_fixed(t *testing.T) {
	host := newSwregHost(t)

	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})
	// Establish auth-dir FIRST (P01.1 strict atomic: a management
	// mutation cannot commit the overlay while auth-dir is unknown —
	// it would be rejected, not queued). The gated pass below is a
	// config CHANGE (A→A2) so it performs real auth writes to park on.
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure A: %v", err)
	}
	host.swregArmSaveGate(nil)

	cfgDone := make(chan error, 1)
	go func() { cfgDone <- s.Configure([]byte(swregConfigA2), false) }()
	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("AuthSave never reached")
	}

	// Read path: ListInstances takes mgmtMu only for the overlay memo —
	// it must complete while the host call is still blocked.
	readDone := make(chan struct{})
	go func() {
		_ = s.ListInstances()
		close(readDone)
	}()
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("ListInstances blocked >2s while AuthSave in flight — read path still serialized")
	}
	if !s.mgmtMu.TryLock() {
		t.Fatal("mgmtMu held across the in-flight host call")
	}
	s.mgmtMu.Unlock()

	// Mutation path: CreateInstance enqueues its own full sync, which
	// queues behind the gated pass — it must still be waiting (the
	// "returns after reconciled" contract), but on the worker, not mgmtMu.
	mgmtDone := make(chan error, 1)
	go func() {
		_, err := s.CreateInstance(management.InstanceSpec{
			ID: "late", Adapter: "openai-compat",
			BaseURL: "http://127.0.0.1:9999", Keys: []string{"lk"},
			AllowPrivateUpstream: true,
		})
		mgmtDone <- err
	}()
	select {
	case err := <-mgmtDone:
		t.Fatalf("CreateInstance returned while AuthSave in flight (err=%v) — sync wait lost?", err)
	case <-time.After(300 * time.Millisecond):
		// Expected: still queued behind the in-flight worker pass.
	}
	host.swregReleaseSave()
	select {
	case err := <-cfgDone:
		if err != nil {
			t.Fatalf("Configure: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Configure stuck")
	}
	select {
	case err := <-mgmtDone:
		if err != nil {
			t.Fatalf("CreateInstance after release: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("management call never completed after Configure")
	}
	// The late instance's credential was minted by the worker pass its
	// CreateInstance waited on.
	if !swregFileExists(host, auth.FileName("late", "lk")) {
		t.Fatal("CreateInstance returned but its credential file was never minted")
	}
}

// ---------------------------------------------------------------------------
// 2. Stale write: a catalog push re-saving a file must never resurrect a
//    credential the newest desired-state already pruned.
// ---------------------------------------------------------------------------

// TestRegression_StaleWrite_pushResurrectsPrunedFile_fixed reproduces the
// old hazard interleaving — an in-flight catalog push parked inside
// AuthSave while a newer Configure prunes the file — and asserts the
// worker eliminates it: pushes and full reconciles are serialized on ONE
// goroutine, so the stale sweep's write lands BEFORE the empty-config
// pass runs, and that pass then deletes the file. After Configure(empty)
// returns the zombie cannot exist.
//
// Deterministic interleave (all barrier-driven):
//
//  1. Configure(cfgA) mints a/k1 (catalog.Static → no OnChange noise).
//  2. Arm the save gate for catalog_rev docs; enqueueCatalogPush("a") —
//     exactly what catalog.OnChange calls on the discovery goroutine.
//     Its sweep parks inside AuthSave BEFORE writing.
//  3. Configure(cfgEmpty) commits the wiped desired-state and waits on
//     the worker — its full pass queues behind the parked push.
//  4. Release: the push sweep's write lands (file still exists — the
//     prune has not run yet), the push pass completes, THEN the full
//     pass runs reconcile(cfg-empty): the file's instance is gone and
//     its sig verifies → pruned.
//
// FIXED result: the file is gone after Configure(empty) returns — the
// resurrection window is closed by serialization, not by timing luck.
func TestRegression_StaleWrite_pushResurrectsPrunedFile_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure A: %v", err)
	}
	mintedName := auth.FileName("a", "k1")
	if !swregFileExists(host, mintedName) {
		t.Fatalf("expected minted file %s", mintedName)
	}

	// Park the push sweep's AuthSave (catalog_rev docs only — the mint
	// already completed ungated).
	host.swregArmSaveGate(swregHasCatalogRev)
	s.enqueueCatalogPush("a") // the OnChange entrypoint, fire-and-forget

	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("push sweep AuthSave never reached")
	}

	// While the stale sweep is parked inside AuthSave (pre-write), commit
	// the empty config: its full pass queues on the worker behind the push.
	// Wait until the enqueue actually lands (syncGen advances inside
	// enqueueFullSync) so the release below cannot race the commit.
	genBefore := s.syncGen.Load()
	cfgBDone := make(chan error, 1)
	go func() { cfgBDone <- s.Configure([]byte(swregConfigEmpty), false) }()
	swregWaitFor(t, func() bool { return s.syncGen.Load() > genBefore },
		"empty-config desired-state to enqueue")

	// Release: the parked write lands first, the prune runs after it —
	// the exact ordering the worker guarantees.
	host.swregReleaseSave()

	select {
	case err := <-cfgBDone:
		if err != nil {
			t.Fatalf("Configure empty: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Configure empty stuck")
	}
	swregDrainSync(t, s)

	// FIXED: the push sweep's write landed before the prune, and the
	// prune deleted it — no zombie file survives the newest desired-state.
	if swregFileExists(host, mintedName) {
		t.Fatalf("stale push resurrected %s after the empty-config pass", mintedName)
	}
	if docs := swregDocsFor(t, host, "a"); len(docs) != 0 {
		t.Fatalf("credential docs for deleted instance a survived: %+v", docs)
	}
}

// ---------------------------------------------------------------------------
// 3. Delete-then-recreate / dropped keys: the trust window.
// ---------------------------------------------------------------------------

// TestRegression_DeleteRecreate_droppedKeyWindow_fixed pins the dropped-key
// trust window under the worker:
//
//	(a) Service-driven removal has NO window: RemoveInstanceKey returns
//	    only after the worker pass pruned the dropped key's file, so
//	    ParseAuth can never accept it afterwards.
//	(b) A credential file written by a FOREIGN writer (outside the plugin —
//	    the test calls host.AuthSave directly, bypassing the service) can
//	    still land after a pass scanned the directory. P01.2-R F3 closed
//	    the serving window: ParseAuth rejects it immediately
//	    (TrustKeyDropped — the sig is valid but the key left the
//	    effective keyset), and the NEXT committed pass prunes the file.
//	    Revocation no longer waits for the physical prune.
func TestRegression_DeleteRecreate_droppedKeyWindow_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})
	// Establish auth-dir first (P01.1: CreateInstance is rejected while
	// auth-dir is unknown — strict atomic has no degraded adopt). The
	// empty config then prunes instance a's credentials; auth-dir
	// stays known via the memo.
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure A: %v", err)
	}
	if err := s.Configure([]byte(swregConfigEmpty), false); err != nil {
		t.Fatalf("Configure empty: %v", err)
	}

	spec := management.InstanceSpec{
		ID: "c", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9903",
		Keys: []string{"k1", "k2"}, AllowPrivateUpstream: true,
	}
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create c: %v", err)
	}
	droppedName := auth.FileName("c", "k1")
	keptName := auth.FileName("c", "k2")
	if !swregFileExists(host, droppedName) || !swregFileExists(host, keptName) {
		t.Fatalf("expected minted files %s and %s", droppedName, keptName)
	}

	// (a) Service path: removing the key retracts its credential before
	// the call returns — no dropped-key window.
	if _, err := s.RemoveInstanceKey("c", 0); err != nil {
		t.Fatalf("remove key: %v", err)
	}
	if swregFileExists(host, droppedName) {
		t.Fatalf("dropped key file %s survived RemoveInstanceKey return", droppedName)
	}
	docs := swregDocsFor(t, host, "c")
	if len(docs) != 1 || docs[0].UpstreamKey != "k2" {
		t.Fatalf("credentials for c = %+v, want exactly k2", docs)
	}
	if _, handled, err := s.ParseAuth("provider-hub", keptName,
		swregReadFile(t, host, keptName)); err != nil || !handled {
		t.Fatalf("kept key rejected after key removal: handled=%v err=%v", handled, err)
	}

	// (b) Foreign-write residual: a signed doc for a key outside the
	// keyset, written directly to the host (bypassing the service), lands
	// after a pass — accepted until the next commit's pass prunes it.
	inst := s.current().Config.Instances["c"]
	if inst == nil {
		t.Fatal("instance c missing after key removal")
	}
	host.swregArmSaveGate(func(doc json.RawMessage) bool {
		return strings.Contains(string(doc), "k-old")
	})
	staleDoc := s.mintedAuthDoc(inst, "k-old")
	saveDone := make(chan error, 1)
	go func() {
		_, err := host.AuthSave(auth.FileName("c", "k-old"), staleDoc)
		saveDone <- err
	}()
	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("stale AuthSave never reached")
	}

	// A committed pass runs while the foreign file is still absent.
	if err := s.Configure([]byte(swregConfigEmpty), false); err != nil {
		t.Fatalf("Configure during parked save: %v", err)
	}
	host.swregReleaseSave()
	select {
	case err := <-saveDone:
		if err != nil {
			t.Fatalf("stale save: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stale save stuck")
	}

	staleName := auth.FileName("c", "k-old")
	if !swregFileExists(host, staleName) {
		t.Fatal("stale file did not materialize")
	}
	// P01.2-R F3: a signed credential whose key left the effective
	// keyset is REVOKED immediately — ParseAuth rejects it (handled=false)
	// even in the residual window before the next pass prunes the file.
	// Key revocation no longer waits for the physical prune.
	if _, handled, err := s.ParseAuth("provider-hub", staleName, swregReadFile(t, host, staleName)); err != nil || handled {
		t.Fatalf("foreign dropped-key file must be rejected immediately (F3): handled=%v err=%v", handled, err)
	}
	if err := s.Configure([]byte(swregConfigEmpty), false); err != nil {
		t.Fatalf("Configure prune pass: %v", err)
	}
	if swregFileExists(host, staleName) {
		t.Fatal("next committed pass did not prune the foreign dropped-key file")
	}
}

// TestRegression_DeleteRecreate_deleteThenCreate_sameID_fixed covers the
// management-level delete→create-same-id sequence under the worker:
// DeleteInstance's full pass prunes EVERY provider-hub file of the
// removed instance (pruneRemovedInstances covers ad-hoc/unsigned files
// reconcile deliberately skips), and the recreate mints fresh
// credentials — the invariant the worker must keep (no credential of
// the OLD spec survives, no file of the NEW spec is removed by the OLD
// delete's sweep).
func TestRegression_DeleteRecreate_deleteThenCreate_sameID_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})
	// Establish auth-dir first (P01.1: CreateInstance is rejected while
	// auth-dir is unknown — strict atomic has no degraded adopt).
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure A: %v", err)
	}
	if err := s.Configure([]byte(swregConfigEmpty), false); err != nil {
		t.Fatalf("Configure empty: %v", err)
	}

	specOld := management.InstanceSpec{
		ID: "c", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9903",
		Keys: []string{"ck-old"}, AllowPrivateUpstream: true,
	}
	if _, err := s.CreateInstance(specOld); err != nil {
		t.Fatalf("create c: %v", err)
	}
	oldName := auth.FileName("c", "ck-old")
	if !swregFileExists(host, oldName) {
		t.Fatalf("expected minted file %s", oldName)
	}

	if err := s.DeleteInstance("c"); err != nil {
		t.Fatalf("delete c: %v", err)
	}
	if swregFileExists(host, oldName) {
		t.Fatalf("delete left file %s", oldName)
	}

	specNew := management.InstanceSpec{
		ID: "c", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9903",
		Keys: []string{"ck-new"}, AllowPrivateUpstream: true,
	}
	if _, err := s.CreateInstance(specNew); err != nil {
		t.Fatalf("recreate c: %v", err)
	}

	docs := swregDocsFor(t, host, "c")
	if len(docs) != 1 || docs[0].UpstreamKey != "ck-new" {
		t.Fatalf("credentials for c = %+v, want exactly ck-new", docs)
	}
	for _, e := range func() []os.DirEntry {
		entries, _ := os.ReadDir(host.authDir)
		return entries
	}() {
		raw := swregReadFile(t, host, e.Name())
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		if doc["instance"] == "c" && doc["upstream_key"] == "ck-old" {
			t.Fatalf("stale ck-old credential survived: %s", e.Name())
		}
	}
}

// ---------------------------------------------------------------------------
// 4. Partial failure: AuthSave writes the file but returns an error.
// ---------------------------------------------------------------------------

// TestRegression_PartialFailure_saveErrorAfterWrite_fixed pins the
// "disk write succeeded, RPC reported failure" case under the worker.
// P01a A3 changed the observable timing: the write-then-error mint now
// FAILS the pass, and runWithRetry's next attempt re-lists auth-dir —
// the keeper-scan finds the file that landed despite the error and does
// NOT re-mint (reconcile-before-retry). So by the time Configure
// returns, MintIssues is already clean: the heal happens INSIDE the
// first Configure's retry budget, not on a later pass. The second
// Configure still proves no gratuitous re-mint (plain saves flat).
//
// Note: saveErrAfterW fails EVERY AuthSave (including catalog pushes),
// so the pass keeps failing at the push step and last_error stays set —
// that is the honest signal for a persistently broken host; the test
// only asserts the mint-side healing.
func TestRegression_PartialFailure_saveErrorAfterWrite_fixed(t *testing.T) {
	host := newSwregHost(t)
	host.saveErrAfterW = errors.New("host: upsert failed after write")
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if !swregFileExists(host, auth.FileName("a", "k1")) {
		t.Fatal("expected file on disk even though AuthSave returned error")
	}
	// The bounded retry's keeper-scan already reconciled the landed file:
	// no MintIssues survive the first Configure (A3 FIX1 semantics).
	if len(s.current().MintIssues) != 0 {
		t.Fatalf("MintIssues not cleared by in-Configure retry: %v", s.current().MintIssues)
	}
	// Second Configure: keeper path — count only mint saves (docs
	// without catalog_rev): push sweeps save every pass by design and
	// must not mask a re-mint. (saveErrAfterW still fails every save,
	// so pushes keep erroring — irrelevant to the mint assertion.)
	plainBefore := host.savePlainTotal.Load()
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure 2: %v", err)
	}
	if host.savePlainTotal.Load() != plainBefore {
		t.Fatalf("second pass re-minted despite keeper on disk: plain saves %d -> %d",
			plainBefore, host.savePlainTotal.Load())
	}
	if len(s.current().MintIssues) != 0 {
		t.Fatalf("MintIssues not cleared after successful reconcile: %v", s.current().MintIssues)
	}
}

// ---------------------------------------------------------------------------
// 5. Stop while a host call is in flight.
// ---------------------------------------------------------------------------

// TestRegression_Stop_duringInFlightSync_fixed verifies bounded Stop: the
// worker is cancelled and awaited up to the bound BEFORE the catalog
// loops stop; a synchronous host call already in flight may outlive it
// (documented), the blocked pass still completes afterwards, and no new
// desired-state is ever enqueued once syncStopped is set — a post-Stop
// Configure swaps the snapshot but mints nothing.
func TestRegression_Stop_duringInFlightSync_fixed(t *testing.T) {
	host := newSwregHost(t)
	host.swregArmSaveGate(nil)

	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: catalog.Static{}})

	cfgDone := make(chan error, 1)
	go func() { cfgDone <- s.Configure([]byte(swregConfigA), false) }()
	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("AuthSave never reached")
	}

	stopDone := make(chan struct{})
	go func() { s.Stop(2 * time.Second); close(stopDone) }()
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop itself blocked >5s — worker stop not bounded")
	}
	// The in-flight pass outlives Stop: Configure is still waiting on the
	// gated AuthSave.
	select {
	case err := <-cfgDone:
		t.Fatalf("Configure returned before saveRelease (err=%v) — unexpected", err)
	default:
	}

	// Post-Stop enqueues are dropped: a new Configure commits the
	// snapshot but the dead worker never mints its credential.
	if err := s.Configure([]byte(swregConfigB), false); err != nil {
		t.Fatalf("post-Stop Configure: %v", err)
	}
	if swregFileExists(host, auth.FileName("b", "k1")) {
		t.Fatal("post-Stop Configure minted a credential — enqueue not dropped")
	}

	host.swregReleaseSave()
	select {
	case err := <-cfgDone:
		if err != nil {
			t.Fatalf("Configure after release: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Configure never finished")
	}
}

// ---------------------------------------------------------------------------
// 6. Reload spam / coalescing: worker pass counts vs enqueued desired-states.
// ---------------------------------------------------------------------------

// TestRegression_ReloadSpam_sequentialConfigures_fixed counts host.auth.*
// calls across rapid SEQUENTIAL Configures: each Configure waits for its
// own pass, so passes cannot coalesce — identical config finds keepers
// (no mint saves) AND, since P01a A3 (M5 fingerprint skip), performs ZERO
// auth writes at all: the publish fingerprint is unchanged so the
// catalog push is skipped entirely.
func TestRegression_ReloadSpam_sequentialConfigures_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure 1: %v", err)
	}
	listsAfterFirst := host.listTotal.Load()
	savesAfterFirst := host.saveTotal.Load()

	const reloads = 5
	for i := 0; i < reloads; i++ {
		if err := s.Configure([]byte(swregConfigA), false); err != nil {
			t.Fatalf("reload %d: %v", i, err)
		}
	}
	lists := host.listTotal.Load() - listsAfterFirst
	saves := host.saveTotal.Load() - savesAfterFirst
	t.Logf("FIXED: %d sequential identical reloads → %d host.auth.list calls, %d host.auth.save calls",
		reloads, lists, saves)
	if lists < reloads {
		t.Fatalf("expected ≥%d AuthList calls (one reconcile per pass), got %d", reloads, lists)
	}
	// M5: an identical reload is a pure read pass — no mint, no catalog
	// push, no flag rewrite. Any AuthSave here is a gratuitous rewrite.
	if saves != 0 {
		t.Fatalf("identical config performed %d auth saves — fingerprint skip broken?", saves)
	}
}

// TestRegression_Coalescing_concurrentEnqueues_fixed proves desired-state
// coalescing on the worker: while one full pass is blocked inside a
// gated host call, 5 catalog pushes + 2 Configures enqueue — the pushes
// merge into one pending push job, the newer full desired-state absorbs
// it and the older full, so exactly ONE additional pass runs for 8
// enqueued desired-states. Every waiter is still released by the
// covering pass (per-job done channels).
//
// P01a A3 note: the blocked Configure uses swregConfigA2 (an extra key)
// because the M5 fingerprint skip makes an IDENTICAL reload perform no
// AuthSave at all — there would be nothing to park the save gate on.
func TestRegression_Coalescing_concurrentEnqueues_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	// Record completed pass generations via the test hook (set before any
	// enqueue so the worker's read happens-after the write).
	var hookMu sync.Mutex
	var gens []uint64
	s.syncDoneHook = func(g uint64) {
		hookMu.Lock()
		gens = append(gens, g)
		hookMu.Unlock()
	}
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure baseline: %v", err)
	}
	hookMu.Lock()
	gens = nil
	hookMu.Unlock()

	// Block the running pass inside a catalog_rev AuthSave. The config
	// differs from baseline (extra key k2) so the publish fingerprint
	// changed and the catalog push actually performs saves.
	host.swregArmSaveGate(swregHasCatalogRev)
	cfgDone := make(chan error, 1)
	go func() { cfgDone <- s.Configure([]byte(swregConfigA2), false) }()
	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("AuthSave never reached")
	}

	// Enqueue 5 pushes + 2 Configures while the pass is blocked: all
	// desired-states land in the pending slot and coalesce. Wait until
	// every enqueue has landed (each path does exactly one syncGen.Add)
	// before releasing — otherwise a late Configure would start a third
	// pass and the coalescing assertion could not be deterministic.
	// At this point syncGen covers the baseline Configure and the blocked
	// Configure (its pass is already running). Remaining enqueues: 5
	// pushes + 2 Configures = 7 more generations.
	wantGen := s.syncGen.Load() + 7
	for i := 0; i < 5; i++ {
		s.enqueueCatalogPush("a")
	}
	mgmtDone := make(chan error, 2)
	go func() { mgmtDone <- s.Configure([]byte(swregConfigA), false) }()
	go func() { mgmtDone <- s.Configure([]byte(swregConfigA), false) }()
	swregWaitFor(t, func() bool { return s.syncGen.Load() >= wantGen },
		"all coalescing-test enqueues to land")

	host.swregReleaseSave()

	select {
	case err := <-cfgDone:
		if err != nil {
			t.Fatalf("blocked Configure: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Configure did not finish")
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-mgmtDone:
			if err != nil {
				t.Fatalf("concurrent Configure: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("concurrent Configure did not finish")
		}
	}
	swregDrainSync(t, s)

	hookMu.Lock()
	completed := append([]uint64{}, gens...)
	hookMu.Unlock()
	t.Logf("FIXED: 8 enqueued desired-states (1 running + 5 pushes + 2 configures) → %d passes", len(completed))
	// The running pass completes, then exactly ONE coalesced pass covers
	// the merged push + both Configures (newest full subsumes all).
	if len(completed) != 2 {
		t.Fatalf("expected 2 completed passes (running + 1 coalesced), got %d: %v", len(completed), completed)
	}
}

// TestRegression_ReloadSpam_mgmtMuSerializes_fixed verifies read-only
// management views never queue behind an in-flight host sync: while
// AuthSave is blocked on the worker, ListInstances completes and mgmtMu
// stays free.
func TestRegression_ReloadSpam_mgmtMuSerializes_fixed(t *testing.T) {
	host := newSwregHost(t)
	host.swregArmSaveGate(nil)

	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	cfgDone := make(chan error, 1)
	go func() { cfgDone <- s.Configure([]byte(swregConfigA), false) }()
	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("AuthSave never reached")
	}

	readDone := make(chan struct{})
	go func() {
		_ = s.ListInstances()
		close(readDone)
	}()
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("ListInstances blocked >2s while AuthSave in flight — read path serialized behind sync")
	}
	host.swregReleaseSave()
	select {
	case err := <-cfgDone:
		if err != nil {
			t.Fatalf("Configure: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Configure stuck")
	}
	select {
	case <-readDone:
	case <-time.After(10 * time.Second):
		t.Fatal("ListInstances never completed after Configure")
	}
}

// ---------------------------------------------------------------------------
// 7. A3 FIX1 — bounded retry is LIVE: item-level host/IO failures now fail
//    the pass so runWithRetry re-runs it with backoff.
// ---------------------------------------------------------------------------

// TestRegression_Retry_transientSaveFailure_recoversInSameConfigure_fixed
// proves the retry machinery is no longer dead code: the FIRST
// host.auth.save fails before writing (transient outage), the pass fails,
// runWithRetry re-runs it after backoff, and the SAME Configure call
// returns only after the credential is minted — no second Configure
// needed. The retry's keeper-scan must not re-mint: plainSaves (mint
// writes, no catalog_rev) stays at exactly 1.
func TestRegression_Retry_transientSaveFailure_recoversInSameConfigure_fixed(t *testing.T) {
	host := newSwregHost(t)
	host.failSaveTimes.Store(1) // first AuthSave fails pre-write
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if !swregFileExists(host, auth.FileName("a", "k1")) {
		t.Fatal("credential not minted after retry")
	}
	// Exactly one credential file for (a,k1): the failed first attempt
	// never landed, the retry's keeper-scan found nothing and minted
	// once — no duplicate. (savePlainTotal counts CALLS, so the failed
	// attempt + the successful mint already sum to 2.)
	docs := swregDocsFor(t, host, "a")
	if len(docs) != 1 || docs[0].UpstreamKey != "k1" {
		t.Fatalf("credentials for a = %+v, want exactly one k1 doc", docs)
	}
	// The pass ended clean: last_error cleared, MintIssues empty.
	if le := s.syncw.status().LastError; le != "" {
		t.Fatalf("last_error = %q after successful retry", le)
	}
	if iss := s.current().MintIssues; len(iss) != 0 {
		t.Fatalf("MintIssues not clean after retry: %v", iss)
	}
}

// TestRegression_Retry_hostDown_exhaustsAndSurfaces_lastError_fixed proves
// a fully-down host exhausts the bounded retries: the pass fails 3 times
// (no spin), last_error is visible on the sync status surface, and the
// NEXT committed pass is the recovery opportunity — clearing the fault
// and re-Configuring heals without restart.
func TestRegression_Retry_hostDown_exhaustsAndSurfaces_lastError_fixed(t *testing.T) {
	host := newSwregHost(t)
	host.failListTimes.Store(100) // every auth.list fails
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})

	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	// Bounded: exactly maxAttempts list calls for the reconcile step
	// (plus the New() probe and any push-step lists never reached).
	lists := host.listTotal.Load()
	swregWaitFor(t, func() bool { return s.syncw.lastDone.Load() >= s.syncGen.Load() },
		"failed pass to drain")
	if got := host.listTotal.Load(); got != lists {
		t.Fatalf("auth.list kept spinning after retries exhausted: %d -> %d", lists, got)
	}
	if le := s.syncw.status().LastError; le == "" {
		t.Fatal("last_error empty after exhausted retries — failure invisible")
	}
	if swregFileExists(host, auth.FileName("a", "k1")) {
		t.Fatal("credential minted while host was down")
	}
	// Recovery: the next committed pass is the healing opportunity.
	host.failListTimes.Store(0)
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("recovery Configure: %v", err)
	}
	if !swregFileExists(host, auth.FileName("a", "k1")) {
		t.Fatal("credential not minted on recovery pass")
	}
	if le := s.syncw.status().LastError; le != "" {
		t.Fatalf("last_error = %q after recovery", le)
	}
}

// ---------------------------------------------------------------------------
// 8. A3 FIX2 — persist failure surface on /status (P01.1 strict atomic).
// ---------------------------------------------------------------------------

// TestRegression_OverlayStatus_persistErrorSurface_fixed verifies the
// P01.1 diagnostics surface: a rejected commit (overlay path blocked by
// a directory → precondition read failure) surfaces
// last_persist_error on /status.overlay while the mutation itself
// returns a real error — and a later successful commit clears the
// recorded error. The P01b "dirty" flag is gone: STRICT ATOMIC never
// holds uncommitted RAM state, so the status exposes "unconfirmed"
// (post-rename unverified) instead.
//
// Uses the same directory-at-path block as the B1 overlay regression
// tests (chmod is useless — root ignores it).
func TestRegression_OverlayStatus_persistErrorSurface_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	// Auth-dir is known (minted files exist) but the overlay PATH is
	// blocked: every read on it fails EISDIR → precondition read error.
	if err := os.Mkdir(overlayPathOf(host.fakeHost), 0o700); err != nil {
		t.Fatalf("block overlay path: %v", err)
	}
	defer func() { _ = os.Remove(overlayPathOf(host.fakeHost)) }()
	ov := func() map[string]any {
		m, ok := s.statusPayload()["overlay"].(map[string]any)
		if !ok {
			t.Fatalf("status payload missing overlay surface")
		}
		return m
	}
	// Rejected commit: real error + last_persist_error recorded.
	if _, err := s.SetRoutingEnabled(true); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("SetRoutingEnabled err = %v, want persist_failed", err)
	}
	if pe, _ := ov()["last_persist_error"].(string); pe == "" {
		t.Fatal("overlay.last_persist_error empty after rejected commit")
	}
	if unc, _ := ov()["unconfirmed"].(bool); unc {
		t.Fatal("overlay.unconfirmed true after pre-rename rejection — only post-rename sets it")
	}
	// The P01b dirty flag no longer exists — no uncommitted RAM state.
	if _, has := ov()["dirty"]; has {
		t.Fatal("overlay.dirty still reported — STRICT ATOMIC has no dirty state")
	}
	// Unblock and mutate again: the commit lands, error clears.
	if err := os.Remove(overlayPathOf(host.fakeHost)); err != nil {
		t.Fatalf("unblock overlay path: %v", err)
	}
	if _, err := s.SetRoutingEnabled(false); err != nil {
		t.Fatalf("SetRoutingEnabled after unblock: %v", err)
	}
	if pe, _ := ov()["last_persist_error"].(string); pe != "" {
		t.Fatalf("overlay.last_persist_error = %q after clean commit", pe)
	}
}

// ---------------------------------------------------------------------------
// 9. A3 FIX3 — fingerprint skip: identical reloads perform ZERO auth writes;
//    a routing change still pushes.
// ---------------------------------------------------------------------------

// TestRegression_FingerprintSkip_identicalReload_zeroWrites_fixed is the M5
// contract: two identical Configures in a row — the second pass finds
// keepers AND skips the catalog push entirely (publish fingerprint
// unchanged), so host.auth.save is never called. A routing toggle changes
// the routing fingerprint and MUST push again.
func TestRegression_FingerprintSkip_identicalReload_zeroWrites_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure 1: %v", err)
	}
	savesAfterFirst := host.saveTotal.Load()
	if savesAfterFirst == 0 {
		t.Fatal("setup: first Configure performed no auth saves — push never ran?")
	}
	// Identical reload: pure read pass.
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure 2 (identical): %v", err)
	}
	if got := host.saveTotal.Load() - savesAfterFirst; got != 0 {
		t.Fatalf("identical reload performed %d auth saves — fingerprint skip broken", got)
	}
	// Routing change: fingerprint differs → every enabled instance pushes.
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled: %v", err)
	}
	if got := host.saveTotal.Load() - savesAfterFirst; got == 0 {
		t.Fatal("routing change performed no auth saves — push skipped incorrectly")
	}
	// And the NEXT identical reload is quiet again (fingerprint re-cached).
	savesAfterRouting := host.saveTotal.Load()
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure 3 (identical): %v", err)
	}
	// NB: SetRoutingEnabled persisted an overlay routing spec, so the
	// effective config now carries routing.enabled=true — the identical
	// YAML reload merges the SAME overlay → same effective config → the
	// fingerprint still matches and no push runs.
	if got := host.saveTotal.Load() - savesAfterRouting; got != 0 {
		t.Fatalf("post-routing identical reload performed %d auth saves", got)
	}
}

// ---------------------------------------------------------------------------
// 10. A3 FIX4 — disconnect × connect race: the removal job deletes only the
//     file names snapshotted at enqueue time.
// ---------------------------------------------------------------------------

// ccConfigYAML2 adds a second config key so a Configure over it changes
// the publish fingerprint (forces a catalog push — needed to park the
// save gate for the disconnect-race interleave).
const ccConfigYAML2 = `enabled: true
instances:
  cc-1:
    adapter: commandcode
    base-url: "http://127.0.0.1:9903"
    allow-private-upstream: true
    keys: ["cfg-key-1", "cfg-key-2"]
    models: ["cmd-x"]
  cc-pin:
    adapter: commandcode
    base-url: "http://127.0.0.1:9903"
    allow-private-upstream: true
    keys: ["pin-key-1"]
    models: ["cmd-x"]
    plan: "go"
  plain:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9902"
    allow-private-upstream: true
    keys: ["pb-key-1"]
    models: ["m1"]
`

// TestRegression_Disconnect_connectRace_snapshotNames_fixed reproduces the
// M4 race: DisconnectInstance snapshots the ad-hoc file set at enqueue
// time; a credential connected AFTER that snapshot (but before the
// worker's removal scan) must survive. Deterministic interleave:
//
//  1. cc-1 configured; one ad-hoc credential file on disk.
//  2. A full pass is parked inside a gated catalog_rev AuthSave.
//  3. DisconnectInstance runs: pre-scan snapshots {old-file}, enqueues
//     the ad-hoc removal + a catalog push — both queued behind the pass.
//  4. A NEW ad-hoc credential lands on disk (the connect callback's
//     AuthSave — ungated, no catalog_rev).
//  5. Release: the pass completes, the disconnect push runs, then the
//     removal job re-scans — sees BOTH files but deletes only the
//     snapshotted name.
//
// FIXED: old file gone, new file survives, DisconnectInstance returns.
func TestRegression_Disconnect_connectRace_snapshotNames_fixed(t *testing.T) {
	host := newSwregHost(t)
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(ccConfigYAML), false); err != nil {
		t.Fatalf("Configure cc: %v", err)
	}

	// One ad-hoc (unsigned, key outside the config keyset) credential.
	oldName := auth.FileName("cc-1", "adhoc-old")
	oldDoc, _ := json.Marshal(map[string]any{
		"type": auth.ProviderID, "kind": auth.ProviderID,
		"instance": "cc-1", "upstream_key": "adhoc-old", "name": "old",
	})
	if _, err := host.AuthSave(oldName, oldDoc); err != nil {
		t.Fatalf("seed old ad-hoc credential: %v", err)
	}

	// Park a full pass inside a catalog_rev save: the extra config key
	// changes the publish fingerprint so the push actually writes.
	host.swregArmSaveGate(swregHasCatalogRev)
	cfgDone := make(chan error, 1)
	go func() { cfgDone <- s.Configure([]byte(ccConfigYAML2), false) }()
	select {
	case <-host.saveEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("gated AuthSave never reached")
	}

	// Disconnect: pre-scan sees ONLY the old file (the new one does not
	// exist yet) → snapshot = {oldName}. Its jobs queue behind the pass.
	// genBefore is captured BEFORE the goroutine launches so the +2 wait
	// below counts exactly the two disconnect enqueues.
	genBefore := s.syncGen.Load()
	discDone := make(chan error, 1)
	go func() {
		_, err := s.DisconnectInstance("cc-1")
		discDone <- err
	}()
	// Wait until BOTH disconnect enqueues landed (ad-hoc removal + push).
	swregWaitFor(t, func() bool { return s.syncGen.Load() >= genBefore+2 },
		"disconnect enqueues to land")

	// The connect callback completes NOW: a new ad-hoc credential lands
	// after the disconnect snapshot but before the removal runs.
	newName := auth.FileName("cc-1", "adhoc-new")
	newDoc, _ := json.Marshal(map[string]any{
		"type": auth.ProviderID, "kind": auth.ProviderID,
		"instance": "cc-1", "upstream_key": "adhoc-new", "name": "new",
	})
	if _, err := host.AuthSave(newName, newDoc); err != nil {
		t.Fatalf("seed new ad-hoc credential: %v", err)
	}

	host.swregReleaseSave()
	select {
	case err := <-cfgDone:
		if err != nil {
			t.Fatalf("blocked Configure: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Configure did not finish")
	}
	select {
	case err := <-discDone:
		if err != nil {
			t.Fatalf("DisconnectInstance: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("DisconnectInstance did not finish")
	}

	// FIXED: the snapshotted file is gone; the post-snapshot credential
	// survives — the removal never re-scans-and-deletes blindly.
	if swregFileExists(host, oldName) {
		t.Fatal("snapshotted ad-hoc credential survived disconnect")
	}
	if !swregFileExists(host, newName) {
		t.Fatal("post-disconnect credential was retracted — M4 race not fixed")
	}
	var newDocs int
	for _, d := range swregDocsFor(t, host, "cc-1") {
		if d.UpstreamKey == "adhoc-new" {
			newDocs++
		}
	}
	if newDocs != 1 {
		t.Fatalf("adhoc-new docs on disk = %d, want 1", newDocs)
	}
}
