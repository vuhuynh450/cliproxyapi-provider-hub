package catalog

// nativecat.go — the P03 native model-metadata cache (design:
// docs/P03_DESIGN.md §2/§4).
//
// NativeCatalog caches the host's host.model.catalog response per native
// provider. Routing targets whose provider is NOT a configured instance
// resolve metadata here instead of the per-instance discovery catalog or
// the embedded spec table. The cache is driven ONLY by the sync worker
// (RefreshDue on a timer + config syncs) — never by the request path.
//
// States per provider (NativeState):
//   - ok: last fetch returned entries; data is fresh.
//   - empty-no-credential: last fetch succeeded with zero entries. An
//     empty catalog is AMBIGUOUS (no credential vs nothing published)
//     so last-known-good keeps serving inside the stale window and no
//     tombstones are created.
//   - error-timeout / error-rpc: last fetch failed; last-known-good
//     keeps serving until 2xTTL after the last NON-EMPTY success
//     (dataAt), then lookups degrade to the spec fallback.
//   - unsupported-callback: the host does not implement
//     host.model.catalog (sticky — never re-fetched).
//   - fetching is transient (single-flight), reported via Statuses.
//
// A model present in the last non-empty fetch but absent from a later
// successful non-empty fetch is a confirmed withdrawal: Lookup returns a
// confirmed-negative Meta (all sources SourceRuntime, zero values,
// empty levels) so spec can never resurrect it.
//
// Refresh policy: TTL 5min, refresh at 80% (4min) so entries rarely serve
// near expiry; stale-while-error bounded at 2xTTL. Single-flight per
// provider; fetch timeout 5s via goroutine+timer (upstream.Caller takes
// no context). LRU cap 32 providers; Sync(cfg) evicts providers no
// longer referenced by the committed config.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

const (
	// NativeCatalogTTL is the freshness window of one provider fetch.
	NativeCatalogTTL = 5 * time.Minute
	// nativeRefreshFraction is the TTL fraction at which RefreshDue
	// refetches (80% -> refresh at 4min, before expiry).
	nativeRefreshFraction = 0.8
	// nativeStaleWindow bounds stale-while-error / ambiguous-empty
	// serving: last-known-good data is served at most 2xTTL after the
	// last NON-EMPTY successful fetch, then lookups degrade.
	nativeStaleWindow = 2 * NativeCatalogTTL
	// nativeMaxProviders caps the cache (LRU eviction beyond it).
	nativeMaxProviders = 32
	// nativeCallTimeout bounds one host.model.catalog RPC — the host
	// answers in ~1-6ms measured, so 5s is generous headroom.
	nativeCallTimeout = 5 * time.Second
	// nativeErrBackoffBase/Cap bound the fetch-error retry: the first
	// failure waits 30s, each consecutive failure doubles the wait up to
	// 5min (P03-R M3 — errors must not retry every native tick forever).
	nativeErrBackoffBase = 30 * time.Second
	nativeErrBackoffCap  = 5 * time.Minute
)

// NativeState names the per-provider cache state surfaced via /status.
type NativeState string

const (
	NativeStatePending           NativeState = "pending"
	NativeStateOK                NativeState = "ok"
	NativeStateFetching          NativeState = "fetching"
	NativeStateErrorTimeout      NativeState = "error-timeout"
	NativeStateErrorRPC          NativeState = "error-rpc"
	NativeStateEmptyNoCredential NativeState = "empty-no-credential"
	NativeStateUnsupported       NativeState = "unsupported-callback"
)

// NativeStatus is the read-only per-provider status for /status.
type NativeStatus struct {
	State  NativeState `json:"state"`
	Models int         `json:"models"`
	// Vanished counts confirmed withdrawals (models present in the last
	// non-empty fetch, absent from a later one) — the per-model
	// "target-vanished" signal of design §4 surfaced at provider grain.
	Vanished  int       `json:"vanished,omitempty"`
	FetchedAt time.Time `json:"fetched_at,omitempty"`
	Err       string    `json:"error,omitempty"`
}

// hostModelCatalogRequest mirrors pluginapi.HostModelCatalogRequest.
type hostModelCatalogRequest struct {
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// hostModelCatalogResponse mirrors pluginapi.HostModelCatalogResponse.
type hostModelCatalogResponse struct {
	Models []hostModelCatalogEntry `json:"models"`
}

// hostModelCatalogEntry mirrors pluginapi.HostModelCatalogEntry — only
// the fields the resolver consumes are decoded; the rest of the wire
// surface is ignored.
type hostModelCatalogEntry struct {
	ID                       string   `json:"id"`
	ContextLength            int64    `json:"context_length"`
	MaxCompletionTokens      int64    `json:"max_completion_tokens"`
	SupportedParameters      []string `json:"supported_parameters"`
	SupportedInputModalities []string `json:"supported_input_modalities"`
	Thinking                 *struct {
		Levels []string `json:"levels"`
	} `json:"thinking"`
	Providers []string `json:"providers"`
}

// nativeProviderEntry is the mutable per-provider cache slot. All fields
// are guarded by NativeCatalog.mu; maps are replaced wholesale (never
// mutated in place) so a concurrent Lookup sees a consistent snapshot.
type nativeProviderEntry struct {
	state     NativeState
	models    map[string]modelmeta.Meta // last served non-empty set
	gone      map[string]bool           // confirmed withdrawals (tombstones)
	sig       string                    // content signature for change detection
	fetchedAt time.Time                 // last SUCCESSFUL fetch (any outcome)
	dataAt    time.Time                 // last successful NON-EMPTY fetch
	err       string
	fetching  bool
	lastUsed  int64 // unixnano, LRU
	// errStreak/nextRetry implement the bounded fetch-error backoff
	// (P03-R M3): consecutive failures retry at 30s doubling to a 5min
	// cap instead of every 30s native tick forever; any successful RPC
	// (even an ambiguous empty one) resets the streak. fetchedAt is NOT
	// advanced on error — it stays the last-success timestamp so the
	// TTL gate keeps measuring freshness from real data, and nextRetry
	// alone paces retries.
	errStreak int
	nextRetry time.Time
}

// NativeCatalog is the host.model.catalog cache. It is safe for
// concurrent use: lookups take a short mutex; fetches run outside it.
type NativeCatalog struct {
	call upstream.Caller
	logf func(level, format string, args ...any)

	mu          sync.Mutex
	provs       map[string]*nativeProviderEntry
	ctx         context.Context
	cancel      context.CancelFunc
	stopOnce    sync.Once
	now         func() time.Time
	ttl         time.Duration
	staleWin    time.Duration
	maxProvs    int
	callTimeout time.Duration
}

// NewNativeCatalog builds the cache over a host caller (the service
// passes a lazy host.ModelCaller() closure). logf may be nil.
func NewNativeCatalog(call upstream.Caller, logf func(string, string, ...any)) *NativeCatalog {
	ctx, cancel := context.WithCancel(context.Background())
	return &NativeCatalog{
		call:        call,
		logf:        logf,
		provs:       map[string]*nativeProviderEntry{},
		ctx:         ctx,
		cancel:      cancel,
		now:         time.Now,
		ttl:         NativeCatalogTTL,
		staleWin:    nativeStaleWindow,
		maxProvs:    nativeMaxProviders,
		callTimeout: nativeCallTimeout,
	}
}

// SetClock overrides the clock — test hook for deterministic TTL.
func (nc *NativeCatalog) SetClock(now func() time.Time) {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	nc.now = now
}

// SetCallTimeout overrides the per-fetch RPC timeout — test hook.
func (nc *NativeCatalog) SetCallTimeout(d time.Duration) {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	nc.callTimeout = d
}

func (nc *NativeCatalog) log(level, format string, args ...any) {
	if nc.logf != nil {
		nc.logf(level, format, args...)
	}
}

func (nc *NativeCatalog) clock() time.Time {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	return nc.now()
}

// refreshAt returns the instant a provider becomes due for refetch
// (80% of TTL after the last successful fetch attempt).
func (nc *NativeCatalog) refreshAt() time.Duration {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	return time.Duration(float64(nc.ttl) * nativeRefreshFraction)
}

// Lookup resolves one native model id (the WHOLE public model id, e.g.
// "devin/swe-2-1") against the cached provider catalog. ok=false means
// "no native evidence" — the caller falls through to spec/unknown.
// A tombstoned model returns ok=true with a confirmed-negative Meta.
func (nc *NativeCatalog) Lookup(provider, model string) (modelmeta.Meta, bool) {
	if nc == nil {
		return modelmeta.Meta{}, false
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	nc.mu.Lock()
	st := nc.provs[provider]
	if st == nil {
		nc.mu.Unlock()
		return modelmeta.Meta{}, false
	}
	st.lastUsed = nc.now().UnixNano()
	now := nc.now()
	fresh := !st.dataAt.IsZero() && now.Sub(st.dataAt) < nc.staleWin
	var m modelmeta.Meta
	found := false
	if fresh && st.models != nil {
		if mm, ok := st.models[model]; ok {
			m, found = mm, true
		} else if st.gone[model] {
			m, found = goneMeta(), true
		}
	}
	nc.mu.Unlock()
	return m, found
}

// Meta is the modelmeta.Lookup adapter: it returns the resolved Meta or
// the zero Meta when the provider/model has no native evidence.
func (nc *NativeCatalog) Meta(provider, model string) modelmeta.Meta {
	m, _ := nc.Lookup(provider, model)
	return m
}

// goneMeta renders the confirmed-negative record for a vanished model:
// every field carries SourceRuntime so Merge lets it beat spec values,
// values stay zero and Levels is an authoritative empty set.
func goneMeta() modelmeta.Meta {
	return modelmeta.Meta{
		ContextSource:   modelmeta.SourceRuntime,
		MaxOutputSource: modelmeta.SourceRuntime,
		ToolsSource:     modelmeta.SourceRuntime,
		VisionSource:    modelmeta.SourceRuntime,
		AudioSource:     modelmeta.SourceRuntime,
		LevelsSource:    modelmeta.SourceRuntime,
		Levels:          []string{},
		Confidence:      "verified",
	}
}

// entryMeta maps one host catalog entry onto modelmeta.Meta. Only
// fields the host actually published assert a source: absent
// supported_parameters / supported_input_modalities stay Unknown
// (missing is not unsupported); a present field is authoritative —
// membership decides the boolean, absence inside a present list is a
// confirmed negative. Thinking present with a non-empty levels list
// yields the runtime level set; Thinking absent or level-less stays
// Unknown (an empty levels array cannot be distinguished from an
// omitted one through omitempty — TỰ QUYẾT, documented in the P03
// report). MaxCompletionTokens is the only output limit consumed;
// InputTokenLimit/OutputTokenLimit/MaxContextLength are not used as
// fallbacks (P03_DESIGN §1.3 — undecided fields stay unused).
func entryMeta(e *hostModelCatalogEntry) modelmeta.Meta {
	m := modelmeta.Meta{Confidence: "verified"}
	if e == nil || strings.TrimSpace(e.ID) == "" {
		return modelmeta.Meta{Confidence: "unknown"}
	}
	if e.ContextLength > 0 {
		m.ContextWindow, m.ContextSource = e.ContextLength, modelmeta.SourceRuntime
	}
	if e.MaxCompletionTokens > 0 {
		m.MaxOutput, m.MaxOutputSource = e.MaxCompletionTokens, modelmeta.SourceRuntime
	}
	if e.SupportedParameters != nil {
		m.ToolsSource = modelmeta.SourceRuntime
		for _, p := range e.SupportedParameters {
			if p == "tools" || p == "tool_choice" {
				m.Tools = true
				break
			}
		}
	}
	if e.SupportedInputModalities != nil {
		m.VisionSource = modelmeta.SourceRuntime
		m.AudioSource = modelmeta.SourceRuntime
		for _, mod := range e.SupportedInputModalities {
			switch mod {
			case "image":
				m.Vision = true
			case "audio":
				m.Audio = true
			}
		}
	}
	if e.Thinking != nil && len(e.Thinking.Levels) > 0 {
		m.Levels = modelmeta.NormalizeLevels(e.Thinking.Levels)
		m.LevelsSource = modelmeta.SourceRuntime
	}
	return m
}

// providersContain reports whether the entry's providers[] names the
// queried provider (case-insensitive). Entries without a providers
// field or naming only other providers are never native evidence —
// plugin-published entries (providers ["provider-hub"]) must not leak.
func providersContain(providers []string, provider string) bool {
	for _, p := range providers {
		if strings.EqualFold(strings.TrimSpace(p), provider) {
			return true
		}
	}
	return false
}

// parseCatalog decodes one host.model.catalog result into the provider's
// model map. Only entries whose providers[] contains provider count.
func parseCatalog(raw json.RawMessage, provider string) (map[string]modelmeta.Meta, error) {
	var resp hostModelCatalogResponse
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decode host.model.catalog: %w", err)
		}
	}
	out := make(map[string]modelmeta.Meta, len(resp.Models))
	for i := range resp.Models {
		e := &resp.Models[i]
		if !providersContain(e.Providers, provider) {
			continue
		}
		id := strings.TrimSpace(e.ID)
		if id == "" {
			continue
		}
		if _, dup := out[id]; dup {
			continue // first occurrence wins; host order is deterministic
		}
		out[id] = entryMeta(e)
	}
	return out, nil
}

// contentSig renders the served content of one provider slot for
// change detection: every model's metadata fields plus the tombstone
// set, in sorted order.
func contentSig(models map[string]modelmeta.Meta, gone map[string]bool) string {
	ids := make([]string, 0, len(models)+len(gone))
	for id := range models {
		ids = append(ids, id)
	}
	for id := range gone {
		if _, ok := models[id]; !ok {
			ids = append(ids, "\x00"+id)
		}
	}
	sort.Strings(ids)
	var b strings.Builder
	for _, id := range ids {
		if strings.HasPrefix(id, "\x00") {
			b.WriteString("GONE:")
			b.WriteString(id[1:])
			b.WriteByte('\n')
			continue
		}
		m := models[id]
		fmt.Fprintf(&b, "%s|%d|%d|%v|%v|%v|%v|%v|%v|%v|%v|%s|%v\n",
			id, m.ContextWindow, m.MaxOutput,
			m.ContextSource, m.MaxOutputSource, m.Tools, m.ToolsSource,
			m.Vision, m.VisionSource, m.Audio, m.AudioSource,
			strings.Join(m.Levels, ","), m.LevelsSource)
	}
	return b.String()
}

// classifyFetchErr maps a fetch error onto a state. Timeouts
// (context deadline or the local RPC timer) are error-timeout; the
// host's "unsupported host callback" envelope is sticky
// unsupported-callback; everything else is error-rpc.
func classifyFetchErr(err error) NativeState {
	if err == nil {
		return NativeStateOK
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errFetchTimeout) {
		return NativeStateErrorTimeout
	}
	var he *upstream.HostError
	if errors.As(err, &he) && he != nil &&
		he.Code == "host_call_failed" &&
		strings.Contains(he.Message, "unsupported host callback") {
		return NativeStateUnsupported
	}
	return NativeStateErrorRPC
}

var errFetchTimeout = errors.New("host.model.catalog timeout")

// doFetch performs one host.model.catalog?provider=X RPC with the
// configured timeout. The upstream.Caller has no context parameter, so
// the call runs in a goroutine raced against the timer and the catalog
// lifetime context; a timed-out call's goroutine may outlive it (bounded
// — the host answers quickly or the process stops).
func (nc *NativeCatalog) doFetch(ctx context.Context, provider string) (map[string]modelmeta.Meta, error) {
	if nc.call == nil {
		return nil, errors.New("no host caller")
	}
	type result struct {
		raw json.RawMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		// A panicking host caller must surface as an error result, not a
		// silently dropped send that leaves doFetch waiting for the
		// timeout (P03-R L3).
		defer func() {
			if p := recover(); p != nil {
				ch <- result{err: fmt.Errorf("host.model.catalog panic: %v", p)}
			}
		}()
		raw, err := nc.call(upstream.MethodHostModelCatalog,
			hostModelCatalogRequest{Provider: provider})
		ch <- result{raw, err}
	}()
	nc.mu.Lock()
	timeout := nc.callTimeout
	nc.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		return parseCatalog(r.raw, provider)
	case <-timer.C:
		return nil, errFetchTimeout
	case <-nc.ctx.Done():
		return nil, nc.ctx.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fetchAndStore runs one provider fetch and applies the result under
// the lock. Returns true when the served content signature changed
// (drives the worker's republish decision via RefreshDue's changed
// list — the worker additionally compares the full effective signature).
func (nc *NativeCatalog) fetchAndStore(ctx context.Context, provider string, st *nativeProviderEntry) bool {
	models, err := nc.doFetch(ctx, provider)
	nc.mu.Lock()
	defer nc.mu.Unlock()
	st.fetching = false
	if nc.provs[provider] != st {
		return false // evicted mid-flight (Sync) — drop the result
	}
	now := nc.now()
	st.lastUsed = now.UnixNano()
	if err != nil {
		st.err = err.Error()
		st.state = classifyFetchErr(err)
		// Bounded error backoff (P03-R M3): nextRetry adds an
		// exponential 30s→5min delay on top of the TTL gate — a
		// persistently failing provider is retried at most once per
		// backoff window instead of every native tick. fetchedAt stays
		// at the last SUCCESS so the freshness gate keeps measuring
		// from real data; the streak resets on the next successful RPC
		// (empty included — the transport recovered).
		st.errStreak++
		backoff := nativeErrBackoffBase << (st.errStreak - 1)
		if backoff <= 0 || backoff > nativeErrBackoffCap {
			backoff = nativeErrBackoffCap
		}
		st.nextRetry = now.Add(backoff)
		return false
	}
	st.err = ""
	st.fetchedAt = now
	st.errStreak = 0
	st.nextRetry = time.Time{}
	if len(models) == 0 {
		// Ambiguous empty: keep serving last-known-good inside the
		// stale window; dataAt is NOT advanced so the window still
		// bounds how long stale data may live. Tombstones persist —
		// an empty catalog proves nothing about withdrawals.
		st.state = NativeStateEmptyNoCredential
		return false
	}
	// Non-empty success: confirmed withdrawals are STICKY across
	// generations (P03-R H2). The old code rebuilt `gone` from
	// st.models — the previous generation only — so a model absent
	// for two fetches in a row lost its tombstone on the second and
	// the spec fallback resurrected it. Now: start from the carried
	// tombstone set, drop ids that reappeared in this fetch, and add
	// ids that were in the previous served set but are absent now.
	gone := make(map[string]bool, len(st.gone)+len(st.models))
	for id := range st.gone {
		gone[id] = true
	}
	for id := range st.models {
		if _, ok := models[id]; !ok {
			gone[id] = true
		}
	}
	for id := range models {
		delete(gone, id) // reappearance clears the tombstone
	}
	sig := contentSig(models, gone)
	changed := sig != st.sig
	st.models = models
	st.gone = gone
	st.sig = sig
	st.state = NativeStateOK
	st.dataAt = now
	return changed
}

// RefreshDue fetches every provider whose cache is missing or older
// than 80% of TTL. It is the ONLY refresh entry point — called by the
// sync worker on its timer and after sync passes; never from request
// paths. Single-flight per provider: a concurrent call for a provider
// already fetching returns immediately (waiters use the current cache).
// Unsupported providers are never re-fetched. Returns the providers
// whose served content changed during this call.
func (nc *NativeCatalog) RefreshDue(ctx context.Context, providers []string) []string {
	if nc == nil {
		return nil
	}
	type job struct {
		provider string
		st       *nativeProviderEntry
	}
	now := nc.clock()
	refreshAt := nc.refreshAt()
	nc.mu.Lock()
	var jobs []job
	seen := map[string]bool{}
	for _, raw := range providers {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		st := nc.provs[p]
		if st == nil {
			st = &nativeProviderEntry{state: NativeStatePending}
			nc.provs[p] = st
		}
		if st.state == NativeStateUnsupported || st.fetching {
			continue
		}
		// Error backoff gate (P03-R M3): a provider inside its retry
		// window is skipped even when the TTL gate would allow a fetch.
		if !st.nextRetry.IsZero() && now.Before(st.nextRetry) {
			continue
		}
		if !st.fetchedAt.IsZero() && now.Sub(st.fetchedAt) < refreshAt {
			continue // fresh enough
		}
		st.fetching = true
		st.state = NativeStateFetching
		jobs = append(jobs, job{p, st})
	}
	nc.mu.Unlock()

	var changed []string
	for _, j := range jobs {
		if nc.fetchAndStore(ctx, j.provider, j.st) {
			changed = append(changed, j.provider)
		}
	}
	return changed
}

// Sync prunes providers no longer referenced by the committed config
// and enforces the LRU cap. Called on every effective-config apply —
// entries for dropped providers are evicted so a re-added provider
// starts fresh rather than serving stale data.
func (nc *NativeCatalog) Sync(cfg config.Config) {
	if nc == nil {
		return
	}
	keep := nativeProviderSet(cfg)
	nc.mu.Lock()
	defer nc.mu.Unlock()
	for p := range nc.provs {
		if !keep[p] {
			delete(nc.provs, p)
		}
	}
	if len(nc.provs) > nc.maxProvs {
		type kv struct {
			p   string
			use int64
		}
		all := make([]kv, 0, len(nc.provs))
		for p, st := range nc.provs {
			all = append(all, kv{p, st.lastUsed})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].use < all[j].use })
		for i := 0; i < len(all)-nc.maxProvs; i++ {
			delete(nc.provs, all[i].p)
		}
	}
}

// Stop cancels in-flight fetches and prevents new ones. Called from
// Service.Stop; a fetch already inside the host call may outlive it
// (bounded — same semantics as the sync worker).
func (nc *NativeCatalog) Stop() {
	if nc == nil {
		return
	}
	nc.stopOnce.Do(func() { nc.cancel() })
}

// Statuses returns the per-provider status map for /status.
func (nc *NativeCatalog) Statuses() map[string]NativeStatus {
	out := map[string]NativeStatus{}
	if nc == nil {
		return out
	}
	nc.mu.Lock()
	defer nc.mu.Unlock()
	for p, st := range nc.provs {
		state := st.state
		if st.fetching {
			state = NativeStateFetching
		}
		out[p] = NativeStatus{
			State:     state,
			Models:    len(st.models),
			Vanished:  len(st.gone),
			FetchedAt: st.fetchedAt,
			Err:       st.err,
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// provider derivation (config -> needed native providers)
// ---------------------------------------------------------------------------

// NativeProviders returns the sorted set of native provider keys the
// committed config needs metadata for: the provider pin of every routing
// target whose provider is not a configured instance, plus the leading
// model segment of unpinned "prov/model" targets when that segment is
// not an instance id (and not provider-hub/smart). Disabled targets and
// aliases still contribute — re-enabling must not wait for a refetch.
func NativeProviders(cfg config.Config) []string {
	set := nativeProviderSet(cfg)
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func nativeProviderSet(cfg config.Config) map[string]bool {
	set := map[string]bool{}
	for _, vm := range cfg.Routing.VirtualModels {
		if vm == nil {
			continue
		}
		for _, t := range vm.Targets {
			model := strings.TrimSpace(t.Model)
			if model == "" ||
				strings.HasPrefix(model, config.SmartModelPrefix) ||
				strings.Contains(model, "/"+config.SmartModelPrefix) {
				continue // virtual ids are never native targets
			}
			provider := strings.TrimSpace(t.Provider)
			if provider != "" && provider != ProviderID {
				if _, isInst := cfg.Instances[provider]; !isInst {
					set[strings.ToLower(provider)] = true
				}
				continue
			}
			// Unpinned (or provider-hub pin): the first model segment is
			// the provider candidate.
			i := strings.IndexByte(model, '/')
			if i <= 0 {
				continue // no determinable provider
			}
			seg := model[:i]
			if seg == ProviderID || seg == "smart" {
				continue
			}
			if _, isInst := cfg.Instances[seg]; isInst {
				continue // instance wins — custom target
			}
			set[strings.ToLower(seg)] = true
		}
	}
	return set
}
