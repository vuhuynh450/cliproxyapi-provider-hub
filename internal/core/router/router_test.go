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
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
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
	_, handled, err := r.Execute(context.Background(), smartReq("smart/nope"), testRouting(), testDeps())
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
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), off, testDeps()); err == nil {
		t.Fatalf("disabled routing must fail")
	}
	if _, _, err := r.Execute(context.Background(), smartReq("smart/disabled-alias"), testRouting(), testDeps()); err == nil {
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
	_, handled, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
	var se *executor.StatusError
	if !handled || !errors.As(err, &se) || se.Code != "invalid_credential" {
		t.Fatalf("binding error must surface: handled=%v err=%v", handled, err)
	}
}

// TestQualifiedSmartIDNotVirtual pins the canonical-only contract: a
// "<prefix>/smart/<alias>" id is no longer virtual — the router does not
// handle it, it never performs a host.model.execute call, and instance-
// prefix checks stay the executor's job (executor.Prepare re-checks the
// bound instance against the model prefix on its own path).
func TestQualifiedSmartIDNotVirtual(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := newRouter(t, c)
	for _, model := range []string{
		"inst-a/smart/coding-auto",
		"prov-a/smart/coding-auto",
		"unknown-x/smart/coding-auto",
		// commandcode/smart/x is a REAL upstream model shape — never a
		// virtual alias.
		"commandcode/smart/x",
	} {
		_, handled, err := r.Execute(context.Background(), smartReq(model), testRouting(), testDeps())
		if handled || err != nil {
			t.Fatalf("%s must not be handled as virtual: handled=%v err=%v", model, handled, err)
		}
	}
	if len(c.seen) != 0 {
		t.Fatalf("qualified smart ids must not reach the host model API: %v", c.seen)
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
	resp, handled, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
	if !handled || err != nil {
		t.Fatalf("execute: handled=%v err=%v", handled, err)
	}
	if !strings.Contains(string(resp.Payload), `"model":"smart/coding-auto"`) {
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
	resp, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
	if err != nil {
		t.Fatalf("fallback should succeed: %v", err)
	}
	if !strings.Contains(string(resp.Payload), `"model":"smart/coding-auto"`) {
		t.Fatalf("response: %s", resp.Payload)
	}
	if st, ok := r.TargetStates()["prov-b/m2"]; !ok || st.Until.IsZero() {
		t.Fatalf("prov-b/m2 must be in cooldown: %v", r.TargetStates())
	}
	// Second call skips the cooled target entirely: prov-b/m2 sees no
	// further execute (total = 2 from call one + 1 retry on prov-a/m1).
	resp2, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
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
	_, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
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
	_, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "all_targets_unavailable" || se.HTTPStatus != 503 || !se.Retryable {
		t.Fatalf("want all_targets_unavailable/503/retryable, got %+v", se)
	}
	if len(r.TargetStates()) != 2 {
		t.Fatalf("both targets should be cooled: %v", r.TargetStates())
	}
	// Immediate retry: everything cooled -> zero further host calls.
	_, _, err = r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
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
	_, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
	if err != nil {
		t.Fatalf("non-2xx status_code must fall back: %v", err)
	}
	if !downed(r, "prov-b/m2") {
		t.Fatalf("target should be cooled")
	}
}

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
	headers, handled, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "client-s1", sk, testRouting(), testDeps())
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
	if len(payloads) != 2 || !strings.Contains(payloads[0], `"model":"smart/coding-auto"`) || payloads[1] != "[DONE]" {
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
	_, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	if err != nil {
		t.Fatalf("open fallback should succeed: %v", err)
	}
	if !downed(r, "prov-b/m2") {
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
	_, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, testRouting(), testDeps())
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
	_, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, testRouting(), testDeps())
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
	_, handled, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	var se *executor.StatusError
	if !handled || !errors.As(err, &se) || se.Code != "all_targets_unavailable" {
		t.Fatalf("want all_targets_unavailable: %v", err)
	}
	if payloads, closed, _ := sk.snapshot(); closed || len(payloads) > 0 {
		t.Fatalf("client stream must not be touched when routing fails")
	}
}

// ---------------------------------------------------------------------------
// Phase 2: provider-keyed cooldowns, backoff, half-open, quota gate
// ---------------------------------------------------------------------------

// forcedRouting pins target 1 to provider "xai" and reuses the same model
// id under a second provider — same model id, different health records.
func forcedRouting() config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"forced": {
				Alias: "forced", Enabled: true,
				Targets: []config.RouteTarget{
					{Model: "shared/m1", Provider: "xai", Enabled: true},
					{Model: "shared/m1", Provider: "grok", Enabled: true},
				},
			},
		},
	}
}

func TestForcedProviderOnWire(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"shared/m1"}`)},
	}}
	r := newRouter(t, c)
	_, _, err := r.Execute(context.Background(), smartReq("smart/forced"), forcedRouting(), testDeps())
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	reqs := c.callsTo(upstream.MethodHostModelExecute)
	var wr hostModelExecRequest
	if err := json.Unmarshal(reqs[0], &wr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if wr.ForcedProvider != "xai" {
		t.Fatalf("forced_provider must ride the wire: %+v", wr)
	}
}

func TestProviderKeyedCooldownsAreIndependent(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota")},
			okExecResponse(`{"model":"shared/m1"}`),
			okExecResponse(`{"model":"shared/m1"}`),
		},
	}}
	r := newRouter(t, c)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/forced"), forcedRouting(), testDeps()); err != nil {
		t.Fatalf("fallback: %v", err)
	}
	states := r.TargetStates()
	if !downed(r, "xai\x00shared/m1") {
		t.Fatalf("xai|shared/m1 must be cooled: %v", states)
	}
	if _, ok := states["grok\x00shared/m1"]; ok {
		t.Fatalf("grok|shared/m1 must stay healthy: %v", states)
	}
	// Second request: xai target skipped, grok target still serves.
	if _, _, err := r.Execute(context.Background(), smartReq("smart/forced"), forcedRouting(), testDeps()); err != nil {
		t.Fatalf("second execute: %v", err)
	}
	reqs := c.callsTo(upstream.MethodHostModelExecute)
	var wr hostModelExecRequest
	if err := json.Unmarshal(reqs[2], &wr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if wr.ForcedProvider != "grok" {
		t.Fatalf("second call must route to grok: %+v", wr)
	}
}

func TestBackoffSteps(t *testing.T) {
	want := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second, 300 * time.Second, 300 * time.Second}
	for i, w := range want {
		if got := backoff(i + 1); got != w {
			t.Fatalf("backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestHalfOpenSingleFlight(t *testing.T) {
	clock := &fakeClock{now: time.Now()}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Now:          clock.Now,
	})
	target := config.RouteTarget{Model: "prov-a/m1", Enabled: true}
	// Cool the target, then expire the cooldown.
	r.markDown(keyOf(target), &targetError{status: 503, err: errors.New("x")})
	clock.Advance(31 * time.Second)
	// First admission past expiry claims the probe slot.
	ok, probe := r.admit("a", target, testDeps())
	if !ok || !probe {
		t.Fatalf("first admit must be the probe: ok=%v probe=%v", ok, probe)
	}
	// Concurrent admissions treat the target as still down.
	for i := 0; i < 3; i++ {
		if ok, probe := r.admit("a", target, testDeps()); ok || probe {
			t.Fatalf("admit %d must not pass while probing", i)
		}
	}
	// Probe failure applies the NEXT backoff step (failures=2 -> 60s).
	before := clock.Now()
	r.settle("a", keyOf(target), true, &targetError{status: 503, err: errors.New("still down")})
	st := r.TargetStates()[keyOf(target)]
	if got := st.Until.Sub(before); got < 59*time.Second || got > 61*time.Second {
		t.Fatalf("second failure must back off ~60s, got %v", got)
	}
	// Expire again; this time the probe succeeds and clears the record.
	clock.Advance(61 * time.Second)
	ok, probe = r.admit("a", target, testDeps())
	if !ok || !probe {
		t.Fatalf("admit after second expiry: ok=%v probe=%v", ok, probe)
	}
	r.settle("a", keyOf(target), true, nil)
	if _, ok := r.TargetStates()[keyOf(target)]; ok {
		t.Fatalf("successful probe must clear the record")
	}
	// Healthy again: plain admission, no probe flag.
	ok, probe = r.admit("a", target, testDeps())
	if !ok || probe {
		t.Fatalf("healthy target must admit without probe: ok=%v probe=%v", ok, probe)
	}
}

func TestRetryAfterHeaderRaisesCooldown(t *testing.T) {
	clock := &fakeClock{now: time.Now()}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{result: hostModelExecResponse{
				StatusCode: 429,
				Headers:    http.Header{"Retry-After": []string{"120"}},
				Body:       []byte(`{"error":"rl"}`),
			}},
			okExecResponse(`{"model":"prov-a/m1"}`),
		},
	}}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Now:          clock.Now,
	})
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	st := r.TargetStates()["prov-b/m2"]
	if got := st.Until.Sub(clock.Now()); got < 119*time.Second || got > 121*time.Second {
		t.Fatalf("Retry-After 120 must raise the cooldown to ~120s, got %v", got)
	}
}

func TestContextCanceledNoCooldown(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(0, "context canceled")},
			okExecResponse(`{"model":"prov-a/m1"}`),
		},
	}}
	r := newRouter(t, c)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("cancel must fall back: %v", err)
	}
	if _, ok := r.TargetStates()["prov-b/m2"]; ok {
		t.Fatalf("context canceled must not penalize the target: %v", r.TargetStates())
	}
}

func TestEntryProtocolFromFormat(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"prov-b/m2"}`)},
	}}
	r := newRouter(t, c)
	req := smartReq("smart/coding-auto")
	req.Format = "gemini"
	if _, _, err := r.Execute(context.Background(), req, testRouting(), testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	var wr hostModelExecRequest
	_ = json.Unmarshal(c.callsTo(upstream.MethodHostModelExecute)[0], &wr)
	if wr.EntryProtocol != "gemini" {
		t.Fatalf("entry_protocol must follow Format: %+v", wr)
	}
	// SourceFormat is the fallback when Format is empty.
	req2 := smartReq("smart/coding-auto")
	req2.SourceFormat = "claude"
	c.byMeth[upstream.MethodHostModelExecute] = []scriptedResult{okExecResponse(`{"model":"prov-b/m2"}`)}
	if _, _, err := r.Execute(context.Background(), req2, testRouting(), testDeps()); err != nil {
		t.Fatalf("execute 2: %v", err)
	}
	_ = json.Unmarshal(c.callsTo(upstream.MethodHostModelExecute)[1], &wr)
	if wr.EntryProtocol != "claude" {
		t.Fatalf("entry_protocol must follow SourceFormat: %+v", wr)
	}
}

func TestQuotaGateHoldsUntilRetry(t *testing.T) {
	clock := &fakeClock{now: time.Now()}
	var authCalls int
	var auths []auth.FileEntry
	retryAt := clock.now.Add(120 * time.Second)
	auths = []auth.FileEntry{
		{Name: "provider-hub-prov-b-0123456789.json", Provider: "provider-hub", Unavailable: true, NextRetryAfter: retryAt},
	}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota")},
			okExecResponse(`{"model":"prov-a/m1"}`),
			okExecResponse(`{"model":"prov-a/m1"}`),
			okExecResponse(`{"model":"prov-a/m1"}`),
			okExecResponse(`{"model":"prov-b/m2"}`),
		},
	}}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Now:          clock.Now,
		AuthList: func() ([]auth.FileEntry, error) {
			authCalls++
			return auths, nil
		},
	})
	// Failure 1: prov-b/m2 cooled 30s, prov-a/m1 serves.
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("execute 1: %v", err)
	}
	// Cooldown expired; every candidate auth is still unavailable until
	// +120s -> the gate extends the hold instead of spending a probe.
	clock.Advance(31 * time.Second)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("execute 2: %v", err)
	}
	if authCalls != 1 {
		t.Fatalf("one auth.list refresh expected, got %d", authCalls)
	}
	if c.count(upstream.MethodHostModelExecute) != 3 {
		t.Fatalf("prov-b/m2 must not be probed while quota-held: %d", c.count(upstream.MethodHostModelExecute))
	}
	st := r.TargetStates()["prov-b/m2"]
	if got := st.Until.Sub(clock.Now()); got < 89*time.Second || got > 91*time.Second {
		t.Fatalf("hold must extend to next_retry_after (~89s remaining), got %v", got)
	}
	// A second evaluation inside the 5s window reuses the snapshot.
	clock.Advance(2 * time.Second)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("execute 3: %v", err)
	}
	if authCalls != 1 {
		t.Fatalf("min-interval must suppress the refresh, got %d calls", authCalls)
	}
	// Past next_retry_after + refresh window: auths recover -> probe runs.
	clock.Advance(95 * time.Second)
	auths = []auth.FileEntry{
		{Name: "provider-hub-prov-b-0123456789.json", Provider: "provider-hub"},
	}
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("execute 4: %v", err)
	}
	reqs := c.callsTo(upstream.MethodHostModelExecute)
	var wr hostModelExecRequest
	_ = json.Unmarshal(reqs[len(reqs)-1], &wr)
	if wr.Model != "prov-b/m2" {
		t.Fatalf("after recovery the probe must run against prov-b/m2: %+v", wr)
	}
	if _, ok := r.TargetStates()["prov-b/m2"]; ok {
		t.Fatalf("successful probe must clear the record")
	}
}

func TestQuotaGateAuthListFailureOpens(t *testing.T) {
	clock := &fakeClock{now: time.Now()}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(503, "down")},
			okExecResponse(`{"model":"prov-a/m1"}`),
			okExecResponse(`{"model":"prov-b/m2"}`),
		},
	}}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Now:          clock.Now,
		AuthList:     func() ([]auth.FileEntry, error) { return nil, errors.New("auth.list down") },
	})
	// Execute 1: prov-b/m2 cools down, prov-a/m1 serves.
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("execute 1: %v", err)
	}
	clock.Advance(31 * time.Second)
	// Auth list errors fail OPEN: the probe still runs.
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("auth.list failure must not pin the target: %v", err)
	}
}

func TestPruneDropsStaleCooldowns(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := newRouter(t, c)
	r.markDown("prov-b/m2", &targetError{status: 503, err: errors.New("x")})
	r.markDown("gone/m9", &targetError{status: 503, err: errors.New("x")})
	// testRouting keeps prov-b/m2 as an enabled target; gone/m9 is stale.
	r.Prune(testRouting())
	if !downed(r, "prov-b/m2") {
		t.Fatalf("enabled target cooldown must survive prune")
	}
	if _, ok := r.TargetStates()["gone/m9"]; ok {
		t.Fatalf("stale key must be pruned")
	}
}

// ---------------------------------------------------------------------------
// Phase 2: stream classification
// ---------------------------------------------------------------------------

func TestStreamFirstChunkErrorDocFallsBack(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1"), streamOpen("hs-2")},
		upstream.MethodHostModelStreamRead: {
			// First chunk IS an upstream error document (provider answered
			// 200, then emitted the failure inside the stream).
			{result: hostModelStreamReadResponse{Payload: []byte(`{"error":{"message":"insufficient_quota: x"}}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"prov-a/m1","marker":"second"}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	_, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	if err != nil {
		t.Fatalf("error-doc first chunk must fall back: %v", err)
	}
	if !downed(r, "prov-b/m2") {
		t.Fatalf("error-doc target must be cooled")
	}
	waitFor(t, func() bool { return c.count(upstream.MethodHostModelStreamClose) >= 2 }, "both host streams close")
	payloads, _, _ := sk.snapshot()
	// The committed payload is target 2's chunk (model rewritten to the
	// public alias; the marker proves it came from the second target).
	if len(payloads) != 1 || !strings.Contains(payloads[0], `"marker":"second"`) {
		t.Fatalf("payloads: %v", payloads)
	}
	// The error-doc message classifies as quota -> 429 in history.
	var found bool
	for _, ev := range r.Recent(16) {
		if ev.Event == "fallback" && ev.Status == "429" {
			found = true
		}
	}
	if !found {
		t.Fatalf("quota error-doc must classify as 429: %v", r.Recent(16))
	}
}

func TestStreamFirstReadEmptyDoneFallsBack(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1"), streamOpen("hs-2")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Done: true}}, // ended pre-content
			{result: hostModelStreamReadResponse{Payload: []byte(`{"x":1}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, testRouting(), testDeps()); err != nil {
		t.Fatalf("empty done must fall back: %v", err)
	}
	waitFor(t, sk.isClosed, "pump close")
	payloads, _, _ := sk.snapshot()
	if len(payloads) != 1 || !strings.Contains(payloads[0], `"x":1`) {
		t.Fatalf("payloads: %v", payloads)
	}
}

func TestStreamQuotaStringFallback429(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1"), streamOpen("hs-2")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Error: "Rate limit reached for model", Done: true}},
			{result: hostModelStreamReadResponse{Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	_, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, testRouting(), testDeps())
	// Second target also ends immediately -> all_targets_unavailable, but
	// the quota string must have classified the first failure as 429.
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "all_targets_unavailable" {
		t.Fatalf("want exhaustion, got %v", err)
	}
	var found bool
	for _, ev := range r.Recent(16) {
		if ev.Event == "fallback" && ev.Status == "429" && ev.Target == "prov-b/m2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("quota phrase must classify as 429: %v", r.Recent(16))
	}
}

func TestStatusAndHistorySurface(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota")},
			okExecResponse(`{"model":"prov-a/m1"}`),
		},
	}}
	r := newRouter(t, c)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	status := Status(testRouting(), r)
	if len(status) == 0 {
		t.Fatalf("status must list aliases")
	}
	var entry map[string]any
	for _, a := range status {
		if a["alias"] == "coding-auto" {
			for _, te := range a["targets"].([]map[string]any) {
				if te["model"] == "prov-b/m2" {
					entry = te
				}
			}
		}
	}
	if entry == nil || entry["cooldown_until"] == "" || entry["failures"] != 1 {
		t.Fatalf("status entry must show cooldown + failures: %v", entry)
	}
	if len(r.Recent(8)) == 0 {
		t.Fatalf("history must record route events")
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// downed reports whether the target currently has a cooldown record with
// a deadline in the future (or a probe in flight).
func downed(r *Router, key string) bool {
	st, ok := r.TargetStates()[key]
	return ok && (st.Probing || time.Now().Before(st.Until))
}

// controllable clock for cooldown tests.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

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

// TestExecuteCanonicalAliasSuccess: a canonical "smart/<alias>" request
// resolves through the router — the target is rewritten, while the
// response echoes the exact public id the client sent.
func TestExecuteCanonicalAliasSuccess(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"prov-b/m2","choices":[]}`)},
	}}
	r := newRouter(t, c)
	resp, handled, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), testRouting(), testDeps())
	if !handled || err != nil {
		t.Fatalf("execute: handled=%v err=%v", handled, err)
	}
	if !strings.Contains(string(resp.Payload), `"model":"smart/coding-auto"`) {
		t.Fatalf("response model must echo the canonical public id: %s", resp.Payload)
	}
	reqs := c.callsTo(upstream.MethodHostModelExecute)
	if len(reqs) != 1 {
		t.Fatalf("want 1 host.model.execute, got %d", len(reqs))
	}
	var wr hostModelExecRequest
	if err := json.Unmarshal(reqs[0], &wr); err != nil {
		t.Fatalf("decode wire request: %v", err)
	}
	if wr.Model != "prov-b/m2" || wr.Stream || wr.HostCallbackID != "cb-1" {
		t.Fatalf("wire request: %+v", wr)
	}
	var body map[string]any
	if err := json.Unmarshal(wr.Body, &body); err != nil {
		t.Fatalf("wire body: %v", err)
	}
	if body["model"] != "prov-b/m2" || body["reasoning_effort"] != "low" {
		t.Fatalf("rewritten body: %v", body)
	}
}

// TestStreamCanonicalAliasSuccess: the canonical alias streams through
// the same target and every chunk echoes "smart/<alias>".
func TestStreamCanonicalAliasSuccess(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-canon")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"prov-b/m2","choices":[{"delta":{"content":"a"}}]}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`[DONE]`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newRouter(t, c)
	headers, handled, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "client-canon", sk, testRouting(), testDeps())
	if !handled || err != nil {
		t.Fatalf("stream: handled=%v err=%v", handled, err)
	}
	if ct := headers.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("headers: %v", headers)
	}
	waitFor(t, sk.isClosed, "pump close")
	if c.count(upstream.MethodHostModelStreamClose) != 1 {
		t.Fatal("host model stream must be closed")
	}
	payloads, _, message := sk.snapshot()
	if len(payloads) != 2 || !strings.Contains(payloads[0], `"model":"smart/coding-auto"`) || payloads[1] != "[DONE]" {
		t.Fatalf("payloads: %v", payloads)
	}
	if message != "" {
		t.Fatalf("clean close expected, got %q", message)
	}
}

// ---------------------------------------------------------------------------
// status view: context policy + resolved metadata
// ---------------------------------------------------------------------------

// TestStatusContextPolicy pins the management read-path contract behind
// the routing UI: the stored context policy and the resolved per-target/
// alias metadata must round-trip through Status — a Status that omits
// context_policy renders every saved Adaptive alias as "Legacy" in the UI.
func TestStatusContextPolicy(t *testing.T) {
	cfg := config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"ctx": {
				Alias: "ctx", Enabled: true,
				ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{
					{Model: "swe", Enabled: true},
					{Model: "deep", Enabled: true},
				},
			},
			"legacy": {
				Alias: "legacy", Enabled: true,
				Targets: []config.RouteTarget{
					{Model: "swe", Enabled: true},
				},
			},
		},
	}
	metas := map[string]modelmeta.Meta{
		"swe":  {ContextWindow: 262144, ContextSource: modelmeta.SourceSpec, MaxOutput: 64000, MaxOutputSource: modelmeta.SourceSpec},
		"deep": {ContextWindow: 1000000, ContextSource: modelmeta.SourceSpec, MaxOutput: 32000, MaxOutputSource: modelmeta.SourceSpec},
	}
	r := New(Options{
		CallerFor: func() upstream.Caller { return nil },
		Logf:      func(string, string, ...any) {},
		MetaFor:   func(t config.RouteTarget) modelmeta.Meta { return metas[t.Model] },
	})
	entry := statusEntryFor(t, Status(cfg, r), "ctx")
	if entry["context_policy"] != config.ContextPolicyAdaptive {
		t.Fatalf("policy not surfaced: %v", entry["context_policy"])
	}
	// Adaptive advertises the widest chain window and the smallest
	// output (the same derivation VirtualMeta publishes to /v1/models).
	if entry["context_window"] != int64(1000000) || entry["max_output"] != int64(32000) ||
		entry["context_source"] != "spec" || entry["max_output_source"] != "spec" {
		t.Fatalf("alias aggregate: %v", entry)
	}
	deep := statusTargetFor(t, entry, "deep")
	if deep["context_window"] != int64(1000000) || deep["context_source"] != "spec" {
		t.Fatalf("deep target metadata: %v", deep)
	}
	mods, _ := entry["input_modalities"].([]string)
	if len(mods) != 1 || mods[0] != "text" {
		t.Fatalf("advertised modalities: %v", entry["input_modalities"])
	}
	legacy := statusEntryFor(t, Status(cfg, r), "legacy")
	if legacy["context_policy"] != "" || legacy["context_window"] != int64(0) ||
		legacy["context_source"] != "unknown" {
		t.Fatalf("legacy alias must advertise no policy: %v", legacy)
	}
	if _, ok := legacy["input_modalities"]; ok {
		t.Fatalf("legacy alias must not advertise modalities: %v", legacy["input_modalities"])
	}
}

// TestStatusContextOverrideAndCustom: per-target overrides surface with
// the override source; custom aliases advertise their declared
// window/budget; nil MetaFor falls back to overrides-only and reports
// unknown elsewhere.
func TestStatusContextOverrideAndCustom(t *testing.T) {
	cfg := config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"ctx": {
				Alias: "ctx", Enabled: true,
				ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{
					{Model: "deep", ContextWindow: 123456, MaxOutput: 23456, Enabled: true},
				},
			},
			"manual": {
				Alias: "manual", Enabled: true,
				ContextPolicy: config.ContextPolicyCustom, ContextWindow: 90000, OutputBudget: 8000,
				Targets: []config.RouteTarget{{Model: "swe", Enabled: true}},
			},
		},
	}
	r := newRouter(t, &scriptedCaller{byMeth: map[string][]scriptedResult{}})
	ctx := statusEntryFor(t, Status(cfg, r), "ctx")
	deep := statusTargetFor(t, ctx, "deep")
	if deep["context_window"] != int64(123456) || deep["max_output"] != int64(23456) ||
		deep["context_source"] != "override" || deep["max_output_source"] != "override" {
		t.Fatalf("target override not surfaced: %v", deep)
	}
	manual := statusEntryFor(t, Status(cfg, r), "manual")
	if manual["context_window"] != int64(90000) || manual["max_output"] != int64(8000) ||
		manual["context_source"] != "override" || manual["max_output_source"] != "override" {
		t.Fatalf("custom alias metadata: %v", manual)
	}
	swe := statusTargetFor(t, manual, "swe")
	if swe["context_window"] != int64(0) || swe["context_source"] != "unknown" {
		t.Fatalf("nil MetaFor must report unknown: %v", swe)
	}
}

// statusEntryFor finds one alias entry by name.
func statusEntryFor(t *testing.T, status []map[string]any, alias string) map[string]any {
	t.Helper()
	for _, entry := range status {
		if entry["alias"] == alias {
			return entry
		}
	}
	t.Fatalf("alias %q missing from status: %v", alias, status)
	return nil
}

// statusTargetFor finds one target entry inside an alias entry.
func statusTargetFor(t *testing.T, alias map[string]any, model string) map[string]any {
	t.Helper()
	targets, _ := alias["targets"].([]map[string]any)
	for _, entry := range targets {
		if entry["model"] == model {
			return entry
		}
	}
	t.Fatalf("target %q missing from alias: %v", model, alias)
	return nil
}
