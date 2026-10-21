package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// driveCollect runs a non-stream Drive and returns the decoded document.
func driveCollect(t *testing.T, a *commandCode, up *ccFakeUpstream, in DriverInput) map[string]any {
	t.Helper()
	res, err := a.Drive(context.Background(), up, in)
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(res.Payload, &doc); err != nil {
		t.Fatalf("payload not JSON: %v\n%s", err, res.Payload)
	}
	return doc
}

func ccStreamEvents(events ...string) func(int, upstream.Request) (upstream.Stream, error) {
	i := 0
	return func(int, upstream.Request) (upstream.Stream, error) {
		defer func() { i++ }()
		return ccOK(events...), nil
	}
}

// --- endpoints + headers ----------------------------------------------------

func TestCCProviderEndpointsAndHeaders(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"choices":[{"index":0,"delta":{"content":"hi"}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
	)}
	in := ccInput("deepseek/deepseek-v4-pro", nil, "")
	doc := driveCollect(t, a, up, in)
	if up.count() != 1 {
		t.Fatalf("requests = %d", up.count())
	}
	req := up.last()
	if req.URL != "http://up.test/provider/v1/chat/completions" {
		t.Fatalf("url = %s", req.URL)
	}
	if req.Headers["Authorization"][0] != "Bearer user_testkey" {
		t.Fatalf("auth = %v", req.Headers["Authorization"])
	}
	if _, has := req.Headers["X-Cmd-Zdr"]; has {
		t.Fatal("x-cmd-zdr sent without opt-in")
	}
	if _, has := req.Headers["X-Command-Code-Version"]; has {
		t.Fatal("legacy version header on provider path")
	}
	var body map[string]any
	_ = json.Unmarshal(req.Body, &body)
	if body["model"] != "deepseek/deepseek-v4-pro" || body["stream"] != true {
		t.Fatalf("body = %s", req.Body)
	}
	// assembled completion
	choices := doc["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "hi" || doc["model"] != "cc-1/deepseek/deepseek-v4-pro" {
		t.Fatalf("doc = %v", doc)
	}
	usage := doc["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(3) || usage["completion_tokens"] != float64(2) {
		t.Fatalf("usage = %v", usage)
	}
}

func TestCCAnthropicEndpointForClaude(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"yo"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":4,"output_tokens":1}}`,
		`{"type":"message_stop"}`,
	)}
	in := ccInput("claude-x", nil, "")
	doc := driveCollect(t, a, up, in)
	if up.last().URL != "http://up.test/provider/v1/messages" {
		t.Fatalf("url = %s", up.last().URL)
	}
	msg := doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "yo" {
		t.Fatalf("doc = %v", doc)
	}
}

func TestCCPlanGoUsesLegacy(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"type":"text-delta","id":"t","text":"leg"}`,
		`{"type":"finish","finishReason":"stop","totalUsage":{"inputTokens":1,"outputTokens":1}}`,
	)}
	in := ccInput("m", ccInst("go", false), "")
	driveCollect(t, a, up, in)
	req := up.last()
	if req.URL != "http://up.test/alpha/generate" {
		t.Fatalf("url = %s", req.URL)
	}
	if req.Headers["X-Command-Code-Version"][0] != ccCompatVersion {
		t.Fatalf("version header = %v", req.Headers)
	}
	if req.Headers["X-Project-Slug"][0] != "cc-1" {
		t.Fatalf("project slug = %v", req.Headers)
	}
	if req.Headers["X-Cli-Environment"][0] != "production" || req.Headers["X-Taste-Learning"][0] != "true" {
		t.Fatalf("legacy headers = %v", req.Headers)
	}
	var body map[string]any
	_ = json.Unmarshal(req.Body, &body)
	if body["threadId"] == "" {
		t.Fatal("legacy threadId missing")
	}
	params := body["params"].(map[string]any)
	if params["temperature"] != 0.3 {
		t.Fatalf("legacy default temperature = %v", params["temperature"])
	}
}

func TestCCZDRHeader(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: ccStreamEvents(
		`{"choices":[{"index":0,"delta":{"content":"x"}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	)}
	driveCollect(t, a, up, ccInput("m", ccInst("", true), ""))
	if up.last().Headers["X-Cmd-Zdr"][0] != "1" {
		t.Fatalf("zdr header = %v", up.last().Headers)
	}
}

// --- plan-gate flip -----------------------------------------------------------

func upgrade403(_ int, _ upstream.Request) (upstream.Stream, error) {
	return ccStatus(403, `{"error":{"code":"upgrade_required","message":"plan doesn't include API access"}}`), nil
}

func legacyOK(_ int, _ upstream.Request) (upstream.Stream, error) {
	return ccOK(
		`{"type":"text-delta","id":"t","text":"legacy text"}`,
		`{"type":"finish","finishReason":"stop","totalUsage":{"inputTokens":2,"outputTokens":2}}`,
	), nil
}

func TestCCFlipOnUpgradeRequired(t *testing.T) {
	a, _ := fastAdapter(t)
	inst := ccInst("", false)
	in := ccInput("m", inst, "")
	// Provider API answers the plan gate; the same request is replayed on
	// the legacy transport.
	call := 0
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		call++
		if call == 1 {
			return upgrade403(0, req)
		}
		return legacyOK(0, req)
	}}
	doc := driveCollect(t, a, up, in)
	if up.count() != 2 {
		t.Fatalf("requests = %d", up.count())
	}
	first, second := up.request(0), up.request(1)
	if first.URL != "http://up.test/provider/v1/chat/completions" {
		t.Fatalf("first url = %s", first.URL)
	}
	if second.URL != "http://up.test/alpha/generate" {
		t.Fatalf("flip did not hit legacy: %s", second.URL)
	}
	if second.Headers["X-Command-Code-Version"][0] != ccCompatVersion {
		t.Fatal("flipped request lacks legacy headers")
	}
	msg := doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "legacy text" {
		t.Fatalf("doc = %v", doc)
	}

	// Sticky: the next call on the same (instance, model, key) skips the
	// Provider API entirely.
	up2 := &ccFakeUpstream{serve: legacyOK}
	if _, err := a.Drive(context.Background(), up2, in); err != nil {
		t.Fatalf("pinned drive: %v", err)
	}
	if up2.count() != 1 || up2.last().URL != "http://up.test/alpha/generate" {
		t.Fatalf("pin not sticky: %d requests, last %s", up2.count(), up2.last().URL)
	}
}

func TestCCPinKeyedByInstanceModelKey(t *testing.T) {
	a, _ := fastAdapter(t)
	inst := ccInst("", false)
	flipOnce := func() *ccFakeUpstream {
		call := 0
		return &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
			call++
			if call == 1 {
				return upgrade403(0, req)
			}
			return legacyOK(0, req)
		}}
	}
	in := ccInput("m", inst, "")
	driveCollect(t, a, flipOnce(), in)
	// Different model: not pinned -> provider path attempted again.
	up := flipOnce()
	driveCollect(t, a, up, ccInput("other-model", inst, ""))
	if up.request(0).URL != "http://up.test/provider/v1/chat/completions" {
		t.Fatalf("model cross-pin leaked: %s", up.request(0).URL)
	}
	// Different key (other account): also not pinned.
	in2 := ccInput("m", inst, "")
	in2.Key = "user_otherkey"
	up = flipOnce()
	driveCollect(t, a, up, in2)
	if up.request(0).URL != "http://up.test/provider/v1/chat/completions" {
		t.Fatalf("key cross-pin leaked: %s", up.request(0).URL)
	}
	// Different instance id: not pinned either.
	in3 := ccInput("m", inst, "")
	inst2 := ccInst("", false)
	inst2.ID = "cc-2"
	in3.Inst = inst2
	up = flipOnce()
	driveCollect(t, a, up, in3)
	if up.request(0).URL != "http://up.test/provider/v1/chat/completions" {
		t.Fatalf("instance cross-pin leaked: %s", up.request(0).URL)
	}
}

func TestCCLegacy403IsFatal(t *testing.T) {
	a, _ := fastAdapter(t)
	// Legacy transport has no fallback: a plan-gate-shaped 403 surfaces.
	up := &ccFakeUpstream{serve: upgrade403}
	in := ccInput("m", ccInst("go", false), "")
	_, err := a.Drive(context.Background(), up, in)
	var ee *ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
	if ee.Code != "invalid_api_key" || ee.HTTPStatus != 403 {
		t.Fatalf("ee = %+v", ee)
	}
	if up.count() != 1 {
		t.Fatalf("requests = %d", up.count())
	}
}

func TestCCVersionGateNotAFlip(t *testing.T) {
	a, _ := fastAdapter(t)
	// 403 naming a minVersion is the stale-client gate, not the plan gate.
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		return ccStatus(403, `{"error":{"code":"upgrade_required","minVersion":"9.9.9","message":"client out of date"}}`), nil
	}}
	_, err := a.Drive(context.Background(), up, ccInput("m", nil, ""))
	var ee *ExecError
	if !errors.As(err, &ee) || ee.HTTPStatus != 403 || ee.Code != "invalid_api_key" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(ee.Message, "out of date") && !strings.Contains(ee.Message, "9.9.9") {
		t.Fatalf("version gate message = %q", ee.Message)
	}
	if up.count() != 1 {
		t.Fatalf("version gate flipped/retried: %d requests", up.count())
	}
	// No pin recorded: a later call still starts on the Provider API.
	up2 := &ccFakeUpstream{serve: legacyOK}
	_, _ = a.Drive(context.Background(), up2, ccInput("m", nil, ""))
	if up2.last().URL != "http://up.test/provider/v1/chat/completions" {
		t.Fatalf("version gate pinned legacy: %s", up2.last().URL)
	}
}

// --- retry ladder ---------------------------------------------------------------

func TestCCRetry429ThenSuccess(t *testing.T) {
	a, waits := fastAdapter(t)
	call := 0
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		call++
		if call <= 2 {
			return ccStatus(429, `{"error":"slow down"}`), nil
		}
		return ccOK(
			`{"choices":[{"index":0,"delta":{"content":"ok"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		), nil
	}}
	doc := driveCollect(t, a, up, ccInput("m", nil, ""))
	if up.count() != 3 {
		t.Fatalf("requests = %d, want 3", up.count())
	}
	// Reference ladder: max(1s, 500ms·2^attempt) — attempts 0 and 1 are 1s.
	if len(*waits) != 2 || (*waits)[0] != time.Second || (*waits)[1] != time.Second {
		t.Fatalf("backoff waits = %v", *waits)
	}
	if doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"] != "ok" {
		t.Fatalf("doc = %v", doc)
	}
}

func TestCCRetryExhaustion(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		return ccStatus(503, `{"error":"down"}`), nil
	}}
	_, err := a.Drive(context.Background(), up, ccInput("m", nil, ""))
	var ee *ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
	// maxRetries=2 -> 3 attempts total; surfaced as retryable unavailable.
	if up.count() != 3 {
		t.Fatalf("requests = %d, want 3", up.count())
	}
	if ee.Code != "upstream_unavailable" || !ee.Retryable {
		t.Fatalf("ee = %+v", ee)
	}
}

// TestCCRetryAfterHonoredOnStreamOpen: a 429 whose response carries
// Retry-After must wait exactly the server-named delay (reference
// retry.ts:39-46), not the fixed 500ms·2^n ladder — the stream headers
// reach classifyHTTPStatus via upstream.Stream.Headers.
func TestCCRetryAfterHonoredOnStreamOpen(t *testing.T) {
	a, waits := fastAdapter(t)
	call := 0
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		call++
		if call == 1 {
			st := ccStatus(429, `{"error":"slow down"}`)
			st.headers = http.Header{"Retry-After": {"2"}}
			return st, nil
		}
		return ccOK(
			`{"choices":[{"index":0,"delta":{"content":"ok"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		), nil
	}}
	doc := driveCollect(t, a, up, ccInput("m", nil, ""))
	if up.count() != 2 {
		t.Fatalf("requests = %d, want 2", up.count())
	}
	// Honoured wait: 2s named by the header, not the 1s ladder rung.
	if len(*waits) != 1 || (*waits)[0] != 2*time.Second {
		t.Fatalf("waits = %v, want [2s]", *waits)
	}
	if doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"] != "ok" {
		t.Fatalf("doc = %v", doc)
	}
}

// TestCCRetryAfterCapIsFatal: a Retry-After beyond ccMaxRetryDelayMs is a
// retry-after-cap failure — surfaced as quota_exceeded, never retried.
func TestCCRetryAfterCapIsFatal(t *testing.T) {
	a, waits := fastAdapter(t)
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		st := ccStatus(429, `{"error":"slow down"}`)
		st.headers = http.Header{"Retry-After": {"300"}}
		return st, nil
	}}
	_, err := a.Drive(context.Background(), up, ccInput("m", nil, ""))
	var ee *ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
	if up.count() != 1 {
		t.Fatalf("requests = %d, want 1 (no retry past the cap)", up.count())
	}
	if ee.Code != "quota_exceeded" || ee.Retryable {
		t.Fatalf("ee = %+v", ee)
	}
	if !strings.Contains(ee.Message, "Retry-After delay exceeds max retry delay") {
		t.Fatalf("message = %q", ee.Message)
	}
	if len(*waits) != 0 {
		t.Fatalf("capped wait must not sleep: %v", *waits)
	}
}

func TestCCWindowLimitIsFatal(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		return ccStatus(429, `{"error":{"code":"RATE_LIMITED","message":"usage limit for your plan (5-hour)","rateLimit":{"window":"fiveHour"}}}`), nil
	}}
	_, err := a.Drive(context.Background(), up, ccInput("m", nil, ""))
	var ee *ExecError
	if !errors.As(err, &ee) || ee.Code != "quota_exceeded" || ee.Retryable {
		t.Fatalf("err = %v", err)
	}
	if up.count() != 1 {
		t.Fatalf("window limit retried: %d", up.count())
	}
}

func TestCCFatal400NoRetry(t *testing.T) {
	a, _ := fastAdapter(t)
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		return ccStatus(400, `{"error":{"message":"bad request"}}`), nil
	}}
	_, err := a.Drive(context.Background(), up, ccInput("m", nil, ""))
	var ee *ExecError
	if !errors.As(err, &ee) || ee.Code != "invalid_request" || ee.HTTPStatus != 400 {
		t.Fatalf("err = %v", err)
	}
	if up.count() != 1 {
		t.Fatalf("400 retried: %d", up.count())
	}
}

func TestCCTruncatedStreamRetried(t *testing.T) {
	a, _ := fastAdapter(t)
	call := 0
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		call++
		if call == 1 {
			// clean EOF before any content or finish event (truncated open)
			return &ccFakeStream{status: 200, chunks: [][]byte{[]byte(": keep-alive\n\n")}}, nil
		}
		return ccOK(
			`{"choices":[{"index":0,"delta":{"content":"full"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		), nil
	}}
	doc := driveCollect(t, a, up, ccInput("m", nil, ""))
	if up.count() != 2 {
		t.Fatalf("requests = %d", up.count())
	}
	msg := doc["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "full" {
		t.Fatalf("doc = %v", doc)
	}
}

func TestCCMidStreamReadErrorRetried(t *testing.T) {
	a, _ := fastAdapter(t)
	call := 0
	up := &ccFakeUpstream{serve: func(_ int, req upstream.Request) (upstream.Stream, error) {
		call++
		if call == 1 {
			return &ccFakeStream{status: 200, chunks: [][]byte{
				[]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n"),
			}, err: errors.New("connection reset")}, nil
		}
		return ccOK(
			`{"choices":[{"index":0,"delta":{"content":"ok"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		), nil
	}}
	// The dying attempt already emitted a content part: the reference gates
	// retries on attemptEmitted==false, so this surfaces instead of replaying.
	_, err := a.Drive(context.Background(), up, ccInput("m", nil, ""))
	var ee *ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
	if up.count() != 1 {
		t.Fatalf("emitted attempt retried: %d requests", up.count())
	}
	if !ee.Retryable {
		t.Fatalf("network failure not retryable: %+v", ee)
	}
}
