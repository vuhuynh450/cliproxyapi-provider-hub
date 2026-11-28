package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
)

// ---------------------------------------------------------------------------
// observer fake + normalizer seams
// ---------------------------------------------------------------------------

// captureObserver records every observer event for assertions.
type captureObserver struct {
	mu       sync.Mutex
	active   bool
	started  []usage.Request
	attempts []usage.Attempt
	finished []usage.Request
}

func (o *captureObserver) Active() bool { return o.active }
func (o *captureObserver) RequestStarted(r usage.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.started = append(o.started, r)
}
func (o *captureObserver) AttemptFinished(a usage.Attempt) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.attempts = append(o.attempts, a)
}
func (o *captureObserver) RequestFinished(r usage.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.finished = append(o.finished, r)
}

func (o *captureObserver) reqs() (started, finished []usage.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]usage.Request{}, o.started...), append([]usage.Request{}, o.finished...)
}

func (o *captureObserver) atts() []usage.Attempt {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]usage.Attempt{}, o.attempts...)
}

// The router normalizers are package seams: tests substitute a small
// OpenAI-style parser mirroring PLAN §4 so hook assertions are
// independent of the backend lane's normalize implementation.
func installFakeNormalizers(t *testing.T) {
	t.Helper()
	oldBody, oldStream := normalizeBody, normalizeStream
	t.Cleanup(func() { normalizeBody, normalizeStream = oldBody, oldStream })
	normalizeBody = func(body []byte) (usage.Counters, bool) {
		var doc struct {
			Usage map[string]any `json:"usage"`
		}
		if json.Unmarshal(body, &doc) != nil || doc.Usage == nil {
			return usage.Counters{}, false
		}
		c := fakeCounters(doc.Usage)
		c.Source = usage.SourceResponseBody
		return c, true
	}
	normalizeStream = func(payload []byte, acc *usage.Counters) bool {
		found := false
		for _, line := range strings.Split(string(payload), "\n") {
			line = strings.TrimSpace(line)
			for strings.HasPrefix(line, "data:") {
				line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
			if line == "" || line == "[DONE]" {
				continue
			}
			var doc map[string]any
			if json.Unmarshal([]byte(line), &doc) != nil || doc == nil {
				continue
			}
			if _, isErr := doc["error"]; isErr {
				continue
			}
			u, ok := doc["usage"].(map[string]any)
			if !ok {
				continue
			}
			found = true
			c := fakeCounters(u)
			// Last-wins, field-wise merge; counters never sum.
			if c.Input != nil {
				acc.Input = c.Input
			}
			if c.Output != nil {
				acc.Output = c.Output
			}
			if c.Cached != nil {
				acc.Cached = c.Cached
			}
			if c.CacheWrite != nil {
				acc.CacheWrite = c.CacheWrite
			}
			if c.Reasoning != nil {
				acc.Reasoning = c.Reasoning
			}
			if c.ReportedTot != nil {
				acc.ReportedTot = c.ReportedTot
			}
			if acc.Input != nil || acc.Output != nil {
				total := deref(acc.Input) + deref(acc.Output)
				acc.Total = &total
				acc.Completeness = usage.CompletenessReported
			} else if acc.Total == nil && acc.ReportedTot != nil {
				acc.Total = acc.ReportedTot
				acc.Completeness = usage.CompletenessPartial
			}
			acc.Source = usage.SourceStreamChunk
		}
		return found
	}
}

func fakeCounters(u map[string]any) usage.Counters {
	var c usage.Counters
	c.Input = numPtr(u["prompt_tokens"])
	if c.Input == nil {
		c.Input = numPtr(u["input_tokens"])
	}
	c.Output = numPtr(u["completion_tokens"])
	if c.Output == nil {
		c.Output = numPtr(u["output_tokens"])
	}
	if d, ok := u["prompt_tokens_details"].(map[string]any); ok {
		c.Cached = numPtr(d["cached_tokens"])
	}
	if d, ok := u["completion_tokens_details"].(map[string]any); ok {
		c.Reasoning = numPtr(d["reasoning_tokens"])
	}
	if c.Reasoning == nil {
		c.Reasoning = numPtr(u["reasoning_tokens"])
	}
	c.ReportedTot = numPtr(u["total_tokens"])
	if c.Input != nil || c.Output != nil {
		total := deref(c.Input) + deref(c.Output)
		c.Total = &total
		c.Completeness = usage.CompletenessReported
	} else if c.ReportedTot != nil {
		c.Total = c.ReportedTot
		c.Completeness = usage.CompletenessPartial
	}
	return c
}

func numPtr(v any) *int64 {
	f, ok := v.(float64)
	if !ok || f < 0 {
		return nil
	}
	n := int64(f)
	return &n
}

func deref(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// usageRouting gives the alias a display name so the request snapshot can
// be asserted; targets mirror testRouting().
func usageRouting() config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"coding-auto": {
				Alias: "coding-auto", DisplayName: "Coding Auto", Enabled: true,
				Targets: []config.RouteTarget{
					{Model: "prov-b/m2", Reasoning: "low", Enabled: true},
					{Model: "prov-a/m1", Enabled: true},
				},
			},
		},
	}
}

func newUsageRouter(_ *testing.T, c *scriptedCaller, obs usage.Observer) *Router {
	return New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Logf:         func(string, string, ...any) {},
		Usage:        obs,
	})
}

func waitFinished(t *testing.T, o *captureObserver, n int) {
	t.Helper()
	waitFor(t, func() bool { _, f := o.reqs(); return len(f) >= n }, "usage request records")
}

func usageAttemptsWithMissing(atts []usage.Attempt) int {
	n := 0
	for _, a := range atts {
		if a.Counters.Completeness == usage.CompletenessMissing {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// A: single request, single attempt
// ---------------------------------------------------------------------------

func TestUsageSingleRequestSingleAttempt(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			okExecResponse(`{"model":"prov-b/m2","choices":[],"usage":{"prompt_tokens":10000,"completion_tokens":2000,"total_tokens":12000}}`),
		},
	}}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), usageRouting(), testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	started, finished := obs.reqs()
	if len(started) != 1 || len(finished) != 1 {
		t.Fatalf("want 1 started + 1 finished, got %d/%d", len(started), len(finished))
	}
	if started[0].Status != usage.RequestInProgress || started[0].Stream || started[0].VirtualModelID != "smart/coding-auto" {
		t.Fatalf("request start: %+v", started[0])
	}
	req := finished[0]
	if req.Status != usage.RequestSuccess || req.AttemptCount != 1 || req.SkippedTargets != 0 ||
		req.SelectedTarget != "prov-b/m2" || req.FallbackReason != "" ||
		req.VirtualModelName != "Coding Auto" {
		t.Fatalf("request record: %+v", req)
	}
	atts := obs.atts()
	if len(atts) != 1 {
		t.Fatalf("want 1 attempt, got %d", len(atts))
	}
	a := atts[0]
	if a.RequestID != req.RequestID || a.AttemptID != req.RequestID+":0" || a.Index != 0 {
		t.Fatalf("attempt identity: %+v", a)
	}
	if a.Status != usage.StatusSuccess || a.TargetModelID != "prov-b/m2" || a.Reasoning != "low" ||
		a.VirtualModelID != "smart/coding-auto" || a.VirtualModelName != "Coding Auto" ||
		a.MayHaveConsumed || a.ErrorCategory != "" {
		t.Fatalf("attempt record: %+v", a)
	}
	if deref(a.Counters.Input) != 10000 || deref(a.Counters.Output) != 2000 ||
		deref(a.Counters.Total) != 12000 ||
		a.Counters.Completeness != usage.CompletenessReported || a.Counters.Source != usage.SourceResponseBody {
		t.Fatalf("attempt counters: %+v", a.Counters)
	}
}

// ---------------------------------------------------------------------------
// B: fallback — first attempt 429 without usage, second succeeds
// ---------------------------------------------------------------------------

func TestUsageFallbackRecordsBothAttempts(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{result: hostModelExecResponse{StatusCode: 429, Body: []byte(`{"error":{"message":"quota"}}`)}},
			okExecResponse(`{"model":"prov-a/m1","usage":{"prompt_tokens":20000,"completion_tokens":3000,"total_tokens":23000}}`),
		},
	}}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), usageRouting(), testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	_, finished := obs.reqs()
	if len(finished) != 1 {
		t.Fatalf("want 1 request, got %d", len(finished))
	}
	req := finished[0]
	if req.Status != usage.RequestSuccess || req.AttemptCount != 2 || req.SkippedTargets != 0 ||
		req.SelectedTarget != "prov-a/m1" || req.FallbackReason != usage.ErrorQuota {
		t.Fatalf("request record: %+v", req)
	}
	atts := obs.atts()
	if len(atts) != 2 {
		t.Fatalf("want 2 attempts, got %d", len(atts))
	}
	a0, a1 := atts[0], atts[1]
	if a0.Index != 0 || a0.Status != usage.StatusFailed || a0.ErrorCategory != usage.ErrorQuota || a0.ErrorStatus != 429 {
		t.Fatalf("attempt0: %+v", a0)
	}
	if a0.Counters.Completeness != usage.CompletenessMissing || a0.Counters.Source != usage.SourceNone {
		t.Fatalf("attempt0 usage must be missing: %+v", a0.Counters)
	}
	if a1.Index != 1 || a1.Status != usage.StatusSuccess || deref(a1.Counters.Input) != 20000 || deref(a1.Counters.Output) != 3000 {
		t.Fatalf("attempt1: %+v", a1)
	}
	if usageAttemptsWithMissing(atts) != 1 {
		t.Fatalf("missing-usage count must be 1: %+v", atts)
	}
}

// ---------------------------------------------------------------------------
// C: usage on BOTH attempts — totals sum attempts, never double-counted
// ---------------------------------------------------------------------------

func TestUsageBothAttemptsCarryUsage(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{result: hostModelExecResponse{StatusCode: 500, Body: []byte(`{"error":"down","usage":{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100}}`)}},
			okExecResponse(`{"model":"prov-a/m1","usage":{"prompt_tokens":2000,"completion_tokens":200,"total_tokens":2200}}`),
		},
	}}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), usageRouting(), testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	atts := obs.atts()
	if len(atts) != 2 {
		t.Fatalf("want 2 attempts, got %d", len(atts))
	}
	var input, output int64
	for _, a := range atts {
		if a.Counters.Completeness == usage.CompletenessMissing {
			t.Fatalf("both attempts should carry usage: %+v", a.Counters)
		}
		input += deref(a.Counters.Input)
		output += deref(a.Counters.Output)
	}
	if input != 3000 || output != 300 {
		t.Fatalf("attempt token sum must be 3000/300 (no double count), got %d/%d", input, output)
	}
	_, finished := obs.reqs()
	if finished[0].AttemptCount != 2 || finished[0].Status != usage.RequestSuccess {
		t.Fatalf("request: %+v", finished[0])
	}
}

// ---------------------------------------------------------------------------
// D: cached + reasoning stay out of the canonical total
// ---------------------------------------------------------------------------

func TestUsageCachedAndReasoningNotInTotal(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			okExecResponse(`{"model":"prov-b/m2","usage":{"prompt_tokens":100000,"completion_tokens":10000,"total_tokens":110000,"prompt_tokens_details":{"cached_tokens":80000},"completion_tokens_details":{"reasoning_tokens":6000}}}`),
		},
	}}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), usageRouting(), testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	a := obs.atts()[0]
	if deref(a.Counters.Input) != 100000 || deref(a.Counters.Output) != 10000 ||
		deref(a.Counters.Cached) != 80000 || deref(a.Counters.Reasoning) != 6000 ||
		deref(a.Counters.Total) != 110000 {
		t.Fatalf("total must be input+output=110000 (cached/reasoning are components): %+v", a.Counters)
	}
}

// ---------------------------------------------------------------------------
// E: streaming scenarios
// ---------------------------------------------------------------------------

// cancelSink fails every Emit — the client went away mid-stream.
type cancelSink struct{}

func (cancelSink) Emit(string, []byte) error { return errors.New("client gone") }
func (cancelSink) Close(string, string)      {}

func TestUsageStreamUsageOnlyFinalChunk(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"prov-b/m2","choices":[{"delta":{"content":"a"}}]}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"prov-b/m2","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, usageRouting(), testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFinished(t, obs, 1)
	_, finished := obs.reqs()
	req := finished[0]
	if req.Status != usage.RequestSuccess || !req.Stream || req.SelectedTarget != "prov-b/m2" || req.AttemptCount != 1 {
		t.Fatalf("request: %+v", req)
	}
	a := obs.atts()[0]
	if a.Status != usage.StatusSuccess || !a.MayHaveConsumed ||
		deref(a.Counters.Input) != 5 || deref(a.Counters.Output) != 2 ||
		a.Counters.Source != usage.SourceStreamChunk {
		t.Fatalf("attempt: %+v / %+v", a, a.Counters)
	}
}

func TestUsageStreamCumulativeLastWins(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","choices":[{"delta":{"content":"a"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, usageRouting(), testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFinished(t, obs, 1)
	a := obs.atts()[0]
	if deref(a.Counters.Input) != 10 || deref(a.Counters.Output) != 4 {
		t.Fatalf("cumulative events must be last-wins (10/4), got %d/%d", deref(a.Counters.Input), deref(a.Counters.Output))
	}
}

func TestUsageStreamDataPrefixAndBare(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			// SSE-framed payload carries a usage object.
			{result: hostModelStreamReadResponse{Payload: []byte(`data: {"model":"x","usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10}}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, usageRouting(), testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFinished(t, obs, 1)
	a := obs.atts()[0]
	if deref(a.Counters.Input) != 8 || deref(a.Counters.Output) != 2 {
		t.Fatalf("data:-prefixed usage must parse: %+v", a.Counters)
	}
}

func TestUsageStreamMissingUsage(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","choices":[{"delta":{"content":"a"}}]}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`[DONE]`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, usageRouting(), testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFinished(t, obs, 1)
	a := obs.atts()[0]
	if a.Status != usage.StatusSuccess ||
		a.Counters.Completeness != usage.CompletenessMissing || a.Counters.Source != usage.SourceNone {
		t.Fatalf("missing usage must stay missing (not zero): %+v / %+v", a, a.Counters)
	}
}

func TestUsageStreamDuplicateFinalEvent(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, usageRouting(), testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFinished(t, obs, 1)
	a := obs.atts()[0]
	if deref(a.Counters.Input) != 7 || deref(a.Counters.Output) != 3 {
		t.Fatalf("duplicate final event must not double count: %+v", a.Counters)
	}
	if len(obs.atts()) != 1 {
		t.Fatalf("one attempt only: %d", len(obs.atts()))
	}
}

func TestUsageStreamErrorAfterCommit(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","choices":[{"delta":{"content":"a"}}]}`)}},
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)}},
			{result: hostModelStreamReadResponse{Error: "midstream boom", Done: true}},
		},
	}}
	sk := &sink{}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", sk, usageRouting(), testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFinished(t, obs, 1)
	_, finished := obs.reqs()
	req := finished[0]
	if req.Status != usage.RequestFailed || req.SelectedTarget != "" {
		t.Fatalf("request must fail after commit: %+v", req)
	}
	a := obs.atts()[0]
	if a.Status != usage.StatusFailed || a.ErrorCategory != usage.ErrorTransient || !a.MayHaveConsumed {
		t.Fatalf("attempt must fail transient with consumption flag: %+v", a)
	}
	if deref(a.Counters.Input) != 9 || deref(a.Counters.Output) != 4 {
		t.Fatalf("partial usage must be kept: %+v", a.Counters)
	}
}

func TestUsageStreamClientCancel(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"x","choices":[{"delta":{"content":"a"}}]}`)}},
		},
	}}
	r := newUsageRouter(t, c, obs)
	if _, _, err := r.ExecuteStream(context.Background(), smartReq("smart/coding-auto"), "s1", cancelSink{}, usageRouting(), testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFinished(t, obs, 1)
	_, finished := obs.reqs()
	req := finished[0]
	if req.Status != usage.RequestFailed {
		t.Fatalf("cancel must fail the request: %+v", req)
	}
	a := obs.atts()[0]
	if a.Status != usage.StatusFailed || a.ErrorCategory != usage.ErrorCanceled || !a.MayHaveConsumed {
		t.Fatalf("attempt must fail canceled with consumption flag: %+v", a)
	}
}

// ---------------------------------------------------------------------------
// G: 50 concurrent requests — unique request IDs, no cross-attribution
// ---------------------------------------------------------------------------

// modelEchoCaller answers every execute with a usage body derived from
// the requested target model ("prov/m-<n>" -> input n*100), so a
// mis-attributed record is provable.
type modelEchoCaller struct{}

func (modelEchoCaller) call(method string, payload any) (json.RawMessage, error) {
	if method != upstream.MethodHostModelExecute {
		return nil, fmt.Errorf("unexpected method %s", method)
	}
	wr, ok := payload.(hostModelExecRequest)
	if !ok {
		return nil, fmt.Errorf("unexpected payload %T", payload)
	}
	n, err := strconv.Atoi(strings.TrimPrefix(wr.Model, "prov/m-"))
	if err != nil {
		return nil, fmt.Errorf("bad target model %q", wr.Model)
	}
	body := fmt.Sprintf(`{"model":%q,"usage":{"prompt_tokens":%d,"completion_tokens":1,"total_tokens":%d}}`,
		wr.Model, n*100, n*100+1)
	return json.Marshal(hostModelExecResponse{StatusCode: 200, Headers: http.Header{}, Body: []byte(body)})
}

func TestUsageConcurrentRequestsUniqueIDs(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	const n = 50
	routing := config.Routing{
		Enabled:       true,
		VirtualModels: map[string]*config.VirtualModel{},
	}
	for i := 0; i < n; i++ {
		alias := fmt.Sprintf("alias-%d", i)
		routing.VirtualModels[alias] = &config.VirtualModel{
			Alias:   alias,
			Enabled: true,
			Targets: []config.RouteTarget{{Model: fmt.Sprintf("prov/m-%d", i), Enabled: true}},
		}
	}
	ec := modelEchoCaller{}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return ec.call },
		CheckBinding: checkBindingOK("inst-a"),
		Usage:        obs,
	})
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := r.Execute(context.Background(), smartReq(fmt.Sprintf("smart/alias-%d", i)), routing, testDeps())
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("execute: %v", err)
		}
	}
	_, finished := obs.reqs()
	atts := obs.atts()
	if len(finished) != n || len(atts) != n {
		t.Fatalf("want %d requests + %d attempts, got %d/%d", n, n, len(finished), len(atts))
	}
	ids := map[string]bool{}
	for _, req := range finished {
		if ids[req.RequestID] {
			t.Fatalf("duplicate request id %s", req.RequestID)
		}
		ids[req.RequestID] = true
	}
	for _, a := range atts {
		if !ids[a.RequestID] {
			t.Fatalf("attempt %s references unknown request %s", a.AttemptID, a.RequestID)
		}
		// Cross-attribution check: alias-<n> must target prov/m-<n> with
		// input n*100.
		var aliasN, targetN int
		if _, err := fmt.Sscanf(a.VirtualModelID, "smart/alias-%d", &aliasN); err != nil {
			t.Fatalf("bad virtual id %q", a.VirtualModelID)
		}
		if _, err := fmt.Sscanf(a.TargetModelID, "prov/m-%d", &targetN); err != nil {
			t.Fatalf("bad target id %q", a.TargetModelID)
		}
		if aliasN != targetN || deref(a.Counters.Input) != int64(aliasN*100) {
			t.Fatalf("cross-attribution: %+v", a)
		}
	}
}

// ---------------------------------------------------------------------------
// H: routing config swapped mid-request — the record keeps the old target
// ---------------------------------------------------------------------------

func TestUsageSnapshotKeepsOldTargets(t *testing.T) {
	installFakeNormalizers(t)
	obs := &captureObserver{active: true}
	routing := usageRouting()
	var once sync.Once
	caller := func(method string, payload any) (json.RawMessage, error) {
		if method != upstream.MethodHostModelExecute {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		// While the first request is in flight, the config surface swaps
		// the alias's targets. The in-flight loop (enabledTargets slice)
		// must keep its snapshot.
		once.Do(func() {
			routing.VirtualModels["coding-auto"].Targets = []config.RouteTarget{{Model: "prov-b/m2", Enabled: true, Reasoning: "high"}}
		})
		wr := payload.(hostModelExecRequest)
		body := fmt.Sprintf(`{"model":%q,"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, wr.Model)
		return json.Marshal(hostModelExecResponse{StatusCode: 200, Headers: http.Header{}, Body: []byte(body)})
	}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return caller },
		CheckBinding: checkBindingOK("inst-a"),
		Usage:        obs,
	})
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), routing, testDeps()); err != nil {
		t.Fatalf("execute 1: %v", err)
	}
	a := obs.atts()[0]
	if a.TargetModelID != "prov-b/m2" || a.Reasoning != "low" {
		t.Fatalf("in-flight attempt must keep the snapshot target: %+v", a)
	}
	// The next request sees the swapped config.
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), routing, testDeps()); err != nil {
		t.Fatalf("execute 2: %v", err)
	}
	if obs.atts()[1].TargetModelID != "prov-b/m2" || obs.atts()[1].Reasoning != "high" {
		t.Fatalf("next attempt must see the new config: %+v", obs.atts()[1])
	}
}

// ---------------------------------------------------------------------------
// nil/inactive observer — no tracker, no panic, no records
// ---------------------------------------------------------------------------

func TestUsageNilObserverZeroOverhead(t *testing.T) {
	if tr := newUsageTracker(nil, "m", "n", false, time.Now); tr != nil {
		t.Fatalf("nil observer must yield nil tracker")
	}
	if tr := newUsageTracker(&captureObserver{active: false}, "m", "n", false, time.Now); tr != nil {
		t.Fatalf("inactive observer must yield nil tracker")
	}
	// nil-tracker methods are total no-ops.
	var tr *usageTracker
	tr.start()
	tr.skipTarget(0)
	var a *usageAttempt
	a.finish(nil, nil, false)
	a.finishStream(usage.StatusFailed, usage.ErrorUnknown, true)
	tr.finishRequest(usage.RequestFailed, "", "")
	tr.markCommitted()
	_ = tr.isCommitted()

	// Full execute with nil Usage must work unchanged.
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			okExecResponse(`{"model":"prov-b/m2"}`),
			okExecResponse(`{"model":"prov-b/m2"}`),
		},
	}}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Usage:        nil,
	})
	if _, _, err := r.Execute(context.Background(), smartReq("smart/coding-auto"), usageRouting(), testDeps()); err != nil {
		t.Fatalf("execute with nil observer: %v", err)
	}
	// An inactive observer receives no records at all.
	inactive := &captureObserver{active: false}
	r2 := newUsageRouter(t, c, inactive)
	if _, _, err := r2.Execute(context.Background(), smartReq("smart/coding-auto"), usageRouting(), testDeps()); err != nil {
		t.Fatalf("execute with inactive observer: %v", err)
	}
	if started, finished := inactive.reqs(); len(started) != 0 || len(finished) != 0 || len(inactive.atts()) != 0 {
		t.Fatalf("inactive observer must see nothing")
	}
}
