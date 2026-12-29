// Token estimation + payload body rewrite for Adaptive Context Routing.
//
// The estimator answers one question per request: "how big is this
// prompt, conservatively?" — InputTokens (with a 10% safety margin) and
// the output budget the client asked for, plus a Confidence tag so the
// context gate and history know how much to trust the numbers.
//
// Everything here is a documented heuristic, never exact tokenizer
// output: it exists to pick a context-fitting target before the upstream
// sees the request. Undercounting risks an upstream context overflow;
// overcounting just skips a target that might have fit — so every
// rounding goes UP and the margin rides on top.
package router

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
)

const (
	// estimatePerMessageOverhead is the fixed token cost of one chat
	// message (role + framing), matching the widely-used OpenAI rule.
	estimatePerMessageOverhead = 4
	// estimateToolCallOverhead is the per tool_call structure cost
	// (id/type envelope around name + arguments).
	estimateToolCallOverhead = 16
	// estimateToolSchemaOverhead is the per tools[] entry cost on top of
	// the schema's JSON size (name/wrapper framing).
	estimateToolSchemaOverhead = 16
	// estimateToolChoiceCost is the flat cost of an explicit tool_choice.
	estimateToolChoiceCost = 32

	// imageTokensLow/High are the fixed tile estimates for one image
	// part. "low" detail downsamples heavily; "high"/auto/unknown gets
	// the conservative full-tile count (a real 1024px image at high
	// detail lands near 765–1105; 1536 keeps us above the common case).
	imageTokensLow  = 128
	imageTokensHigh = 1536
	// audioTokensPerSecond converts a declared audio duration (seconds)
	// to tokens (~32 tok/s is the conservative end of published rates).
	audioTokensPerSecond = 32
	// audioTokensDefault is the flat estimate when no duration is given.
	audioTokensDefault = 768

	// nonASCIITextDivisor halves the chars-per-token assumption once a
	// string contains ANY non-ASCII byte. Vietnamese UTF-8 averages ~3
	// bytes/rune and tokenizers split diacritics aggressively, so
	// bytes/2 is deliberately above a naive runes/2.
	nonASCIITextDivisor = 2
	asciiTextDivisor    = 4

	// nonASCIILowConfidencePct: above this share of non-ASCII bytes in
	// counted text the estimate is marked "low" confidence.
	nonASCIILowConfidencePct = 20
	// estimateMarginPct is the safety margin applied (ceiled) to the
	// summed input tokens — covers fields we don't model and tokenizer
	// drift (PLAN §6.10).
	estimateMarginPct = 10
)

// Estimate is the per-request size verdict used by the context gate.
type Estimate struct {
	// InputTokens is the estimated prompt size INCLUDING the safety
	// margin. Always >= 1.
	InputTokens int64
	// OutputBudget is the requested output cap: explicit
	// max_completion_tokens/max_tokens when present and positive,
	// otherwise the policy default passed to Estimate.
	OutputBudget int64
	// Confidence: "high" (explicit output, all-ASCII text), "medium"
	// (default output or mixed text), "low" (multimodal or >20%
	// non-ASCII), "unknown" (non-JSON body).
	Confidence string
}

// payloadDoc is a request payload parsed once and reused: Estimate reads
// it, TargetBody rewrites it — no second unmarshal. doc == nil means the
// body is not a JSON object (estimates fall back to raw size, TargetBody
// passes the bytes through untouched).
type payloadDoc struct {
	raw []byte
	doc map[string]any
}

// parsePayload unmarshals a JSON object body once. Non-object results
// (scalar, array, null, invalid JSON) leave doc nil — the caller treats
// the body as opaque.
func parsePayload(b []byte) *payloadDoc {
	d := &payloadDoc{raw: b}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err == nil && doc != nil {
		d.doc = doc
	}
	return d
}

// payload picks the outbound body (Payload over OriginalRequest, matching
// the executor's rule).
func payload(req executor.ExecRequest) []byte {
	if len(bytes.TrimSpace(req.Payload)) > 0 {
		return req.Payload
	}
	return req.OriginalRequest
}

// ---------------------------------------------------------------------------
// estimation
// ---------------------------------------------------------------------------

// estimator accumulates the count and the confidence signals in one walk.
type estimator struct {
	tokens      int64 // pre-margin sum
	textBytes   int64 // all counted string bytes (denominator)
	nonASCII    int64 // non-ASCII bytes inside counted strings
	multimodal  bool  // any image/audio part seen
	explicitOut bool  // max_tokens / max_completion_tokens present and > 0
}

// Estimate computes the conservative size verdict. defaultOutput supplies
// the output budget when the body does not name one.
func (d *payloadDoc) Estimate(defaultOutput int64) Estimate {
	if d.doc == nil {
		// Non-JSON body: raw bytes at the ASCII rate, unknown confidence.
		return Estimate{
			InputTokens:  max(int64(len(d.raw))/asciiTextDivisor, 1),
			OutputBudget: defaultOutput,
			Confidence:   "unknown",
		}
	}

	e := &estimator{}
	output := defaultOutput
	// Output budget: the newer field wins when both are present.
	if v, ok := positiveNumber(d.doc["max_completion_tokens"]); ok {
		output, e.explicitOut = v, true
	} else if v, ok := positiveNumber(d.doc["max_tokens"]); ok {
		output, e.explicitOut = v, true
	}

	// Messages: the OpenAI canonical field, plus string/array "input"
	// for responses-API-shaped bodies. Top-level "system" is a string in
	// Anthropic-shaped passthrough payloads.
	switch msgs := d.doc["messages"].(type) {
	case []any:
		for _, m := range msgs {
			if mm, ok := m.(map[string]any); ok {
				e.message(mm)
			}
		}
	}
	switch in := d.doc["input"].(type) {
	case string:
		e.text(in)
	case []any:
		for _, m := range in {
			if mm, ok := m.(map[string]any); ok {
				e.message(mm)
			} else if s, ok := m.(string); ok {
				e.text(s)
			}
		}
	}
	if s, ok := d.doc["system"].(string); ok {
		e.text(s)
	}
	if s, ok := d.doc["prompt"].(string); ok {
		e.text(s)
	}

	// Tools: each schema at JSON-size/4 + per-tool overhead; an explicit
	// tool_choice adds a flat cost.
	if tools, ok := d.doc["tools"].([]any); ok {
		for _, t := range tools {
			e.jsonText(t)
			e.tokens += estimateToolSchemaOverhead
		}
	}
	if _, ok := d.doc["tool_choice"]; ok {
		e.tokens += estimateToolChoiceCost
	}

	// 10% safety margin, rounded up, then a floor of 1 token.
	total := e.tokens + ceilDiv(e.tokens, estimateMarginPct)
	if total < 1 {
		total = 1
	}

	est := Estimate{InputTokens: total, OutputBudget: output}
	switch {
	case e.multimodal || (e.textBytes > 0 && e.nonASCII*100 > e.textBytes*nonASCIILowConfidencePct):
		est.Confidence = "low"
	case e.explicitOut && e.nonASCII == 0:
		est.Confidence = "high"
	default:
		est.Confidence = "medium"
	}
	return est
}

// message counts one chat message: per-message overhead + content
// (string or multimodal parts) + reasoning/tool-call fields.
func (e *estimator) message(m map[string]any) {
	e.tokens += estimatePerMessageOverhead

	switch c := m["content"].(type) {
	case string:
		e.text(c)
	case []any:
		for _, p := range c {
			if pm, ok := p.(map[string]any); ok {
				e.contentPart(pm)
			} else if s, ok := p.(string); ok {
				e.text(s)
			}
		}
	}
	// Reasoning channels count like content (thinking tokens are still
	// input/context on the upstream's books).
	if s, ok := m["reasoning_content"].(string); ok {
		e.text(s)
	}
	if s, ok := m["reasoning"].(string); ok {
		e.text(s)
	}
	// Tool calls emitted by an assistant turn: name + arguments at text
	// rate + per-call overhead. Covers OpenAI (function:{name,
	// arguments}) and flattened/custom tool_call shapes.
	for _, key := range []string{"tool_calls", "function_call", "tool_use"} {
		if calls, ok := m[key].([]any); ok {
			for _, tc := range calls {
				e.tokens += estimateToolCallOverhead
				if tm, ok := tc.(map[string]any); ok {
					e.toolCall(tm)
				}
			}
		}
	}
	// Tool/function result linkage ids ride with the message.
	if s, ok := m["tool_call_id"].(string); ok {
		e.text(s)
	}
	if s, ok := m["name"].(string); ok {
		e.text(s)
	}
}

// toolCall counts one tool invocation: nested function.name/arguments
// (OpenAI) or flat name/arguments/input fields.
func (e *estimator) toolCall(tm map[string]any) {
	if s, ok := tm["name"].(string); ok {
		e.text(s)
	}
	if fn, ok := tm["function"].(map[string]any); ok {
		if s, ok := fn["name"].(string); ok {
			e.text(s)
		}
		e.field(fn["arguments"])
	}
	e.field(tm["arguments"])
	e.field(tm["input"])
}

// field counts an arbitrary JSON value at its marshaled size when it is
// not a plain string.
func (e *estimator) field(v any) {
	if s, ok := v.(string); ok {
		e.text(s)
	} else if v != nil {
		e.jsonText(v)
	}
}

// contentPart counts one element of a multi-part content array.
func (e *estimator) contentPart(p map[string]any) {
	typ, _ := p["type"].(string)
	switch {
	case strings.Contains(typ, "image"):
		e.multimodal = true
		e.tokens += imageTokens(p)
	case strings.Contains(typ, "audio"):
		e.multimodal = true
		e.tokens += audioTokens(p)
	case typ == "" && len(p) == 0:
		// empty part — nothing to count
	case p["text"] != nil:
		if s, ok := p["text"].(string); ok {
			e.text(s)
		} else {
			e.jsonText(p["text"])
		}
	default:
		// Unknown part shape: count its JSON envelope (conservative for
		// structured parts that carry text under other keys).
		e.jsonText(p)
	}
}

// imageTokens maps detail to the fixed tile estimate: "low" is the only
// discount — "high", "auto" and anything unlabeled get the full count.
func imageTokens(p map[string]any) int64 {
	detail := ""
	if s, ok := p["detail"].(string); ok {
		detail = strings.ToLower(strings.TrimSpace(s))
	} else if u, ok := p["image_url"].(map[string]any); ok {
		if s, ok := u["detail"].(string); ok {
			detail = strings.ToLower(strings.TrimSpace(s))
		}
	}
	if detail == "low" {
		return imageTokensLow
	}
	return imageTokensHigh
}

// audioTokens uses a declared duration (seconds) at 32 tok/s ceiled, or
// the flat default when unknown.
func audioTokens(p map[string]any) int64 {
	if sec, ok := positiveNumber(p["duration"]); ok {
		return int64(math.Ceil(audioTokensPerSecond * float64(sec)))
	}
	return audioTokensDefault
}

// text counts a string at the ASCII rate, halving the divisor when it
// carries any non-ASCII byte (UTF-8 languages tokenize much denser).
func (e *estimator) text(s string) {
	n := int64(len(s))
	e.textBytes += n
	na := int64(0)
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			na++
		}
	}
	e.nonASCII += na
	if na > 0 {
		e.tokens += (n + nonASCIITextDivisor - 1) / nonASCIITextDivisor
	} else {
		e.tokens += ceilDiv(n, asciiTextDivisor)
	}
}

// jsonText counts a structured value by its marshaled size at the text
// rate — used for tool schemas and object-typed arguments.
func (e *estimator) jsonText(v any) {
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 {
		return
	}
	e.text(string(b))
}

// positiveNumber extracts a >0 JSON number, saturating at MaxInt64 so a
// hostile exponent cannot wrap into a negative budget.
func positiveNumber(v any) (int64, bool) {
	f, ok := v.(float64)
	if !ok || f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if f >= math.MaxInt64 {
		return math.MaxInt64, true
	}
	return int64(f), true
}

func ceilDiv(n, d int64) int64 {
	if n <= 0 {
		return 0
	}
	return (n + d - 1) / d
}

// ---------------------------------------------------------------------------
// body rewrite
// ---------------------------------------------------------------------------

// TargetBody rewrites the executor payload for one route target on an
// already-parsed doc (the hot path parses once): the model field becomes
// the REAL target id, stream follows the request mode, and — when effort
// is non-empty — the canonical effort is stamped as reasoning_effort (the
// OpenAI wire field; the host executor adapters translate it for
// non-openai exits when needed). clean additionally removes a conflicting
// reasoning.effort from the client document so the stamped level is the
// single source of truth (auto/fixed modes). With effort == "" the body
// passes through untouched apart from model/stream (legacy per-target
// overrides aside — callers pass target.Reasoning as effort there).
// Non-JSON bodies pass through unchanged. The parsed doc is never
// mutated: fields are stamped on a shallow clone, and the reasoning
// object is cloned again before effort is removed, so Estimate can run
// before or after and repeated calls for different targets stay
// independent.
func (d *payloadDoc) TargetBody(target config.RouteTarget, stream bool, effort string, clean bool) []byte {
	if d == nil || d.doc == nil {
		if d == nil {
			return nil
		}
		return d.raw
	}
	doc := maps.Clone(d.doc)
	doc["model"] = target.Model
	doc["stream"] = stream
	if e := strings.TrimSpace(effort); e != "" {
		doc["reasoning_effort"] = e
		if clean {
			// Keep the wire unambiguous: a client-sent reasoning.effort
			// that disagrees (or simply duplicates) the stamped level is
			// removed; an emptied reasoning object is dropped too.
			if r, ok := doc["reasoning"].(map[string]any); ok {
				reasoning := maps.Clone(r)
				delete(reasoning, "effort")
				if len(reasoning) == 0 {
					delete(doc, "reasoning")
				} else {
					doc["reasoning"] = reasoning
				}
			}
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return d.raw
	}
	return out
}
