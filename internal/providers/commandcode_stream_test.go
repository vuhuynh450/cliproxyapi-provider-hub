package providers

import (
	"encoding/json"
	"strings"
	"testing"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad event json %q: %v", s, err)
	}
	return m
}

func partsOf(t *testing.T, p ccParser, events ...string) []ccPart {
	t.Helper()
	var out []ccPart
	for _, e := range events {
		parts, err := p.Parse(decode(t, e))
		if err != nil {
			t.Fatalf("parse %q: %v", e, err)
		}
		out = append(out, parts...)
	}
	return out
}

func TestCCLegacyParserTextAndToolCall(t *testing.T) {
	p := ccLegacyParser{}
	parts := partsOf(t, p,
		`{"type":"text-start","id":"t1"}`,
		`{"type":"text-delta","id":"t1","text":"hel"}`,
		`{"type":"text-delta","id":"t1","text":"lo"}`,
		`{"type":"text-end","id":"t1"}`,
		`{"type":"tool-call","toolCallId":"c1","toolName":"f","input":{"x":1}}`,
		`{"type":"finish","finishReason":"stop","totalUsage":{"inputTokens":10,"outputTokens":5,"inputTokenDetails":{"cacheReadTokens":4}}}`,
	)
	kinds := []string{}
	var text strings.Builder
	var finish *ccPart
	var sawCall bool
	for i, pt := range parts {
		kinds = append(kinds, string(pt.Kind))
		switch pt.Kind {
		case ccPartTextDelta:
			text.WriteString(pt.Delta)
		case ccPartToolCall:
			sawCall = true
			if pt.ToolCallID != "c1" || pt.ToolName != "f" {
				t.Fatalf("tool-call = %+v", pt)
			}
			// input object marshalled to JSON text
			if !strings.Contains(pt.Input, `"x":1`) {
				t.Fatalf("tool input = %q", pt.Input)
			}
		case ccPartFinish:
			finish = &parts[i]
		}
	}
	if !sawCall || finish == nil {
		t.Fatalf("parts = %v", kinds)
	}
	if text.String() != "hello" {
		t.Fatalf("text = %q", text.String())
	}
	if finish.Finish.Unified != "stop" || finish.Finish.Raw != "stop" {
		t.Fatalf("finish = %+v", finish.Finish)
	}
	u := finish.Finish.Usage
	if u.InputTotal != 10 || u.InputCacheRead != 4 || u.InputNoCache != 6 || u.OutputTotal != 5 {
		t.Fatalf("usage = %+v", u)
	}
	if finish.Finish.SynthesizedUsage {
		t.Fatal("reported usage marked synthesized")
	}
}

func TestCCLegacyParserErrorAndGuards(t *testing.T) {
	p := ccLegacyParser{}
	if _, err := p.Parse(decode(t, `{"type":"error","error":{"message":"boom"}}`)); err == nil {
		t.Fatal("error event accepted")
	} else if _, ok := err.(*ccStreamError); !ok {
		t.Fatalf("err type = %T", err)
	}
	// finish "other" without a raw reason is not an ending.
	if _, err := p.Parse(decode(t, `{"type":"finish","finishReason":"other"}`)); err == nil {
		t.Fatal("finish/other accepted")
	}
	// network-failure finish reasons raise.
	if _, err := p.Parse(decode(t, `{"type":"finish","finishReason":"network_error"}`)); err == nil {
		t.Fatal("network finish accepted")
	}
	// finish without totalUsage → synthesized usage marker.
	parts, err := p.Parse(decode(t, `{"type":"finish","finishReason":"stop"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !parts[0].Finish.SynthesizedUsage {
		t.Fatal("missing usage not marked synthesized")
	}
	// abort is terminal without a finish part.
	if !ccEventIsTerminal(decode(t, `{"type":"abort"}`)) {
		t.Fatal("abort not terminal")
	}
}

func TestCCOpenAIParser(t *testing.T) {
	p := newCCOpenAIParser()
	parts := partsOf(t, p,
		`{"id":"x","choices":[{"index":0,"delta":{"reasoning_content":"think "}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"reasoning_content":"more"}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"content":"ans"}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"f","arguments":""}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\""}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"x","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":2}}}`,
	)
	var text, reasoning strings.Builder
	var finish *ccPart
	callParts := map[string]string{}
	var sawInputEnd bool
	for i := range parts {
		pt := parts[i]
		switch pt.Kind {
		case ccPartTextDelta:
			text.WriteString(pt.Delta)
		case ccPartReasoningDelta:
			reasoning.WriteString(pt.Delta)
		case ccPartToolInputStart:
			callParts[pt.ID] = ""
		case ccPartToolInputDelta:
			callParts[pt.ID] += pt.Delta
		case ccPartToolInputEnd:
			sawInputEnd = true
		case ccPartFinish:
			finish = &pt
		}
	}
	if reasoning.String() != "think more" || text.String() != "ans" {
		t.Fatalf("reasoning=%q text=%q", reasoning.String(), text.String())
	}
	if callParts["call_1"] != `{"a":1}` {
		t.Fatalf("tool args = %q", callParts["call_1"])
	}
	if !sawInputEnd {
		t.Fatal("tool-input-end missing")
	}
	if finish == nil || finish.Finish.Unified != "tool-calls" {
		t.Fatalf("finish = %+v", finish)
	}
	if finish.Finish.SynthesizedUsage {
		t.Fatal("usage reported but marked synthesized")
	}
	u := finish.Finish.Usage
	if u.InputTotal != 9 || u.InputCacheRead != 2 || u.OutputTotal != 3 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestCCOpenAIParserFinishWithoutUsage(t *testing.T) {
	// finish_reason chunk then EOF (no usage-only chunk): the finish part
	// carries SynthesizedUsage so the transport can treat it as truncated.
	p := newCCOpenAIParser()
	parts := partsOf(t, p,
		`{"choices":[{"index":0,"delta":{"content":"x"}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
	)
	var fin *ccPart
	for i := range parts {
		if parts[i].Kind == ccPartFinish {
			fin = &parts[i]
		}
	}
	if fin == nil || !fin.Finish.SynthesizedUsage {
		t.Fatalf("finish = %+v", fin)
	}
}

func TestCCAnthropicParser(t *testing.T) {
	p := newCCAnthropicParser()
	parts := partsOf(t, p,
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","id":"th0"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"f"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":":2}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":11,"output_tokens":7,"cache_read_input_tokens":5}}`,
		`{"type":"message_stop"}`,
	)
	var reasoning strings.Builder
	var sawSig bool
	var call *ccPart
	var fin *ccPart
	for i := range parts {
		pt := parts[i]
		switch pt.Kind {
		case ccPartReasoningDelta:
			reasoning.WriteString(pt.Delta)
		case ccPartReasoningEnd:
			if pt.Signature == "sig-1" {
				sawSig = true
			}
		case ccPartToolCall:
			call = &parts[i]
		case ccPartFinish:
			fin = &parts[i]
		}
	}
	if reasoning.String() != "plan" || !sawSig {
		t.Fatalf("reasoning=%q sig=%v", reasoning.String(), sawSig)
	}
	if call == nil || call.ToolCallID != "tu_1" || call.Input != `{"x":2}` {
		t.Fatalf("tool call = %+v", call)
	}
	if fin == nil || fin.Finish.Unified != "tool-calls" {
		t.Fatalf("finish = %+v", fin)
	}
	u := fin.Finish.Usage
	if u.InputTotal != 16 || u.InputNoCache != 11 || u.InputCacheRead != 5 || u.OutputTotal != 7 {
		t.Fatalf("anthropic usage = %+v", u)
	}
}

func TestCCAnthropicUnmodelledAndStopWithoutDelta(t *testing.T) {
	p := newCCAnthropicParser()
	parts := partsOf(t, p,
		`{"type":"content_block_start","index":0,"content_block":{"type":"citation","id":"c0"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_stop"}`,
	)
	if len(p.UnmodelledBlocks()) != 1 || p.UnmodelledBlocks()[0] != "citation" {
		t.Fatalf("unmodelled = %v", p.UnmodelledBlocks())
	}
	var fin *ccPart
	for i := range parts {
		if parts[i].Kind == ccPartFinish {
			fin = &parts[i]
		}
	}
	// message_stop without a preceding message_delta finish produces a
	// synthesized-usage stop finish.
	if fin == nil || !fin.Finish.SynthesizedUsage || fin.Finish.Unified != "stop" {
		t.Fatalf("finish = %+v", fin)
	}
}

func TestCCMapFinishReason(t *testing.T) {
	cases := map[string]string{
		"stop": "stop", "end_turn": "stop", "pause_turn": "stop",
		"tool_use": "tool-calls", "tool_calls": "tool-calls",
		"max_tokens": "length", "length": "length",
		"model_context_window_exceeded": "length",
		"error":                         "error", "weird_reason": "stop",
	}
	for raw, want := range cases {
		if got, _ := ccMapFinishReason(raw); got != want {
			t.Errorf("%q: got %q want %q", raw, got, want)
		}
	}
}
