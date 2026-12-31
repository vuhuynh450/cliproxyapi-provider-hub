package core

// syncworker.go — the P01a sequential sync worker (design:
// docs/P01A_LOCK_AUDIT.md §6).
//
// Every host.auth.* call and auth-file mutation driven by config changes
// runs on ONE dedicated goroutine, serialized by desired-state generation.
// mgmtMu now only covers overlay read-modify-write + snapshot swap +
// enqueue — it never wraps a host call, a disk scan or a sleep. Callers
// that need the sync to have landed (Configure, management CRUD) capture
// a syncWaiter and wait AFTER releasing mgmtMu, preserving the old
// "mutation returns after its auth files are reconciled" contract
// without holding the management lock across host I/O.
//
// Job kinds:
//   - syncKindFull: full reconcile — keeper scan + prune + mint, prune of
//     instances removed since the previous desired state, disabled-flag
//     rewrite, catalog push for every enabled instance.
//   - syncKindPush: catalog push only for the listed instances (catalog
//     OnChange, connect save, disconnect) — reconciles nothing, but does
//     re-stamp the routing record when independent is ON (P02-D2R F2:
//     discovery metadata reaches smart/* only via a record re-save).
//   - syncKindAdHocRemove: delete one instance's ad-hoc (unsigned,
//     unconfigured-key) connect credentials + ccmeta sidecars (disconnect).
//
// Coalescing: enqueues while a pass runs only overwrite `pending`; the
// newest desired-state always wins and stale generations never run.
// Push jobs for the same kind merge their instance lists. Per-item
// failures are recorded, never fail the pass; a pass-level failure
// retries with bounded backoff and is abandoned as soon as a newer
// generation is pending. Stop cancels the worker context, drops new
// enqueues and waits bounded — a synchronous host call already in
// flight may outlive it (documented, same as before).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// syncKind identifies the work a syncDesired asks the worker to run.
type syncKind int

const (
	// syncKindFull reconciles auth files to the desired config, prunes
	// removed instances, rewrites disabled flags and pushes catalogs.
	syncKindFull syncKind = iota
	// syncKindPush only re-saves auth files of pushInstanceIDs with a
	// bumped catalog_rev (discovery/connect-driven pushes).
	syncKindPush
	// syncKindAdHocRemove deletes one instance's ad-hoc connect
	// credentials (disconnect) — ad-hocInstance carries the instance.
	syncKindAdHocRemove
)

// Late-auth probe schedule (P01b bounded self-retry): while auth-dir is
// unknown the worker probes host.auth.list on a doubling backoff
// (2s→4s→…→60s cap) for at most probeLifetime. After the cap the probe
// stops — a host that never materializes auth files is not polled
// forever; management mutations, sync passes and AuthSave signals keep
// their own bounded probes regardless.
const (
	probeMaxDelay = 60 * time.Second
	probeLifetime = 30 * time.Minute
	// nativeTickInterval bounds how late a TTL-due host.model.catalog
	// refresh runs; the cache's own 80%-of-TTL gate makes most ticks
	// no-ops. 30s keeps a 5min TTL refreshed well before expiry.
	nativeTickInterval = 30 * time.Second
)

// lateAuthProbeInitDelay is the probe's initial backoff, atomic because
// tests shrink it before New() (the worker reads it inside
// newSyncWorker before its goroutine starts — set-then-New is
// happens-before clean). Production keeps the 2s default.
var lateAuthProbeInitDelay atomic.Int64 // nanoseconds

func init() { lateAuthProbeInitDelay.Store(int64(2 * time.Second)) }

// syncDesired is the immutable desired-state a worker pass reconciles
// towards. cfg is captured at commit time (the effective config after
// overlay merge, or the live snapshot for push jobs) — the worker never
// re-reads the live snapshot, so a pass can never act on a config newer
// or older than the one committed with the job.
//
// done is closed when this job's effects are complete: either the job
// itself ran, or a NEWER coalesced job that subsumes it completed (a
// newer full pass covers every older full/push desired-state; a full
// pending job covers a dropped push for any enabled instance). covered
// carries the done channels of jobs this one absorbed.
type syncDesired struct {
	generation uint64
	kind       syncKind
	cfg        config.Config // full: committed effective config; push: cfg at enqueue
	// prevCfg is the effective config committed before this one. The
	// disabled-flag rewrite uses it to detect disabled→enabled
	// TRANSITIONS: only then are `disabled` flags cleared — a
	// credential-level disabled flag on an instance that was never
	// disabled stays intact (the old syncDisabledFiles/enableInstanceFiles
	// contract).
	prevCfg config.Config
	// pruneInstances lists instances explicitly deleted through the
	// management API: EVERY provider-hub file claiming one of them
	// (signed minted + unsigned ad-hoc) is removed — the old
	// removeAuthsForInstance contract, moved onto the worker. Config-
	// driven removals do NOT set this: reconcile's signed-only prune
	// already retracts minted credentials, and foreign unsigned files
	// must survive (they were never ours to delete).
	pruneInstances []string
	// pushInstanceIDs lists instances for syncKindPush jobs.
	pushInstanceIDs []string
	// adHocInstance is the disconnect target for syncKindAdHocRemove.
	adHocInstance *config.Instance
	// adHocFileNames is the snapshot of ad-hoc credential file NAMES taken
	// at enqueue time: the removal job deletes only files in this set, so
	// a credential connected AFTER the disconnect request (but before the
	// worker scan) is never retracted (P01a M4 race fix).
	adHocFileNames map[string]bool

	done    chan struct{}
	covered []chan struct{}
}

// syncWorker serializes every host.auth.* + auth-file mutation.
type syncWorker struct {
	svc *Service

	mu           sync.Mutex
	pending      *syncDesired   // newest coalescable desired-state; nil = clean
	pendingAdHoc []*syncDesired // FIFO of ad-hoc removals (never coalesced, never displaced)
	changed      chan struct{}  // capacity 1, coalesced wakeup
	lastDone     atomic.Uint64  // highest generation whose pass finished (ok or failed)
	lastErr      atomic.Value   // string — last pass-level error, "" when clean
	lastAt       atomic.Int64   // unixnano of last pass completion

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	maxAttempts int
	baseBackoff time.Duration
	maxBackoff  time.Duration

	// authProbe is the P01b late-auth probe (see service.go
	// probeAuthDir/needsAuthProbe): while auth-dir is unknown the
	// worker wakes on a timer and runs ONE rate-limited host.auth.list
	// probe plus the late-auth recovery. It lives on the worker
	// goroutine (no extra goroutine, no host calls after Stop) and
	// backs off probeInitDelay→probeMaxDelay, capped by probeLifetime
	// so a host that NEVER produces auth files is not polled forever.
	// P01.1: needsAuthProbe is now auth-dir-unknown ONLY — strict
	// atomic has no uncommitted overlay state to flush.
	probeTimer *time.Timer
	probeDelay time.Duration
	probeStart time.Time

	// nativeTimer drives the P03 host.model.catalog refresh: the native
	// cache is refreshed ONLY on this worker goroutine (nativeTick —
	// beside probeTick — plus RefreshDue inside full/push passes), so
	// request paths never block on or trigger host RPCs. The tick is a
	// cheap TTL gate; the timer interval only bounds how late a due
	// refresh runs.
	nativeTimer *time.Timer
}

// syncWaiter is what enqueue* returns: wait until the worker has
// completed the pass covering this job — the job itself, or a newer
// coalesced job that subsumed it. Per-job done channels (not a global
// generation counter) are required because ad-hoc removals are NOT
// covered by later full passes: a DisconnectInstance waiter must observe
// its own removal, not merely "some pass with a higher generation".
type syncWaiter struct {
	w *syncWorker
	d *syncDesired
}

func (w *syncWaiter) wait() {
	if w == nil || w.d == nil {
		return
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case <-w.d.done:
			return
		case <-w.w.done:
			return // worker exited (Stop) — never wedge a caller
		case <-time.After(2 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return // bounded: never wedge a management call on the worker
		}
	}
}

func newSyncWorker(s *Service) *syncWorker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &syncWorker{
		svc:         s,
		changed:     make(chan struct{}, 1),
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		maxAttempts: 3,
		baseBackoff: 500 * time.Millisecond,
		maxBackoff:  5 * time.Second,
		probeDelay:  time.Duration(lateAuthProbeInitDelay.Load()),
		probeStart:  time.Now(),
	}
	w.probeTimer = time.NewTimer(w.probeDelay)
	w.nativeTimer = time.NewTimer(nativeTickInterval)
	go w.run()
	return w
}

// stop cancels the worker and waits up to bound for it to exit. A pass
// already inside a synchronous host call may outlive the bound — the
// worker checks ctx between items and exits at the next boundary.
func (w *syncWorker) stop(bound time.Duration) {
	w.cancel()
	select {
	case <-w.done:
	case <-time.After(bound):
	}
}

// enqueue installs d as the newest pending desired-state and wakes the
// worker. Coalescing rules for the main slot: a pending job is replaced
// only by a newer generation; a full job absorbs any pending push; two
// pending pushes merge their instance lists. syncKindAdHocRemove jobs
// bypass the main slot entirely (pendingAdHoc FIFO) — they are explicit
// destructive operations that must run exactly once, in commit order,
// even while a full sync is pending — reconcile deliberately never
// touches unsigned foreign files, so nothing else would ever remove
// them. A job whose effects are subsumed by a newer pending job has its
// done channel parked on that job's covered list; it is closed when the
// covering pass completes. Returns a waiter satisfied once the covering
// pass has completed. No-op (nil waiter) once the service is stopped —
// the host bridge may already be gone.
func (w *syncWorker) enqueue(d *syncDesired) *syncWaiter {
	if w == nil || d == nil {
		return nil
	}
	if d.done == nil {
		d.done = make(chan struct{})
	}
	if w.svc.syncStopped.Load() {
		close(d.done) // dropped: nothing will ever run it
		return nil
	}
	w.mu.Lock()
	if d.kind == syncKindAdHocRemove {
		w.pendingAdHoc = append(w.pendingAdHoc, d)
	} else if w.pending != nil {
		switch {
		case d.generation < w.pending.generation:
			// Defensive: generations are monotonic so this cannot happen
			// via enqueue* — but a hand-built stale job must never
			// displace newer pending work; the pending job covers it.
			w.pending.covered = append(w.pending.covered, d.done)
		case d.kind == syncKindPush && w.pending.kind == syncKindPush:
			// Merge push targets into the pending push job; the newest
			// committed cfg wins for instance lookups. d's waiter is
			// covered by the merged job.
			w.pending.pushInstanceIDs = mergeIDs(w.pending.pushInstanceIDs, d.pushInstanceIDs)
			w.pending.cfg = d.cfg
			w.pending.covered = append(w.pending.covered, d.done)
		case w.pending.kind == syncKindPush || d.kind == syncKindFull:
			// The new job subsumes the pending one: pending was a push
			// (a full pass re-pushes every enabled instance — covers it)
			// or d is a full pass (its newer cfg covers any older full
			// or push desired-state). pruneInstances are NOT covered:
			// they name explicit management deletes whose unsigned
			// ad-hoc files only pruneRemovedInstances removes — merge
			// them so coalescing never silently drops a delete
			// (P01.2-R; generation-safe because pruneRemovedInstances
			// re-validates IDs against the live config at run time).
			old := w.pending
			if d.kind == syncKindFull {
				d.pruneInstances = mergeIDs(d.pruneInstances, old.pruneInstances)
			}
			w.pending = d
			d.covered = append(d.covered, old.done)
			d.covered = append(d.covered, old.covered...)
		default:
			// d is a push and pending is full: the full pass already
			// pushes every enabled instance — d is covered.
			w.pending.covered = append(w.pending.covered, d.done)
		}
	} else {
		w.pending = d
	}
	waiter := &syncWaiter{w: w, d: d}
	w.mu.Unlock()
	select {
	case w.changed <- struct{}{}:
	default:
	}
	return waiter
}

func mergeIDs(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, id := range append(append([]string{}, a...), b...) {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// enqueueFullSync commits a full reconcile for cfg; prevCfg is the
// previously committed effective config (disabled→enabled transition
// detection) and pruneIDs names instances explicitly deleted through
// the management API whose every provider-hub file must be removed.
func (s *Service) enqueueFullSync(cfg, prevCfg config.Config, pruneIDs ...string) *syncWaiter {
	if s.syncw == nil {
		return nil
	}
	gen := s.syncGen.Add(1)
	return s.syncw.enqueue(&syncDesired{
		generation:     gen,
		kind:           syncKindFull,
		cfg:            cfg,
		prevCfg:        prevCfg,
		pruneInstances: pruneIDs,
	})
}

// enqueueCatalogPush schedules a catalog-only push for instanceID
// (catalog.OnChange, connect save, disconnect). Pushes coalesce: the
// pass uses the cfg captured at enqueue time — the newest committed
// config at that moment — never a staler or newer one. Returns a waiter
// so callers that must preserve a synchronous contract (disconnect) can
// await the push; OnChange ignores it.
func (s *Service) enqueueCatalogPush(instanceID string) *syncWaiter {
	if s.syncw == nil {
		return nil
	}
	gen := s.syncGen.Add(1)
	return s.syncw.enqueue(&syncDesired{
		generation:      gen,
		kind:            syncKindPush,
		cfg:             s.current().Config,
		pushInstanceIDs: []string{instanceID},
	})
}

// enqueueCatalogPushAll schedules ONE push job covering every listed
// instance — used by native publish invalidation so a metadata change
// republishes the whole surface (alias aggregates can shift from any
// single target's provider) with a single coalesced pass. An empty id
// list is still a valid job: its tail runs touchRoutingRecord, which is
// exactly what routing.independent needs when no custom instance exists.
func (s *Service) enqueueCatalogPushAll(instanceIDs []string) *syncWaiter {
	if s.syncw == nil {
		return nil
	}
	gen := s.syncGen.Add(1)
	return s.syncw.enqueue(&syncDesired{
		generation:      gen,
		kind:            syncKindPush,
		cfg:             s.current().Config,
		pushInstanceIDs: instanceIDs,
	})
}

// enqueueAdHocRemove schedules deletion of one instance's ad-hoc connect
// credentials plus their ccmeta sidecars (disconnect). Ad-hoc removals
// live in a separate FIFO: they are explicit destructive operations that
// must run exactly once, in commit order, even while a full sync is
// pending — reconcile deliberately never touches unsigned foreign
// files, so nothing else would ever remove them. fileNames is the
// enqueue-time snapshot of ad-hoc credential file names: only those are
// removed at run time, so a credential connected after the disconnect
// request survives (P01a M4).
func (s *Service) enqueueAdHocRemove(inst *config.Instance, fileNames map[string]bool) *syncWaiter {
	if s.syncw == nil {
		return nil
	}
	gen := s.syncGen.Add(1)
	return s.syncw.enqueue(&syncDesired{
		generation:     gen,
		kind:           syncKindAdHocRemove,
		adHocInstance:  inst,
		adHocFileNames: fileNames,
	})
}

// waitSync blocks until the worker has completed a pass covering gen
// (or the bound expires / the worker exits).
func (s *Service) waitSync(w *syncWaiter) {
	if w != nil {
		w.wait()
	}
}

// syncStatus is the /status surface for the worker (audit §6.10):
// pending flag, last completed generation, last pass-level error, time.
type syncStatus struct {
	Pending       bool   `json:"pending"`
	LastDone      uint64 `json:"last_done"`
	LastError     string `json:"last_error,omitempty"`
	LastCompleted string `json:"last_completed,omitempty"`
}

func (w *syncWorker) status() syncStatus {
	if w == nil {
		return syncStatus{}
	}
	w.mu.Lock()
	pending := w.pending != nil || len(w.pendingAdHoc) > 0
	w.mu.Unlock()
	out := syncStatus{
		Pending:  pending,
		LastDone: w.lastDone.Load(),
	}
	if v := w.lastErr.Load(); v != nil {
		out.LastError = v.(string)
	}
	if at := w.lastAt.Load(); at != 0 {
		out.LastCompleted = time.Unix(0, at).UTC().Format(time.RFC3339)
	}
	return out
}

// run is the worker loop: take the newest pending desired-state, run
// its pass (with bounded retry), repeat while newer work arrived. The
// probeTimer case is the P01b late-auth probe: it fires on a backing-off
// schedule and is a no-op once auth-dir is known (needsAuthProbe —
// P01.1 strict atomic has no uncommitted overlay state to flush). The
// timer dies with the worker — Stop cancels ctx and the loop exits
// without further probes.
func (w *syncWorker) run() {
	defer func() {
		w.probeTimer.Stop()
		w.nativeTimer.Stop()
		close(w.done)
	}()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.changed:
		case <-w.probeTimer.C:
			w.probeTick()
			w.probeTimer.Reset(w.probeDelay)
		case <-w.nativeTimer.C:
			w.nativeTick()
			w.nativeTimer.Reset(nativeTickInterval)
		}
		for {
			w.mu.Lock()
			d := w.pending
			w.pending = nil
			var adHoc *syncDesired
			if d == nil && len(w.pendingAdHoc) > 0 {
				adHoc = w.pendingAdHoc[0]
				w.pendingAdHoc = w.pendingAdHoc[1:]
			}
			w.mu.Unlock()
			if d == nil {
				if adHoc == nil {
					break
				}
				d = adHoc
			}
			w.runWithRetry(d)
			w.mu.Lock()
			more := w.pending != nil || len(w.pendingAdHoc) > 0
			w.mu.Unlock()
			if !more {
				break
			}
		}
	}
}

// probeTick is one late-auth probe step on the worker goroutine. It is a
// cheap gate first (needsAuthProbe — no host call, no lock held) and
// only then the rate-limited host.auth.list probe + recovery. The
// backoff doubles per fired tick up to probeMaxDelay and the whole probe
// retires after probeLifetime; needsAuthProbe stops it the moment
// auth-dir is known (P01.1: no dirty state remains to probe for).
func (w *syncWorker) probeTick() {
	// P01.2: credential holds from unconfirmed commits are re-confirmed
	// on EVERY probe tick — independent of the auth-dir probe's own
	// retirement, so a hold can never outlive the probe lifetime.
	w.svc.reconfirmUnconfirmed()
	if !w.svc.needsAuthProbe() {
		return
	}
	w.probeDelay *= 2
	if w.probeDelay > probeMaxDelay {
		w.probeDelay = probeMaxDelay
	}
	if time.Since(w.probeStart) > probeLifetime {
		// Lifetime cap: stop probing entirely — park the timer far out
		// and let needsAuthProbe's cheap gate keep it inert. Mutations,
		// sync passes and AuthSave signals still probe on their own.
		w.probeDelay = probeLifetime
	}
	w.svc.probeAuthDir()
}

// nativeTick is one P03 native-catalog refresh step on the worker
// goroutine: refresh every provider the committed config needs (TTL
// gated inside NativeCatalog.RefreshDue — cheap no-op when fresh) and
// run the publish-invalidation check. Called from the nativeTimer case
// and — via the service — at the end of every full/push sync pass, so
// a config commit also refreshes immediately rather than waiting a
// tick. Safe under tests: RefreshDue is single-flight per provider.
func (w *syncWorker) nativeTick() {
	w.svc.refreshNativeCatalog(w.ctx)
}

// runWithRetry executes one desired-state with bounded backoff. A newer
// pending generation abandons the retry loop immediately — reconciling
// a stale state again is wasted work the newest pass will cover. When
// the job reaches a terminal state (success, attempts exhausted or
// cancellation) its done channel and every covered job's done channel
// are closed: waiters for coalesced-away desired-states are released by
// the pass that subsumed them.
func (w *syncWorker) runWithRetry(d *syncDesired) {
	defer func() {
		close(d.done)
		for _, ch := range d.covered {
			close(ch)
		}
	}()
	var err error
	for attempt := 1; ; attempt++ {
		err = w.svc.runSyncPass(w.ctx, d)
		// lastDone is a high-water mark, not the last finisher: ad-hoc
		// jobs can complete after a newer full pass and must not drag
		// the reported generation backwards.
		for {
			cur := w.lastDone.Load()
			if d.generation <= cur || w.lastDone.CompareAndSwap(cur, d.generation) {
				break
			}
		}
		if err == nil || attempt >= w.maxAttempts || w.ctx.Err() != nil {
			break
		}
		w.mu.Lock()
		stale := w.pending != nil && w.pending.generation > d.generation
		w.mu.Unlock()
		if stale {
			break
		}
		backoff := w.baseBackoff << (attempt - 1)
		if backoff > w.maxBackoff {
			backoff = w.maxBackoff
		}
		select {
		case <-w.ctx.Done():
		case <-time.After(backoff):
		}
	}
	if err != nil {
		w.lastErr.Store(err.Error())
	} else {
		w.lastErr.Store("")
	}
	w.lastAt.Store(time.Now().UnixNano())
}

// runSyncPass executes one desired-state and returns an aggregate error
// for RETRYABLE failures only — host.auth.* call failures and auth-file
// I/O errors. Logic errors (unparseable docs, validation) are recorded
// by the callees (problems/MintIssues/logf) and never fail the pass.
// Item failures inside a step are also aggregated: a pass with any
// retryable failure is re-run by runWithRetry with bounded backoff —
// every step is idempotent (keeper-scan only mints what is missing,
// pushes/flag-writes skip unchanged content, deletes re-scan), and the
// next attempt's AuthList IS the "đọc lại trước retry" reconciliation
// the Leader spec requires after a write-then-error AuthSave.
func (s *Service) runSyncPass(ctx context.Context, d *syncDesired) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var passErr error
	// P03: every full/push pass refreshes the native model catalog and
	// runs publish invalidation BEFORE the catalog pushes — the fresh
	// effective-metadata salt then applies to THIS pass's fingerprint
	// compare, so a metadata change republishes inside the same pass
	// instead of enqueueing a follow-up push job after the waiter
	// already returned (P03-R H1). Ad-hoc removals skip it: they carry
	// no config change.
	if d.kind == syncKindFull || d.kind == syncKindPush {
		s.refreshNativeCatalog(ctx)
	}
	switch d.kind {
	case syncKindFull:
		if !s.skipMint {
			// A reconcile failure (auth.list down, mass mint failure)
			// aborts the pass: the dependent steps would hit the same
			// dead host and their errors would only add noise. The
			// retry re-runs the whole pass.
			if err := s.reconcileAuthsFor(d.cfg); err != nil {
				passErr = err
			}
		}
		if passErr == nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Explicit management deletes lose ALL their provider-hub
			// files (signed minted + unsigned ad-hoc) — serialized with
			// every other auth-file mutation. Config-driven removals are
			// handled inside reconcile (signed files of unknown
			// instances) and deliberately leave foreign unsigned files
			// alone.
			pruneErr := s.pruneRemovedInstances(d.pruneInstances)
			// Disabled-flag reconcile + catalog push for every enabled
			// instance: a full pass republishes the whole model surface
			// (routing/alias changes reach every instance's auth files).
			// The flag rewrite clears `disabled` only on
			// disabled→enabled transitions (prevCfg → cfg), preserving
			// per-credential flags. PushAll skips instances whose publish
			// fingerprint is unchanged (P01a M5: no gratuitous auth
			// rewrites on identical reloads).
			flagErr := s.rewriteDisabledFlags(d.cfg, d.prevCfg)
			// P02: converge the plugin-owned routing record after the
			// credential reconcile (secret ring bound, auth-dir memo fed)
			// and before the catalog pushes — it is a full-pass-only
			// step, never part of push/ad-hoc jobs.
			recordErr := s.syncRoutingRecord(d.cfg)
			pushErr := s.pushAllEnabledCatalogs(d.cfg)
			passErr = errors.Join(pruneErr, flagErr, recordErr, pushErr)
		}
	case syncKindPush:
		var errs []error
		for _, id := range d.pushInstanceIDs {
			if err := ctx.Err(); err != nil {
				return err
			}
			inst := d.cfg.Instances[id]
			// Push jobs are EXPLICIT re-registration signals (catalog
			// OnChange diff, connect save, disconnect retraction) — the
			// catalog_rev bump IS the payload, so they are never
			// fingerprint-skipped (only full-pass pushAllEnabledCatalogs
			// gates on unchanged publish state, P01a M5).
			if err := s.pushCatalogModelsFor(id, d.cfg); err != nil {
				errs = append(errs, err)
				continue
			}
			// Record the pushed fingerprint so a later identical full
			// pass skips the redundant re-push.
			s.noteCatalogPushed(id, inst, d.cfg)
		}
		// P02-D2R F2: a push job is also a discovery-metadata refresh
		// signal — re-stamp the routing record (catalog_rev bump) so the
		// host re-runs model.for_auth for the record auth and smart/*
		// picks up fresh metadata. No-op unless independent is ON and a
		// converged enabled record exists; errors join the pass so the
		// bounded retry re-runs it.
		errs = append(errs, s.touchRoutingRecord(d.cfg))
		passErr = errors.Join(errs...)
	case syncKindAdHocRemove:
		passErr = s.removeAdHocAuthsForInstance(d.adHocInstance, d.adHocFileNames)
	}
	// Every completed pass is also an auth-dir discovery signal: a late
	// host auth file makes the next overlay touch able to persist (P01b
	// bounded retry — rate-limited inside probeAuthDir). A FAILED pass
	// skips the probe — auth-dir discovery rides successful syncs only.
	if passErr == nil {
		s.probeAuthDir()
	}
	if s.syncDoneHook != nil {
		s.syncDoneHook(d.generation)
	}
	// P01.2: every completed pass is also a re-confirmation opportunity
	// for credential holds left by unconfirmed commits — the pass just
	// ran with the holds in place, so re-checking durability here
	// bounds the hold window by worker activity (no extra timer).
	s.reconfirmUnconfirmed()
	return passErr
}

// ---------------------------------------------------------------------------
// pass steps (moved out of applyEffective / CRUD tails)
// ---------------------------------------------------------------------------

// reconcileAuthsFor is reconcileAuths bound to an explicit desired
// config: classification runs against cfg (not the live snapshot), so a
// pass can never judge files by a config it was not committed for.
//
// Returns an aggregate RETRYABLE error: host.auth.list failure (the scan
// cannot prove keeper state — minting blind could duplicate credentials,
// so the pass aborts before touching anything), auth-file read/prune
// failures and host.auth.save failures. Logic outcomes (unparseable
// docs, untrusted files) stay in problems/MintIssues only. Every attempt
// re-lists the auth dir first — that IS the reconcile-before-retry the
// spec requires after a write-then-error AuthSave: a file that landed
// despite the error becomes a keeper and is never re-minted.
func (s *Service) reconcileAuthsFor(cfg config.Config) error {
	var problems []string
	var retryErrs []error
	// MintIssues/MintedAt reflect the LAST attempt even when it failed —
	// /status must show the reconcile is unhealthy, not stale-clean.
	defer func() {
		s.mu.Lock()
		snap := *s.snap.Load()
		snap.MintIssues = problems
		snap.MintedAt = time.Now().UTC()
		s.snap.Store(&snap)
		s.mu.Unlock()
	}()
	s.sec.Ensure() // persisted ring -> sigs from a previous boot stay valid

	// clsSnap is the classification view of the DESIRED config — built
	// once per pass so every file is judged by the same committed state.
	clsSnap := &snapshot{Config: cfg}

	// credFile is an on-disk provider-hub credential seen in auth-dir.
	type credFile struct {
		name, path, instance, key, sig string
		trust                          auth.Trust
	}
	var files []credFile
	var corrupt []credFile // unparseable files squatting on a minted name
	entries, err := s.host.AuthList()
	if err != nil {
		problems = append(problems, fmt.Sprintf("auth list: %v", err))
		return fmt.Errorf("auth list: %w", err)
	}
	// Every auth-list observation feeds the auth-dir memo so the
	// overlay path resolves without another host call (P01b).
	if dir := authDirFromEntries(entries); dir != "" {
		s.authDirMemo.Store(dir)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			// An unreadable file cannot be classified — it might be a
			// keeper we would re-mint over. Retryable: the next attempt
			// re-lists and re-reads.
			problems = append(problems, fmt.Sprintf("read %s: %v", e.Name, err))
			retryErrs = append(retryErrs, fmt.Errorf("read %s: %w", e.Name, err))
			continue
		}
		// P02: a routing record is never a credential — skip it before
		// any credential classification so it can never be pruned as
		// "corrupt minted" even under a minted-looking name.
		if auth.IsRoutingDoc(raw) {
			continue
		}
		var doc auth.Credential
		unmarshalErr := json.Unmarshal(raw, &doc)
		kind := doc.Type
		if kind == "" {
			kind = doc.Kind
		}
		// Garbage under a plugin-minted file name (provider-hub-*-<10
		// hex>.json) can never serve — auth.parse rejects it — and it
		// can never become a keeper: remove it so reconcile can re-mint
		// a valid credential in its place. Files with valid content
		// under a non-minted name (drops, seeds, alien providers) stay
		// untouched regardless of content.
		if unmarshalErr != nil || kind != auth.ProviderID {
			if auth.IsMintedFileName(e.Name) {
				corrupt = append(corrupt, credFile{name: e.Name, path: e.Path})
			}
			continue
		}
		if _, err := auth.ParseFile(raw); err != nil && auth.IsMintedFileName(e.Name) {
			// Same treatment for structurally-broken provider-hub docs
			// under a minted name (missing instance/key).
			corrupt = append(corrupt, credFile{name: e.Name, path: e.Path})
			continue
		}
		files = append(files, credFile{
			name: e.Name, path: e.Path,
			instance: strings.TrimSpace(doc.Instance),
			key:      strings.TrimSpace(doc.UpstreamKey),
			sig:      strings.TrimSpace(doc.Sig),
		})
	}

	// Classify first, then decide: anything not passing the binding check
	// (bad sig, foreign-bound key, unknown instance) is removed outright —
	// a stale file signed by a previous boot can never win over a valid one.
	// keeper keys on (instance, key): two instances may legitimately reuse
	// the same upstream key material (each needs its own sig-bound file).
	keeper := map[string]credFile{} // keeper[inst+"\x00"+key]
	prune := corrupt
	for _, f := range files {
		f.trust = s.classifyCfg(clsSnap, f.instance, f.key, f.sig)
		if !f.trust.Accepted() {
			if f.trust == auth.TrustKeyDropped {
				// Signed credential whose key left the DESIRED keyset —
				// revoked for serving (P01.2-R F3) but its FILE is held
				// while the owning commit is unconfirmed, exactly like
				// the TrustSigned dropped-key prune below. The hold
				// check must run HERE: this branch prunes before the
				// keyset comparison is ever reached.
				if !s.holdKeyDrop(f.instance, f.key) {
					prune = append(prune, f)
				}
				continue
			}
			if f.trust == auth.TrustUnknownInstance {
				if cfg.Instances[f.instance] == nil && f.sig != "" && s.sec.Verify(f.instance, f.key, f.sig) {
					// The instance vanished from the effective config and the
					// credential was plugin-minted (our sig verifies): removing
					// the instance must retract its credentials. Unsigned
					// foreign files stay untouched, as do files of a DISABLED
					// instance (still in cfg — they keep their disabled flag).
					// P01.2: a pending unconfirmed DELETE holds the prune —
					// the dirent may still be lost, resurrecting the instance;
					// its credentials must survive until re-confirmation.
					if !s.holdInstanceDelete(f.instance) {
						prune = append(prune, f)
					}
				}
				continue
			}
			prune = append(prune, f)
			continue
		}
		inst := cfg.Instances[f.instance]
		if inst == nil {
			continue
		}
		if _, ok := inst.KeySet[f.key]; !ok {
			// classifyCfg reports TrustKeyDropped for a signed file
			// whose key left the DESIRED keyset — it is !Accepted and
			// was already handled (hold-gated prune) above, so a
			// TrustSigned file can only reach this point through the
			// live-snapshot path. Keep the hold check for symmetry.
			if f.trust == auth.TrustSigned {
				// A plugin-signed credential for a key dropped from the
				// keyset was minted by an earlier config — prune it so
				// removing a key actually retracts access (config and UI
				// keysets are authoritative). Unsigned ad-hoc files (T7
				// runtime drops) still pass through untouched.
				// P01.2: a pending unconfirmed key-drop holds the prune —
				// the dirent may still be lost, resurrecting the key.
				if !s.holdKeyDrop(f.instance, f.key) {
					prune = append(prune, f)
				}
			}
			continue
		}
		// Duplicate credential files for the SAME (instance, key) pair
		// compete for a single keeper slot — the higher-trust (or
		// lexicographically first on ties) file wins, the rest is pruned.
		pair := f.instance + "\x00" + f.key
		if existing, ok := keeper[pair]; ok {
			if f.trust.Rank() > existing.trust.Rank() ||
				f.trust.Rank() == existing.trust.Rank() && f.name < existing.name {
				prune = append(prune, existing)
				keeper[pair] = f
			} else {
				prune = append(prune, f)
			}
			continue
		}
		keeper[pair] = f
	}

	for _, f := range prune {
		if err := removeFile(f.path); err != nil {
			problems = append(problems, fmt.Sprintf("prune %s: %v", f.name, err))
			retryErrs = append(retryErrs, fmt.Errorf("prune %s: %w", f.name, err))
			continue
		}
		// The credential is gone — retract its account caches too (a
		// pruned key's plan/balance reads must not outlive the file;
		// corrupt entries carry no key and invalidate nothing).
		if f.key != "" && f.instance != "" {
			s.dropCredentialCaches(f.instance, cfg.Instances[f.instance], f.key)
		}
	}

	ids := make([]string, 0, len(cfg.Instances))
	for id := range cfg.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	type mintedRef struct{ inst, key, name string }
	var minted []mintedRef
	secretBefore := s.sec.Sentinel() // detects any secret change during minting
	for _, id := range ids {
		inst := cfg.Instances[id]
		if inst.Disabled {
			continue // disabled instances never mint credentials
		}
		for _, key := range inst.Keys {
			if _, covered := keeper[inst.ID+"\x00"+key]; covered {
				continue
			}
			name := auth.FileName(inst.ID, key)
			savedPath, err := s.host.AuthSave(name, s.mintedAuthDoc(inst, key))
			if err != nil {
				// Write-then-error: the file may be on disk anyway — the
				// NEXT attempt's AuthList keeper-scan reconciles before
				// any re-mint (never a blind retry).
				problems = append(problems, fmt.Sprintf("save %s: %v", name, err))
				retryErrs = append(retryErrs, fmt.Errorf("save %s: %w", name, err))
				continue
			}
			minted = append(minted, mintedRef{inst.ID, key, name})
			s.noteAuthPath(savedPath) // first save reveals auth-dir
		}
	}
	// If Ensure adopted a persisted secret mid-mint, files signed with the
	// abandoned ephemeral secret are bad-sig — re-save them all once.
	if s.sec.Sentinel() != secretBefore {
		for _, m := range minted {
			inst := cfg.Instances[m.inst]
			if inst == nil {
				continue
			}
			if _, err := s.host.AuthSave(m.name, s.mintedAuthDoc(inst, m.key)); err != nil {
				problems = append(problems, fmt.Sprintf("re-sign %s: %v", m.name, err))
				retryErrs = append(retryErrs, fmt.Errorf("re-sign %s: %w", m.name, err))
			}
		}
	}
	return errors.Join(retryErrs...)
}

// classifyCfg is Classify bound to an explicit snapshot — the worker's
// passes classify files against the DESIRED config they were committed
// with, never against a snapshot that may have drifted mid-pass.
func (s *Service) classifyCfg(snap *snapshot, instance, key, sig string) auth.Trust {
	inst := snap.Config.Instances[instance]
	if inst == nil || inst.Disabled {
		return auth.TrustUnknownInstance
	}
	if sig != "" {
		s.sec.Ensure() // only needed when a signature is actually compared
		if !s.sec.Verify(instance, key, sig) {
			return auth.TrustBadSig
		}
		// Mirror Classify (P01.2-R F3): a valid sig whose key left the
		// effective keyset is TrustKeyDropped — rejected for serving,
		// pruned by reconcile once any hold releases.
		if _, ok := inst.KeySet[key]; !ok {
			return auth.TrustKeyDropped
		}
		return auth.TrustSigned
	}
	if _, ok := inst.KeySet[key]; ok {
		return auth.TrustConfigured
	}
	// The key belongs to another configured instance -> the file is a
	// tampered or cross-bound credential (contract §7.9 defense-in-depth).
	for id, other := range snap.Config.Instances {
		if id == instance {
			continue
		}
		if _, ok := other.KeySet[key]; ok {
			return auth.TrustForeignKey
		}
	}
	return auth.TrustAdHoc
}

// pruneRemovedInstances deletes every provider-hub auth file claiming
// one of the explicitly deleted instance IDs — the management delete's
// retraction (old removeAuthsForInstance), moved into the worker so it
// is serialized with every other auth-file mutation. Unlike
// reconcileAuths' signed-only prune this removes ad-hoc/unsigned files
// too: an operator deleting an instance expects its connect credentials
// gone, not merely inert. Config-driven instance removal never lists
// IDs here — foreign unsigned files survive those.
func (s *Service) pruneRemovedInstances(ids []string) error {
	if s.host == nil || len(ids) == 0 {
		return nil
	}
	// P01.2: drop IDs whose delete commit is still UNCONFIRMED — their
	// credentials must survive until the overlay dirent is re-confirmed
	// durable (a power loss could resurrect the instance). Skip the
	// per-id lock entirely when no holds exist (the common case).
	if s.hasPendingHolds() {
		live := ids[:0]
		for _, id := range ids {
			if !s.holdInstanceDelete(id) {
				live = append(live, id)
			}
		}
		ids = live
	}
	// Generation safety (P01.2-R probe D): pruneIDs were captured when
	// the pass was ENQUEUED — an instance deleted-then-recreated while
	// this pass sat pending must not lose its FRESH credentials to the
	// stale sweep. Skip any id present in the CURRENT effective config:
	// the delete it belonged to was superseded by the re-create (whose
	// own lifecycle manages the files now). This check is unconditional
	// — it also covers the window where the delete's hold already went
	// stale but the pass still carries the old ID.
	cur := s.current().Config
	kept := ids[:0]
	for _, id := range ids {
		if cur.Instances[id] == nil {
			kept = append(kept, id)
		}
	}
	ids = kept
	if len(ids) == 0 {
		return nil
	}
	gone := map[string]bool{}
	for _, id := range ids {
		gone[id] = true
	}
	entries, err := s.host.AuthList()
	if err != nil {
		s.logf("warn", "provider-hub: prune removed instances: auth list: %v", err)
		return fmt.Errorf("prune removed instances: auth list: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			continue
		}
		// P02: routing records have no instance binding — never pruned
		// as instance credentials.
		if auth.IsRoutingDoc(raw) {
			continue
		}
		doc, err := auth.ParseFile(raw)
		if err != nil || doc == nil || !gone[doc.Instance] {
			continue
		}
		if err := removeFile(e.Path); err != nil {
			s.logf("warn", "provider-hub: prune removed instance %s file %s: %v", doc.Instance, e.Name, err)
			errs = append(errs, fmt.Errorf("prune %s: %w", e.Name, err))
			continue
		}
		s.dropCredentialCaches(doc.Instance, s.current().Config.Instances[doc.Instance], doc.UpstreamKey)
	}
	return errors.Join(errs...)
}

// rewriteDisabledFlags reconciles the `disabled` flag of every
// provider-hub auth file with cfg, preserving the old
// syncDisabledFiles + enableInstanceFiles contract:
//
//   - Files claiming a DISABLED instance get disabled:true (set every
//     pass — idempotent).
//   - Files claiming an instance that TRANSITIONED disabled→enabled
//     between prevCfg and cfg get the flag cleared — this covers both
//     the management enable route and config-driven re-enable (the old
//     code only handled the former; config-driven enable left files
//     disabled forever).
//   - Files of instances absent from cfg, or enabled throughout, are
//     left alone: a credential-level `disabled` flag written by hand or
//     via the host's auth-files API stays intact.
//
// Verified host behaviour (v8.0.35): disabled:true makes the watcher
// re-parse the file, auth.Disabled is set, the scheduler skips the
// credential and the host unregisters its published models. catalog_rev
// is bumped alongside so the watcher sees a content change.
func (s *Service) rewriteDisabledFlags(cfg, prevCfg config.Config) error {
	if s.noPush || s.skipMint || s.host == nil {
		return nil
	}
	entries, err := s.host.AuthList()
	if err != nil {
		s.logf("warn", "provider-hub: disabled-flag sync: auth list: %v", err)
		return fmt.Errorf("disabled-flag sync: auth list: %w", err)
	}
	var errs []error
	rev := s.catalogRev.Add(1)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			continue
		}
		// P02: routing records are plugin-owned but NOT credentials —
		// the disabled flag belongs to syncRoutingRecord alone.
		if auth.IsRoutingDoc(raw) {
			continue
		}
		doc, err := auth.ParseFile(raw)
		if err != nil || doc == nil {
			continue
		}
		// P01.2: an unconfirmed disable/enable or delete holds the flag
		// rewrite — the credential file must stay byte-identical until
		// the commit's durability is re-confirmed.
		if s.holdBlocksInstanceFiles(doc.Instance) {
			continue
		}
		inst := cfg.Instances[doc.Instance]
		if inst == nil {
			continue // foreign or already-pruned instance
		}
		// needSet: disabled instance whose file lacks the flag.
		// needClear: enabled instance whose file carries the flag AND
		// the instance transitioned disabled→enabled (prevCfg still
		// disabled) — the old enableInstanceFiles contract, now also
		// covering config-driven re-enable. A per-credential disabled
		// flag on an instance enabled throughout is preserved.
		var prevDisabled bool
		if prev := prevCfg.Instances[doc.Instance]; prev != nil {
			prevDisabled = prev.Disabled
		}
		needSet := inst.Disabled && !doc.Disabled
		needClear := !inst.Disabled && doc.Disabled && prevDisabled
		if !needSet && !needClear {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		if inst.Disabled {
			fields["disabled"] = true
		} else {
			delete(fields, "disabled")
		}
		fields["catalog_rev"] = rev
		out, err := json.Marshal(fields)
		if err != nil {
			continue
		}
		if _, err := s.host.AuthSave(e.Name, out); err != nil {
			s.logf("warn", "provider-hub: disabled-flag sync %s: %v", e.Name, err)
			errs = append(errs, fmt.Errorf("disabled-flag sync %s: %w", e.Name, err))
		}
	}
	return errors.Join(errs...)
}

// publishFingerprint renders the publish-relevant state of one enabled
// instance as a canonical string: every field that can change the
// model.for_auth output (adapter, endpoint, keys, model filters, plan
// pins, disabled state). json.Marshal on the struct is deterministic —
// field order fixed, KeySet unexported — so equal configs fingerprint
// equal and any real change fingerprints differently. Used by
// pushAllEnabledCatalogs to skip gratuitous auth rewrites (P01a M5).
func publishFingerprint(inst *config.Instance) string {
	raw, err := json.Marshal(inst)
	if err != nil {
		return inst.ID // unreachable: flat struct marshal cannot fail
	}
	return string(raw)
}

// routingFingerprint renders the declarative routing spec (canonical
// JSON — map keys sorted by encoding/json) so alias/target changes are
// detected even when the built Routing value would compare equal.
func routingFingerprint(r config.Routing) string {
	spec := config.SpecOf(r)
	raw, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	return string(raw)
}

// metaSalt returns the current publish-metadata salt (P03-R H1/M1) —
// the NativeMetaSignature of the last refreshNativeCatalog. Mixed into
// every publish fingerprint so a metadata change invalidates the skip
// cache even when an invalidation push was coalesced away. metaMu
// guards it (refreshNativeCatalog may run off the pass goroutine in
// tests).
func (s *Service) metaSalt() string {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.catalogMetaSalt
}

// noteCatalogPushed records the publish fingerprint a successful push
// just wrote to disk, so later passes skip re-pushing unchanged state
// (P01a M5). inst==nil or disabled clears the entry: those instances are
// never push targets, and a stale fingerprint must not suppress the
// retraction push a re-enabled instance needs. Worker goroutine only.
// The stored fingerprint carries the CURRENT meta salt so a later salt
// bump (metadata change) mismatches and forces a republish.
func (s *Service) noteCatalogPushed(instanceID string, inst *config.Instance, cfg config.Config) {
	if s.catalogInstFP == nil {
		s.catalogInstFP = map[string]string{}
	}
	salt := s.metaSalt()
	if inst == nil || inst.Disabled {
		delete(s.catalogInstFP, instanceID)
		return
	}
	s.catalogInstFP[instanceID] = publishFingerprint(inst) + "\x01" + salt
	// A catalog push publishes the CURRENT routing too (for_auth output
	// includes smart/* aliases) — advance the routing fingerprint so a
	// later full pass with the same routing does not re-push needlessly.
	// Safe: push jobs run after every earlier-committed full pass, and a
	// routing CHANGE always produces a different fingerprint that forces
	// the next full pass to push regardless of this cache.
	s.catalogRoutingFP = routingFingerprint(cfg.Routing) + "\x01" + salt
}

// pushAllEnabledCatalogs re-saves every enabled instance's auth files
// with a bumped catalog_rev — the worker-side replacement for
// pushRoutingModels: virtual aliases publish on EVERY instance, so any
// full pass (which may carry a routing change) must re-run
// model.for_auth for all of them.
//
// Fingerprint skip (P01a M5 — "không ghi lại auth vô cớ"): each enabled
// instance's publish fingerprint and the routing spec fingerprint are
// cached on the service (worker-goroutine only, advanced by
// noteCatalogPushed on every successful push — full pass or push job).
// A pass whose fingerprints are all unchanged performs NO auth writes at
// all — an identical Configure reload is a pure read pass. The first
// pass after boot always pushes (cache starts empty), a routing change
// re-pushes every enabled instance, and an instance config change
// re-pushes only that instance. Disabled instances are excluded from the
// fingerprint — their flag rewrite is handled by rewriteDisabledFlags,
// and pushing them would be wasted writes.
func (s *Service) pushAllEnabledCatalogs(cfg config.Config) error {
	if s.noPush || s.skipMint {
		return nil
	}
	// The publish-metadata salt (P03-R H1/M1) is part of every compared
	// fingerprint: a native/discovery metadata change bumps it, so a
	// full pass whose config fingerprints are unchanged STILL republishes
	// — the invalidation push it may have coalesced away is covered by
	// the pass itself.
	salt := s.metaSalt()
	routingFP := routingFingerprint(cfg.Routing) + "\x01" + salt
	ids := make([]string, 0, len(cfg.Instances))
	for id, inst := range cfg.Instances {
		if inst != nil && !inst.Disabled {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	// Drop fingerprints of instances that left the enabled set so the
	// map stays bounded and a re-enabled instance is judged fresh.
	enabled := make(map[string]bool, len(ids))
	for _, id := range ids {
		enabled[id] = true
	}
	for id := range s.catalogInstFP {
		if !enabled[id] {
			delete(s.catalogInstFP, id)
		}
	}
	var firstErr error
	for _, id := range ids {
		inst := cfg.Instances[id]
		fp := publishFingerprint(inst) + "\x01" + salt
		if s.catalogRoutingFP == routingFP && s.catalogInstFP[id] == fp {
			continue // publish state unchanged — no gratuitous rewrite
		}
		if err := s.pushCatalogModelsFor(id, cfg); err != nil {
			s.logf("warn", "provider-hub: catalog push %s: %v", id, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		s.noteCatalogPushed(id, inst, cfg)
	}
	// A failed instance keeps its stale fingerprint, so the retry (or
	// the next pass) re-pushes exactly it; successful siblings already
	// recorded theirs via noteCatalogPushed.
	return firstErr
}

// pushCatalogModelsFor re-saves every accepted provider-hub auth file
// bound to instanceID with a bumped `catalog_rev` field — the
// model-push channel (verified against host v8.0.35):
//
//   - `model.register`/`model.static` are skipped under
//     executor_model_scope:"oauth" — only `model.for_auth` exists.
//   - Re-saving IDENTICAL content is dropped by the file watcher
//     (authFileUnchanged hash-match, internal/watcher/events.go), so the
//     write must differ — `catalog_rev` is ignored by our parser and the
//     host's auth parser but changes the file hash.
//   - Changed file -> Write event -> synthesize -> authEqual=false ->
//     AuthUpdateActionModify -> completeModelRegistrationForAuth ->
//     ModelsForAuth re-runs per auth -> the new published set lands in
//     the registry/scheduler.
//
// cfg is the DESIRED config the calling job was committed with — the
// instance lookup and the binding check both use it, never the live
// snapshot (which may already carry a newer commit). Re-saving also
// preserves the credential's models[] widening (runtime drops like the
// T7 flow keep their extra models). Files that fail the structural
// parse or the binding check are skipped — except when the instance is
// absent from cfg, where every structurally-parseable file claiming it
// is re-saved so the host retracts its auths/models.
func (s *Service) pushCatalogModelsFor(instanceID string, cfg config.Config) error {
	if s.noPush || s.skipMint {
		return nil
	}
	if s.host == nil {
		return nil
	}
	entries, err := s.host.AuthList()
	if err != nil {
		s.logf("warn", "provider-hub: catalog push for %s: auth list: %v", instanceID, err)
		return fmt.Errorf("catalog push %s: auth list: %w", instanceID, err)
	}
	inst := cfg.Instances[instanceID]
	rev := s.catalogRev.Add(1)
	// A file can be skipped transiently while reconcileAuths re-signs it
	// (minted with an ephemeral secret, persisted secret adopted mid-mint).
	// Sweep twice with a short delay so that window cannot drop the push.
	// Both sweeps share one rev: the second only re-saves files whose
	// content actually differs from what sweep 1 wrote.
	errs := []error{s.pushSweep(entries, instanceID, cfg, inst, rev)}
	time.Sleep(150 * time.Millisecond)
	entries, err = s.host.AuthList()
	if err != nil {
		errs = append(errs, fmt.Errorf("catalog push %s: re-list: %w", instanceID, err))
		return errors.Join(errs...)
	}
	errs = append(errs, s.pushSweep(entries, instanceID, cfg, inst, rev))
	return errors.Join(errs...)
}

// pushSweep re-saves every accepted auth file claiming instanceID with
// the given catalog_rev. Files that fail the structural parse or the
// binding check (against cfg) are skipped — except when inst is nil
// (instance removed from the desired config): every parseable file
// claiming it is re-saved so the host retracts its auths and their
// published models.
//
// A file still carrying disabled:true on an ENABLED instance is skipped:
// the disabled-flag rewrite clears the flag and a sweep that read the
// file earlier must not write the stale flag back (the sweep would
// otherwise lose the race and leave a model-less credential behind).
func (s *Service) pushSweep(entries []auth.FileEntry, instanceID string, cfg config.Config, inst *config.Instance, rev uint64) error {
	clsSnap := &snapshot{Config: cfg}
	var errs []error
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			continue
		}
		// P02: routing records carry no instance — never a push target.
		if auth.IsRoutingDoc(raw) {
			continue
		}
		doc, err := auth.ParseFile(raw)
		if err != nil || doc == nil || doc.Instance != instanceID {
			continue
		}
		// P01.2: an unconfirmed delete/disable holds the push re-save —
		// rewriting the file (even just catalog_rev) would signal the
		// host to re-evaluate a credential whose owning commit may still
		// be lost.
		if s.holdBlocksInstanceFiles(doc.Instance) {
			continue
		}
		if inst != nil {
			if inst.Disabled || doc.Disabled {
				continue
			}
			if trust := s.classifyCfg(clsSnap, doc.Instance, doc.UpstreamKey, doc.Sig); !trust.Accepted() {
				continue
			}
		}
		var fields map[string]any
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		fields["catalog_rev"] = rev
		out, err := json.Marshal(fields)
		if err != nil {
			continue
		}
		if _, err := s.host.AuthSave(e.Name, out); err != nil {
			s.logf("warn", "provider-hub: catalog push %s -> %s: %v", instanceID, e.Name, err)
			errs = append(errs, fmt.Errorf("catalog push %s -> %s: %w", instanceID, e.Name, err))
		}
	}
	return errors.Join(errs...)
}
