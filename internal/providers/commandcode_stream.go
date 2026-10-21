// Command Code SSE codecs — a semantic port of the reference stream.ts.
// Three dialects share one internal stream-part model:
//
//   - legacy /alpha/generate events (text-*, reasoning-*, tool-call,
//     finish with totalUsage, error, the finish-less {"type":"abort"}
//     terminal);
//   - Provider API OpenAI dialect (choices[].delta chunks; the trailing
//     usage-only choices:[] chunk is terminal only after a finish_reason);
//   - Provider API Anthropic dialect (content_block_* lifecycles,
//     message_delta{stop_reason,usage}, message_stop).
package providers

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// --- internal stream part ---------------------------------------------------

type ccPartKind string

const (
	ccPartTextStart      ccPartKind = "text-start"
	ccPartTextDelta      ccPartKind = "text-delta"
	ccPartTextEnd        ccPartKind = "text-end"
	ccPartReasoningStart ccPartKind = "reasoning-start"
	ccPartReasoningDelta ccPartKind = "reasoning-delta"
	ccPartReasoningEnd   ccPartKind = "reasoning-end"
	ccPartToolInputStart ccPartKind = "tool-input-start"
	ccPartToolInputDelta ccPartKind = "tool-input-delta"
	ccPartToolInputEnd   ccPartKind = "tool-input-end"
	ccPartToolCall       ccPartKind = "tool-call"
	ccPartFinish         ccPartKind = "finish"
	ccPartError          ccPartKind = "error"
)

// ccPart is the AI-SDK-v3-shaped internal stream part. Signature and
// RedactedData carry Anthropic provider metadata on reasoning parts
// (signature on reasoning-end, redactedData on reasoning-start) so a paused
// turn's continuation can replay the block verbatim.
type ccPart struct {
	Kind     ccPartKind
	ID       string
	Delta    string
	ToolName string
	// ToolCallID / Input are set on tool-call parts (Input is raw JSON text).
	ToolCallID   string
	Input        string
	Signature    string
	RedactedData string
	Finish       ccFinish
	Err          error
}

// ccFinish is the finish payload: the wire's stop reason mapped to the
// unified vocabulary plus the turn usage.
type ccFinish struct {
	Unified string // "stop" | "tool-calls" | "length" | "error" | "other"
	Raw     string
	Usage   ccUsage
	// SynthesizedUsage marks a finish whose usage the codec invented (the
	// wire reported none). The transport refuses to emit such a finish as a
	// complete turn — the usage chunk it was waiting for never arrived.
	SynthesizedUsage bool
}

// ccUsage is the cache-inclusive token accounting the reference's
// LanguageModelV3Usage carries.
type ccUsage struct {
	InputTotal      int64
	InputNoCache    int64
	InputCacheRead  int64
	InputCacheWrite int64
	OutputTotal     int64
	OutputText      int64
	OutputReasoning int64
}

func ccZeroUsage() ccUsage { return ccUsage{} }

// ccAddUsage folds one response's usage into the turn's running total
// (upstream's addUsage2): component-wise, cache-inclusive.
func ccAddUsage(a, b ccUsage) ccUsage {
	return ccUsage{
		InputTotal:      a.InputTotal + b.InputTotal,
		InputNoCache:    a.InputNoCache + b.InputNoCache,
		InputCacheRead:  a.InputCacheRead + b.InputCacheRead,
		InputCacheWrite: a.InputCacheWrite + b.InputCacheWrite,
		OutputTotal:     a.OutputTotal + b.OutputTotal,
		OutputText:      a.OutputText + b.OutputText,
		OutputReasoning: a.OutputReasoning + b.OutputReasoning,
	}
}

// ccNormalizeUsageSplit enforces text + reasoning == total on the output
// block: the reported total is the signal and text is re-derived — never
// inventing a reasoning count the mapper did not report.
func ccNormalizeUsageSplit(u ccUsage) ccUsage {
	if u.OutputTotal >= 0 && u.OutputText+u.OutputReasoning == u.OutputTotal {
		return u
	}
	total := u.OutputTotal
	if total < 0 {
		total = 0
	}
	reasoning := u.OutputReasoning
	if reasoning < 0 {
		reasoning = 0
	}
	if reasoning > total {
		reasoning = total
	}
	u.OutputTotal = total
	u.OutputReasoning = reasoning
	u.OutputText = total - reasoning
	return u
}

// --- finish vocabulary --------------------------------------------------------

const ccPauseTurnReason = "pause_turn"

var ccToolCallFinishReasons = map[string]bool{
	"tool_use": true, "tool-calls": true, "tool_calls": true,
	"function_call": true, "function-call": true,
}

var ccLengthFinishReasons = map[string]bool{
	"length": true, "max_tokens": true, "max-tokens": true,
	"max_output_tokens": true, "max-output-tokens": true,
	"model_context_window_exceeded": true, "model-context-window-exceeded": true,
}

// ccMapFinishReason maps a wire stop reason to the unified vocabulary
// (reference mapFinishReason): tool-call and length families get their own
// unified reason, "error" stays error, and everything else — including
// pause_turn and every unknown reason — is a completed "stop" (upstream
// maps every unrecognized reason to end_turn; a turn that ended must never
// be reported as "other").
func ccMapFinishReason(reason any) (unified, raw string) {
	raw, _ = reason.(string)
	if raw == "" {
		raw = "unknown"
	}
	n := strings.ToLower(raw)
	switch {
	case ccToolCallFinishReasons[n]:
		return "tool-calls", raw
	case ccLengthFinishReasons[n]:
		return "length", raw
	case n == "error":
		return "error", raw
	}
	return "stop", raw
}

var ccNetworkFailureFinishRE = regexp.MustCompile(`^(?i)(?:network|connection|upstream)[-_\s]?error$`)

// ccIsNetworkFailureFinishReason: a finish reason naming a connection
// failure — the stream died mid-turn, it never ended.
func ccIsNetworkFailureFinishReason(reason string) bool {
	return ccNetworkFailureFinishRE.MatchString(strings.TrimSpace(reason))
}

// --- event parsing ------------------------------------------------------------

// ccParseStreamEventLine is parseStreamEventLine: one SSE line in, the
// decoded JSON event out (nil for comments, event:/data:[DONE] framing and
// unparseable payloads).
func ccParseStreamEventLine(line string) map[string]any {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, ":") || strings.HasPrefix(trimmed, "event:") {
		return nil
	}
	if strings.HasPrefix(trimmed, "data:") {
		trimmed = strings.TrimSpace(trimmed[5:])
	}
	if trimmed == "" || trimmed == "[DONE]" {
		return nil
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return nil
	}
	return v
}

// ccStreamError is the server's own error event surfaced as a classifiable
// failure (reference ProviderStreamError): the event's retryability signals
// ride on the facts.
type ccStreamError struct {
	message string
	facts   ccStreamErrorFacts
}

func (e *ccStreamError) Error() string { return e.message }

// ccStreamErrorFacts are the facts an error event gives about its own
// failure.
type ccStreamErrorFacts struct {
	message        string
	reportedStatus int
	hasStatus      bool
	retryableFlag  *bool
	code           string
	window         any
}

func ccStreamFactsFrom(event map[string]any) ccStreamErrorFacts {
	inner := event
	if e, ok := event["error"].(map[string]any); ok {
		inner = e
	}
	facts := ccStreamErrorFacts{
		message: firstNonEmpty(ccErrorMessage(event["error"]), ccErrorMessage(event["message"])),
		code:    stringField(inner["code"]),
	}
	if s, ok := ccNumberValue(inner["statusCode"]); ok {
		facts.reportedStatus, facts.hasStatus = int(s), true
	} else if s, ok := ccNumberValue(inner["status"]); ok {
		facts.reportedStatus, facts.hasStatus = int(s), true
	}
	if b, ok := inner["isRetryable"].(bool); ok {
		facts.retryableFlag = &b
	}
	if rl, ok := inner["rateLimit"].(map[string]any); ok {
		facts.window = rl["window"]
	}
	return facts
}

func ccThrowStreamError(event map[string]any, message string) error {
	return &ccStreamError{message: ccRedactText(message), facts: ccStreamFactsFrom(event)}
}

// ccNumberValue accepts numbers and numeric strings (some gateways quote
// token counts).
func ccNumberValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%g", &f); err == nil {
			return f, true
		}
	}
	return 0, false
}

// --- usage reading ---------------------------------------------------------

func ccTokenCount(v any) (int64, bool) {
	f, ok := ccNumberValue(v)
	if !ok {
		return 0, false
	}
	return int64(f), true
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// ccReasoningFrom reads the reasoning share of a usage report across the
// dialects' spellings (reference reasoningFrom): OpenAI nests it in
// completion_tokens_details.reasoning_tokens, Anthropic in
// output_tokens_details.thinking_tokens, the legacy codec normalizes to
// camelCase; every container is consulted, first positive count wins.
func ccReasoningFrom(rec map[string]any) int64 {
	var candidates []any
	for _, key := range []string{"completion_tokens_details", "output_tokens_details", "outputTokenDetails"} {
		if details := asMap(rec[key]); details != nil {
			for _, k := range []string{"reasoning_tokens", "reasoningTokens", "thinking_tokens", "thinkingTokens"} {
				candidates = append(candidates, details[k])
			}
		}
	}
	candidates = append(candidates, rec["reasoningTokens"])
	for _, c := range candidates {
		if v, ok := ccTokenCount(c); ok && v > 0 {
			return v
		}
	}
	return 0
}

// ccOutputTokens splits a billed completion total into text + reasoning
// shares (reasoning is billed inside the total; text is the remainder,
// clamped into [0,total]).
func ccOutputTokens(total, reasoning int64) (outTotal, text, reasoningOut int64) {
	if total < 0 {
		total = 0
	}
	if reasoning < 0 {
		reasoning = 0
	}
	if reasoning > total {
		reasoning = total
	}
	return total, total - reasoning, reasoning
}

// ccUsageFromLegacy maps the legacy codec's totalUsage record.
func ccUsageFromLegacy(event map[string]any) (ccUsage, bool) {
	usage := asMap(event["totalUsage"])
	if usage == nil {
		return ccUsage{}, false
	}
	details := asMap(usage["inputTokenDetails"])
	totalInput, _ := ccTokenCount(usage["inputTokens"])
	cacheRead, _ := ccTokenCount(details["cacheReadTokens"])
	cacheWrite, _ := ccTokenCount(details["cacheWriteTokens"])
	noCache, hasExplicit := ccTokenCount(details["noCacheTokens"])
	if !hasExplicit {
		noCache = totalInput - cacheRead - cacheWrite
		if noCache < 0 {
			noCache = 0
		}
	}
	output, _ := ccTokenCount(usage["outputTokens"])
	oTotal, oText, oReasoning := ccOutputTokens(output, ccReasoningFrom(usage))
	return ccUsage{
		InputTotal:      totalInput,
		InputNoCache:    noCache,
		InputCacheRead:  cacheRead,
		InputCacheWrite: cacheWrite,
		OutputTotal:     oTotal,
		OutputText:      oText,
		OutputReasoning: oReasoning,
	}, true
}

// ccExtractUsage reads the shared OpenAI/Anthropic usage spellings.
func ccExtractUsage(usage any) (in, out, reasoning, cacheRead, cacheWrite int64, ok bool) {
	rec := asMap(usage)
	if rec == nil {
		return 0, 0, 0, 0, 0, false
	}
	in = firstCount(rec, "prompt_tokens", "input_tokens", "inputTokens", "promptTokens")
	out = firstCount(rec, "completion_tokens", "output_tokens", "outputTokens", "completionTokens")
	promptDetails := asMap(rec["prompt_tokens_details"])
	cacheRead = firstCount(rec, "cache_read_input_tokens", "cacheReadTokens", "cacheRead")
	if cacheRead == 0 {
		cacheRead, _ = ccTokenCount(promptDetails["cached_tokens"])
	}
	if cacheRead == 0 {
		cacheRead, _ = ccTokenCount(rec["prompt_cache_hit_tokens"])
	}
	cacheWrite = firstCount(rec, "cache_creation_input_tokens", "cacheWriteTokens", "cacheWrite")
	if in == 0 && out == 0 && cacheRead == 0 && cacheWrite == 0 {
		// An empty usage object still counts when it carried any of the
		// count keys (reported zeros); a bare {} means no usage at all.
		for _, k := range []string{"prompt_tokens", "input_tokens", "inputTokens", "completion_tokens", "output_tokens", "outputTokens"} {
			if _, exists := rec[k]; exists {
				return 0, 0, ccReasoningFrom(rec), 0, 0, true
			}
		}
		return 0, 0, 0, 0, 0, false
	}
	return in, out, ccReasoningFrom(rec), cacheRead, cacheWrite, true
}

func firstCount(rec map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := ccTokenCount(rec[k]); ok {
			return v
		}
	}
	return 0
}

// ccUsageFromOpenAI maps the OpenAI usage shape: prompt_tokens already
// counts the cached prefix (cache-inclusive).
func ccUsageFromOpenAI(eventOrUsage any) (ccUsage, bool) {
	u := eventOrUsage
	if m := asMap(eventOrUsage); m != nil {
		if _, isUsage := m["usage"]; isUsage {
			u = m["usage"]
		}
	}
	in, out, reasoning, cr, cw, ok := ccExtractUsage(u)
	if !ok {
		return ccUsage{}, false
	}
	noCache := in - cr - cw
	if noCache < 0 {
		noCache = 0
	}
	oTotal, oText, oReasoning := ccOutputTokens(out, reasoning)
	return ccUsage{
		InputTotal: in, InputNoCache: noCache, InputCacheRead: cr, InputCacheWrite: cw,
		OutputTotal: oTotal, OutputText: oText, OutputReasoning: oReasoning,
	}, true
}

// ccUsageFromAnthropic maps the Anthropic usage shape: input_tokens
// excludes the cached prefix, so the inclusive total is the sum of the
// three buckets.
func ccUsageFromAnthropic(eventOrUsage any) (ccUsage, bool) {
	u := eventOrUsage
	if m := asMap(eventOrUsage); m != nil {
		if _, isUsage := m["usage"]; isUsage {
			u = m["usage"]
		}
	}
	in, out, reasoning, cr, cw, ok := ccExtractUsage(u)
	if !ok {
		return ccUsage{}, false
	}
	oTotal, oText, oReasoning := ccOutputTokens(out, reasoning)
	return ccUsage{
		InputTotal: in + cr + cw, InputNoCache: in, InputCacheRead: cr, InputCacheWrite: cw,
		OutputTotal: oTotal, OutputText: oText, OutputReasoning: oReasoning,
	}, true
}

// --- parser interface ---------------------------------------------------------

// ccParser is a per-attempt event parser: one decoded SSE event in, stream
// parts out. CloseStream closes every part still open when the transport
// ends the stream without a terminal event. UnmodelledBlocks reports
// content-block types the stream carried that the parser does not model —
// consulted before continuing a paused turn.
type ccParser interface {
	Parse(event map[string]any) ([]ccPart, error)
	CloseStream() []ccPart
	UnmodelledBlocks() []string
}

// --- legacy /alpha/generate codec ------------------------------------------------

// ccFinishlessTerminals are the legacy event types that end a stream
// without a finish part — {"type":"abort"}, the server's "generation
// aborted" terminal.
var ccFinishlessTerminals = map[string]bool{"abort": true}

func ccEventIsTerminal(event map[string]any) bool {
	return ccFinishlessTerminals[stringField(event["type"])]
}

// ccLegacyParser is the stateless legacy mapper wrapped as a parser.
type ccLegacyParser struct{}

func (ccLegacyParser) CloseStream() []ccPart      { return nil }
func (ccLegacyParser) UnmodelledBlocks() []string { return nil }

func (ccLegacyParser) Parse(event map[string]any) ([]ccPart, error) {
	if event == nil {
		return nil, nil
	}
	idOf := func(def string) string {
		if v := stringField(event["toolCallId"]); v != "" {
			return v
		}
		if v := stringField(event["id"]); v != "" {
			return v
		}
		return def
	}
	switch stringField(event["type"]) {
	case "text-start":
		return []ccPart{{Kind: ccPartTextStart, ID: idOf("text")}}, nil
	case "text-delta":
		return []ccPart{{Kind: ccPartTextDelta, ID: idOf("text"), Delta: stringField(event["text"])}}, nil
	case "text-end":
		return []ccPart{{Kind: ccPartTextEnd, ID: idOf("text")}}, nil
	case "reasoning-start":
		return []ccPart{{Kind: ccPartReasoningStart, ID: idOf("reasoning")}}, nil
	case "reasoning-delta":
		return []ccPart{{Kind: ccPartReasoningDelta, ID: idOf("reasoning"), Delta: stringField(event["text"])}}, nil
	case "reasoning-end":
		return []ccPart{{Kind: ccPartReasoningEnd, ID: idOf("reasoning")}}, nil
	case "tool-result":
		return nil, nil
	case "tool-call":
		id := idOf("")
		name := stringField(event["toolName"])
		input := event["input"]
		if input == nil {
			input = event["args"]
		}
		if input == nil {
			input = event["arguments"]
		}
		argsText := "{}"
		switch v := input.(type) {
		case string:
			argsText = v
		default:
			if b, err := json.Marshal(v); err == nil {
				argsText = string(b)
			}
		}
		return []ccPart{
			{Kind: ccPartToolInputStart, ID: id, ToolName: name},
			{Kind: ccPartToolInputDelta, ID: id, Delta: argsText},
			{Kind: ccPartToolInputEnd, ID: id},
			{Kind: ccPartToolCall, ToolCallID: id, ToolName: name, Input: argsText},
		}, nil
	case "finish":
		if err := ccAssertLegacyFinishEndedTurn(event); err != nil {
			return nil, err
		}
		unified, raw := ccMapFinishReason(event["finishReason"])
		if rawReason := stringField(event["rawFinishReason"]); rawReason != "" {
			raw = rawReason
		}
		usage, ok := ccUsageFromLegacy(event)
		return []ccPart{{Kind: ccPartFinish, Finish: ccFinish{
			Unified: unified, Raw: raw,
			Usage:            usage,
			SynthesizedUsage: !ok,
		}}}, nil
	case "error":
		msg := firstNonEmpty(ccErrorMessage(event["error"]), ccErrorMessage(event["message"]), "Command Code stream error")
		return nil, ccThrowStreamError(event, msg)
	}
	// Events with no part of their own — including the finish-less
	// terminals ccEventIsTerminal owns.
	return nil, nil
}

// ccAssertLegacyFinishEndedTurn ports the legacy consume loop's two finish
// guards: a finish reporting "other" with no raw reason, and a reason
// naming a network/connection/upstream failure — neither is an ending, so
// both raise instead of mapping.
func ccAssertLegacyFinishEndedTurn(event map[string]any) error {
	rawReason := stringField(event["rawFinishReason"])
	if rawReason == "" && strings.EqualFold(stringField(event["finishReason"]), "other") {
		return &ccTransportError{message: ccTruncationMessage, failure: ccFailureTruncation, status: 502}
	}
	reason := rawReason
	if reason == "" {
		reason = stringField(event["finishReason"])
	}
	if reason != "" && ccIsNetworkFailureFinishReason(reason) {
		return &ccTransportError{
			message: ccRedactText(fmt.Sprintf("Provider finished with reason %q — upstream connection failed mid-stream", reason)),
			failure: ccFailureNetwork, status: 502,
		}
	}
	return nil
}

// --- OpenAI Provider codec --------------------------------------------------

// ccOpenAIParser is the per-stream stateful OpenAI parser (reference
// createOpenAIStreamParser): it owns tool-call argument accumulation, the
// last finish reason (the trailing usage-only chunk reuses it), and
// text/reasoning part lifecycles.
type ccOpenAIParser struct {
	toolBuffers   map[int]*ccToolBuffer
	nextIndex     int
	lastFinish    *ccFinish
	reasoningOn   bool
	reasoningDone bool
	reasoningID   string
	textOn        bool
	textDone      bool
	textID        string
}

type ccToolBuffer struct {
	id      string
	name    string
	input   string
	started bool
	emitted bool
}

func newCCOpenAIParser() *ccOpenAIParser {
	return &ccOpenAIParser{toolBuffers: map[int]*ccToolBuffer{}}
}

func (p *ccOpenAIParser) UnmodelledBlocks() []string { return nil }

func (p *ccOpenAIParser) closeReasoning() []ccPart {
	if p.reasoningOn && !p.reasoningDone && p.reasoningID != "" {
		p.reasoningDone = true
		return []ccPart{{Kind: ccPartReasoningEnd, ID: p.reasoningID}}
	}
	return nil
}

func (p *ccOpenAIParser) closeText() []ccPart {
	if p.textOn && !p.textDone && p.textID != "" {
		p.textDone = true
		return []ccPart{{Kind: ccPartTextEnd, ID: p.textID}}
	}
	return nil
}

func (p *ccOpenAIParser) CloseStream() []ccPart {
	return append(p.closeReasoning(), p.closeText()...)
}

func firstChoice(event map[string]any) map[string]any {
	if arr, ok := event["choices"].([]any); ok && len(arr) > 0 {
		if m, ok := arr[0].(map[string]any); ok {
			return m
		}
	}
	return nil
}

func (p *ccOpenAIParser) Parse(event map[string]any) ([]ccPart, error) {
	if event == nil {
		return nil, nil
	}
	if _, hasErr := event["error"]; hasErr || stringField(event["type"]) == "error" {
		return nil, ccThrowStreamError(event, firstNonEmpty(
			ccErrorMessage(event["error"]), ccErrorMessage(event), "Provider stream error"))
	}
	var parts []ccPart
	choice := firstChoice(event)
	var delta map[string]any
	if choice != nil {
		delta = asMap(choice["delta"])
	}
	eventID := stringField(event["id"])

	if delta != nil {
		reasoning := stringField(delta["reasoning"])
		if reasoning == "" {
			reasoning = stringField(delta["reasoning_content"])
		}
		if reasoning != "" {
			if !p.reasoningOn || p.reasoningDone {
				if p.textOn && !p.textDone {
					parts = append(parts, p.closeText()...)
				}
				p.reasoningOn, p.reasoningDone = true, false
				p.reasoningID = orDefault(eventID, "reasoning-0")
				parts = append(parts, ccPart{Kind: ccPartReasoningStart, ID: p.reasoningID})
			}
			parts = append(parts, ccPart{Kind: ccPartReasoningDelta, ID: orDefault(p.reasoningID, eventID), Delta: reasoning})
		}

		if content := stringField(delta["content"]); content != "" {
			if p.reasoningOn && !p.reasoningDone {
				parts = append(parts, p.closeReasoning()...)
			}
			if !p.textOn || p.textDone {
				p.textOn, p.textDone = true, false
				p.textID = orDefault(eventID, "text-0")
				parts = append(parts, ccPart{Kind: ccPartTextStart, ID: p.textID})
			}
			parts = append(parts, ccPart{Kind: ccPartTextDelta, ID: orDefault(p.textID, eventID), Delta: content})
		}

		toolCalls := delta["tool_calls"]
		if toolCalls == nil {
			toolCalls = delta["toolCalls"]
		}
		// An empty array is not a tool call: some dialect providers attach
		// tool_calls: [] to every content chunk, and treating it as a tool
		// boundary would split the open parts once per chunk.
		if arr, ok := toolCalls.([]any); ok && len(arr) > 0 {
			if p.reasoningOn && !p.reasoningDone {
				parts = append(parts, p.closeReasoning()...)
			}
			if p.textOn && !p.textDone {
				parts = append(parts, p.closeText()...)
			}
			for _, tc := range arr {
				tcm, ok := tc.(map[string]any)
				if !ok {
					continue
				}
				fn := asMap(tcm["function"])
				name := firstNonEmpty(stringField(fn["name"]), stringField(tcm["name"]))
				args := stringField(fn["arguments"])
				id := stringField(tcm["id"])
				index, hasIndex := ccNumberValue(tcm["index"])
				idx := int(index)
				if !hasIndex {
					// Fragments usually carry index; when absent, continue the
					// most recent tool call.
					if len(p.toolBuffers) > 0 {
						idx = -1
						for k := range p.toolBuffers {
							if k > idx {
								idx = k
							}
						}
					} else {
						idx = p.nextIndex
						p.nextIndex++
					}
				}
				buf := p.toolBuffers[idx]
				if buf == nil {
					buf = &ccToolBuffer{id: orDefault(id, fmt.Sprintf("tool-%d", idx)), name: name}
					p.toolBuffers[idx] = buf
				}
				if id != "" {
					buf.id = id
				}
				if name != "" {
					buf.name = name
				}
				if args != "" && !buf.emitted {
					buf.input += args
				}
				if !buf.started && buf.name != "" {
					buf.started = true
					parts = append(parts, ccPart{Kind: ccPartToolInputStart, ID: buf.id, ToolName: buf.name})
					// Arguments that arrived before the name opened the part
					// still belong to this call — flush them now.
					if buf.input != "" {
						parts = append(parts, ccPart{Kind: ccPartToolInputDelta, ID: buf.id, Delta: buf.input})
					}
				} else if args != "" && !buf.emitted && buf.started {
					parts = append(parts, ccPart{Kind: ccPartToolInputDelta, ID: buf.id, Delta: args})
				}
				// Complete as soon as the accumulated arguments parse as JSON;
				// the finish chunk below flushes anything that never completes.
				if buf.started && !buf.emitted && json.Valid([]byte(buf.input)) {
					buf.emitted = true
					parts = append(parts,
						ccPart{Kind: ccPartToolInputEnd, ID: buf.id},
						ccPart{Kind: ccPartToolCall, ToolCallID: buf.id, ToolName: buf.name, Input: buf.input})
				}
			}
		}
	}

	rawUsage, hasUsage := event["usage"]
	finishRaw := firstNonEmpty(
		stringField(choiceFinish(choice, "finish_reason")),
		stringField(choiceFinish(choice, "finishReason")),
		stringField(event["finish_reason"]),
		stringField(event["finishReason"]),
	)
	var finishReason *ccFinish
	if finishRaw != "" {
		unified, raw := ccMapFinishReason(finishRaw)
		finishReason = &ccFinish{Unified: unified, Raw: raw}
		p.lastFinish = finishReason
	}
	// A usage report alone does not end the turn (some dialect providers
	// attach cumulative usage to every chunk); the dialect's only
	// usage-only terminal is the trailing choices:[] report, and it counts
	// only once a finish_reason has been seen.
	if p.lastFinish != nil {
		if p.reasoningOn && !p.reasoningDone {
			parts = append(parts, p.closeReasoning()...)
		}
		if p.textOn && !p.textDone {
			parts = append(parts, p.closeText()...)
		}
		// Flush any tool call whose terminal args chunk never arrived.
		for idx, buf := range p.toolBuffers {
			if buf.started && !buf.emitted {
				parts = append(parts,
					ccPart{Kind: ccPartToolInputEnd, ID: buf.id},
					ccPart{Kind: ccPartToolCall, ToolCallID: buf.id, ToolName: buf.name, Input: buf.input})
			}
			delete(p.toolBuffers, idx)
		}
		reason := finishReason
		if reason == nil {
			reason = p.lastFinish
		}
		// A usage chunk we cannot read is still a reported usage chunk (the
		// turn is complete and reports zeros), unlike a finish_reason chunk
		// whose trailing usage chunk never arrived.
		fin := ccFinish{Unified: reason.Unified, Raw: reason.Raw}
		if hasUsage && rawUsage != nil {
			if u, ok := ccUsageFromOpenAI(rawUsage); ok {
				fin.Usage = u
			} else {
				fin.Usage = ccZeroUsage()
			}
		} else {
			fin.SynthesizedUsage = true
		}
		parts = append(parts, ccPart{Kind: ccPartFinish, Finish: fin})
	}
	return parts, nil
}

func choiceFinish(choice map[string]any, key string) any {
	if choice == nil {
		return nil
	}
	return choice[key]
}

// --- Anthropic Provider codec ------------------------------------------------

// ccAnthropicParser is the per-stream stateful Anthropic parser (reference
// createAnthropicStreamParser): it owns content-block lifecycles (the stop
// event names only the block index, never its type), tool input_json
// fragments, thinking signatures, redacted blocks, and the
// message_delta/message_stop terminal pair.
type ccAnthropicParser struct {
	toolBlocks           map[int]*ccToolBuffer
	blocks               map[int]*ccAnthropicBlock
	unmodelled           map[string]bool
	order                []string // deterministic unmodelled ordering
	messageDeltaFinished bool
}

type ccAnthropicBlock struct {
	kind      string // "text" | "tool_use" | "thinking" | "redacted_thinking" | "other"
	id        string
	signature string
}

func newCCAnthropicParser() *ccAnthropicParser {
	return &ccAnthropicParser{
		toolBlocks: map[int]*ccToolBuffer{},
		blocks:     map[int]*ccAnthropicBlock{},
		unmodelled: map[string]bool{},
	}
}

func (p *ccAnthropicParser) UnmodelledBlocks() []string {
	return p.order
}

func (p *ccAnthropicParser) recordUnmodelled(t string) {
	if !p.unmodelled[t] {
		p.unmodelled[t] = true
		p.order = append(p.order, t)
	}
}

// openPart resolves the part a delta belongs to, synthesizing the start
// when the delta's own start never arrived. Returns nil when the index
// holds a different kind — a delta for it would be an orphan.
func (p *ccAnthropicParser) openPart(index int, kind string) ([]ccPart, string, bool) {
	if existing := p.blocks[index]; existing != nil {
		expected := "text"
		if kind == "thinking" {
			expected = "thinking"
		}
		if existing.kind != expected {
			return nil, "", false
		}
		return nil, existing.id, true
	}
	var id string
	if kind == "text" {
		id = fmt.Sprintf("text-%d", index)
	} else {
		id = fmt.Sprintf("thinking-%d", index)
	}
	p.blocks[index] = &ccAnthropicBlock{kind: kind, id: id}
	var start ccPart
	if kind == "text" {
		start = ccPart{Kind: ccPartTextStart, ID: id}
	} else {
		start = ccPart{Kind: ccPartReasoningStart, ID: id}
	}
	return []ccPart{start}, id, true
}

func (p *ccAnthropicParser) Parse(event map[string]any) ([]ccPart, error) {
	if event == nil {
		return nil, nil
	}
	typ := stringField(event["type"])
	switch typ {
	case "content_block_start":
		block := asMap(event["content_block"])
		index := int(numberOrZero(event["index"]))
		switch stringField(block["type"]) {
		case "tool_use":
			id := orDefault(stringField(block["id"]), fmt.Sprintf("tool-%d", index))
			name := stringField(block["name"])
			p.blocks[index] = &ccAnthropicBlock{kind: "tool_use", id: id}
			p.toolBlocks[index] = &ccToolBuffer{id: id, name: name, started: true}
			return []ccPart{{Kind: ccPartToolInputStart, ID: id, ToolName: name}}, nil
		case "thinking":
			id := orDefault(stringField(block["id"]), fmt.Sprintf("thinking-%d", index))
			b := &ccAnthropicBlock{kind: "thinking", id: id, signature: stringField(block["signature"])}
			p.blocks[index] = b
			return []ccPart{{Kind: ccPartReasoningStart, ID: id}}, nil
		case "text":
			id := fmt.Sprintf("text-%d", index)
			p.blocks[index] = &ccAnthropicBlock{kind: "text", id: id}
			return []ccPart{{Kind: ccPartTextStart, ID: id}}, nil
		case "redacted_thinking":
			if data := stringField(block["data"]); data != "" {
				id := orDefault(stringField(block["id"]), fmt.Sprintf("redacted-%d", index))
				p.blocks[index] = &ccAnthropicBlock{kind: "redacted_thinking", id: id}
				return []ccPart{{Kind: ccPartReasoningStart, ID: id, RedactedData: data}}, nil
			}
			p.blocks[index] = &ccAnthropicBlock{kind: "other", id: orDefault(stringField(block["id"]), fmt.Sprintf("block-%d", index))}
			p.recordUnmodelled(orDefault(stringField(block["type"]), "untyped"))
			return nil, nil
		default:
			p.blocks[index] = &ccAnthropicBlock{kind: "other", id: orDefault(stringField(block["id"]), fmt.Sprintf("block-%d", index))}
			p.recordUnmodelled(orDefault(stringField(block["type"]), "untyped"))
			return nil, nil
		}
	case "content_block_delta":
		delta := asMap(event["delta"])
		index := int(numberOrZero(event["index"]))
		if text := stringField(delta["text"]); text != "" {
			start, id, ok := p.openPart(index, "text")
			if !ok {
				return nil, nil
			}
			return append(start, ccPart{Kind: ccPartTextDelta, ID: id, Delta: text}), nil
		}
		if thinking := stringField(delta["thinking"]); thinking != "" {
			start, id, ok := p.openPart(index, "thinking")
			if !ok {
				return nil, nil
			}
			return append(start, ccPart{Kind: ccPartReasoningDelta, ID: id, Delta: thinking}), nil
		}
		if partial := stringField(delta["partial_json"]); partial != "" {
			buf := p.toolBlocks[index]
			if buf == nil {
				// A fragment carries neither id nor name — without its block
				// start there is no part to attach it to; drop it.
				return nil, nil
			}
			if buf.emitted {
				return nil, nil
			}
			buf.input += partial
			out := []ccPart{{Kind: ccPartToolInputDelta, ID: buf.id, Delta: partial}}
			if json.Valid([]byte(buf.input)) {
				buf.emitted = true
				out = append(out,
					ccPart{Kind: ccPartToolInputEnd, ID: buf.id},
					ccPart{Kind: ccPartToolCall, ToolCallID: buf.id, ToolName: buf.name, Input: buf.input})
			}
			return out, nil
		}
		if signature := stringField(delta["signature"]); signature != "" {
			if entry := p.blocks[index]; entry != nil && entry.kind == "thinking" {
				entry.signature = signature
			}
			return nil, nil
		}
		return nil, nil
	case "content_block_stop":
		index := int(numberOrZero(event["index"]))
		entry := p.blocks[index]
		delete(p.blocks, index)
		if entry != nil {
			switch entry.kind {
			case "tool_use":
				if buf := p.toolBlocks[index]; buf != nil {
					delete(p.toolBlocks, index)
					if buf.emitted {
						return nil, nil
					}
					return []ccPart{
						{Kind: ccPartToolInputEnd, ID: buf.id},
						{Kind: ccPartToolCall, ToolCallID: buf.id, ToolName: buf.name, Input: buf.input},
					}, nil
				}
			case "thinking", "redacted_thinking":
				part := ccPart{Kind: ccPartReasoningEnd, ID: entry.id, Signature: entry.signature}
				return []ccPart{part}, nil
			case "text":
				return []ccPart{{Kind: ccPartTextEnd, ID: entry.id}}, nil
			default:
				// Unmodelled block: it opened no part, so it closes none.
				return nil, nil
			}
		}
		if buf := p.toolBlocks[index]; buf != nil {
			delete(p.toolBlocks, index)
			if buf.emitted {
				return nil, nil
			}
			return []ccPart{
				{Kind: ccPartToolInputEnd, ID: buf.id},
				{Kind: ccPartToolCall, ToolCallID: buf.id, ToolName: buf.name, Input: buf.input},
			}, nil
		}
		return nil, nil
	case "message_stop":
		// Once message_delta produced the finish, a bare message_stop adds
		// neither usage nor a reason — map to nothing rather than emit a
		// zeroed finish the transport would prefer.
		if p.messageDeltaFinished {
			return nil, nil
		}
		return ccAnthropicEventToParts(event)
	}

	parts, err := ccAnthropicEventToParts(event)
	if err != nil {
		return nil, err
	}
	if typ == "message_delta" {
		p.messageDeltaFinished = true
	}
	return parts, nil
}

// CloseStream closes the content parts this stream opened (tool calls are
// settled by their own tool-call part, never by a bare end).
func (p *ccAnthropicParser) CloseStream() []ccPart {
	var parts []ccPart
	for _, entry := range p.blocks {
		switch entry.kind {
		case "thinking":
			parts = append(parts, ccPart{Kind: ccPartReasoningEnd, ID: entry.id, Signature: entry.signature})
		case "redacted_thinking":
			parts = append(parts, ccPart{Kind: ccPartReasoningEnd, ID: entry.id})
		case "text":
			parts = append(parts, ccPart{Kind: ccPartTextEnd, ID: entry.id})
		}
	}
	p.blocks = map[int]*ccAnthropicBlock{}
	return parts
}

// ccAnthropicEventToParts is the stateless Anthropic mapper: errors, the
// terminal message_delta/message_stop, ping/message_start, and the
// top-level usage fallback. Content-block events return nothing here —
// only the stateful parser can complete them.
func ccAnthropicEventToParts(event map[string]any) ([]ccPart, error) {
	if event == nil {
		return nil, nil
	}
	typ := stringField(event["type"])
	if typ == "error" || event["error"] != nil {
		return nil, ccThrowStreamError(event, firstNonEmpty(
			ccErrorMessage(event["error"]), ccErrorMessage(event["message"]), "Provider stream error"))
	}
	switch typ {
	case "content_block_start", "content_block_delta", "content_block_stop":
		return nil, nil
	case "message_delta":
		delta := asMap(event["delta"])
		stop := firstNonEmpty(stringField(delta["stop_reason"]), stringField(delta["stopReason"]), "stop")
		unified, raw := ccMapFinishReason(stop)
		usage, ok := ccUsageFromAnthropic(event)
		return []ccPart{{Kind: ccPartFinish, Finish: ccFinish{
			Unified: unified, Raw: raw, Usage: usage, SynthesizedUsage: !ok,
		}}}, nil
	case "message_stop":
		return []ccPart{{Kind: ccPartFinish, Finish: ccFinish{
			Unified: "stop", Raw: "stop", SynthesizedUsage: true,
		}}}, nil
	case "ping", "message_start":
		return nil, nil
	}
	if event["usage"] != nil {
		if usage, ok := ccUsageFromAnthropic(event); ok {
			stop := stringField(event["finish_reason"])
			if stop == "" {
				stop = "stop"
			}
			unified, raw := ccMapFinishReason(stop)
			return []ccPart{{Kind: ccPartFinish, Finish: ccFinish{
				Unified: unified, Raw: raw, Usage: usage,
			}}}, nil
		}
	}
	return nil, nil
}

func numberOrZero(v any) float64 {
	f, _ := ccNumberValue(v)
	return f
}
