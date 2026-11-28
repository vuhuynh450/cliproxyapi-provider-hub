package usage

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// maxTokenValue is the corruption guard for a single counter field.
// Values at or above it (or negative ones) are treated as absent
// (NULL), never clamped to zero. Sums of such fields stay far inside
// int64 range, so arithmetic afterwards cannot overflow.
const maxTokenValue = int64(1_000_000_000_000_000) // 1e15

// usageRaw is one observed usage object before canonical totals and
// completeness are derived. Field-wise merge semantics operate on this
// shape: Total and Completeness are recomputed after every merge.
type usageRaw struct {
	input       *int64
	output      *int64
	cached      *int64
	cacheWrite  *int64
	reasoning   *int64
	reportedTot *int64
}

// NormalizeBody extracts the OpenAI-style top-level "usage" object from
// a non-stream response body. It is lenient: unknown keys, nulls and
// alternate counter names are tolerated, invalid values become NULL.
// The bool reports whether a usage object was present.
func NormalizeBody(body []byte) (Counters, bool) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return Counters{Source: SourceNone, Completeness: CompletenessMissing}, false
	}
	raw, ok := decodeUsage(doc["usage"])
	if !ok {
		return Counters{Source: SourceNone, Completeness: CompletenessMissing}, false
	}
	c := finalize(raw)
	c.Source = SourceResponseBody
	return c, true
}

// NormalizeStreamPayload merges usage counters from one stream payload
// into acc. The payload may be a bare JSON object, an SSE frame with a
// "data:" prefix, or several SSE lines; "[DONE]" markers, blank lines
// and error documents are skipped. Each payload may carry multiple
// usage events; events merge last-wins field-wise (a field present in a
// later event overwrites, an absent field keeps the earlier value) —
// counters are never added together. Returns true when at least one
// usage object was observed in this payload.
func NormalizeStreamPayload(payload []byte, acc *Counters) bool {
	if acc == nil || len(payload) == 0 {
		return false
	}
	raw := usageRaw{
		input:       acc.Input,
		output:      acc.Output,
		cached:      acc.Cached,
		cacheWrite:  acc.CacheWrite,
		reasoning:   acc.Reasoning,
		reportedTot: acc.ReportedTot,
	}
	found := false
	forEachUsageEvent(payload, func(u usageRaw) {
		raw.merge(u)
		found = true
	})
	if !found {
		return false
	}
	*acc = finalize(raw)
	acc.Source = SourceStreamChunk
	return true
}

// forEachUsageEvent invokes cb for every usage object found in payload.
// Bare JSON (possibly multi-line) is tried first; otherwise the payload
// is scanned line by line with the SSE "data:" prefix stripped.
func forEachUsageEvent(payload []byte, cb func(usageRaw)) {
	var doc map[string]any
	if json.Unmarshal(payload, &doc) == nil {
		if raw, ok := decodeUsage(doc["usage"]); ok {
			cb(raw)
		}
		return
	}
	for _, line := range bytes.Split(payload, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("data:")) {
			line = bytes.TrimSpace(line[len("data:"):])
		}
		if len(line) == 0 {
			continue
		}
		var d map[string]any
		if json.Unmarshal(line, &d) != nil {
			continue
		}
		if raw, ok := decodeUsage(d["usage"]); ok {
			cb(raw)
		}
	}
}

// merge applies field-wise last-wins semantics: a non-nil field of u
// overwrites, a nil field leaves the previous value.
func (r *usageRaw) merge(u usageRaw) {
	if u.input != nil {
		r.input = u.input
	}
	if u.output != nil {
		r.output = u.output
	}
	if u.cached != nil {
		r.cached = u.cached
	}
	if u.cacheWrite != nil {
		r.cacheWrite = u.cacheWrite
	}
	if u.reasoning != nil {
		r.reasoning = u.reasoning
	}
	if u.reportedTot != nil {
		r.reportedTot = u.reportedTot
	}
}

// decodeUsage reads one usage object into raw counters. v must be the
// value of a top-level "usage" key; absent/null/non-object → ok=false.
func decodeUsage(v any) (raw usageRaw, ok bool) {
	m, isMap := v.(map[string]any)
	if !isMap {
		return usageRaw{}, false
	}

	details := func(key string) map[string]any {
		if d, ok := m[key].(map[string]any); ok {
			return d
		}
		return nil
	}
	num := func(val any) *int64 { return tokenValue(val) }

	// OpenAI canonical keys.
	input := num(m["prompt_tokens"])
	output := num(m["completion_tokens"])
	cached := num(details("prompt_tokens_details")["cached_tokens"])
	reasoning := num(details("completion_tokens_details")["reasoning_tokens"])
	var cacheWrite *int64
	reported := num(m["total_tokens"])

	// Lenient fallbacks.
	if input == nil {
		input = num(m["input_tokens"])
	}
	if output == nil {
		output = num(m["output_tokens"])
	}
	if cached == nil {
		cached = num(m["cached_tokens"])
	}
	if cached == nil {
		cached = num(m["cache_read_input_tokens"])
	}
	if cached == nil {
		cached = num(m["prompt_cache_hit_tokens"])
	}
	if reasoning == nil {
		reasoning = num(details("output_tokens_details")["reasoning_tokens"])
	}
	if reasoning == nil {
		reasoning = num(m["reasoning_tokens"])
	}
	cacheRead := num(m["cache_read_input_tokens"])
	cacheCreation := num(m["cache_creation_input_tokens"])
	cacheWrite = cacheCreation

	// Anthropic-ish shape: no prompt_tokens but input_tokens present.
	// Semantics: input = input + cache_read + cache_creation; the cache
	// parts are components of input, never of the canonical total.
	if m["prompt_tokens"] == nil {
		if in := num(m["input_tokens"]); in != nil {
			sum := *in
			if cacheRead != nil {
				sum += *cacheRead
			}
			if cacheCreation != nil {
				sum += *cacheCreation
			}
			input = &sum
		}
	}

	raw = usageRaw{
		input:       input,
		output:      output,
		cached:      cached,
		cacheWrite:  cacheWrite,
		reasoning:   reasoning,
		reportedTot: reported,
	}
	return raw, true
}

// finalize derives the canonical total and completeness from raw
// counters. Total is input+output whenever at least one side is known
// (cached/reasoning are never added); when only the reported total
// exists it is kept and the record is partial.
func finalize(r usageRaw) Counters {
	c := Counters{
		Input:       r.input,
		Output:      r.output,
		Cached:      r.cached,
		CacheWrite:  r.cacheWrite,
		Reasoning:   r.reasoning,
		ReportedTot: r.reportedTot,
	}
	switch {
	case r.input != nil || r.output != nil:
		var in, out int64
		if r.input != nil {
			in = *r.input
		}
		if r.output != nil {
			out = *r.output
		}
		total := in + out
		c.Total = &total
	case r.reportedTot != nil:
		c.Total = r.reportedTot
	}
	if r.input != nil && r.output != nil {
		c.Completeness = CompletenessReported
	} else {
		c.Completeness = CompletenessPartial
	}
	return c
}

// tokenValue converts a JSON value into a counter. Numbers must be
// whole and within [0, 1e15); numeric strings are accepted leniently.
// Anything else (negative, fractional, bool, oversized) becomes nil —
// an unknown counter, never a clamped zero.
func tokenValue(v any) *int64 {
	switch t := v.(type) {
	case float64:
		if t < 0 || t >= float64(maxTokenValue) {
			return nil
		}
		i := int64(t)
		if float64(i) != t {
			return nil
		}
		return &i
	case string:
		i, err := strconv.ParseInt(t, 10, 64)
		if err != nil || i < 0 || i >= maxTokenValue {
			return nil
		}
		return &i
	case json.Number:
		i, err := t.Int64()
		if err != nil || i < 0 || i >= maxTokenValue {
			return nil
		}
		return &i
	}
	return nil
}
