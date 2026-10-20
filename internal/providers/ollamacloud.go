package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ollamaCloud is the Ollama Cloud adapter (base-url default
// https://ollama.com). It discovers via GET /api/tags, keeps only
// "completion"-capable entries (cloud lists "decision"/"vision"-only
// models that cannot serve chat), enriches them with POST /api/show
// (context length, thinking levels), prepares chat payloads for the
// cloud's OpenAI-compat restrictions and reads per-key quota via
// GET /api/balance.
//
// Contract sources: docs/research/RESEARCH-OLLAMA.md (verified 2026-10-20).
type ollamaCloud struct {
	mu         sync.Mutex
	showCache  map[string]showInfo // key: name + "\x00" + digest
	balance    map[string]balanceEntry
	showCalls  int // rate-limit guard across the adapter lifetime
	showMax    int
	balanceTTL time.Duration
}

type showInfo struct {
	contextLength int64
	thinking      []string
	capabilities  map[string]bool
}

type balanceEntry struct {
	raw     json.RawMessage
	err     error
	fetched time.Time
}

func newOllamaCloud() *ollamaCloud {
	return &ollamaCloud{
		showCache:  map[string]showInfo{},
		balance:    map[string]balanceEntry{},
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

// DiscoverModels implements Adapter: GET /api/tags, then an optional
// per-model /api/show enrich pass (bounded, cached by digest; enrich
// failures only lose metadata, never the model).
func (a *ollamaCloud) DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error) {
	resp, err := get(ctx, up, inst, "/api/tags", discoveryTimeout)
	if err != nil {
		return nil, err
	}
	var tags ollamaTagsResponse
	if err := json.Unmarshal(resp.Body, &tags); err != nil {
		return nil, fmt.Errorf("decode /api/tags: %w", err)
	}
	type entry struct {
		model  Model
		digest string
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
// call yields a zero showInfo (cached, so the next pass skips it).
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
// service.
func (a *ollamaCloud) Balance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error) {
	cacheKey := BaseURL(inst) + "\x00" + key
	a.mu.Lock()
	if e, ok := a.balance[cacheKey]; ok && time.Since(e.fetched) < a.balanceTTL {
		raw, err := e.raw, e.err
		a.mu.Unlock()
		return raw, err
	}
	a.mu.Unlock()

	raw, err := a.fetchBalance(ctx, up, inst, key)
	a.mu.Lock()
	a.balance[cacheKey] = balanceEntry{raw: raw, err: err, fetched: time.Now()}
	a.mu.Unlock()
	return raw, err
}

func (a *ollamaCloud) fetchBalance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error) {
	if up == nil {
		return nil, fmt.Errorf("no upstream transport configured")
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(callCtx, callTimeout)
	defer cancel()
	resp, err := up.Do(callCtx, upstream.Request{
		Method:  http.MethodGet,
		URL:     BaseURL(inst) + "/api/balance",
		Headers: keyHeader(inst, key),
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("/api/balance: status %d", resp.StatusCode)
	}
	// Validate it is a JSON document (object/array) so /status embeds a
	// real balance document, not a scalar fragment like `"error"` or `42`.
	var probe any
	if json.Unmarshal(resp.Body, &probe) != nil {
		return nil, fmt.Errorf("/api/balance: invalid JSON")
	}
	switch probe.(type) {
	case map[string]any, []any:
	default:
		return nil, fmt.Errorf("/api/balance: not a JSON document")
	}
	return json.RawMessage(resp.Body), nil
}

func capSet(caps []string) map[string]bool {
	out := make(map[string]bool, len(caps))
	for _, c := range caps {
		out[strings.ToLower(strings.TrimSpace(c))] = true
	}
	return out
}
