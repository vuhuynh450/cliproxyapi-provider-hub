package providers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// --- pause_turn continuations --------------------------------------------------

func TestCCLegacyPauseContinuationByteIdentical(t *testing.T) {
	a, _ := fastAdapter(t)
	call := 0
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		call++
		if call == 1 {
			return ccOK(
				`{"type":"text-delta","id":"t","text":"part1 "}`,
				`{"type":"finish","finishReason":"pause_turn","totalUsage":{"inputTokens":1,"outputTokens":1}}`,
			), nil
		}
		return ccOK(
			`{"type":"text-delta","id":"t","text":"part2"}`,
			`{"type":"finish","finishReason":"stop","totalUsage":{"inputTokens":2,"outputTokens":2}}`,
		), nil
	}}
	in := ccInput("m", ccInst("go", false), "")
	doc := driveCollect(t, a, up, in)
	if up.count() != 2 {
		t.Fatalf("requests = %d", up.count())
	}
	// The legacy continuation re-POSTs the frozen body byte-for-byte.
	if !equalBytes(up.request(0).Body, up.request(1).Body) {
		t.Fatalf("legacy continuation body changed:\n%s\n---\n%s", up.request(0).Body, up.request(1).Body)
	}
	msg := doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "part1 part2" {
		t.Fatalf("content = %v", msg["content"])
	}
	// Both legs' usage folds into the turn total.
	usage := doc["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(3) || usage["completion_tokens"] != float64(3) {
		t.Fatalf("usage = %v", usage)
	}
}

func TestCCProviderPauseContinuationAppendsTurn(t *testing.T) {
	a, _ := fastAdapter(t)
	call := 0
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		call++
		if call == 1 {
			return ccOK(
				`{"choices":[{"index":0,"delta":{"content":"first "}}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"pause_turn"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1}}`,
			), nil
		}
		return ccOK(
			`{"choices":[{"index":0,"delta":{"content":"second"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1}}`,
		), nil
	}}
	doc := driveCollect(t, a, up, ccInput("m", nil, ""))
	if up.count() != 2 {
		t.Fatalf("requests = %d", up.count())
	}
	var b1, b2 map[string]any
	_ = json.Unmarshal(up.request(0).Body, &b1)
	_ = json.Unmarshal(up.request(1).Body, &b2)
	m1, _ := b1["messages"].([]any)
	m2, _ := b2["messages"].([]any)
	if len(m2) != len(m1)+1 {
		t.Fatalf("continuation did not append: %d vs %d", len(m1), len(m2))
	}
	last := m2[len(m2)-1].(map[string]any)
	if last["role"] != "assistant" || last["content"] != "first " {
		t.Fatalf("resumed assistant msg = %v", last)
	}
	msg := doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "first second" {
		t.Fatalf("content = %v", msg)
	}
	usage := doc["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(5) || usage["completion_tokens"] != float64(2) {
		t.Fatalf("usage = %v", usage)
	}
}

func TestCCPauseTurnLimit(t *testing.T) {
	a, _ := fastAdapter(t)
	// Every leg pauses.
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		return ccOK(
			`{"choices":[{"index":0,"delta":{"content":"x"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"pause_turn"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		), nil
	}}
	_, err := a.Drive(context.Background(), up, ccInput("m", nil, ""))
	var ee *ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
	if ee.HTTPStatus != 502 || ee.Retryable {
		t.Fatalf("pause-limit surfacing = %+v", ee)
	}
	if !strings.Contains(ee.Message, "paus") {
		t.Fatalf("message = %q", ee.Message)
	}
	// 1 initial + MAX_PAUSE_CONTINUATIONS legs.
	if up.count() != ccMaxPauseContinuations+1 {
		t.Fatalf("requests = %d, want %d", up.count(), ccMaxPauseContinuations+1)
	}
}

func TestCCPauseWithUnmodelledBlockFails(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		return ccOK(
			`{"type":"content_block_start","index":0,"content_block":{"type":"citation","id":"c0"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"pause_turn"},"usage":{"input_tokens":1,"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		), nil
	}}
	in := ccInput("claude-x", nil, "")
	_, err := a.Drive(context.Background(), up, in)
	var ee *ExecError
	if !errors.As(err, &ee) || ee.HTTPStatus != 502 {
		t.Fatalf("err = %v", err)
	}
	if up.count() != 1 {
		t.Fatalf("unmodelled pause continued: %d", up.count())
	}
}

// --- streaming path -------------------------------------------------------------

func TestCCStreamEmitsOpenAIChunks(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"choices":[{"index":0,"delta":{"content":"he"}}]}`,
		`{"choices":[{"index":0,"delta":{"content":"llo"}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}`,
	)}
	sink := newCCSink()
	if err := a.DriveStream(context.Background(), up, ccInput("m", nil, ""), sink); err != nil {
		t.Fatalf("DriveStream: %v", err)
	}
	if msg := sink.waitClose(t); msg != "" {
		t.Fatalf("closed with %q", msg)
	}
	sink.mu.Lock()
	frames := append([]string(nil), sink.frames...)
	sink.mu.Unlock()
	// content deltas, finish chunk, usage chunk, [DONE]
	if len(frames) != 5 || frames[4] != "[DONE]" {
		t.Fatalf("frames = %v", frames)
	}
	for _, f := range frames[:4] {
		if strings.HasPrefix(f, "data:") {
			t.Fatalf("bare-json mode emitted prefixed frame: %q", f)
		}
	}
	var c0, c2 map[string]any
	_ = json.Unmarshal([]byte(frames[0]), &c0)
	delta := c0["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if delta["content"] != "he" || c0["model"] != "cc-1/m" {
		t.Fatalf("chunk0 = %s", frames[0])
	}
	_ = json.Unmarshal([]byte(frames[2]), &c2)
	fin := c2["choices"].([]any)[0].(map[string]any)
	if fin["finish_reason"] != "stop" {
		t.Fatalf("finish chunk = %s", frames[2])
	}
	var c3 map[string]any
	_ = json.Unmarshal([]byte(frames[3]), &c3)
	if c3["usage"].(map[string]any)["total_tokens"] != float64(6) {
		t.Fatalf("usage chunk = %s", frames[3])
	}
}

func TestCCStreamSSEPrefix(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"choices":[{"index":0,"delta":{"content":"x"}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	)}
	sink := newCCSink()
	in := ccInput("m", nil, "")
	in.SSEPrefix = true
	if err := a.DriveStream(context.Background(), up, in, sink); err != nil {
		t.Fatal(err)
	}
	sink.waitClose(t)
	if len(sink.frames) == 0 || !strings.HasPrefix(sink.frames[0], "data: ") {
		t.Fatalf("frames = %v", sink.frames)
	}
	if sink.frames[len(sink.frames)-1] != "data: [DONE]" {
		t.Fatalf("last frame = %q", sink.frames[len(sink.frames)-1])
	}
}

func TestCCStreamToolCallsChunked(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_9","function":{"name":"f","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3}}`,
	)}
	sink := newCCSink()
	if err := a.DriveStream(context.Background(), up, ccInput("m", nil, ""), sink); err != nil {
		t.Fatal(err)
	}
	if msg := sink.waitClose(t); msg != "" {
		t.Fatalf("closed with %q", msg)
	}
	var sawStart, sawArgs, sawFin bool
	for _, f := range sink.frames {
		var m map[string]any
		if json.Unmarshal([]byte(f), &m) != nil {
			continue
		}
		delta, _ := m["choices"].([]any)
		if len(delta) == 0 {
			continue
		}
		d, _ := delta[0].(map[string]any)["delta"].(map[string]any)
		if tcs, ok := d["tool_calls"].([]any); ok && len(tcs) > 0 {
			tc := tcs[0].(map[string]any)
			if tc["id"] == "call_9" && tc["index"] == float64(0) {
				sawStart = true
			}
			if fn, ok := tc["function"].(map[string]any); ok && fn["arguments"] == `{"a":1}` {
				sawArgs = true
			}
		}
		if delta[0].(map[string]any)["finish_reason"] == "tool_calls" {
			sawFin = true
		}
	}
	if !sawStart || !sawArgs || !sawFin {
		t.Fatalf("tool-call frames = %v", sink.frames)
	}
}

func TestCCStreamErrorDocOnFailure(t *testing.T) {
	a, _ := fastAdapter(t)
	// Mid-stream the upstream sends its own error event: surfaced as an
	// error doc + error close, never a silent success.
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"choices":[{"index":0,"delta":{"content":"x"}}]}`,
		`{"error":{"message":"provider exploded","statusCode":500}}`,
	)}
	sink := newCCSink()
	if err := a.DriveStream(context.Background(), up, ccInput("m", nil, ""), sink); err != nil {
		t.Fatal(err)
	}
	msg := sink.waitClose(t)
	if msg == "" || !strings.Contains(msg, "provider exploded") {
		t.Fatalf("close = %q", msg)
	}
	last := sink.frames[len(sink.frames)-1]
	if !strings.Contains(last, `"error"`) || !strings.Contains(last, "provider exploded") {
		t.Fatalf("error frame = %q", last)
	}
	if strings.Contains(last, "user_testkey") || strings.Contains(msg, "user_testkey") {
		t.Fatal("key leaked into error path")
	}
}

func TestCCStreamEmitFailureStopsUpstream(t *testing.T) {
	a, _ := fastAdapter(t)
	st := &ccFakeStream{status: 200, closed: make(chan struct{}), chunks: [][]byte{
		[]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"y\"}}]}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n"),
	}}
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		return st, nil
	}}
	sink := newCCSink()
	sink.emitAt = 1
	if err := a.DriveStream(context.Background(), up, ccInput("m", nil, ""), sink); err != nil {
		t.Fatal(err)
	}
	sink.waitClose(t)
	select {
	case <-st.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream stream not closed after emit failure")
	}
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
