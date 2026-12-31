package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/router"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// snapshot is the immutable view of plugin state swapped atomically on
// register/reconfigure; in-flight requests keep reading their snapshot.
type snapshot struct {
	Config config.Config
	// ConfigYAML is the last successfully parsed base document. Overlay
	// mutations (management routes) re-apply on top of it; a rejected
	// document leaves the previous value in place.
	ConfigYAML []byte
	// StartedAt records when the service was constructed (process/image load).
	StartedAt time.Time
	// ConfiguredAt is when the last successful Configure happened.
	ConfiguredAt time.Time
	// Issues holds non-fatal validation notes from the last Configure.
	Issues []Issue
	// ConfigError is set when the applied YAML was rejected (register path
	// tolerates it; the plugin stays alive but serves no instance).
	ConfigError string
	// MintIssues records host.auth.save problems from the last mint pass.
	MintIssues []string
	// MintedAt is when the last auth mint pass ran.
	MintedAt time.Time
}

// Options tunes a Service; zero values keep the production defaults.
type Options struct {
	// Upstream overrides the upstream transport; nil means "the dispatcher
	// must set it" (host callbacks). Tests inject fakes or Direct.
	Upstream upstream.Upstream
	// Secrets overrides the signing-secret ring; nil constructs an
	// ephemeral ring bound to auth-dir discovered via host.auth.list.
	Secrets *auth.Secrets
	// Catalog selects the per-instance model source; nil = dynamic
	// discovery (catalog.Dynamic over Options.Upstream, with credential
	// re-save pushes on diff). Tests inject catalog.Static{}.
	Catalog catalog.Source
	// SkipMint disables the reconcile pass (no host.auth.list/save calls);
	// used by tests that only exercise request paths.
	SkipMint bool
	// SkipCatalogPush disables the auth re-save that pushes catalog
	// diffs to the host (tests with fake hosts may enable it).
	SkipCatalogPush bool
}

// Service is the plugin singleton driven from the ABI dispatcher.
type Service struct {
	host    Host
	version string

	// sec signs minted credentials (HMAC over instance|upstream_key). It
	// persists to <auth-dir>/.provider-hub-secret (0600, non-.json so the
	// watcher ignores it) — minted sigs stay valid across restarts. The
	// ring keeps up to 8 entries: the active secret signs, all verify.
	sec *auth.Secrets

	exec *executor.Executor
	// router handles canonical "smart/<alias>" virtual models via the
	// host.model.* callbacks; nil-caller builds still work (they report
	// upstream_unavailable on smart requests).
	router *router.Router
	// usage is the analytics observer wired into the router. Created
	// before the router so Options.Usage can hold it; the DB opens lazily
	// (never on the request path) and Configure feeds it each effective
	// config's analytics section.
	usage *usage.Collector

	catalog catalog.Source
	snap    atomic.Pointer[snapshot]

	mu       sync.Mutex // serializes Configure + snapshot mint bookkeeping
	started  time.Time
	skipMint bool
	noPush   bool

	// authDirMemo caches the auth-dir location once observed (from
	// host.auth.save paths or host.auth.list entries) — the overlay file
	// lives beside it.
	authDirMemo atomic.Value // string

	// mgmtMu serializes management-driven mutations (overlay edits +
	// applyEffective) against each other and Configure.
	mgmtMu sync.Mutex
	// ov is the committed in-memory copy of the overlay — under STRICT
	// ATOMIC (P01.1) it only ever holds content that was durably
	// committed or read back from disk; rejected mutations never touch
	// it, so there is no uncommitted-RAM state and no deferred flush.
	// ovDisk holds the exact bytes last read from or written to the
	// overlay file (nil = known-absent) — the precondition every commit
	// verifies before renaming. ovState classifies the last disk
	// observation for the /status surface. ovUnconfirmed marks the last
	// commit as post-rename-but-unverified. All guarded by mgmtMu.
	ov            overlay
	ovDisk        []byte
	ovState       overlayDiskState
	ovUnconfirmed bool

	// discMu guards the auth-dir discovery probe's rate limit
	// (probeAuthDir): at most one host.AuthList probe per interval.
	// probeAuthDir is the ONLY path that may call the host for
	// auth-dir discovery — authDir() itself never does (P01b: no host
	// call under mgmtMu; mutation entry points probe BEFORE taking the
	// lock so the common case never calls the host inside it either).
	discMu   sync.Mutex
	discLast time.Time
	// discoverLists counts host.AuthList calls made through
	// discoverAuthDir — the auth-dir discovery path only (probes,
	// secrets.Ensure binding, authDirSync). Other AuthList consumers
	// (reconcile, catalog pushes, the router quota gate) do NOT count,
	// so tests can assert the periodic probe went quiet.
	discoverLists atomic.Int32

	// ovDirSyncHook, when non-nil (tests only), replaces the post-rename
	// directory fsync inside overlayCommit — used to exercise the
	// unconfirmed-commit (persist_unconfirmed) path.
	ovDirSyncHook func(dir string) error
	// ovRenameHook, when non-nil (tests only), replaces os.Rename(tmp,
	// path) inside writeOverlayFile — used to exercise a TRUE pre-rename
	// rename failure (distinct from the precondition-read failure a
	// blocked overlay path produces).
	ovRenameHook func(tmp, path string) error
	// ovReadHook, when non-nil (tests only), replaces os.ReadFile inside
	// overlay reads (refresh + commit precondition + post-rename
	// verify) — used to inject precondition-read failures.
	ovReadHook func(path string) ([]byte, error)

	// catalogRev stamps the harmless `catalog_rev` field written into
	// re-saved auth files so the watcher observes a content change. It is
	// seeded with the process clock (below): after a plugin hot-reload the
	// counter would restart at 0 and the first post-reload push could
	// re-stamp a file with the SAME catalog_rev it already carries — an
	// unchanged hash that the host watcher dedupes, silently dropping the
	// re-registration event that unregisters/re-registers auths on plugin
	// swaps. A time seed keeps every stamp unique across reloads.
	catalogRev atomic.Uint64

	// connMu guards connections: instance id -> browser connect session
	// (task CC-2 loopback callback listener). Finished sessions stay
	// recorded so connect-status can report connected/expired/error.
	connMu      sync.Mutex
	connections map[string]*ccSession

	// planMu guards planCache: "inst\x00key" -> in-flight/cached account
	// plan lookup for the account view (single-flight, 60 s TTL).
	planMu    sync.Mutex
	planCache map[string]*ccPlanEntry

	// candMu guards the routing-candidate cache (host.auth.models view for
	// GET /routing/models): a short-TTL snapshot so a management render
	// does not round-trip the host on every call. candAt zero means cold.
	// The lock never wraps the host call itself.
	candMu    sync.Mutex
	candCache []management.RoutingModel
	candAt    time.Time

	// syncw is the P01a sequential sync worker: every host.auth.* call
	// and auth-file mutation driven by config changes runs on its single
	// goroutine, serialized by desired-state generation. mgmtMu never
	// wraps a host call — callers wait on the returned syncWaiter AFTER
	// releasing mgmtMu.
	syncw *syncWorker
	// syncGen mints monotonic desired-state generations.
	syncGen atomic.Uint64
	// syncStopped drops new enqueues once Stop begins (the host bridge
	// may already be gone — never call it after Stop).
	syncStopped atomic.Bool
	// syncDoneHook, when set (tests), fires after each completed worker
	// pass with the generation that ran.
	syncDoneHook func(generation uint64)

	// catalogInstFP/catalogRoutingFP cache the last fully-pushed publish
	// fingerprint per enabled instance and for the routing spec — the
	// worker's full pass skips catalog pushes whose fingerprint is
	// unchanged (P01a M5: identical reloads perform no auth writes).
	// Accessed only from the sync-worker goroutine — no lock needed.
	catalogInstFP    map[string]string
	catalogRoutingFP string

	// recordState is the P02 routing-record sync state published by the
	// worker (syncRoutingRecord) for the /status surface: state +
	// reason + last desired published set. Written only on the worker
	// goroutine; read lock-free by statusPayload via atomic.Value.
	recordState atomic.Value // recordSyncState

	// nativecat is the P03 host.model.catalog cache (catalog.NativeCatalog).
	// It is refreshed ONLY by the sync worker (nativeTick beside
	// probeTick + RefreshDue inside runSyncPass) — never by request
	// paths. Metadata lookups go through s.metaView which binds this
	// cache to the committed config.
	nativecat *catalog.NativeCatalog
	// nativeRepublishes counts republish schedules triggered by native
	// catalog content changes (publish invalidation, P03 §5). Test
	// surface; production behavior is the enqueueSyncPush it drives.
	nativeRepublishes atomic.Int64

	// catalogMetaSalt is the effective publish-metadata signature of the
	// committed config (P03-R H1/M1): catalog.NativeMetaSignature over
	// enabled aliases/targets. It is the "metadata generation" mixed
	// into every publish fingerprint — a native/discovery metadata
	// change bumps it even when the routing spec and instance configs
	// are byte-identical, so a full pass republishes instead of
	// trusting a fingerprint that cannot see metadata.
	// nativeMetaSig is the last computed signature — the compare half
	// of the invalidation check (signature diff => bump salt + schedule
	// republish). metaMu guards both: refreshNativeCatalog may run on
	// the worker goroutine OR a drained-test goroutine while the
	// worker's native timer is live.
	metaMu          sync.Mutex
	catalogMetaSalt string
	nativeMetaSig   string
	// nativeMetaSigSet marks that a signature baseline exists: the
	// FIRST computation only establishes it (plus the salt) — there is
	// no previously-published metadata generation to invalidate, and
	// firing a republish push there would enqueue work AFTER the pass's
	// waiter already returned (async saves racing test assertions).
	nativeMetaSigSet bool
	// postInvalidationHook, when set (tests only), runs on the worker
	// goroutine inside refreshNativeCatalog IMMEDIATELY AFTER an
	// invalidation push job is enqueued — the deterministic interleave
	// point for coalescing tests (P03-R H1): a full pass enqueued here
	// is guaranteed to land while the push job is still pending, so the
	// push is covered by the full pass.
	postInvalidationHook func()

	// ovLastErr records the most recent overlayCommit failure (any
	// outcome — rejected, conflict, uncertain) for the /status overlay
	// surface; cleared on the next successful commit. Guarded by mgmtMu.
	ovLastErr string

	// pendingHolds tracks credential-file holds owed by UNCONFIRMED
	// overlay commits (P01.2): a post-rename dirsync failure leaves the
	// mutation's durability unverified, so the worker must not prune or
	// rewrite the affected credentials until re-confirmation (dirsync
	// success) or a clean commit supersedes them. Keyed by a unique
	// commit sequence + the committed bytes; holds self-invalidate when
	// the committed overlay no longer reflects the mutation (instance
	// re-created, key re-added, flag reverted). All guarded by mgmtMu;
	// read by the sync worker WITHOUT the lock via the hold* helpers
	// which take it briefly.
	pendingHolds map[string]credHold
	holdSeq      uint64
	// holdBaseCfg is the effective config captured BEFORE the first
	// pending hold's mutation re-applied — the prevCfg the
	// reconfirm-triggered cleanup pass needs so disabled→enabled flag
	// clears still fire for transitions that happened inside the held
	// window. Empty when no holds are pending. Guarded by mgmtMu.
	holdBaseCfg config.Config
	// holdRelease carries the cleanup a hold-releasing clean commit
	// owes the worker (P01.2-R F1/F2): set by overlayCommit when a
	// clean commit clears pending holds, consumed by the NEXT
	// reapplyFromOverlay which enqueues the cleanup pass AFTER its own
	// mutation pass (FIFO order preserved). Guarded by mgmtMu.
	holdRelease *holdRelease
}

// New constructs the service singleton.
func New(host Host, version string, opts Options) *Service {
	s := &Service{
		host:          host,
		version:       version,
		catalog:       opts.Catalog,
		started:       time.Now().UTC(),
		skipMint:      opts.SkipMint,
		noPush:        opts.SkipCatalogPush,
		connections:   map[string]*ccSession{},
		planCache:     map[string]*ccPlanEntry{},
		catalogInstFP: map[string]string{},
		pendingHolds:  map[string]credHold{},
	}
	if opts.Secrets != nil {
		s.sec = opts.Secrets
	} else {
		s.sec = auth.NewSecrets(s.discoverAuthDir)
	}
	if s.catalog == nil {
		// The dynamic catalog needs the on-change hook bound to the
		// service, so it is built after s exists. OnChange only enqueues
		// a catalog push on the sync worker — it never calls the host
		// itself (P01a: discovery goroutines must not do auth-file I/O).
		s.catalog = catalog.NewDynamic(opts.Upstream, func(id string) { s.enqueueCatalogPush(id) }, s.logf)
	}
	s.exec = &executor.Executor{Deps: s, Upstream: opts.Upstream, Warnf: s.logf}
	s.usage = usage.NewCollector(s.usageOptions(config.Analytics{
		Enabled:       config.DefaultAnalyticsEnabled,
		RetentionDays: config.DefaultAnalyticsRetentionDays,
		QueueSize:     config.DefaultAnalyticsQueueSize,
	}))
	s.router = router.New(router.Options{
		CallerFor: host.ModelCaller,
		CheckBinding: func(req executor.ExecRequest) (*config.Instance, error) {
			inst, _, err := s.exec.CheckBinding(req)
			return inst, err
		},
		// P02: the router's record-credential branch re-verifies the
		// storage signature itself — it never trusts the role marker.
		// P02.1 F3: req.AuthID (host identity = auth file rel-path) must
		// equal the canonical record name or the record is untrusted.
		RoutingRecordAuth: func(req executor.ExecRequest) (*auth.RoutingRecord, bool) {
			return s.routingRecordFor(req.AuthAttributes, req.AuthMetadata, req.AuthID, req.StorageJSON)
		},
		AuthList: s.host.AuthList,
		Logf:     s.logf,
		MetaFor:  s.MetaFor,
		// P03: request-path resolutions bind ONE metadata generation —
		// the metaView captures {catalog src, native cache, committed
		// config} once per intersection so a mid-flight native refresh
		// cannot mix generations (contract §2.4).
		MetaForView: func() func(config.RouteTarget) modelmeta.Meta {
			view := s.metaView(s.current().Config)
			return func(t config.RouteTarget) modelmeta.Meta {
				return catalog.TargetMeta(t, view)
			}
		},
		Usage: s.usage,
	})
	s.catalogRev.Store(uint64(time.Now().UnixNano()))
	// P03: the native model-metadata cache resolves host.model.catalog
	// for providers that are not configured instances. The caller is
	// resolved lazily per fetch (host.ModelCaller may be rebound by
	// tests/registration) and nil-safe — a missing transport classifies
	// as error-rpc and the spec fallback keeps serving.
	s.nativecat = catalog.NewNativeCatalog(func(method string, payload any) (json.RawMessage, error) {
		call := host.ModelCaller()
		if call == nil {
			return nil, fmt.Errorf("host model caller unavailable")
		}
		return call(method, payload)
	}, s.logf)
	s.snap.Store(&snapshot{Config: config.Config{Instances: map[string]*config.Instance{}}, StartedAt: s.started})
	s.ov = overlay{Instances: map[string]*overlayEntry{}}
	s.syncw = newSyncWorker(s)
	// First auth-dir probe: on a warm auth-dir the memo fills before
	// the first management call needs it; on a cold one the probe is a
	// no-op and later probes (sync passes, overlay touches, secret
	// binding) retry with the same rate limit.
	s.probeAuthDir()
	return s
}

// authDirFromEntries derives the auth directory from host.auth.list
// entry paths (first entry wins — the host lists one directory).
func authDirFromEntries(entries []auth.FileEntry) string {
	for _, e := range entries {
		if e.Path != "" {
			return filepath.Dir(e.Path)
		}
	}
	return ""
}

// discoverAuthDir locates auth-dir from host.auth.list entry paths; used
// by the secret ring before it is bound and by the async discovery
// probe. Every successful probe also feeds authDirMemo so the overlay
// path resolves without another host call. This DOES call the host —
// callers must not hold mgmtMu.
func (s *Service) discoverAuthDir() (string, error) {
	s.discoverLists.Add(1)
	entries, err := s.host.AuthList()
	if err != nil {
		return "", err
	}
	if dir := authDirFromEntries(entries); dir != "" {
		s.authDirMemo.Store(dir)
		return dir, nil
	}
	return "", nil
}

// needsAuthProbe reports whether the late-auth probe should keep
// running: auth-dir is still unknown. Under STRICT ATOMIC (P01.1)
// there is no dirty-overlay state to flush — once auth-dir is known
// the probe has nothing left to do and disengages. The check is a
// cheap gate for the worker's probe timer: no host call, no lock.
func (s *Service) needsAuthProbe() bool {
	return !s.syncStopped.Load() && s.authDir() == ""
}

// probeAuthDir runs ONE bounded auth-dir probe (host.auth.list) while
// auth-dir is undiscoverable. Rate-limited and single-flight per
// service; a no-op once auth-dir is known or the service stops.
// Callers must NOT hold mgmtMu — the mutation entry points invoke it
// BEFORE taking the lock (P01b: durable writes get a bounded
// synchronous retry on auth signals, never an unbounded host call
// inside the management lock).
//
// On a successful discovery it runs recoverLateAuth — the full
// late-auth recovery (overlay load from disk + effective-config
// re-apply). Under STRICT ATOMIC there is no deferred commit to flush:
// rejected mutations were never stored, so recovery only ADOPTS the
// on-disk overlay.
func (s *Service) probeAuthDir() {
	if s.syncStopped.Load() || s.authDir() != "" {
		return
	}
	s.discMu.Lock()
	if time.Since(s.discLast) < 2*time.Second {
		s.discMu.Unlock()
		return
	}
	s.discLast = time.Now()
	s.discMu.Unlock()
	if dir, err := s.discoverAuthDir(); err == nil && dir != "" {
		s.logf("info", "provider-hub: auth-dir discovered")
		// New auth signal: full late-auth recovery — load the overlay
		// from disk (it may never have been read while auth-dir was
		// unknown) and re-apply the effective config so
		// instances/aliases appear (P01b bounded self-retry).
		s.recoverLateAuth()
		// P02: a late auth-dir discovery may be the missing precondition
		// for routing-record minting (the secret ring binds on the next
		// pass). recoverLateAuth only enqueues when the overlay changed,
		// so enqueue a full pass unconditionally — the fingerprint skips
		// keep it a cheap read pass when nothing else changed.
		//
		// Gate on ConfiguredAt: before the first Configure the snapshot
		// is the empty "not yet configured" state — a full pass with it
		// would prune every credential (desired-state reconcile). The
		// wakeup exists for the pending-record case, which requires a
		// committed config anyway.
		if snap := s.current(); !snap.ConfiguredAt.IsZero() {
			s.enqueueFullSync(snap.Config, snap.Config)
		}
	}
}

// recoverLateAuth performs the full recovery once auth-dir becomes
// known — whether learned by a probe, an AuthSave path, or a sync-pass
// listing. While auth-dir was unknown every overlayRefresh early-
// returned, so a pre-existing provider-hub.overlay on disk was NEVER
// loaded into RAM and the effective config lacks its instances/aliases.
// This function refreshes the overlay from disk under mgmtMu (adopting
// disk content or quarantining a corrupt file) and re-applies
// base+overlay via reapplyFromOverlay when the refresh changed RAM —
// the returned syncWaiter is dropped on purpose: callers run on the
// worker goroutine or pre-lock probe paths and must never wait on a
// pass — callers on the worker goroutine or pre-lock probe paths must
// never wait on a sync pass.
//
// STRICT ATOMIC (P01.1): there is NO deferred commit anymore —
// mutations attempted while auth-dir was unknown were rejected with
// real errors and never stored, so recovery only ADOPTS disk truth.
// Rejected requests are never replayed.
//
// Idempotent: when nothing changed (RAM == disk) it performs no
// re-apply, so repeated auth signals are cheap no-ops. Caller must NOT
// hold mgmtMu.
func (s *Service) recoverLateAuth() {
	if s.authDir() == "" {
		return
	}
	s.mgmtMu.Lock()
	before := cloneOverlay(s.ov)
	s.overlayRefresh() // classifies missing/empty/corrupt; adopts disk
	if !overlayEqual(before, s.ov) {
		// Disk content changed RAM — converge the effective config:
		// instances/aliases from the overlay appear and the enqueued
		// full pass mints their credentials.
		s.reapplyFromOverlay()
	}
	s.mgmtMu.Unlock()
}

// noteAuthPath records auth-dir learned from a host.auth.save response
// path: the memo (overlay/secret consumers), the secret ring binding,
// and the late-auth recovery — the first saved credential IS the auth
// signal that reveals auth-dir (P01b bounded self-retry).
func (s *Service) noteAuthPath(path string) {
	if path == "" {
		return
	}
	if dir := filepath.Dir(path); dir != "" {
		s.authDirMemo.Store(dir)
	}
	s.sec.NoteAuthDir(path)
	s.recoverLateAuth()
}

// authDir returns the discovered auth directory WITHOUT any host call
// and WITHOUT touching the secret ring's mutex: authDirMemo only, fed by
// sync-pass AuthList observations, async probes, host.auth.save path
// binding (noteAuthPath) and management writes. "" means
// undiscoverable — callers under mgmtMu must treat it as "not yet known"
// and refuse durable writes rather than block on host.auth.list (P01b).
func (s *Service) authDir() string {
	if v, ok := s.authDirMemo.Load().(string); ok && v != "" {
		return v
	}
	return ""
}

// authDirSync is authDir plus a synchronous discovery fallback. It calls
// host.auth.list — ONLY for callers that provably hold no service lock
// (the usage collector's DB-path closure). Never call under mgmtMu.
func (s *Service) authDirSync() string {
	if dir := s.authDir(); dir != "" {
		return dir
	}
	if dir, err := s.discoverAuthDir(); err == nil {
		return dir
	}
	return ""
}

// usageOptions maps the analytics config section onto collector options.
// Dir is a closure because the auth-dir may only be discovered after the
// first auth file exists; the collector opens its DB lazily (never on the
// request path).
func (s *Service) usageOptions(a config.Analytics) usage.Options {
	return usage.Options{
		Enabled:       a.Enabled,
		RetentionDays: a.RetentionDays,
		QueueSize:     a.QueueSize,
		DBPath:        a.DBPath,
		Dir:           func() string { return s.authDirSync() },
		Logf:          func(level, msg string) { s.logf(level, "%s", msg) },
	}
}

// Configure parses config_yaml and swaps the snapshot. When strict is true
// (plugin.reconfigure), invalid config is rejected and the previous
// snapshot is retained. When false (plugin.register) invalid input is
// recorded in the snapshot (ConfigError) but not returned, so the plugin
// stays registered and can recover on the next reconfigure.
//
// The management overlay (provider-hub.overlay in auth-dir) is re-applied
// on top of the fresh base document, so UI-managed instances and disabled
// flags survive host reconfigures and restarts.
func (s *Service) Configure(configYAML []byte, strict bool) error {
	cfg, issues, err := config.Parse(configYAML)
	if err != nil {
		if strict {
			return Statusf(400, "invalid_config", "provider-hub: %v", err)
		}
		old := s.snap.Load()
		emptyCfg := config.Config{Instances: map[string]*config.Instance{}}
		next := &snapshot{
			Config:       emptyCfg,
			ConfigYAML:   old.ConfigYAML,
			StartedAt:    s.started,
			ConfiguredAt: old.ConfiguredAt,
			Issues:       issues,
			ConfigError:  err.Error(),
		}
		s.snap.Store(next)
		s.catalog.Sync(emptyCfg) // retract discovery loops for the wiped config
		if s.nativecat != nil {
			s.nativecat.Sync(emptyCfg) // P03: drop every native provider
		}
		s.logf("warn", "provider-hub: ignoring invalid config: %v", err)
		// The wiped config is still a desired-state: the worker prunes
		// every signed credential the empty config no longer covers
		// (foreign unsigned files survive, as before). No mgmtMu is held
		// on this path — wait directly.
		w := s.enqueueFullSync(emptyCfg, old.Config)
		s.waitSync(w)
		return nil
	}

	// Bounded auth-dir probe BEFORE the management lock (P01b): the
	// overlay merge needs auth-dir to locate provider-hub.overlay, and
	// the host call must never run inside mgmtMu.
	s.probeAuthDir()
	s.mgmtMu.Lock()
	var overlayIssues []config.Issue
	cfg, overlayIssues = s.mergeOverlay(cfg)
	issues = append(issues, overlayIssues...)
	w := s.applyEffective(cfg, configYAML, issues)
	s.mgmtMu.Unlock()
	// Wait for the sync pass AFTER releasing mgmtMu: the host calls
	// (auth.list/save, file prune) run on the worker, so a slow or
	// re-entrant host never holds the management lock (P01a).
	s.waitSync(w)
	return nil
}

// applyEffective swaps the snapshot to cfg, syncs discovery loops and
// enqueues the auth-file reconcile on the sync worker. baseYAML is the
// pre-overlay document kept for later overlay mutations; nil keeps the
// snapshot's previous value. pruneIDs names instances explicitly deleted
// via the management API (their every provider-hub file is removed).
// Caller must hold s.mgmtMu; the returned waiter must be awaited AFTER
// mgmtMu is released.
func (s *Service) applyEffective(cfg config.Config, baseYAML []byte, issues []Issue, pruneIDs ...string) *syncWaiter {
	// Analytics settings ride every effective config (base YAML + overlay
	// mutations keep the base analytics section). Applying before the
	// snapshot swap keeps the collector in step with the active config.
	s.usage.Update(s.usageOptions(cfg.Analytics))

	snap := &snapshot{
		Config:       cfg,
		ConfigYAML:   baseYAML,
		StartedAt:    s.started,
		ConfiguredAt: time.Now().UTC(),
		Issues:       issues,
	}
	if baseYAML == nil {
		snap.ConfigYAML = s.snap.Load().ConfigYAML
	}
	prevCfg := s.current().Config // disabled→enabled transition detection
	s.mu.Lock()
	s.snap.Store(snap)
	s.mu.Unlock()

	// The routing-candidate view follows the host's registry, which a
	// reconfigure rewrites (catalog pushes, disabled instances): drop the
	// snapshot so the next /routing/models render re-reads host.auth.models.
	s.dropRoutingCandidates()

	// Cooldown state survives reconfigures; drop only records whose
	// (provider,model) is no longer an enabled target.
	s.router.Prune(cfg.Routing)

	// P03: native providers derive from routing targets, not instance
	// enablement — prune cache entries the committed config no longer
	// references so a re-added provider starts fresh.
	s.nativecat.Sync(cfg)

	// Discovery loops skip disabled instances: their credentials are
	// retracted so discovery results would publish nothing.
	s.catalog.Sync(activeConfig(cfg))
	s.cancelConnectSessions(cfg)

	s.logf("info", "provider-hub: configured %d instance(s): %s", len(cfg.Instances), instanceIDs(cfg))
	// Auth-file reconcile + catalog pushes moved to the sync worker
	// (P01a): this function no longer calls the host, so mgmtMu is
	// released before any host.auth.* / disk I/O happens.
	return s.enqueueFullSync(cfg, prevCfg, pruneIDs...)
}

// activeConfig drops disabled instances: they keep no discovery loop and
// publish no models (their auth files are rejected/disabled on the host).
func activeConfig(cfg config.Config) config.Config {
	out := config.Config{
		Enabled:   cfg.Enabled,
		Priority:  cfg.Priority,
		Instances: map[string]*config.Instance{},
	}
	for id, inst := range cfg.Instances {
		if inst == nil || inst.Disabled {
			continue
		}
		out.Instances[id] = inst
	}
	return out
}

func instanceIDs(cfg config.Config) string {
	ids := make([]string, 0, len(cfg.Instances))
	for id := range cfg.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return fmt.Sprintf("%v", ids)
}

func (s *Service) current() *snapshot {
	return s.snap.Load()
}

// Instance implements executor.Deps. Disabled instances report as
// unknown: their credentials must not execute (the host retracts them via
// the disabled auth-file flag; this is the defense-in-depth gate).
func (s *Service) Instance(id string) *config.Instance {
	inst := s.current().Config.Instances[id]
	if inst == nil || inst.Disabled {
		return nil
	}
	return inst
}

// ConfigError implements executor.Deps.
func (s *Service) ConfigError() string {
	return s.current().ConfigError
}

// Classify implements executor.Deps — evaluates a credential's binding to
// its claimed instance against the current snapshot and the secret ring.
// The ordering matches the POC: sig beats config keys, unsigned keys are
// trusted when configured or unbound, foreign-bound keys are rejected.
func (s *Service) Classify(instance, key, sig string) auth.Trust {
	snap := s.current()
	inst := snap.Config.Instances[instance]
	if inst == nil || inst.Disabled {
		return auth.TrustUnknownInstance
	}
	if sig != "" {
		s.sec.Ensure() // only needed when a signature is actually compared
		if !s.sec.Verify(instance, key, sig) {
			return auth.TrustBadSig
		}
		// A valid signature only confers TrustSigned while the key is
		// still in the instance's EFFECTIVE keyset. A key dropped by the
		// latest committed config (clean or unconfirmed — revocation is
		// immediate either way, P01.2-R F3) classifies as TrustKeyDropped:
		// ParseAuth/CheckBinding reject it, while reconcile still prunes
		// the file once its hold releases.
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

func (s *Service) logf(level, format string, args ...any) {
	defer func() { _ = recover() }()
	s.host.Log(level, fmt.Sprintf(format, args...))
}

// Stop releases background work: every per-instance discovery loop is
// cancelled and briefly awaited; open connect sessions are finished so a
// loopback listener cannot outlive the service. The analytics collector
// flushes after the connections stop (requests in flight have already
// handed their records over; the collector never closes its channel).
func (s *Service) Stop(_ time.Duration) {
	// Stop the sync worker FIRST: it drops new enqueues and is awaited
	// bounded, so no auth-file mutation can start after the catalog
	// loops are cancelled below. A pass inside a synchronous host call
	// may outlive the bound — documented P01a semantics.
	s.syncStopped.Store(true)
	if s.syncw != nil {
		s.syncw.stop(2 * time.Second)
	}
	if s.nativecat != nil {
		s.nativecat.Stop()
	}
	s.catalog.Stop()
	s.connMu.Lock()
	for id, sess := range s.connections {
		sess.finish("cancelled", "service stopped")
		delete(s.connections, id)
	}
	s.connMu.Unlock()
	s.usage.Shutdown(2 * time.Second)
}

// ExecRequest aliases executor.ExecRequest for the dispatcher.
type ExecRequest = executor.ExecRequest

// ExecResponse aliases executor.ExecResponse.
type ExecResponse = executor.ExecResponse

// Execute proxies POST <base-url>/v1/chat/completions. Virtual model ids
// (canonical "smart/<alias>") are routed through the host's own model
// executor; everything else goes to the upstream transport.
func (s *Service) Execute(ctx context.Context, req ExecRequest) (ExecResponse, error) {
	if resp, handled, err := s.router.Execute(ctx, req, s.current().Config.Routing, s); handled {
		return resp, err
	}
	return s.exec.Execute(ctx, req)
}

// CountTokens estimates the request's token count. The generic
// OpenAI-compatible upstreams this plugin targets expose no count_tokens
// endpoint, so the plugin answers the host's /v1/messages/count_tokens
// route with a size heuristic (len(payload)/4) instead of a 501 — the
// host's own example plugin uses the same convention ({total_tokens}).
// input_tokens is emitted alongside total_tokens so both the OpenAI and
// Claude count shapes carry the value.
func (s *Service) CountTokens(payload []byte) []byte {
	est := len(payload) / 4
	if est < 1 {
		est = 1
	}
	out, _ := json.Marshal(map[string]any{
		"input_tokens": est,
		"total_tokens": est,
	})
	return out
}

// ExecuteStream opens the upstream stream and pumps chunks to the host;
// virtual aliases open a host model stream instead (fallback allowed
// only until the first chunk is emitted).
func (s *Service) ExecuteStream(ctx context.Context, req ExecRequest, streamID string) (http.Header, error) {
	if headers, handled, err := s.router.ExecuteStream(ctx, req, streamID, streamSink{host: s.host}, s.current().Config.Routing, s); handled {
		return headers, err
	}
	return s.exec.ExecuteStream(ctx, req, streamID, streamSink{host: s.host})
}

// streamSink adapts the Host interface to executor.StreamSink.
type streamSink struct{ host Host }

func (s streamSink) Emit(streamID string, payload []byte) error {
	return s.host.EmitStream(streamID, payload)
}

func (s streamSink) Close(streamID, message string) {
	s.host.CloseOutput(streamID, message)
}
