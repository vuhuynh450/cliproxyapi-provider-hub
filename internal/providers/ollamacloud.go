package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ollamaCloud is the Ollama Cloud adapter (base-url default
// https://ollama.com). Model discovery is primary GET /v1/models
// (OpenAI list shape — live-verified 2026-10-20 to return the same 23
// canonical IDs /api/tags names carry, verbatim, no alias munging);
// GET /api/tags supplies capability metadata and enrich digests and is
// the fallback source when /v1/models errors or returns an empty list.
// Entries are enriched with POST /api/show (context length, thinking
// levels), chat payloads are prepared for the cloud's OpenAI-compat
// restrictions and per-key quota comes from GET /api/balance.
//
// Contract sources: docs/research/RESEARCH-OLLAMA.md (verified 2026-10-20),
// docs/DECISIONS.md D30.
type ollamaCloud struct {
	mu         sync.Mutex
	showCache  map[string]showInfo // key: name + "\x00" + digest
	balance    map[string]balanceEntry
	usage      map[string]balanceEntry // same keying + TTL rules as balance
	showCalls  int                     // rate-limit guard across the adapter lifetime
	showMax    int
	balanceTTL time.Duration
}

type showInfo struct {
	contextLength int64
	thinking      []string
	capabilities  map[string]bool
}

// balanceEntry caches one auxiliary fetch (/api/balance, /api/usage).
// ttl overrides the adapter default for entries whose upstream answer
// told us exactly when to retry (429 + Retry-After); 0 = default TTL.
type balanceEntry struct {
	raw     json.RawMessage
	err     error
	fetched time.Time
	ttl     time.Duration
}

func newOllamaCloud() *ollamaCloud {
	return &ollamaCloud{
		showCache:  map[string]showInfo{},
		balance:    map[string]balanceEntry{},
		usage:      map[string]balanceEntry{},
		showMax:    256,         // lifetime cap; /api/show is per-model metadata
		balanceTTL: time.Minute, // upstream allows 10 req/min/user
	}
}

type ollamaTagsResponse struct {
	Models []ollamaTagEntry `json:"models"`
}

type ollamaTagEntry struct {
	Name         string   `json:"name"`
	Model        string   `json:"model"`
	Digest       string   `json:"digest"`
	Capabilities []string `json:"capabilities"`
}

// DiscoverModels implements Adapter (D30):
//
//  1. GET {base}/v1/models — the authoritative catalog on Ollama Cloud
//     (verified live: identical canonical IDs as /api/tags names).
//     Entries that yield non-empty IDs win; IDs are used verbatim —
//     the adapter never synthesizes, suffixes or rewrites them.
//  2. GET {base}/api/tags — fetched for metadata (capabilities, digest
//     used as the /api/show cache key). A missing/unreadable tags
//     document is not fatal on the primary path; it only loses
//     capability metadata. When /v1/models fails or yields no IDs the
//     tags entries become the model source instead, keeping the
//     "completion"-capable filter and the whole legacy behaviour.
//
// An optional /api/show enrich pass follows in both cases (bounded,
// cached by digest; enrich failures only lose metadata, never the
// model — IDs absent from tags simply have no digest/cache key).
func (a *ollamaCloud) DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error) {
	if ids, err := a.fetchV1ModelIDs(ctx, up, inst); err == nil && len(ids) > 0 {
		return a.discoverFromV1(ctx, up, inst, ids)
	}
	return a.discoverFromTags(ctx, up, inst)
}

// fetchV1ModelIDs returns the de-duplicated upstream IDs GET /v1/models
// advertises (verbatim — whitespace-trimmed only). An error or an empty
// set signals "endpoint absent/unusable" and the caller falls back to
// /api/tags; no synthetic ID is ever added.
func (a *ollamaCloud) fetchV1ModelIDs(ctx context.Context, up upstream.Upstream, inst *Instance) ([]string, error) {
	resp, err := get(ctx, up, inst, "/v1/models", discoveryTimeout)
	if err != nil {
		return nil, err
	}
	var list openAIModelList
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		return nil, fmt.Errorf("decode /v1/models: %w", err)
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(list.Data))
	for _, m := range list.Data {
		id := trimName(m.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

// discoverFromV1 publishes the /v1/models ID set verbatim and joins
// /api/tags metadata on top: capabilities come from the tag entry with
// the same name (v1-only IDs keep zero-value capabilities — tags is a
// metadata source, not an allowlist) and the tag digest feeds the
// /api/show cache key. A tags fetch failure degrades to zero metadata.
func (a *ollamaCloud) discoverFromV1(ctx context.Context, up upstream.Upstream, inst *Instance, ids []string) ([]Model, error) {
	type tagMeta struct {
		caps   map[string]bool
		digest string
		raw    json.RawMessage
	}
	meta := map[string]tagMeta{}
	if resp, err := get(ctx, up, inst, "/api/tags", discoveryTimeout); err == nil {
		var tags ollamaTagsResponse
		if json.Unmarshal(resp.Body, &tags) == nil {
			for _, e := range tags.Models {
				name := trimName(e.Name)
				if name == "" {
					name = trimName(e.Model)
				}
				if name == "" {
					continue
				}
				raw, _ := json.Marshal(e)
				meta[name] = tagMeta{caps: capSet(e.Capabilities), digest: e.Digest, raw: raw}
			}
		}
	}
	out := make([]Model, 0, len(ids))
	digests := make([]string, 0, len(ids))
	for _, id := range ids {
		m := Model{ID: id}
		digest := ""
		if t, ok := meta[id]; ok {
			m.Capabilities = Capabilities{
				Tools:    t.caps["tools"],
				Thinking: t.caps["thinking"],
				Vision:   t.caps["vision"],
			}
			m.Raw = t.raw
			digest = t.digest
		}
		out = append(out, m)
		digests = append(digests, digest)
	}
	a.enrich(ctx, up, inst, out, digests)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// discoverFromTags is the legacy discovery source: GET /api/tags, keep
// only "completion"-capable entries (cloud lists "decision"/"vision"-only
// models that cannot serve chat), enrich via /api/show.
func (a *ollamaCloud) discoverFromTags(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error) {
	resp, err := get(ctx, up, inst, "/api/tags", discoveryTimeout)
	if err != nil {
		return nil, err
	}
	var tags ollamaTagsResponse
	if err := json.Unmarshal(resp.Body, &tags); err != nil {
		return nil, fmt.Errorf("decode /api/tags: %w", err)
	}
	out := make([]Model, 0, len(tags.Models))
	var digests []string
	seen := map[string]struct{}{}
	for _, e := range tags.Models {
		caps := capSet(e.Capabilities)
		// Only chat-capable models are published; decision-only entries
		// (e.g. clef) cannot serve /v1/chat/completions.
		if !caps["completion"] {
			continue
		}
		name := trimName(e.Name)
		if name == "" {
			name = trimName(e.Model)
		}
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		raw, _ := json.Marshal(e)
		out = append(out, Model{
			ID: name,
			Capabilities: Capabilities{
				Tools:    caps["tools"],
				Thinking: caps["thinking"],
				Vision:   caps["vision"],
			},
			Raw: raw,
		})
		digests = append(digests, e.Digest)
	}
	a.enrich(ctx, up, inst, out, digests)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// enrichBudget caps /api/show calls per discovery pass so a huge catalog
// cannot stall the refresh loop or hammer the upstream.
const enrichBudget = 12

// enrich fills ContextLength/ThinkingLevels/capability gaps from
// POST /api/show {"model":id}. Results are cached by (name,digest); a
// digest change invalidates the entry automatically. Failures are silent:
// metadata is best-effort.
func (a *ollamaCloud) enrich(ctx context.Context, up upstream.Upstream, inst *Instance, models []Model, digests []string) {
	if up == nil {
		return
	}
	for i := range models {
		if i >= enrichBudget {
			break
		}
		key := models[i].ID + "\x00" + digests[i]
		a.mu.Lock()
		info, ok := a.showCache[key]
		budgetLeft := a.showCalls < a.showMax
		a.mu.Unlock()
		if !ok {
			if !budgetLeft {
				continue
			}
			info = a.fetchShow(ctx, up, inst, models[i].ID)
			a.mu.Lock()
			a.showCalls++
			// Only successful enriches are cached; failures retry on the
			// next pass (bounded by enrichBudget per pass and showMax
			// lifetime) and a digest change invalidates the entry.
			if info.contextLength > 0 || len(info.thinking) > 0 || len(info.capabilities) > 0 {
				a.showCache[key] = info
			}
			a.mu.Unlock()
		}
		if info.contextLength > 0 {
			models[i].ContextLength = info.contextLength
		}
		if len(info.thinking) > 0 {
			models[i].ThinkingLevels = info.thinking
			models[i].Capabilities.Thinking = true
		}
		if info.capabilities != nil {
			models[i].Capabilities.Tools = models[i].Capabilities.Tools || info.capabilities["tools"]
			models[i].Capabilities.Vision = models[i].Capabilities.Vision || info.capabilities["vision"]
		}
	}
}

type ollamaShowResponse struct {
	ModelInfo    map[string]json.RawMessage `json:"model_info"`
	Capabilities []string                   `json:"capabilities"`
	Thinking     struct {
		Values []string `json:"values"`
	} `json:"thinking"`
}

// fetchShow performs one POST /api/show and extracts the context window
// (first model_info.<arch>.context_length) plus thinking values. A failed
// call yields a zero showInfo which is NOT cached — /v1-only models legitimately
// 404 here and simply stay un-enriched; the call retries on later passes
// bounded by enrichBudget/showMax.
func (a *ollamaCloud) fetchShow(ctx context.Context, up upstream.Upstream, inst *Instance, model string) showInfo {
	payload, _ := json.Marshal(map[string]string{"model": model})
	resp, err := post(ctx, up, inst, "/api/show", payload, callTimeout)
	if err != nil {
		return showInfo{}
	}
	var show ollamaShowResponse
	if err := json.Unmarshal(resp.Body, &show); err != nil {
		return showInfo{}
	}
	info := showInfo{capabilities: capSet(show.Capabilities)}
	// model_info is a flat map of arch-prefixed keys to scalars
	// ({"llama.context_length": 131072, ...}) — scan for the first
	// *.context_length numeric value.
	for key, raw := range show.ModelInfo {
		if !strings.HasSuffix(key, ".context_length") {
			continue
		}
		var n int64
		if json.Unmarshal(raw, &n) == nil && n > 0 {
			info.contextLength = n
			break
		}
	}
	for _, lv := range show.Thinking.Values {
		if lv = strings.TrimSpace(lv); lv != "" {
			info.thinking = append(info.thinking, lv)
		}
	}
	return info
}

// ollamaUnsupported lists /v1/chat/completions request fields Ollama
// Cloud rejects or ignores (RESEARCH-OLLAMA §5/§12): they are stripped
// with a warning rather than failing the request.
var ollamaUnsupported = []string{"tool_choice", "n", "logit_bias", "user", "logprobs", "top_logprobs"}

// PrepareChatRequest implements RequestPreparer: strip unsupported
// fields, warn on remote image URLs (cloud accepts base64 image parts
// only), and inject stream_options.include_usage for streaming.
func (a *ollamaCloud) PrepareChatRequest(body []byte, stream bool) ([]byte, []string) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return body, nil // non-JSON passthrough
	}
	var warnings []string
	for _, f := range ollamaUnsupported {
		if _, has := doc[f]; has {
			delete(doc, f)
			warnings = append(warnings, fmt.Sprintf("dropped unsupported field %q (ollamacloud)", f))
		}
	}
	if imageURLWarn(doc) {
		warnings = append(warnings, "remote image URLs are unsupported on ollamacloud (use base64 image_url data URIs); request may fail upstream")
	}
	ensureStreamUsage(doc, stream)
	out, err := json.Marshal(doc)
	if err != nil {
		return body, warnings
	}
	return out, warnings
}

// imageURLWarn reports whether any message part references a remote
// (http/https) image URL — cloud image inputs are base64-only.
func imageURLWarn(doc map[string]any) bool {
	msgs, _ := doc["messages"].([]any)
	for _, m := range msgs {
		msg, _ := m.(map[string]any)
		parts, _ := msg["content"].([]any)
		for _, p := range parts {
			part, _ := p.(map[string]any)
			// OpenAI shape: {"type":"image_url","image_url":{"url":...}}
			if iu, _ := part["image_url"].(map[string]any); iu != nil {
				if u, _ := iu["url"].(string); strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
					return true
				}
			}
			// Flat shape: {"type":"image_url","image_url":"https://..."}
			if u, _ := part["image_url"].(string); strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
				return true
			}
		}
	}
	return false
}

// Balance implements Balancer: GET /api/balance for one credential.
// Results (including errors) are cached per (instance,key) for
// balanceTTL — the endpoint is limited to 10 req/min/user on the real
// service. A 429 answer extends the entry's TTL to its Retry-After
// delay (capped) so the cache itself obeys the rate limit.
func (a *ollamaCloud) Balance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error) {
	return a.auxCached(ctx, up, inst, key, &a.balance, a.fetchBalance)
}

// Usage implements UsageReporter: GET /api/usage?range=7d&group_by=model
// for one credential. The document is account-scoped — keys of one
// account report identical usage, so callers must never sum entries.
// Cached with the same per-(instance,key) TTL rules as balance.
func (a *ollamaCloud) Usage(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error) {
	return a.auxCached(ctx, up, inst, key, &a.usage, a.fetchUsage)
}

// entryFresh reports whether a cached entry is still inside its TTL
// (the 429/Retry-After override when present, the adapter default else).
func (a *ollamaCloud) entryFresh(e balanceEntry) bool {
	ttl := e.ttl
	if ttl <= 0 {
		ttl = a.balanceTTL
	}
	return time.Since(e.fetched) < ttl
}

// auxCached serves one per-credential auxiliary document (balance,
// usage) through the shared cache: hit inside TTL returns as stored
// (errors included — a failure must not hammer the upstream), miss runs
// fetch and stores its result with the fetch-reported TTL.
func (a *ollamaCloud) auxCached(ctx context.Context, up upstream.Upstream, inst *Instance, key string, cache *map[string]balanceEntry, fetch func(context.Context, upstream.Upstream, *Instance, string) (json.RawMessage, error, time.Duration)) (json.RawMessage, error) {
	cacheKey := BaseURL(inst) + "\x00" + key
	a.mu.Lock()
	if e, ok := (*cache)[cacheKey]; ok && a.entryFresh(e) {
		raw, err := e.raw, e.err
		a.mu.Unlock()
		return raw, err
	}
	a.mu.Unlock()

	raw, err, ttl := fetch(ctx, up, inst, key)
	a.mu.Lock()
	(*cache)[cacheKey] = balanceEntry{raw: raw, err: err, fetched: time.Now(), ttl: ttl}
	a.mu.Unlock()
	return raw, err
}

// InvalidateBalance implements BalanceInvalidator: drop every cached
// balance AND usage entry whose cacheKey belongs to this instance
// (entries are keyed BaseURL(inst)+"\x00"+key, so the prefix selects
// exactly the instance's credentials — a same-URL sibling instance
// shares them).
func (a *ollamaCloud) InvalidateBalance(inst *Instance) {
	prefix := BaseURL(inst) + "\x00"
	a.mu.Lock()
	for k := range a.balance {
		if strings.HasPrefix(k, prefix) {
			delete(a.balance, k)
		}
	}
	for k := range a.usage {
		if strings.HasPrefix(k, prefix) {
			delete(a.usage, k)
		}
	}
	a.mu.Unlock()
}

// InvalidateCredential implements CredentialInvalidator: drop exactly one
// credential's cached balance/usage entries when it is removed. The
// balance cache keys raw key material, so letting removed credentials
// expire only via TTL would keep dead secrets parked.
func (a *ollamaCloud) InvalidateCredential(inst *Instance, key string) {
	if inst == nil || key == "" {
		return
	}
	cacheKey := BaseURL(inst) + "\x00" + key
	a.mu.Lock()
	delete(a.balance, cacheKey)
	delete(a.usage, cacheKey)
	a.mu.Unlock()
}

// retryAfterCap bounds the cache TTL a 429 response may impose via
// Retry-After so a hostile/buggy header cannot pin an entry for hours.
const retryAfterCap = 5 * time.Minute

// retryAfterTTL translates a Retry-After header (seconds, the only form
// Ollama Cloud documents) into a cache TTL for a 429 answer. Non-429
// statuses and absent/unusable headers mean "no override" (0).
func retryAfterTTL(resp upstream.Response) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	secs, err := strconv.Atoi(strings.TrimSpace(http.Header(resp.Headers).Get("Retry-After")))
	if err != nil || secs <= 0 {
		return 0
	}
	if d := time.Duration(secs) * time.Second; d < retryAfterCap {
		return d
	}
	return retryAfterCap
}

// auxGet performs one authenticated GET for an account-level auxiliary
// endpoint (/api/balance, /api/usage) with the standard call timeout.
// The response is returned uninterpreted — status handling and body
// validation belong to each fetcher.
func (a *ollamaCloud) auxGet(ctx context.Context, up upstream.Upstream, inst *Instance, key, path string) (upstream.Response, error) {
	if up == nil {
		return upstream.Response{}, fmt.Errorf("no upstream transport configured")
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(callCtx, callTimeout)
	defer cancel()
	return up.Do(callCtx, upstream.Request{
		Method:  http.MethodGet,
		URL:     BaseURL(inst) + path,
		Headers: keyHeader(inst, key),
	})
}

func (a *ollamaCloud) fetchBalance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error, time.Duration) {
	resp, err := a.auxGet(ctx, up, inst, key, "/api/balance")
	if err != nil {
		return nil, err, 0
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("/api/balance: status %d", resp.StatusCode), retryAfterTTL(resp)
	}
	// Validate it is a JSON document (object/array) so /status embeds a
	// real balance document, not a scalar fragment like `"error"` or `42`.
	var probe any
	if json.Unmarshal(resp.Body, &probe) != nil {
		return nil, fmt.Errorf("/api/balance: invalid JSON"), 0
	}
	switch probe.(type) {
	case map[string]any, []any:
	default:
		return nil, fmt.Errorf("/api/balance: not a JSON document"), 0
	}
	return json.RawMessage(resp.Body), nil, 0
}

// fetchUsage performs GET /api/usage?range=7d&group_by=model — the only
// documented grouping — for one credential. Same timeout, headers and
// Retry-After handling as fetchBalance; the body must be a JSON object.
func (a *ollamaCloud) fetchUsage(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error, time.Duration) {
	resp, err := a.auxGet(ctx, up, inst, key, "/api/usage?range=7d&group_by=model")
	if err != nil {
		return nil, err, 0
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("/api/usage: status %d", resp.StatusCode), retryAfterTTL(resp)
	}
	var probe any
	if json.Unmarshal(resp.Body, &probe) != nil {
		return nil, fmt.Errorf("/api/usage: invalid JSON"), 0
	}
	if _, ok := probe.(map[string]any); !ok {
		return nil, fmt.Errorf("/api/usage: not a JSON document"), 0
	}
	return json.RawMessage(resp.Body), nil, 0
}

// ollamaBalanceDoc mirrors the live-verified GET /api/balance contract
// (docs/OLLAMA_QUOTA_DEBUG.md): `included` is oneOf legacy windows
// (session/weekly remaining_percent) or credits (balance/allowance USD +
// period), `purchased` carries a plain USD balance. Pointers mark field
// presence — 0 is a real value, absent means "upstream did not send it".
type ollamaBalanceDoc struct {
	Included  json.RawMessage `json:"included"`
	Purchased *struct {
		BalanceUSD *float64 `json:"balance_usd"`
	} `json:"purchased"`
}

type ollamaIncluded struct {
	Session *ollamaQuotaWindow `json:"session"`
	Weekly  *ollamaQuotaWindow `json:"weekly"`
	// Credits-plan fields live directly on `included`.
	BalanceUSD   *float64 `json:"balance_usd"`
	AllowanceUSD *float64 `json:"allowance_usd"`
	Period       *struct {
		From  string `json:"from"`
		Until string `json:"until"`
	} `json:"period"`
}

type ollamaQuotaWindow struct {
	RemainingPercent *float64 `json:"remaining_percent"`
	ResetsAt         string   `json:"resets_at"`
}

// NormalizeBalance implements BalanceNormalizer: tolerate both upstream
// `included` shapes, clamp remaining_percent to 0..100, and derive
// used_percent = 100-remaining (rounded to one decimal). Fields the
// document omits stay nil — nothing is fabricated. Unparseable input
// returns nil so callers skip the normalized field entirely.
func (a *ollamaCloud) NormalizeBalance(raw json.RawMessage) *NormalizedBalance {
	var doc ollamaBalanceDoc
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := &NormalizedBalance{}
	if len(doc.Included) > 0 {
		var inc ollamaIncluded
		if json.Unmarshal(doc.Included, &inc) == nil {
			out.Session = normalizeWindow(inc.Session)
			out.Weekly = normalizeWindow(inc.Weekly)
			if inc.BalanceUSD != nil || inc.AllowanceUSD != nil {
				c := &CreditsQuota{}
				if inc.BalanceUSD != nil {
					c.BalanceUSD = *inc.BalanceUSD
				}
				if inc.AllowanceUSD != nil {
					c.AllowanceUSD = *inc.AllowanceUSD
					if *inc.AllowanceUSD > 0 && inc.BalanceUSD != nil {
						// Round to cents: float subtraction of USD values
						// otherwise leaves artifacts like 0.2499999999.
						c.UsedUSD = math.Round((*inc.AllowanceUSD-*inc.BalanceUSD)*100) / 100
					}
				}
				if inc.Period != nil {
					c.PeriodFrom = inc.Period.From
					c.PeriodUntil = inc.Period.Until
				}
				out.Credits = c
			}
		}
	}
	if doc.Purchased != nil && doc.Purchased.BalanceUSD != nil {
		out.Purchased = &MoneyQuota{BalanceUSD: *doc.Purchased.BalanceUSD}
	}
	return out
}

// normalizeWindow converts one legacy quota window: remaining is clamped
// verbatim into 0..100, used is its complement rounded to one decimal.
func normalizeWindow(w *ollamaQuotaWindow) *QuotaWindow {
	if w == nil || w.RemainingPercent == nil {
		return nil
	}
	rem := math.Max(0, math.Min(100, *w.RemainingPercent))
	return &QuotaWindow{
		RemainingPercent: rem,
		UsedPercent:      math.Round(math.Max(0, math.Min(100, 100-rem))*10) / 10,
		ResetsAt:         w.ResetsAt,
	}
}

func capSet(caps []string) map[string]bool {
	out := make(map[string]bool, len(caps))
	for _, c := range caps {
		out[strings.ToLower(strings.TrimSpace(c))] = true
	}
	return out
}
