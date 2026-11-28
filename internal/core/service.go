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
	// ov is the in-memory copy of the overlay last loaded/persisted; it is
	// a fallback when the overlay file disappears mid-run.
	ov overlay
	// ovLoaded reports whether ov was read from disk at least once.
	ovLoaded bool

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
}

// New constructs the service singleton.
func New(host Host, version string, opts Options) *Service {
	s := &Service{
		host:        host,
		version:     version,
		catalog:     opts.Catalog,
		started:     time.Now().UTC(),
		skipMint:    opts.SkipMint,
		noPush:      opts.SkipCatalogPush,
		connections: map[string]*ccSession{},
		planCache:   map[string]*ccPlanEntry{},
	}
	if opts.Secrets != nil {
		s.sec = opts.Secrets
	} else {
		s.sec = auth.NewSecrets(s.discoverAuthDir)
	}
	if s.catalog == nil {
		// The dynamic catalog needs the on-change hook bound to the
		// service, so it is built after s exists.
		s.catalog = catalog.NewDynamic(opts.Upstream, s.pushCatalogModels, s.logf)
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
		AuthList: s.host.AuthList,
		Logf:     s.logf,
		MetaFor:  s.MetaFor,
		Usage:    s.usage,
	})
	s.catalogRev.Store(uint64(time.Now().UnixNano()))
	s.snap.Store(&snapshot{Config: config.Config{Instances: map[string]*config.Instance{}}, StartedAt: s.started})
	return s
}

// discoverAuthDir locates auth-dir from host.auth.list entry paths; used
// by the secret ring before it is bound.
func (s *Service) discoverAuthDir() (string, error) {
	entries, err := s.host.AuthList()
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.Path != "" {
			return filepath.Dir(e.Path), nil
		}
	}
	return "", nil
}

// authDir returns the discovered auth directory, trying the memo, then
// host.auth.list. "" means undiscoverable (no auth files yet).
func (s *Service) authDir() string {
	if v, ok := s.authDirMemo.Load().(string); ok && v != "" {
		return v
	}
	if dir, err := s.discoverAuthDir(); err == nil && dir != "" {
		s.authDirMemo.Store(dir)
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
		Dir:           func() string { return s.authDir() },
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
		s.logf("warn", "provider-hub: ignoring invalid config: %v", err)
		return nil
	}

	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	var overlayIssues []config.Issue
	cfg, overlayIssues = s.mergeOverlay(cfg)
	issues = append(issues, overlayIssues...)
	s.applyEffective(cfg, configYAML, issues)
	return nil
}

// applyEffective swaps the snapshot to cfg, syncs discovery loops and
// reconciles auth files. baseYAML is the pre-overlay document kept for
// later overlay mutations; nil keeps the snapshot's previous value.
// Caller must hold s.mgmtMu.
func (s *Service) applyEffective(cfg config.Config, baseYAML []byte, issues []Issue) {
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

	// Discovery loops skip disabled instances: their credentials are
	// retracted so discovery results would publish nothing.
	s.catalog.Sync(activeConfig(cfg))
	s.syncDisabledFiles(cfg)
	s.cancelConnectSessions(cfg)

	s.logf("info", "provider-hub: configured %d instance(s): %s", len(cfg.Instances), instanceIDs(cfg))
	if !s.skipMint {
		s.reconcileAuths(cfg)
	}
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
		if s.sec.Verify(instance, key, sig) {
			return auth.TrustSigned
		}
		return auth.TrustBadSig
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
