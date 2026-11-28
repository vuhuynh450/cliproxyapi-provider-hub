//go:build wip

package router

// WIP test suite for the unfinished Adaptive Context Routing feature —
// gated behind the "wip" build tag because it references router fields
// (Options.MetaFor, RouteEvent.SkipReason/Decision/InputTokens/
// OutputBudget/ContextLimit) that are not implemented yet. Kept intact so
// the feature lane can finish the implementation and run it with
// `go test -tags wip ./internal/core/router`. Not related to the usage
// analytics work; see docs/USAGE_ANALYTICS_TEST_REPORT.md.
//
// Tests for Phase 5 (Adaptive Context Routing): context-aware eligibility,
// failback, upstream overflow classification and request-scoped history.
// The 9-scenario matrix from docs/ADAPTIVE_CONTEXT_ROUTING.md §4 lives in
// TestContextRoutingScenarios; the remaining tests pin the individual
// contracts (policies, unknown metadata, no-cooldown skips, streaming,
// cancellation, concurrency, history and status).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ---------------------------------------------------------------------------
// context fixtures
// ---------------------------------------------------------------------------

// metaEntry builds a fully-known spec metadata record (0 leaves the field
// Unknown, mirroring a resolver that could not verify it).
func metaEntry(ctxWindow, maxOutput int64) modelmeta.Meta {
	m := modelmeta.Meta{Confidence: "spec"}
	if ctxWindow > 0 {
		m.ContextWindow, m.ContextSource = ctxWindow, modelmeta.SourceSpec
	}
	if maxOutput > 0 {
		m.MaxOutput, m.MaxOutputSource = maxOutput, modelmeta.SourceSpec
	}
	return m
}

// metaRouter wires a Router whose MetaFor answers from a model-id map.
func metaRouter(c *scriptedCaller, metas map[string]modelmeta.Meta, clock *fakeClock) *Router {
	opts := Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Logf:         func(string, string, ...any) {},
		MetaFor: func(t config.RouteTarget) modelmeta.Meta {
			return metas[t.Model]
		},
	}
	if clock != nil {
		opts.Now = clock.Now
	}
	return New(opts)
}

// contextRouting builds the two-target chain used by the scenario matrix:
// swe (priority 1) then deep. window/output are the alias-level custom
// values (ignored by adaptive/safe, which derive their own caps).
func contextRouting(policy string, window, output int64) config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"ctx": {
				Alias: "ctx", Enabled: true,
				ContextPolicy: policy, ContextWindow: window, OutputBudget: output,
				Targets: []config.RouteTarget{
					{Model: "swe", Enabled: true},
					{Model: "deep", Enabled: true},
				},
			},
		},
	}
}

// ctxReq is a request against the contextRouting alias with a custom body.
func ctxReq(body []byte) executor.ExecRequest {
	req := smartReq("smart/ctx")
	req.Payload = body
	return req
}

// bodyInputTokens builds a one-message ASCII body whose Estimate has
// InputTokens >= want (and only a few tokens above it). O is supplied by
// the alias default, so tests exercise the real estimator, not a stub.
func bodyInputTokens(t *testing.T, want int64) []byte {
	t.Helper()
	n := int(want * 4 * 10 / 11) // chars/4 + 10% margin, rounded down
	for i := 0; i < 128; i++ {
		body := []byte(`{"messages":[{"role":"user","content":"` + strings.Repeat("x", n) + `"}]}`)
		got := parsePayload(body).Estimate(0).InputTokens
		if got >= want {
			return body
		}
		n += int(max((want-got)*4, int64(8)))
	}
	t.Fatalf("could not build a body with >= %d input tokens", want)
	return nil
}

// executedModels decodes the target model of every host.model.execute call.
func executedModels(t *testing.T, c *scriptedCaller) []string {
	t.Helper()
	var out []string
	for _, raw := range c.callsTo(upstream.MethodHostModelExecute) {
		var wr hostModelExecRequest
		if err := json.Unmarshal(raw, &wr); err != nil {
			t.Fatalf("decode wire request: %v", err)
		}
		out = append(out, wr.Model)
	}
	return out
}

// openedModels decodes the target model of every execute_stream call.
func openedModels(t *testing.T, c *scriptedCaller) []string {
	t.Helper()
	var out []string
	for _, raw := range c.callsTo(upstream.MethodHostModelExecuteStream) {
		var wr hostModelExecRequest
		if err := json.Unmarshal(raw, &wr); err != nil {
			t.Fatalf("decode wire request: %v", err)
		}
		out = append(out, wr.Model)
	}
	return out
}

// findRouteEvent returns the newest event matching event+target.
func findRouteEvent(r *Router, event, target string) (RouteEvent, bool) {
	for _, ev := range r.Recent(historyCap) {
		if ev.Event == event && ev.Target == target {
			return ev, true
		}
	}
	return RouteEvent{}, false
}

// wantModels asserts the exact target sequence.
func wantModels(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("target sequence = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("target sequence = %v, want %v", got, want)
		}
	}
}

// overflowEnvelope is the upstream-shaped 400 that must classify as a
// request-scoped context overflow (code field wins over plain prose).
func overflowEnvelope() scriptedResult {
	return scriptedResult{result: hostModelExecResponse{
		StatusCode: 400,
		Body: []byte(`{"error":{"message":"This request is too long",` +
			`"type":"invalid_request_error","code":"context_length_exceeded"}}`),
	}}
}

const (
	sweContext  int64 = 262144
	sweOutput   int64 = 64000
	deepContext int64 = 1000000
	deepOutput  int64 = 64000
)

func scenarioMetas() map[string]modelmeta.Meta {
	return map[string]modelmeta.Meta{
		"swe":  metaEntry(sweContext, sweOutput),
		"deep": metaEntry(deepContext, deepOutput),
	}
}

// ---------------------------------------------------------------------------
// §4 — the 9-scenario matrix
// ---------------------------------------------------------------------------

func TestContextRoutingScenarios(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, sweOutput)

	t.Run("1 fit stays on SWE", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"swe"}`)},
		}}
		r := metaRouter(c, metas, nil)
		if _, handled, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps()); !handled || err != nil {
			t.Fatalf("execute: handled=%v err=%v", handled, err)
		}
		wantModels(t, executedModels(t, c), []string{"swe"})
	})

	t.Run("2 SWE quota exhausted falls to DeepSeek", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {
				{err: hostErr(http.StatusTooManyRequests, "quota exceeded")},
				okExecResponse(`{"model":"deep"}`),
			},
		}}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps()); err != nil {
			t.Fatalf("fallback: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"swe", "deep"})
		if !downed(r, "swe") {
			t.Fatalf("quota failure must keep the cooldown semantics")
		}
	})

	t.Run("3 DeepSeek serves a near-1M request", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"deep"}`)},
		}}
		r := metaRouter(c, metas, nil)
		// E ~930k + O 64k = ~994k: over SWE's 262,144, under DeepSeek's 1M.
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 930000)), cfg, testDeps()); err != nil {
			t.Fatalf("near-1M request must fit DeepSeek: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"deep"})
		if ev, ok := findRouteEvent(r, "ctx_skip", "swe"); !ok || ev.SkipReason != "context" {
			t.Fatalf("SWE must be ctx_skip'd: %+v", ev)
		}
	})

	t.Run("4 SWE recovers but overflows the request", func(t *testing.T) {
		clock := &fakeClock{now: timeNow()}
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {
				{err: hostErr(http.StatusTooManyRequests, "quota")},
				okExecResponse(`{"model":"deep"}`),
				okExecResponse(`{"model":"deep"}`),
			},
		}}
		r := metaRouter(c, metas, clock)
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps()); err != nil {
			t.Fatalf("first request: %v", err)
		}
		clock.Advance(31 * time.Second) // SWE cooldown expired: quota recovered
		// E 210k + O 64k = 274k > SWE, < DeepSeek.
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 210000)), cfg, testDeps()); err != nil {
			t.Fatalf("second request: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"swe", "deep", "deep"})
	})

	t.Run("5 compaction shrinks back to SWE", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {
				okExecResponse(`{"model":"deep"}`),
				okExecResponse(`{"model":"swe"}`),
			},
		}}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 210000)), cfg, testDeps()); err != nil {
			t.Fatalf("large request: %v", err)
		}
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 10000)), cfg, testDeps()); err != nil {
			t.Fatalf("compacted request: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"deep", "swe"})
	})

	t.Run("6 compacted request still overflows and quota is gone", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {
				{err: hostErr(http.StatusTooManyRequests, "quota")},
				okExecResponse(`{"model":"deep"}`),
				okExecResponse(`{"model":"deep"}`),
			},
		}}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps()); err != nil {
			t.Fatalf("first request: %v", err)
		}
		// No clock advance: SWE still holds quota, and the request is
		// also over its context. Either reason routes to DeepSeek.
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 210000)), cfg, testDeps()); err != nil {
			t.Fatalf("second request: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"swe", "deep", "deep"})
	})

	t.Run("7 request starts oversized routes straight to DeepSeek", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"deep"}`)},
		}}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 210000)), cfg, testDeps()); err != nil {
			t.Fatalf("execute: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"deep"})
	})

	t.Run("8 every target overflows returns the client-shaped 400", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
		r := metaRouter(c, metas, nil)
		// max_tokens 1.1M keeps the body small; required is over both
		// windows so the context check (not the output check) wins.
		body := []byte(`{"max_tokens":1100000,"messages":[{"role":"user","content":"hi"}]}`)
		_, handled, err := r.Execute(context.Background(), ctxReq(body), cfg, testDeps())
		if !handled {
			t.Fatalf("virtual model must stay handled")
		}
		var se *executor.StatusError
		if !errors.As(err, &se) || se.Code != "request_scoped" ||
			se.HTTPStatus != http.StatusBadRequest || se.Retryable {
			t.Fatalf("want request_scoped/400/non-retryable, got %+v", se)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(se.Message), &doc); err != nil {
			t.Fatalf("Message must be JSON passthrough: %v (%q)", err, se.Message)
		}
		e, _ := doc["error"].(map[string]any)
		if e["type"] != "invalid_request_error" || e["code"] != "context_length_exceeded" {
			t.Fatalf("error shape: %v", doc)
		}
		if got := c.count(upstream.MethodHostModelExecute); got != 0 {
			t.Fatalf("no target may be executed: %d", got)
		}
		ev, ok := findRouteEvent(r, "context_overflow", "")
		if !ok || ev.Status != "400" || ev.Decision != "context_overflow" || ev.SkipReason != "context" {
			t.Fatalf("context_overflow event: %+v", ev)
		}
		if ev.RequestID != "cb-1" || ev.InputTokens <= 0 || ev.OutputBudget != 1100000 {
			t.Fatalf("context_overflow history fields: %+v", ev)
		}
	})

	t.Run("9 large compaction request goes to DeepSeek with history", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"deep"}`)},
		}}
		r := metaRouter(c, metas, nil)
		// E ~786k + O 64k = ~850k (85% of the 1M window).
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 786000)), cfg, testDeps()); err != nil {
			t.Fatalf("execute: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"deep"})
		selected, ok := findRouteEvent(r, "selected", "deep")
		if !ok || selected.ContextLimit != deepContext || selected.OutputBudget != sweOutput {
			t.Fatalf("selected event: %+v", selected)
		}
		if selected.InputTokens < 786000 || selected.RequestID != "cb-1" {
			t.Fatalf("selected event tokens/request id: %+v", selected)
		}
	})
}

// timeNow is a tiny indirection so the scenario clock can start anywhere.
func timeNow() time.Time { return time.Now() }

// ---------------------------------------------------------------------------
// legacy behavior
// ---------------------------------------------------------------------------

// TestLegacyAliasNeverGates pins the migration contract: an alias without
// context_policy never estimates/gates and never writes the new history
// fields — even with a tiny context chain and a nil MetaFor.
func TestLegacyAliasNeverGates(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"prov-b/m2"}`)},
	}}
	r := newRouter(t, c) // MetaFor nil on purpose
	req := smartReq("smart/coding-auto")
	req.Payload = bodyInputTokens(t, 500000) // would overflow every target
	resp, handled, err := r.Execute(context.Background(), req, testRouting(), testDeps())
	if !handled || err != nil {
		t.Fatalf("legacy alias must keep working: handled=%v err=%v", handled, err)
	}
	if !strings.Contains(string(resp.Payload), `"model":"smart/coding-auto"`) {
		t.Fatalf("response: %s", resp.Payload)
	}
	wantModels(t, executedModels(t, c), []string{"prov-b/m2"})
	for _, ev := range r.Recent(16) {
		if ev.RequestID != "" || ev.InputTokens != 0 || ev.OutputBudget != 0 ||
			ev.ContextLimit != 0 || ev.Decision != "" || ev.SkipReason != "" {
			t.Fatalf("legacy event carried scoped fields: %+v", ev)
		}
	}
	// Serialization stays backward-compatible (omitempty).
	raw, err := json.Marshal(r.Recent(1)[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"request_id", "input_tokens", "output_budget", "context_limit", "decision", "skip_reason"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("legacy JSON gained %q: %s", key, raw)
		}
	}
}

// ---------------------------------------------------------------------------
// safe / custom / unknown metadata
// ---------------------------------------------------------------------------

func TestContextPolicySafe(t *testing.T) {
	metas := map[string]modelmeta.Meta{
		"swe":  metaEntry(100000, 64000),
		"deep": metaEntry(200000, 64000), // individually bigger, chain cap is 100k
	}
	cfg := contextRouting(config.ContextPolicySafe, 0, 64000)

	t.Run("over the min known window skips every target", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
		r := metaRouter(c, metas, nil)
		// E 90k + O 64k = 154k > min(100k, 200k).
		_, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 90000)), cfg, testDeps())
		var se *executor.StatusError
		if !errors.As(err, &se) || se.Code != "request_scoped" {
			t.Fatalf("safe must reject requests over the min window: %v", err)
		}
		if got := c.count(upstream.MethodHostModelExecute); got != 0 {
			t.Fatalf("no target may run: %d", got)
		}
		if _, ok := findRouteEvent(r, "ctx_skip", "deep"); !ok {
			t.Fatalf("the larger target must also be ctx_skip'd under safe")
		}
	})

	t.Run("under the min known window uses the priority target", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"swe"}`)},
		}}
		r := metaRouter(c, metas, nil)
		// E 10k + O 64k = 74k <= 100k.
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 10000)), cfg, testDeps()); err != nil {
			t.Fatalf("execute: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"swe"})
	})

	t.Run("unknown target never fits even when the chain is otherwise known", func(t *testing.T) {
		metas := map[string]modelmeta.Meta{
			"swe":  metaEntry(100000, 64000),
			"deep": {}, // unknown context
		}
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"swe"}`)},
		}}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 10000)), cfg, testDeps()); err != nil {
			t.Fatalf("execute: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"swe"})
	})
}

func TestContextPolicyCustom(t *testing.T) {
	metas := map[string]modelmeta.Meta{
		"swe":  metaEntry(50000, 64000),
		"deep": metaEntry(200000, 64000),
	}
	cfg := contextRouting(config.ContextPolicyCustom, 100000, 20000)

	t.Run("window and budget cap the chain", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"deep"}`)},
		}}
		r := metaRouter(c, metas, nil)
		// E 70k + O 20k = 90k <= custom 100k; SWE's own 50k window fails.
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 70000)), cfg, testDeps()); err != nil {
			t.Fatalf("execute: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"deep"})
		if ev, ok := findRouteEvent(r, "selected", "deep"); !ok || ev.ContextLimit != 100000 {
			t.Fatalf("custom ceiling must be the effective limit: %+v", ev)
		}
	})

	t.Run("over the custom window skips every target", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
		r := metaRouter(c, metas, nil)
		// E 90k + O 20k = 110k > custom 100k (DeepSeek's 200k is capped).
		_, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 90000)), cfg, testDeps())
		var se *executor.StatusError
		if !errors.As(err, &se) || se.Code != "request_scoped" {
			t.Fatalf("custom window must reject: %v", err)
		}
		if got := c.count(upstream.MethodHostModelExecute); got != 0 {
			t.Fatalf("no target may run: %d", got)
		}
	})

	t.Run("over the custom output budget is an output skip", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
		r := metaRouter(c, metas, nil)
		body := []byte(`{"max_tokens":25000,"messages":[{"role":"user","content":"hi"}]}`)
		_, _, err := r.Execute(context.Background(), ctxReq(body), cfg, testDeps())
		var se *executor.StatusError
		if !errors.As(err, &se) || se.Code != "request_scoped" {
			t.Fatalf("custom output budget must reject: %v", err)
		}
		ev, ok := findRouteEvent(r, "ctx_skip", "swe")
		if !ok || ev.SkipReason != "output" || ev.Reason != "output" {
			t.Fatalf("output skip event: %+v", ev)
		}
	})
}

func TestContextUnknownMetadata(t *testing.T) {
	t.Run("nil MetaFor skips every target under a policy", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
		r := newRouter(t, c) // MetaFor nil
		cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
		_, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps())
		var se *executor.StatusError
		if !errors.As(err, &se) || se.Code != "request_scoped" {
			t.Fatalf("unknown metadata must not be treated as infinite: %v", err)
		}
		if got := c.count(upstream.MethodHostModelExecute); got != 0 {
			t.Fatalf("no target may run: %d", got)
		}
	})

	t.Run("unknown context skips while a known target still fits", func(t *testing.T) {
		metas := map[string]modelmeta.Meta{
			"swe":  metaEntry(sweContext, sweOutput),
			"deep": {}, // context + output unknown
		}
		// Unknown first: it must be skipped, then the known target serves.
		cfg := contextRouting(config.ContextPolicyAdaptive, 0, sweOutput)
		cfg.VirtualModels["ctx"].Targets = []config.RouteTarget{
			{Model: "deep", Enabled: true},
			{Model: "swe", Enabled: true},
		}
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"swe"}`)},
		}}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps()); err != nil {
			t.Fatalf("execute: %v", err)
		}
		wantModels(t, executedModels(t, c), []string{"swe"})
		if ev, ok := findRouteEvent(r, "ctx_skip", "deep"); !ok || ev.SkipReason != "context" {
			t.Fatalf("unknown target must be ctx_skip'd: %+v", ev)
		}
	})

	t.Run("unknown max output floor is 4096", func(t *testing.T) {
		metas := map[string]modelmeta.Meta{"deep": metaEntry(deepContext, 0)}
		cfg := config.Routing{Enabled: true, VirtualModels: map[string]*config.VirtualModel{
			"ctx": {Alias: "ctx", Enabled: true, ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{{Model: "deep", Enabled: true}}},
		}}

		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecute: {okExecResponse(`{"model":"deep"}`)},
		}}
		r := metaRouter(c, metas, nil)
		atFloor := []byte(`{"max_tokens":4096,"messages":[{"role":"user","content":"hi"}]}`)
		if _, _, err := r.Execute(context.Background(), ctxReq(atFloor), cfg, testDeps()); err != nil {
			t.Fatalf("O=4096 must fit an unknown-output target: %v", err)
		}

		c2 := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
		r2 := metaRouter(c2, metas, nil)
		overFloor := []byte(`{"max_tokens":4097,"messages":[{"role":"user","content":"hi"}]}`)
		_, _, err := r2.Execute(context.Background(), ctxReq(overFloor), cfg, testDeps())
		var se *executor.StatusError
		if !errors.As(err, &se) || se.Code != "request_scoped" {
			t.Fatalf("O=4097 must not fit an unknown-output target: %v", err)
		}
		if ev, ok := findRouteEvent(r2, "ctx_skip", "deep"); !ok || ev.SkipReason != "output" {
			t.Fatalf("unknown output skip event: %+v", ev)
		}
	})
}

// TestContextSkipDoesNotCoolTarget is the failback contract: a ctx_skip is
// request-scoped and must not create a cooldown record, so the next
// request can select the same target again.
func TestContextSkipDoesNotCoolTarget(t *testing.T) {
	metas := map[string]modelmeta.Meta{
		"swe":  metaEntry(100000, 64000),
		"deep": metaEntry(deepContext, 64000),
	}
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			okExecResponse(`{"model":"deep"}`),
			okExecResponse(`{"model":"swe"}`),
		},
	}}
	r := metaRouter(c, metas, nil)
	// E 210k + O 64k = 274k > SWE.
	if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 210000)), cfg, testDeps()); err != nil {
		t.Fatalf("large request: %v", err)
	}
	if st, ok := r.TargetStates()["swe"]; ok {
		t.Fatalf("ctx_skip must not create target state: %+v", st)
	}
	// The next (small) request must try SWE first again.
	if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 10000)), cfg, testDeps()); err != nil {
		t.Fatalf("small request: %v", err)
	}
	wantModels(t, executedModels(t, c), []string{"deep", "swe"})
}

// ---------------------------------------------------------------------------
// upstream overflow classification / failback
// ---------------------------------------------------------------------------

func TestUpstreamOverflowFallsBackWithoutCooldown(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			overflowEnvelope(),
			okExecResponse(`{"model":"deep"}`),
			okExecResponse(`{"model":"swe"}`),
		},
	}}
	r := metaRouter(c, metas, nil)
	body := bodyInputTokens(t, 1000)
	if _, _, err := r.Execute(context.Background(), ctxReq(body), cfg, testDeps()); err != nil {
		t.Fatalf("overflow must fall back: %v", err)
	}
	wantModels(t, executedModels(t, c), []string{"swe", "deep"})
	if st, ok := r.TargetStates()["swe"]; ok {
		t.Fatalf("upstream overflow must not mark the target down: %+v", st)
	}
	ev, ok := findRouteEvent(r, "ctx_overflow_skip", "swe")
	if !ok || ev.Status != "400" || ev.Reason != "context_length_exceeded" {
		t.Fatalf("overflow event: %+v", ev)
	}
	// Next request still tries the same target (no cooldown).
	if _, _, err := r.Execute(context.Background(), ctxReq(body), cfg, testDeps()); err != nil {
		t.Fatalf("second request: %v", err)
	}
	wantModels(t, executedModels(t, c), []string{"swe", "deep", "swe"})
}

func TestUpstreamOverflowExhaustsTo400(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {overflowEnvelope(), overflowEnvelope()},
	}}
	r := metaRouter(c, metas, nil)
	_, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps())
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "request_scoped" || se.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("all-overflow must return context_overflow 400, got %+v", se)
	}
	if len(r.TargetStates()) != 0 {
		t.Fatalf("overflow failures must not cool targets: %v", r.TargetStates())
	}
	if ev, ok := findRouteEvent(r, "context_overflow", ""); !ok || ev.Status != "400" {
		t.Fatalf("context_overflow event: %+v", ev)
	}
}

// TestContextMixedWithQuotaStays503 pins the error selection: one target
// context-skips while another fits but is cooling down -> the request is
// NOT purely context-scoped, so the legacy 503 exhaustion wins.
func TestContextMixedWithQuotaStays503(t *testing.T) {
	metas := map[string]modelmeta.Meta{
		"swe":  metaEntry(100000, 64000),
		"deep": metaEntry(deepContext, 64000),
	}
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := metaRouter(c, metas, nil)
	r.markDown("deep", &targetError{status: http.StatusServiceUnavailable, err: errors.New("down")})

	// E 210k + O 64k = 274k > SWE; DeepSeek fits but is in cooldown.
	_, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 210000)), cfg, testDeps())
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "all_targets_unavailable" || se.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("mix context+quota must stay all_targets_unavailable/503, got %+v", se)
	}
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("no target may run: %d", got)
	}
	if _, ok := findRouteEvent(r, "context_overflow", ""); ok {
		t.Fatalf("mixed failures must not claim a pure context overflow")
	}
}

// TestUpstreamOverflowMixedWithOtherStays503: one overflow plus one
// genuine target failure is not a context-only exhaustion.
func TestUpstreamOverflowMixedWithOtherStays503(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			overflowEnvelope(),
			{err: hostErr(http.StatusServiceUnavailable, "down")},
		},
	}}
	r := metaRouter(c, metas, nil)
	_, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps())
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "all_targets_unavailable" || se.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("overflow+transient must stay 503, got %+v", se)
	}
	if !downed(r, "deep") {
		t.Fatalf("the real 503 failure must still cool the second target")
	}
	if st, ok := r.TargetStates()["swe"]; ok {
		t.Fatalf("the overflow target must stay healthy: %+v", st)
	}
}

func TestQuota429StaysQuotaNotOverflow(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			// A quota status wins over any context phrase in the body.
			{result: hostModelExecResponse{
				StatusCode: http.StatusTooManyRequests,
				Body:       []byte(`{"error":{"code":"context_length_exceeded"}}`),
			}},
			okExecResponse(`{"model":"deep"}`),
		},
	}}
	r := metaRouter(c, metas, nil)
	if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps()); err != nil {
		t.Fatalf("quota fallback: %v", err)
	}
	if !downed(r, "swe") {
		t.Fatalf("429 must still cool the target down")
	}
	if ev, ok := findRouteEvent(r, "fallback", "swe"); !ok || ev.Status != "429" {
		t.Fatalf("quota fallback event: %+v", ev)
	}
	if _, ok := findRouteEvent(r, "ctx_overflow_skip", "swe"); ok {
		t.Fatalf("429 must not be classified as overflow")
	}
}

func TestCanceledRequestIsNotOverflow(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			// A cancellation can surface as 400 and even mention an
			// overflow code; the canceled check must win.
			{err: hostErr(http.StatusBadRequest, "context canceled: context_length_exceeded")},
			okExecResponse(`{"model":"deep"}`),
		},
	}}
	r := metaRouter(c, metas, nil)
	if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 1000)), cfg, testDeps()); err != nil {
		t.Fatalf("cancel must fall back: %v", err)
	}
	if _, ok := r.TargetStates()["swe"]; ok {
		t.Fatalf("cancellation must not cool the target: %v", r.TargetStates())
	}
	if _, ok := findRouteEvent(r, "ctx_overflow_skip", "swe"); ok {
		t.Fatalf("cancellation must not be classified as overflow")
	}
}

// ---------------------------------------------------------------------------
// streaming
// ---------------------------------------------------------------------------

func TestStreamPreCommitOverflowFallsBack(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)

	t.Run("first-chunk error document", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecuteStream: {streamOpen("hs-1"), streamOpen("hs-2")},
			upstream.MethodHostModelStreamRead: {
				{result: hostModelStreamReadResponse{Payload: []byte(
					`{"error":{"message":"maximum context length exceeded","type":"invalid_request_error"}}`)}},
				{result: hostModelStreamReadResponse{Payload: []byte(`{"marker":"deep"}`), Done: true}},
			},
		}}
		sk := &sink{}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.ExecuteStream(context.Background(), ctxReq(bodyInputTokens(t, 1000)), "s1", sk, cfg, testDeps()); err != nil {
			t.Fatalf("pre-commit overflow must fall back: %v", err)
		}
		wantModels(t, openedModels(t, c), []string{"swe", "deep"})
		if _, ok := r.TargetStates()["swe"]; ok {
			t.Fatalf("stream overflow must not mark the target down")
		}
		if ev, ok := findRouteEvent(r, "ctx_overflow_skip", "swe"); !ok || ev.Reason != "context_length_exceeded" {
			t.Fatalf("stream overflow event: %+v", ev)
		}
		waitFor(t, sk.isClosed, "pump close")
	})

	t.Run("stream-open host error message", func(t *testing.T) {
		c := &scriptedCaller{byMeth: map[string][]scriptedResult{
			upstream.MethodHostModelExecuteStream: {
				{err: hostErr(http.StatusBadRequest, "prompt is too long: 300000 tokens > 262144 maximum")},
				streamOpen("hs-2"),
			},
			upstream.MethodHostModelStreamRead: {
				{result: hostModelStreamReadResponse{Payload: []byte(`{"marker":"deep"}`), Done: true}},
			},
		}}
		sk := &sink{}
		r := metaRouter(c, metas, nil)
		if _, _, err := r.ExecuteStream(context.Background(), ctxReq(bodyInputTokens(t, 1000)), "s1", sk, cfg, testDeps()); err != nil {
			t.Fatalf("stream-open overflow must fall back: %v", err)
		}
		wantModels(t, openedModels(t, c), []string{"swe", "deep"})
		if _, ok := r.TargetStates()["swe"]; ok {
			t.Fatalf("stream-open overflow must not mark the target down")
		}
		waitFor(t, sk.isClosed, "pump close")
	})
}

func TestStreamPostCommitOverflowDoesNotFallBack(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-1")}, // only one open
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"model":"swe"}`)}},
			{result: hostModelStreamReadResponse{Error: "maximum context length exceeded", Done: true}},
		},
	}}
	sk := &sink{}
	r := metaRouter(c, metas, nil)
	if _, _, err := r.ExecuteStream(context.Background(), ctxReq(bodyInputTokens(t, 1000)), "s1", sk, cfg, testDeps()); err != nil {
		t.Fatalf("stream open: %v", err)
	}
	waitFor(t, sk.isClosed, "pump close")
	wantModels(t, openedModels(t, c), []string{"swe"})
	payloads, _, message := sk.snapshot()
	if len(payloads) != 2 || !strings.Contains(payloads[1], `"error"`) {
		t.Fatalf("post-commit error must be an error doc, payloads: %v", payloads)
	}
	if !strings.Contains(message, "maximum context length exceeded") {
		t.Fatalf("close message: %q", message)
	}
}

// ---------------------------------------------------------------------------
// concurrency
// ---------------------------------------------------------------------------

// TestConcurrentFitAndOverflowIndependent runs a fitting and an
// oversized request against the same alias: the gate outcome is
// per-request and the two requests must not share state.
func TestConcurrentFitAndOverflowIndependent(t *testing.T) {
	metas := scenarioMetas()
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			okExecResponse(`{"model":"first"}`),
			okExecResponse(`{"model":"second"}`),
		},
	}}
	r := metaRouter(c, metas, nil)

	small := ctxReq(bodyInputTokens(t, 10000))
	large := ctxReq(bodyInputTokens(t, 210000))
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, req := range []executor.ExecRequest{small, large} {
		wg.Add(1)
		go func(req executor.ExecRequest) {
			defer wg.Done()
			<-start
			_, _, err := r.Execute(context.Background(), req, cfg, testDeps())
			errs <- err
		}(req)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent request failed: %v", err)
		}
	}
	// The small request must have executed SWE and the large one DeepSeek —
	// exactly once each, in whichever order the scheduler ran them.
	var swe, deep int
	for _, model := range executedModels(t, c) {
		switch model {
		case "swe":
			swe++
		case "deep":
			deep++
		default:
			t.Fatalf("unexpected target %q", model)
		}
	}
	if swe != 1 || deep != 1 {
		t.Fatalf("per-request eligibility leaked: swe=%d deep=%d", swe, deep)
	}
}

// ---------------------------------------------------------------------------
// request-scoped history + status
// ---------------------------------------------------------------------------

func TestRouteHistoryScopedFields(t *testing.T) {
	metas := map[string]modelmeta.Meta{
		"swe":  metaEntry(100000, 64000),
		"deep": metaEntry(deepContext, 64000),
	}
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"deep"}`)},
	}}
	r := metaRouter(c, metas, nil)
	if _, _, err := r.Execute(context.Background(), ctxReq(bodyInputTokens(t, 210000)), cfg, testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}

	skip, ok := findRouteEvent(r, "ctx_skip", "swe")
	if !ok {
		t.Fatalf("ctx_skip missing: %v", r.Recent(16))
	}
	if skip.RequestID != "cb-1" || skip.InputTokens < 210000 || skip.OutputBudget != 64000 ||
		skip.ContextLimit != 100000 || skip.Decision != "ctx_skip" || skip.SkipReason != "context" {
		t.Fatalf("ctx_skip scoped fields: %+v", skip)
	}
	sel, ok := findRouteEvent(r, "selected", "deep")
	if !ok || sel.RequestID != "cb-1" || sel.Decision != "selected" ||
		sel.ContextLimit != deepContext || sel.OutputBudget != 64000 {
		t.Fatalf("selected scoped fields: %+v", sel)
	}
	// The scoped fields must actually serialize (non-empty).
	raw, err := json.Marshal(skip)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"request_id", "input_tokens", "output_budget", "context_limit", "decision", "skip_reason"} {
		if !strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("history JSON missing %q: %s", key, raw)
		}
	}
}

func TestStatusContextMetadata(t *testing.T) {
	metas := map[string]modelmeta.Meta{
		"swe":  metaEntry(sweContext, sweOutput),
		"deep": metaEntry(deepContext, deepOutput),
	}
	cfg := contextRouting(config.ContextPolicyAdaptive, 0, 64000)

	t.Run("resolved metadata and alias aggregate", func(t *testing.T) {
		r := metaRouter(&scriptedCaller{byMeth: map[string][]scriptedResult{}}, metas, nil)
		entry := statusAlias(t, Status(cfg, r), "ctx")
		if entry["context_policy"] != config.ContextPolicyAdaptive ||
			entry["context_window"] != deepContext || entry["max_output"] != deepOutput ||
			entry["context_source"] != "spec" || entry["max_output_source"] != "spec" {
			t.Fatalf("alias context metadata: %v", entry)
		}
		swe := statusTarget(t, entry, "swe")
		if swe["context_window"] != sweContext || swe["max_output"] != sweOutput ||
			swe["context_source"] != "spec" {
			t.Fatalf("swe target metadata: %v", swe)
		}
	})

	t.Run("target override wins", func(t *testing.T) {
		over := contextRouting(config.ContextPolicyAdaptive, 0, 64000)
		over.VirtualModels["ctx"].Targets[1].ContextWindow = 123456
		over.VirtualModels["ctx"].Targets[1].MaxOutput = 23456
		r := metaRouter(&scriptedCaller{byMeth: map[string][]scriptedResult{}}, metas, nil)
		deep := statusTarget(t, statusAlias(t, Status(over, r), "ctx"), "deep")
		if deep["context_window"] != int64(123456) || deep["max_output"] != int64(23456) ||
			deep["context_source"] != "override" || deep["max_output_source"] != "override" {
			t.Fatalf("target override not surfaced: %v", deep)
		}
	})

	t.Run("nil MetaFor reports unknown/zero", func(t *testing.T) {
		r := newRouter(t, &scriptedCaller{byMeth: map[string][]scriptedResult{}})
		entry := statusAlias(t, Status(testRouting(), r), "coding-auto")
		if entry["context_policy"] != "" || entry["context_window"] != int64(0) ||
			entry["max_output"] != int64(0) || entry["context_source"] != "unknown" {
			t.Fatalf("nil MetaFor status: %v", entry)
		}
		swe := statusTarget(t, entry, "prov-b/m2")
		if swe["context_window"] != int64(0) || swe["context_source"] != "unknown" {
			t.Fatalf("nil MetaFor target status: %v", swe)
		}
	})
}

// statusAlias finds one alias entry by name.
func statusAlias(t *testing.T, status []map[string]any, alias string) map[string]any {
	t.Helper()
	for _, entry := range status {
		if entry["alias"] == alias {
			return entry
		}
	}
	t.Fatalf("alias %q missing from status: %v", alias, status)
	return nil
}

// statusTarget finds one target entry inside an alias entry.
func statusTarget(t *testing.T, alias map[string]any, model string) map[string]any {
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
