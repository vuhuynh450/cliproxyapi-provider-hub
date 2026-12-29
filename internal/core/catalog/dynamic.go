package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/providers"
)

// Snapshot is the immutable per-instance discovery state, swapped
// atomically. A nil/zero FetchedAt means discovery has never completed —
// readers must apply the bootstrap fallback (config models).
type Snapshot struct {
	// Models is the full discovered upstream model list (before
	// include/exclude filtering).
	Models []providers.Model
	// Index maps upstream model id -> Models index for O(1) metadata
	// lookups. Nil on snapshots built before indexing (last-known-good
	// copies may keep a nil Index; ModelMeta falls back to a scan).
	Index map[string]int
	// FetchedAt is the last successful discovery time (zero = never).
	FetchedAt time.Time
	// Stale marks that the last refresh failed and Models may be
	// last-known-good.
	Stale bool
	// Err records the last refresh error for status/log surfaces.
	Err string
}

// instanceState is everything one refresh loop needs.
type instanceState struct {
	inst   atomic.Pointer[config.Instance]
	snap   atomic.Pointer[Snapshot]
	cancel context.CancelFunc
	done   chan struct{}
	// wake nudges this loop to re-read its interval early (reconfigure).
	wake chan struct{}
}

// Status is the read-only per-instance catalog status surfaced via /status.
type Status struct {
	FetchedAt       time.Time `json:"fetched_at,omitempty"`
	Stale           bool      `json:"stale"`
	Err             string    `json:"error,omitempty"`
	DiscoveredCount int       `json:"discovered_count"`
	PublishedCount  int       `json:"published_count"`
	RefreshInterval string    `json:"refresh_interval"`
	// ContextLengths maps upstream model name -> discovered context
	// window for models the adapter could enrich (0/omitted = unknown).
	ContextLengths map[string]int64 `json:"context_lengths,omitempty"`
}

// Dynamic is the discovery-backed Source. For each configured instance it
// runs a bounded refresh loop (per-instance interval, clamped by config)
// that polls the adapter's discovery endpoint through upstream.Upstream.
// Snapshots are lock-free for readers: Models() returns the last
// published set — config models until the first fetch completes, the
// filtered discovery result afterwards.
type Dynamic struct {
	// Upstream is the transport for discovery calls (HostHTTP in
	// production). A nil transport fails refreshes without blocking
	// Models().
	Upstream upstream.Upstream
	// OnChange, when set, fires with the instance ID each time the
	// PUBLISHED model set changes (after include/exclude filtering). It
	// is called synchronously from refresh/Sync goroutines, so it must
	// not block for long; the service uses it to re-save credentials so
	// the host re-runs model.for_auth.
	OnChange func(instanceID string)
	// Logf receives diagnostic lines (discovery failures, clamps). May
	// be nil.
	Logf func(level, format string, args ...any)

	mu    sync.Mutex
	procs map[string]*instanceState
}

// NewDynamic constructs a dynamic Source. Sync must be called with the
// active config before instances publish discovery results.
func NewDynamic(up upstream.Upstream, onChange func(string), logf func(string, string, ...any)) *Dynamic {
	return &Dynamic{
		Upstream: up,
		OnChange: onChange,
		Logf:     logf,
		procs:    map[string]*instanceState{},
	}
}

func (d *Dynamic) logf(level, format string, args ...any) {
	if d.Logf != nil {
		d.Logf(level, format, args...)
	}
}

// publishSet computes the upstream model list an instance publishes from
// a snapshot: config fallback while discovery has never completed, else
// the discovered list intersected with config models (include-list) and
// minus config exclude.
func publishSet(inst *config.Instance, snap *Snapshot) []string {
	if snap == nil || snap.FetchedAt.IsZero() {
		out := make([]string, len(inst.Models))
		copy(out, inst.Models)
		return out
	}
	var include map[string]struct{}
	if len(inst.Models) > 0 {
		include = make(map[string]struct{}, len(inst.Models))
		for _, m := range inst.Models {
			include[m] = struct{}{}
		}
	}
	var exclude map[string]struct{}
	if len(inst.Exclude) > 0 {
		exclude = make(map[string]struct{}, len(inst.Exclude))
		for _, m := range inst.Exclude {
			exclude[m] = struct{}{}
		}
	}
	out := make([]string, 0, len(snap.Models))
	for _, m := range snap.Models {
		if include != nil {
			if _, ok := include[m.ID]; !ok {
				continue
			}
		}
		if exclude != nil {
			if _, banned := exclude[m.ID]; banned {
				continue
			}
		}
		out = append(out, m.ID)
	}
	return out
}

// Models implements Source: it never blocks — the snapshot is read
// atomically and the bootstrap fallback keeps the startup list non-empty
// while the first discovery is still in flight.
func (d *Dynamic) Models(inst *config.Instance) []string {
	if d == nil || inst == nil {
		return nil
	}
	d.mu.Lock()
	st := d.procs[inst.ID]
	d.mu.Unlock()
	if st == nil {
		out := make([]string, len(inst.Models))
		copy(out, inst.Models)
		return out
	}
	return publishSet(inst, st.snap.Load())
}

// ModelMeta implements Metadater: capability metadata for a discovered
// model; returns zero ModelInfo for names not in the snapshot (config
// fallback and extra credential models fall back to the plain Info).
func (d *Dynamic) ModelMeta(instID, upstream string) ModelInfo {
	if d == nil {
		return ModelInfo{}
	}
	d.mu.Lock()
	st := d.procs[instID]
	d.mu.Unlock()
	if st == nil {
		return ModelInfo{}
	}
	snap := st.snap.Load()
	if snap == nil {
		return ModelInfo{}
	}
	m, ok := snapshotModel(snap, upstream)
	if !ok {
		return ModelInfo{}
	}
	inst := st.inst.Load()
	info := Info(inst, upstream)
	if m.DisplayName != "" {
		info.DisplayName = m.DisplayName
	}
	if m.ContextLength > 0 {
		info.ContextLength = m.ContextLength
		info.InputTokenLimit = m.ContextLength
	}
	if m.MaxCompletionTokens > 0 {
		info.MaxCompletionTokens = m.MaxCompletionTokens
		info.OutputTokenLimit = m.MaxCompletionTokens
	}
	if m.Capabilities.Tools {
		info.SupportedParameters = []string{"tools"}
	}
	if m.Capabilities.Vision {
		info.SupportedInputModalities = []string{"text", "image"}
	}
	if m.Capabilities.Thinking {
		info.Thinking = &ThinkingSupport{
			ZeroAllowed:    true,
			DynamicAllowed: true,
			Levels:         m.ThinkingLevels,
		}
	}
	// The discovery record is authoritative for this model only when
	// the adapter actually maps upstream capabilities. ollamacloud
	// fills them from the /api/tags entry (Raw non-nil) and commandcode
	// from its embedded catalog (ccImageModels/efforts); the generic
	// openai-compat adapter returns no capability surface at all.
	if capabilitiesAuthoritative(inst, m) {
		info.CapabilitiesKnown = true
	}
	// LevelsKnown is narrower than CapabilitiesKnown: it asserts the
	// reasoning-level SET itself. commandcode's embedded catalog is
	// on-record for every model — an absent efforts list is a confirmed
	// "no selectable effort levels" (on/off-only models included, spec
	// §3.2). ollamacloud levels come only from the /api/show enrich
	// pass, which is budget-capped: models past the cap keep
	// CapabilitiesKnown (tools/vision come from /api/tags, not the
	// enrich) but must report missing_data, never a fabricated empty
	// set.
	if inst != nil {
		switch adapter, _ := config.NormalizeAdapter(inst.Adapter); adapter {
		case config.AdapterCommandCode:
			info.LevelsKnown = capabilitiesAuthoritative(inst, m)
		case config.AdapterOllamaCloud:
			info.LevelsKnown = len(m.ThinkingLevels) > 0
		}
	}
	return info
}

// capabilitiesAuthoritative reports whether the adapter that produced m
// genuinely knows the model's capabilities. It is deliberately narrow:
// only adapters whose discovery record maps upstream capability data
// qualify, so an absent boolean can be trusted as a known-negative.
func capabilitiesAuthoritative(inst *config.Instance, m providers.Model) bool {
	if inst == nil {
		return false
	}
	adapter, _ := config.NormalizeAdapter(inst.Adapter)
	switch adapter {
	case config.AdapterCommandCode:
		return true
	case config.AdapterOllamaCloud:
		// ollamacloud only maps capabilities when the /api/tags entry
		// matched (Raw is that entry); v1-only IDs without tags stay
		// unknown.
		return len(m.Raw) > 0
	default:
		return false
	}
}

// Status returns a snapshot of the catalog status for /status.
func (d *Dynamic) Status(instID string) Status {
	d.mu.Lock()
	st := d.procs[instID]
	d.mu.Unlock()
	if st == nil {
		return Status{}
	}
	inst := st.inst.Load()
	snap := st.snap.Load()
	out := Status{}
	if inst != nil {
		out.RefreshInterval = inst.RefreshInterval.String()
		out.PublishedCount = len(publishSet(inst, snap))
	}
	if snap != nil {
		out.FetchedAt = snap.FetchedAt
		out.Stale = snap.Stale
		out.Err = snap.Err
		out.DiscoveredCount = len(snap.Models)
		for _, m := range snap.Models {
			if m.ContextLength > 0 {
				if out.ContextLengths == nil {
					out.ContextLengths = map[string]int64{}
				}
				out.ContextLengths[m.ID] = m.ContextLength
			}
		}
	}
	return out
}

// InstanceQuota returns per-key balance snapshots for instances whose
// adapter implements providers.Balancer (e.g. ollamacloud /api/balance),
// enriched with the adapter's normalized view (BalanceNormalizer) and
// account usage (UsageReporter) when available. Unknown adapters and
// missing transports yield a nil map (the caller simply omits the quota
// field). Individual key failures are reported per entry; the call
// never fails wholesale.
func (d *Dynamic) InstanceQuota(ctx context.Context, inst *config.Instance) map[string]QuotaEntry {
	if d == nil || d.Upstream == nil || inst == nil {
		return nil
	}
	adapter, ok := providers.Lookup(inst.Adapter).(providers.Balancer)
	if !ok || adapter == nil {
		return nil
	}
	normalizer, _ := providers.Lookup(inst.Adapter).(providers.BalanceNormalizer)
	reporter, _ := providers.Lookup(inst.Adapter).(providers.UsageReporter)
	out := make(map[string]QuotaEntry, len(inst.Keys))
	for _, key := range inst.Keys {
		raw, err := adapter.Balance(ctx, d.Upstream, inst, key)
		entry := QuotaEntry{Balance: raw}
		if err != nil {
			entry.Error = err.Error()
		}
		if normalizer != nil && len(raw) > 0 {
			// Normalization is best-effort: a document the adapter cannot
			// shape simply leaves Normalized empty — the raw Balance still
			// carries the diagnostic payload.
			entry.Normalized = normalizer.NormalizeBalance(raw)
		}
		if reporter != nil {
			// Usage is account-scoped and supplementary: a fetch failure
			// lands on UsageError only — it must not mark the entry's
			// balance read as failed.
			if uraw, uerr := reporter.Usage(ctx, d.Upstream, inst, key); uerr != nil {
				entry.UsageError = uerr.Error()
			} else if stats := parseUsageStats(uraw); stats != nil {
				// The quota week is derived, not upstream: anchor it on
				// the balance document's weekly reset instant (absent →
				// no weekly surface at all).
				var resetsAt string
				if entry.Normalized != nil && entry.Normalized.Weekly != nil {
					resetsAt = entry.Normalized.Weekly.ResetsAt
				}
				stats.Weekly = deriveWeeklyWindow(stats, resetsAt)
				entry.Usage = stats
			}
		}
		out[key] = entry
	}
	return out
}

// InvalidateInstanceQuota drops the adapter's cached balance entries for
// inst so the next InstanceQuota call re-fetches them. Adapters without
// a balance cache (non-Balancer, or Balancer without BalanceInvalidator)
// make this a no-op.
func (d *Dynamic) InvalidateInstanceQuota(inst *config.Instance) {
	if d == nil || inst == nil {
		return
	}
	if inv, ok := providers.Lookup(inst.Adapter).(providers.BalanceInvalidator); ok {
		inv.InvalidateBalance(inst)
	}
}

// QuotaEntry is one credential's balance snapshot for /status. Balance
// carries the adapter's raw document (e.g. the /api/balance JSON) for
// diagnostics; Normalized is the UI-facing view derived from it.
// Usage/UsageError report the adapter's account-usage surface — a usage
// failure never flips Error (the balance read itself succeeded).
type QuotaEntry struct {
	Balance    json.RawMessage              `json:"balance,omitempty"`
	Error      string                       `json:"error,omitempty"`
	Normalized *providers.NormalizedBalance `json:"normalized,omitempty"`
	Usage      *providers.UsageStats        `json:"usage,omitempty"`
	UsageError string                       `json:"usage_error,omitempty"`
}

// usageDoc mirrors the account-usage document adapters currently expose
// (Ollama Cloud GET /api/usage): totals + optional per-model groups +
// time buckets. Token/cost fields are pointers — legacy plans omit them
// entirely and absent must stay distinguishable from 0.
type usageDoc struct {
	From   string `json:"from"`
	Until  string `json:"until"`
	Totals struct {
		RequestCount int             `json:"request_count"`
		UsageUSD     *float64        `json:"usage_usd"`
		InputTokens  *json.Number    `json:"input_tokens"`
		OutputTokens *json.Number    `json:"output_tokens"`
		Groups       []usageGroupDoc `json:"groups"`
	}
	Buckets []struct {
		From         string          `json:"from"`
		RequestCount int             `json:"request_count"`
		Partial      bool            `json:"partial"`
		Groups       []usageGroupDoc `json:"groups"`
	} `json:"buckets"`
}

type usageGroupDoc struct {
	Model        string   `json:"model"`
	RequestCount int      `json:"request_count"`
	UsageUSD     *float64 `json:"usage_usd"`
}

// parseUsageStats decodes a raw account-usage document into the
// normalized UsageStats view: totals plus the model groups (verbatim,
// never aggregated — the document is already account-scoped) and the
// time buckets reduced to their start + request count. Unparseable
// input returns nil (the caller skips the field).
func parseUsageStats(raw json.RawMessage) *providers.UsageStats {
	var doc usageDoc
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := &providers.UsageStats{
		RequestCount: doc.Totals.RequestCount,
		UsageUSD:     doc.Totals.UsageUSD,
		InputTokens:  numberToInt64(doc.Totals.InputTokens),
		OutputTokens: numberToInt64(doc.Totals.OutputTokens),
		From:         doc.From,
		Until:        doc.Until,
	}
	for _, g := range doc.Totals.Groups {
		if strings.TrimSpace(g.Model) == "" {
			continue
		}
		out.Groups = append(out.Groups, providers.UsageModelStat{
			Model:        g.Model,
			RequestCount: g.RequestCount,
			UsageUSD:     g.UsageUSD,
		})
	}
	for _, b := range doc.Buckets {
		bucket := providers.UsageBucket{
			From:         b.From,
			RequestCount: b.RequestCount,
		}
		for _, g := range b.Groups {
			if strings.TrimSpace(g.Model) == "" {
				continue
			}
			bucket.Groups = append(bucket.Groups, providers.UsageModelStat{
				Model:        g.Model,
				RequestCount: g.RequestCount,
				UsageUSD:     g.UsageUSD,
			})
		}
		out.Buckets = append(out.Buckets, bucket)
	}
	return out
}

// deriveWeeklyWindow computes the current quota-week usage window for a
// parsed usage report: the 7 days ending at the account's weekly quota
// reset instant (weekly.resets_at from the balance document — the only
// window boundary upstream publishes, and an undocumented-but-observed
// Monday 00:00 UTC). Buckets whose day starts inside [resetsAt−7d,
// resetsAt) contribute their request_count and per-model groups.
// A missing/invalid resetsAt returns nil — the window is never guessed
// (no Monday-by-convention fallback).
func deriveWeeklyWindow(stats *providers.UsageStats, resetsAt string) *providers.UsageWindow {
	if stats == nil {
		return nil
	}
	end, err := time.Parse(time.RFC3339, strings.TrimSpace(resetsAt))
	if err != nil {
		return nil
	}
	end = end.UTC()
	start := end.Add(-7 * 24 * time.Hour)
	window := &providers.UsageWindow{
		From:         start.Format(time.RFC3339),
		Until:        end.Format(time.RFC3339),
		AssumedStart: true,
	}
	if end.Hour() != 0 || end.Minute() != 0 || end.Second() != 0 || end.Nanosecond() != 0 {
		// The reset is not bucket-aligned: the day bucket containing the
		// window start straddles the boundary and is excluded, so the sum
		// undercounts — the UI must mark the figure approximate.
		window.Approximate = true
	}
	perModel := map[string]int{}
	for _, b := range stats.Buckets {
		from, err := time.Parse(time.RFC3339, b.From)
		if err != nil || from.Before(start) || !from.Before(end) {
			continue
		}
		window.RequestCount += b.RequestCount
		for _, g := range b.Groups {
			if strings.TrimSpace(g.Model) == "" {
				continue
			}
			perModel[g.Model] += g.RequestCount
		}
	}
	for m, n := range perModel {
		window.Groups = append(window.Groups, providers.UsageModelStat{
			Model:        m,
			RequestCount: n,
		})
	}
	sort.Slice(window.Groups, func(i, j int) bool {
		if window.Groups[i].RequestCount != window.Groups[j].RequestCount {
			return window.Groups[i].RequestCount > window.Groups[j].RequestCount
		}
		return window.Groups[i].Model < window.Groups[j].Model
	})
	return window
}

// numberToInt64 tolerantly converts a JSON numeric token count to int64;
// non-integral or absent values yield nil (absent stays absent).
func numberToInt64(n *json.Number) *int64 {
	if n == nil {
		return nil
	}
	if v, err := n.Int64(); err == nil {
		return &v
	}
	if f, err := n.Float64(); err == nil {
		v := int64(f)
		return &v
	}
	return nil
}

// Sync implements Source: starts loops for new instances, restarts loops
// whose adapter/base-url changed, updates the instance pointer for
// interval/model-list changes, and cancels loops for removed instances
// (firing OnChange so their published lists are retracted).
func (d *Dynamic) Sync(cfg config.Config) {
	if d == nil {
		return
	}
	var changed []string

	d.mu.Lock()
	// Removed instances: cancel the loop, drop the snapshot.
	for id, st := range d.procs {
		if _, ok := cfg.Instances[id]; ok {
			continue
		}
		st.cancel()
		delete(d.procs, id)
		changed = append(changed, id)
	}
	for id, inst := range cfg.Instances {
		st, ok := d.procs[id]
		if !ok {
			ctx, cancel := context.WithCancel(context.Background())
			st = &instanceState{cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
			st.inst.Store(inst)
			st.snap.Store(&Snapshot{})
			d.procs[id] = st
			go d.run(ctx, id, st)
			continue
		}
		old := st.inst.Load()
		if old.Adapter != inst.Adapter || old.BaseURL != inst.BaseURL {
			// Discovery endpoint/family changed: restart the loop with a
			// fresh snapshot so stale models of the old endpoint are not
			// treated as last-known-good.
			st.cancel()
			ctx, cancel := context.WithCancel(context.Background())
			st = &instanceState{cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
			st.inst.Store(inst)
			st.snap.Store(&Snapshot{})
			d.procs[id] = st
			go d.run(ctx, id, st)
			continue
		}
		if publishChanged(st, inst) {
			changed = append(changed, id)
		}
		intervalChanged := old.RefreshInterval != inst.RefreshInterval
		st.inst.Store(inst)
		if intervalChanged {
			// Nudge this loop so the new interval takes effect without
			// waiting out the previous period.
			select {
			case st.wake <- struct{}{}:
			default:
			}
		}
	}
	d.mu.Unlock()

	for _, id := range changed {
		if d.OnChange != nil {
			d.OnChange(id)
		}
	}
}

// publishChanged reports whether swapping the loop's instance pointer to
// next changes the published set right now (models/exclude edits apply
// instantly, without waiting for the next fetch).
func publishChanged(st *instanceState, next *config.Instance) bool {
	old := st.inst.Load()
	if old == nil {
		return true
	}
	return !setEqual(publishSet(old, st.snap.Load()), publishSet(next, st.snap.Load()))
}

// Refresh forces an immediate discovery pass for one instance; tests and
// future management routes use it instead of waiting for the ticker.
func (d *Dynamic) Refresh(ctx context.Context, instID string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	st := d.procs[instID]
	d.mu.Unlock()
	if st == nil {
		return
	}
	d.refreshOnce(ctx, instID, st)
}

// run is the per-instance refresh loop: an immediate fetch, then every
// inst.RefreshInterval until ctx is cancelled or the loop is replaced.
func (d *Dynamic) run(ctx context.Context, id string, st *instanceState) {
	defer close(st.done)
	d.refreshOnce(ctx, id, st)
	var timer *time.Timer
	var timerCh <-chan time.Time
	reset := func() {
		inst := st.inst.Load()
		interval := config.RefreshIntervalDefault
		if inst != nil && inst.RefreshInterval > 0 {
			interval = inst.RefreshInterval
		}
		if timer == nil {
			timer = time.NewTimer(interval)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(interval)
		}
		timerCh = timer.C
	}
	reset()
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-st.wake:
			reset()
		case <-timerCh:
			d.refreshOnce(ctx, id, st)
			reset()
		}
	}
}

// refreshOnce runs one discovery call and swaps the snapshot. On success
// the published set is recomputed; a diff fires OnChange (the service
// turns that into credential re-saves so the host re-runs for_auth). On
// failure the previous Models are kept with stale+err marked.
func (d *Dynamic) refreshOnce(ctx context.Context, id string, st *instanceState) {
	inst := st.inst.Load()
	if inst == nil {
		return
	}
	adapter := providers.Lookup(inst.Adapter)
	if adapter == nil {
		d.fail(id, st, fmt.Sprintf("no adapter registered for %q", inst.Adapter))
		return
	}
	models, err := adapter.DiscoverModels(ctx, d.Upstream, inst)
	if err != nil {
		d.fail(id, st, err.Error())
		return
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	oldSnap := st.snap.Load()
	next := &Snapshot{Models: models, Index: modelIndex(models), FetchedAt: time.Now().UTC()}
	before := publishSet(inst, oldSnap)
	after := publishSet(inst, next)
	sigBefore, sigAfter := publishSignature(inst, oldSnap), publishSignature(inst, next)
	st.snap.Store(next)
	if (!setEqual(before, after) || sigBefore != sigAfter) && d.OnChange != nil {
		d.OnChange(id)
	}
	if oldSnap != nil && oldSnap.Err != "" {
		d.logf("info", "provider-hub: catalog %s recovered (%d models)", id, len(models))
	}
}

// fail marks the snapshot stale while preserving last-known-good models.
func (d *Dynamic) fail(id string, st *instanceState, msg string) {
	inst := st.inst.Load()
	old := st.snap.Load()
	next := &Snapshot{Stale: true, Err: msg}
	if old != nil {
		next.Models = old.Models
		next.Index = old.Index
		next.FetchedAt = old.FetchedAt
	}
	before := publishSet(inst, old)
	after := publishSet(inst, next)
	sigBefore, sigAfter := publishSignature(inst, old), publishSignature(inst, next)
	st.snap.Store(next)
	if (!setEqual(before, after) || sigBefore != sigAfter) && d.OnChange != nil {
		d.OnChange(id)
	}
	d.logf("warn", "provider-hub: model discovery for instance %s failed: %s", id, msg)
}

// snapshotModel returns the discovered record for upstream from one
// snapshot. The Index map makes this O(1); a nil Index (last-known-good
// snapshot from before indexing) falls back to a scan. A non-nil Index
// that lacks the id returns false without scanning.
func snapshotModel(snap *Snapshot, upstream string) (providers.Model, bool) {
	if snap == nil {
		return providers.Model{}, false
	}
	if snap.Index != nil {
		i, ok := snap.Index[upstream]
		if !ok {
			return providers.Model{}, false
		}
		return snap.Models[i], true
	}
	for _, m := range snap.Models {
		if m.ID == upstream {
			return m, true
		}
	}
	return providers.Model{}, false
}

// modelIndex builds the upstream id -> Models index lookup.
func modelIndex(models []providers.Model) map[string]int {
	idx := make(map[string]int, len(models))
	for i := range models {
		idx[models[i].ID] = i
	}
	return idx
}

// publishSignature renders the metadata of the published models (ids are
// already sorted by discovery/publishSet). It is compared alongside the id
// set in refreshOnce: an unchanged id set whose context/output/capabilities
// changed still needs the OnChange re-push so the host re-runs model.for_auth
// with the new metadata.
func publishSignature(inst *config.Instance, snap *Snapshot) string {
	if snap == nil {
		return ""
	}
	var b strings.Builder
	for _, id := range publishSet(inst, snap) {
		m, ok := snapshotModel(snap, id)
		if !ok {
			// Config-fallback/bootstrap model with no discovery record.
			b.WriteString(id)
			b.WriteByte(0)
			continue
		}
		fmt.Fprintf(&b, "%s|%d|%d|%v|%t|%t\n", id, m.ContextLength, m.MaxCompletionTokens,
			m.ThinkingLevels, m.Capabilities.Tools, m.Capabilities.Vision)
	}
	return b.String()
}

// Stop cancels every refresh loop and waits briefly for them to exit.
func (d *Dynamic) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	procs := d.procs
	d.procs = map[string]*instanceState{}
	for _, st := range procs {
		st.cancel()
	}
	d.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for _, st := range procs {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		select {
		case <-st.done:
		case <-time.After(remaining):
		}
	}
}
