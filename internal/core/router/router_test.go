package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ---------------------------------------------------------------------------
// fakes
// ---------------------------------------------------------------------------

// scriptedCaller answers host.model.* calls from per-method queues.
// Requests are recorded for assertions (decoded wire structs).
type scriptedCaller struct {
	mu     sync.Mutex
	byMeth map[string][]scriptedResult
	seen   []seenCall
}

type scriptedResult struct {
	result any // marshaled to json.RawMessage
	err    error
}

type seenCall struct {
	method  string
	payload json.RawMessage
}

func (c *scriptedCaller) call(method string, payload any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, _ := json.Marshal(payload)
	c.seen = append(c.seen, seenCall{method: method, payload: raw})
	q := c.byMeth[method]
	if len(q) == 0 {
		return nil, fmt.Errorf("scriptedCaller: no result queued for %s", method)
	}
	res := q[0]
	c.byMeth[method] = q[1:]
	if res.err != nil {
		return nil, res.err
	}
	out, err := json.Marshal(res.result)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *scriptedCaller) callsTo(method string) []json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []json.RawMessage
	for _, s := range c.seen {
		if s.method == method {
			out = append(out, s.payload)
		}
	}
	return out
}

func (c *scriptedCaller) count(method string) int { return len(c.callsTo(method)) }

// hostErr builds a host-side failure envelope error.
func hostErr(status int, msg string) *upstream.HostError {
	return &upstream.HostError{
		Method: upstream.MethodHostModelExecute, Code: "host_call_failed",
		Message: msg, HTTPStatus: status,
	}
}

// staticDeps implements executor.Deps over a fixed config.
type staticDeps struct{ cfg config.Config }

func (d staticDeps) Instance(id string) *config.Instance { return d.cfg.Instances[id] }
func (d staticDeps) ConfigError() string                 { return "" }
func (d staticDeps) Classify(_, _, _ string) auth.Trust  { return auth.TrustSigned }

// checkBindingOK always resolves inst-a (the instance virtual models are
// published under in tests).
func checkBindingOK(instID string) func(executor.ExecRequest) (*config.Instance, error) {
	return func(executor.ExecRequest) (*config.Instance, error) {
		return &config.Instance{ID: instID}, nil
	}
}

// sink records emitted payloads + close message.
type sink struct {
	mu       sync.Mutex
	payloads []string
	closed   bool
	message  string
}

func (s *sink) Emit(_ string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payloads = append(s.payloads, string(payload))
	return nil
}

func (s *sink) Close(_, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.message = msg
}

func (s *sink) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// snapshot returns the emitted payloads + close state under the lock.
func (s *sink) snapshot() (payloads []string, closed bool, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.payloads...), s.closed, s.message
}

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

func testRouting() config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"coding-auto": {
				Alias: "coding-auto", Enabled: true,
				Targets: []config.RouteTarget{
					{Model: "prov-b/m2", Reasoning: "low", Enabled: true},
					{Model: "prov-a/m1", Enabled: true},
				},
			},
			"disabled-alias": {
				Alias: "disabled-alias", Enabled: false,
				Targets: []config.RouteTarget{{Model: "prov-a/m1", Enabled: true}},
			},
		},
	}
}

func testDeps() staticDeps {
	return staticDeps{cfg: config.Config{Instances: map[string]*config.Instance{
		"inst-a": {ID: "inst-a"},
		"prov-a": {ID: "prov-a"},
		"prov-b": {ID: "prov-b"},
	}}}
}

func smartReq(model string) executor.ExecRequest {
	return executor.ExecRequest{
		AuthID: "auth-1", Model: model,
		Payload:        []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`),
		AuthAttributes: map[string]string{"instance": "inst-a"},
		HostCallbackID: "cb-1",
	}
}

func newRouter(t *testing.T, c *scriptedCaller) *Router {
	t.Helper()
	return New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Logf:         func(string, string, ...any) {},
	})
}

func okExecResponse(body string) scriptedResult {
	return scriptedResult{result: hostModelExecResponse{
		StatusCode: 200,
		Headers:    http.Header{"Content-Type": []string{"application/json"}},
		Body:       []byte(body),
	}}
}

// ---------------------------------------------------------------------------
// resolve / dispatch
// ---------------------------------------------------------------------------

func TestNonVirtualModelNotHandled(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := newRouter(t, c)
	_, handled, err := r.Execute(context.Background(), smartReq("inst-a/m1"), testRouting(), testDeps())
	if handled || err != nil {
		t.Fatalf("real model must not be handled: handled=%v err=%v", handled, err)
	}
	if len(c.seen) != 0 {
		t.Fatalf("no host calls expected")
	}
}

func TestUnknownAliasNotFound(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := newRouter(t, c)
	_, handled, err := r.Execute(context.Background(), smartReq("inst-a/smart/nope"), testRouting(), testDeps())
	if !handled {
		t.Fatalf("smart alias must be handled")
	}
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "model_not_found" || se.HTTPStatus != 404 {
		t.Fatalf("want model_not_found/404, got %v", err)
	}
}

func TestDisabledRoutingAndAlias(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := newRouter(t, c)
	off := testRouting()
	off.Enabled = false
	if _, _, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), off, testDeps()); err == nil {
		t.Fatalf("disabled routing must fail")
	}
	if _, _, err := r.Execute(context.Background(), smartReq("inst-a/smart/disabled-alias"), testRouting(), testDeps()); err == nil {
		t.Fatalf("disabled alias must fail")
	}
}

func TestBindingFailurePropagates(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := New(Options{
		CallerFor: func() upstream.Caller { return c.call },
		CheckBinding: func(executor.ExecRequest) (*config.Instance, error) {
			return nil, &executor.StatusError{Code: "invalid_credential", HTTPStatus: 403, Message: "nope"}
		},
	})
	_, handled, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	var se *executor.StatusError
	if !handled || !errors.As(err, &se) || se.Code != "invalid_credential" {
		t.Fatalf("binding error must surface: handled=%v err=%v", handled, err)
	}
}

func TestModelInstanceMismatch(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := newRouter(t, c)
	// prov-a is a configured instance -> its prefix on a credential bound
	// to inst-a is a hard mismatch, even on a virtual remainder.
	_, _, err := r.Execute(context.Background(), smartReq("prov-a/smart/coding-auto"), testRouting(), testDeps())
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "model_instance_mismatch" {
		t.Fatalf("want model_instance_mismatch, got %v", err)
	}
	// Unknown prefixes stay tolerated.
	c.byMeth[upstream.MethodHostModelExecute] = []scriptedResult{okExecResponse(`{"model":"prov-a/m1"}`)}
	_, handled, err := r.Execute(context.Background(), smartReq("unknown-x/smart/coding-auto"), testRouting(), testDeps())
	if !handled || err != nil {
		t.Fatalf("unknown prefix should resolve via bound instance: %v", err)
	}
}

// ---------------------------------------------------------------------------
// non-streaming fallback
// ---------------------------------------------------------------------------

func TestExecuteSuccess(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"prov-b/m2","choices":[]}`)},
	}}
	r := newRouter(t, c)
	resp, handled, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	if !handled || err != nil {
		t.Fatalf("execute: handled=%v err=%v", handled, err)
	}
	if !strings.Contains(string(resp.Payload), `"model":"inst-a/smart/coding-auto"`) {
		t.Fatalf("response model must be the public alias: %s", resp.Payload)
	}
	// Wire request checks: snake_case fields, target model, reasoning,
	// host_callback_id echoed, stream=false.
	reqs := c.callsTo(upstream.MethodHostModelExecute)
	if len(reqs) != 1 {
		t.Fatalf("want 1 host.model.execute, got %d", len(reqs))
	}
	var wr hostModelExecRequest
	if err := json.Unmarshal(reqs[0], &wr); err != nil {
		t.Fatalf("decode wire request: %v", err)
	}
	if wr.Model != "prov-b/m2" || wr.Stream || wr.HostCallbackID != "cb-1" ||
		wr.EntryProtocol != OpenAIProto || wr.ExitProtocol != OpenAIProto {
		t.Fatalf("wire request: %+v", wr)
	}
	var body map[string]any
	if err := json.Unmarshal(wr.Body, &body); err != nil {
		t.Fatalf("wire body: %v", err)
	}
	if body["model"] != "prov-b/m2" || body["reasoning_effort"] != "low" || body["stream"] != false {
		t.Fatalf("rewritten body: %v", body)
	}
}

func TestExecute429FallsBackAndCoolsDown(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota exceeded")},
			okExecResponse(`{"model":"prov-a/m1"}`),
			okExecResponse(`{"model":"prov-a/m1"}`),
		},
	}}
	r := newRouter(t, c)
	resp, _, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	if err != nil {
		t.Fatalf("fallback should succeed: %v", err)
	}
	if !strings.Contains(string(resp.Payload), `"model":"inst-a/smart/coding-auto"`) {
		t.Fatalf("response: %s", resp.Payload)
	}
	if downs := r.Cooldowns(); downs["prov-b/m2"].IsZero() {
		t.Fatalf("prov-b/m2 must be in cooldown: %v", downs)
	}
	// Second call skips the cooled target entirely: prov-b/m2 sees no
	// further execute (total = 2 from call one + 1 retry on prov-a/m1).
	resp2, _, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	if err != nil {
		t.Fatalf("second call should hit prov-a/m1: %v", err)
	}
	_ = resp2
	if got := c.count(upstream.MethodHostModelExecute); got != 3 {
		t.Fatalf("cooled target must be skipped: total executes=%d", got)
	}
}

func TestExecuteFatal4xxStops(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(400, "bad request")},
			okExecResponse(`{"model":"prov-a/m1"}`),
		},
	}}
	r := newRouter(t, c)
	_, _, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	var se *executor.StatusError
	if !errors.As(err, &se) || se.HTTPStatus != 400 {
		t.Fatalf("fatal 4xx must surface immediately: %v", err)
	}
	if got := c.count(upstream.MethodHostModelExecute); got != 1 {
		t.Fatalf("no fallback on fatal: executes=%d", got)
	}
}

func TestExecuteAllDown503(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota")},
			{err: hostErr(503, "down")},
		},
	}}
	r := newRouter(t, c)
	_, _, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "all_targets_unavailable" || se.HTTPStatus != 503 || !se.Retryable {
		t.Fatalf("want all_targets_unavailable/503/retryable, got %+v", se)
	}
	if len(r.Cooldowns()) != 2 {
		t.Fatalf("both targets should be cooled: %v", r.Cooldowns())
	}
	// Immediate retry: everything cooled -> zero further host calls.
	_, _, err = r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	if err == nil {
		t.Fatalf("cooled alias must still fail")
	}
	if got := c.count(upstream.MethodHostModelExecute); got != 2 {
		t.Fatalf("cooldown must skip host calls: %d", got)
	}
}

func TestExecuteNon2xxEnvelopeResult(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{result: hostModelExecResponse{StatusCode: 429, Body: []byte(`{"error":"rl"}`)}},
			okExecResponse(`{"model":"prov-a/m1"}`),
		},
	}}
	r := newRouter(t, c)
	_, _, err := r.Execute(context.Background(), smartReq("inst-a/smart/coding-auto"), testRouting(), testDeps())
	if err != nil {
		t.Fatalf("non-2xx status_code must fall back: %v", err)
	}
	if !r.downed("prov-b/m2") {
		t.Fatalf("target should be cooled")
	}
}

// ---------------------------------------------------------------------------
// streaming
// ---------------------------------------------------------------------------

func streamOpen(id string) scriptedResult {
	return scriptedResult{result: hostModelStreamResponse{
		StatusCode: 200, StreamID: id,
		Headers: http.Header{"Content-Type": []string{"text/event-stream"}},
	}}
}

func TestStreamSuccess(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"prov-b/m2","choices":[{"delta":{"content":"a"}}]}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`[DONE]`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	headers, handled, err := r.ExecuteStream(context.Background(), smartReq("inst-a/smart/coding-auto"), "client-s1", sk, testRouting(), testDeps())
	if !handled || err != nil {
		t.Fatalf("stream: handled=%v err=%v", handled, err)
	}
	if ct := headers.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("headers: %v", headers)
	}
	waitFor(t, sk.isClosed, "pump close")
	if c.count(upstream.MethodHostModelStreamClose) != 1 {
		t.Fatalf("host model stream must be closed")
	}
	payloads, _, message := sk.snapshot()
	if len(payloads) != 2 || !strings.Contains(payloads[0], `"model":"inst-a/smart/coding-auto"`) || payloads[1] != "[DONE]" {
		t.Fatalf("payloads: %v", payloads)
	}
	if message != "" {
		t.Fatalf("clean close expected, got %q", message)
	}
}

func TestStreamOpenFallback(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {
			{err: hostErr(429, "quota")},
			streamOpen("hs-2"),
		},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"prov-a/m1"}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	_, _, err := r.ExecuteStream(context.Background(), smartReq("inst-a/smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	if err != nil {
		t.Fatalf("open fallback should succeed: %v", err)
	}
	if !r.downed("prov-b/m2") {
		t.Fatalf("failed target must be cooled")
	}
	waitFor(t, sk.isClosed, "pump close")
}

func TestStreamFirstChunkErrorFallsBack(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1"), streamOpen("hs-2")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Error: "upstream blew up", Done: true}},
			{result: hostModelStreamReadResponse{Payload: []byte(`{"x":1}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	_, _, err := r.ExecuteStream(context.Background(), smartReq("inst-a/smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	if err != nil {
		t.Fatalf("first-chunk failure must fall back: %v", err)
	}
	waitFor(t, sk.isClosed, "pump close")
	// hs-1 was closed before the retry; hs-2's pump closes it on exit.
	if c.count(upstream.MethodHostModelStreamClose) < 2 {
		t.Fatalf("both host streams must close, got %d", c.count(upstream.MethodHostModelStreamClose))
	}
	payloads, _, _ := sk.snapshot()
	if len(payloads) != 1 || !strings.Contains(payloads[0], `"x":1`) {
		t.Fatalf("payloads: %v", payloads)
	}
}

func TestStreamPostCommitErrorClosesWithError(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"prov-b/m2"}`)}},
			{result: hostModelStreamReadResponse{Error: "midstream boom", Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	_, _, err := r.ExecuteStream(context.Background(), smartReq("inst-a/smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFor(t, sk.isClosed, "pump close")
	// One real chunk + one synthesized error doc; close carries the error.
	payloads, _, message := sk.snapshot()
	if len(payloads) != 2 || !strings.Contains(payloads[1], `"error"`) {
		t.Fatalf("payloads: %v", payloads)
	}
	if !strings.Contains(message, "midstream boom") {
		t.Fatalf("close message: %q", message)
	}
}

func TestStreamAllDown(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {
			{err: hostErr(429, "q")}, {err: hostErr(500, "x")},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	_, handled, err := r.ExecuteStream(context.Background(), smartReq("inst-a/smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	var se *executor.StatusError
	if !handled || !errors.As(err, &se) || se.Code != "all_targets_unavailable" {
		t.Fatalf("want all_targets_unavailable: %v", err)
	}
	if payloads, closed, _ := sk.snapshot(); closed || len(payloads) > 0 {
		t.Fatalf("client stream must not be touched when routing fails")
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
