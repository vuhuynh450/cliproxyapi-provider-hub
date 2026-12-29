package router

// Runtime reasoning-effort enforcement tests
// (docs/SMART_ROUTING_REASONING_PROMPT.md §4-§5): auto/fixed/legacy
// modes, pre-upstream validation (0 host calls on rejection), the
// per-request fallback snapshot and the status surface.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

// levelMeta builds a Meta with a verified reasoning-level set.
func levelMeta(levels ...string) modelmeta.Meta {
	return modelmeta.Meta{Levels: levels, LevelsSource: modelmeta.SourceSpec}
}

// reasoningRouter wires a Router whose MetaFor answers from a model-id map
// of reasoning levels (nil/absent model -> Meta{} = missing data).
func reasoningRouter(c *scriptedCaller, levels map[string][]string) *Router {
	return New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Logf:         func(string, string, ...any) {},
		MetaFor: func(t config.RouteTarget) modelmeta.Meta {
			if lv, ok := levels[t.Model]; ok {
				return levelMeta(lv...)
			}
			return modelmeta.Meta{}
		},
	})
}

// reasoningRouting builds a two-target alias "smart/reas" with the given
// mode/fixed effort and optional per-target overrides.
func reasoningRouting(mode, fixed string, t1Reasoning, t2Reasoning string) config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"reas": {
				Alias: "reas", Enabled: true,
				ReasoningMode: mode, FixedEffort: fixed,
				Targets: []config.RouteTarget{
					{Model: "m-a", Reasoning: t1Reasoning, Enabled: true},
					{Model: "m-b", Reasoning: t2Reasoning, Enabled: true},
				},
			},
		},
	}
}

// reasoningReq builds a smart/reas request with a custom payload body.
func reasoningReq(body string) executor.ExecRequest {
	req := smartReq("smart/reas")
	req.Payload = []byte(body)
	return req
}

const baseBody = `{"model":"smart/reas","messages":[{"role":"user","content":"hi"}]}`

// execBody decodes the wire body of the i-th host.model.execute call.
func execBody(t *testing.T, c *scriptedCaller, i int) map[string]any {
	t.Helper()
	reqs := c.callsTo(upstream.MethodHostModelExecute)
	if i >= len(reqs) {
		t.Fatalf("host.model.execute call %d missing (have %d)", i, len(reqs))
	}
	var wr hostModelExecRequest
	if err := json.Unmarshal(reqs[i], &wr); err != nil {
		t.Fatalf("decode wire request: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(wr.Body, &body); err != nil {
		t.Fatalf("decode wire body: %v", err)
	}
	return body
}

// streamBody decodes the wire body of the i-th execute_stream call.
func streamBody(t *testing.T, c *scriptedCaller, i int) map[string]any {
	t.Helper()
	reqs := c.callsTo(upstream.MethodHostModelExecuteStream)
	if i >= len(reqs) {
		t.Fatalf("host.model.execute_stream call %d missing (have %d)", i, len(reqs))
	}
	var wr hostModelExecRequest
	if err := json.Unmarshal(reqs[i], &wr); err != nil {
		t.Fatalf("decode wire request: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(wr.Body, &body); err != nil {
		t.Fatalf("decode wire body: %v", err)
	}
	return body
}

// wantStatusError asserts the error envelope code + HTTP status.
func wantStatusError(t *testing.T, err error, code string, status int) {
	t.Helper()
	var se *executor.StatusError
	if !errors.As(err, &se) {
		t.Fatalf("want *executor.StatusError %s/%d, got %v", code, status, err)
	}
	if se.Code != code || se.HTTPStatus != status || se.Retryable {
		t.Fatalf("want %s/%d non-retryable, got %+v", code, status, se)
	}
}

// ---------------------------------------------------------------------------
// auto mode
// ---------------------------------------------------------------------------

func TestAutoValidEffortForwardedToEveryTarget(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high", "max"}, "m-b": {"low", "high", "max"}}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")

	// First target fails 429 -> fallback must carry the SAME canonical
	// effort to the second target (one snapshot per request).
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota")},
			okExecResponse(`{"model":"m-b"}`),
		},
	}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":" HIGH ","messages":[]}`)
	if _, _, err := r.Execute(context.Background(), req, cfg, testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got := c.count(upstream.MethodHostModelExecute); got != 2 {
		t.Fatalf("want 2 attempts, got %d", got)
	}
	for i := 0; i < 2; i++ {
		body := execBody(t, c, i)
		if body["reasoning_effort"] != "high" {
			t.Fatalf("attempt %d effort = %v, want canonical high: %v", i, body["reasoning_effort"], body)
		}
	}
}

func TestAutoInvalidEffortRejectedBeforeUpstream(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"ultra","messages":[]}`)
	_, handled, err := r.Execute(context.Background(), req, cfg, testDeps())
	if !handled {
		t.Fatalf("alias must stay handled")
	}
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	se := err.(*executor.StatusError)
	if !strings.Contains(se.Message, "high") || !strings.Contains(se.Message, "low") {
		t.Fatalf("error must list valid levels: %q", se.Message)
	}
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("rejected request must not reach upstream: %d calls", got)
	}
}

func TestAutoConflictRejectedBeforeUpstream(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"low","reasoning":{"effort":"high"},"messages":[]}`)
	_, _, err := r.Execute(context.Background(), req, cfg, testDeps())
	wantStatusError(t, err, "reasoning_effort_conflict", http.StatusBadRequest)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("conflict must not reach upstream: %d calls", got)
	}
}

func TestAutoAbsentEffortStampsNothing(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := reasoningRouter(c, levels)
	if _, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	body := execBody(t, c, 0)
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("absent client effort must not stamp: %v", body)
	}
}

func TestAutoTargetOverrideIsInert(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	// m-a carries a legacy-style override; auto mode must ignore it.
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "max", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := reasoningRouter(c, levels)
	if _, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	body := execBody(t, c, 0)
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("inert override must not stamp under auto: %v", body)
	}
}

func TestAutoReasoningObjectEffortCanonicalized(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning":{"effort":"high","summary":"auto"},"messages":[]}`)
	if _, _, err := r.Execute(context.Background(), req, cfg, testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	body := execBody(t, c, 0)
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning.effort must canonicalize to reasoning_effort: %v", body)
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning == nil {
		t.Fatalf("non-effort reasoning fields must survive: %v", body)
	}
	if _, has := reasoning["effort"]; has {
		t.Fatalf("reasoning.effort must be cleaned once stamped: %v", reasoning)
	}
	if reasoning["summary"] != "auto" {
		t.Fatalf("reasoning.summary must be preserved: %v", reasoning)
	}
}

func TestAutoEmptyIntersectionRejectsAnyEffort(t *testing.T) {
	// m-a and m-b share no level -> empty_intersection.
	levels := map[string][]string{"m-a": {"low"}, "m-b": {"high"}}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"low","messages":[]}`)
	_, _, err := r.Execute(context.Background(), req, cfg, testDeps())
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("empty intersection must reject before upstream: %d calls", got)
	}
}

func TestAutoMissingMetadataRejectsObservedEffort(t *testing.T) {
	// missing_data: the intersection cannot be verified, so an observed
	// client effort is REJECTED 400 before any upstream call (never
	// forwarded blind) — the message must say verification is impossible
	// and tell the client to drop the field (closeout §2).
	levels := map[string][]string{}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"max","messages":[]}`)
	_, handled, err := r.Execute(context.Background(), req, cfg, testDeps())
	if !handled {
		t.Fatalf("alias must stay handled")
	}
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	se := err.(*executor.StatusError)
	if !strings.Contains(se.Message, "missing_data") &&
		!strings.Contains(strings.ToLower(se.Message), "verif") &&
		!strings.Contains(strings.ToLower(se.Message), "unverified") {
		t.Fatalf("error must say metadata is unverifiable: %q", se.Message)
	}
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("rejected request must not reach upstream: %d calls", got)
	}
	// The reasoning.effort wire form is rejected the same way.
	_, _, err = r.Execute(context.Background(),
		reasoningReq(`{"model":"smart/reas","reasoning":{"effort":"high"},"messages":[]}`), cfg, testDeps())
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("reasoning.effort must not reach upstream: %d calls", got)
	}
}

func TestAutoMissingMetadataRejectsEffortStream(t *testing.T) {
	// Same rejection on the streaming path: 0 upstream stream opens.
	levels := map[string][]string{}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	sk := &sink{}
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"max","messages":[]}`)
	_, handled, err := r.ExecuteStream(context.Background(), req, "s1", sk, cfg, testDeps())
	if !handled {
		t.Fatalf("alias must stay handled")
	}
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	if got := c.count(upstream.MethodHostModelExecuteStream); got != 0 {
		t.Fatalf("rejected stream must not open upstream: %d calls", got)
	}
}

func TestAutoMissingMetadataAbsentEffortPassesThrough(t *testing.T) {
	// Absent client effort under missing_data keeps the pre-feature
	// behavior: nothing is stamped and nothing is cleaned — the upstream
	// default applies (closeout §2: "client bỏ trống vẫn chạy theo mặc
	// định upstream").
	levels := map[string][]string{}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := reasoningRouter(c, levels)
	if _, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps()); err != nil {
		t.Fatalf("absent effort must not be blocked: %v", err)
	}
	body := execBody(t, c, 0)
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("absent effort must not stamp under missing_data: %v", body)
	}
}

func TestAutoMalformedEffortRejected(t *testing.T) {
	// A present-but-malformed effort (non-string or whitespace-only) is
	// observable input: auto/fixed reject it 400 before upstream — it is
	// never forwarded blind (spec §5).
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	for name, tc := range map[string]struct {
		mode string
		body string
	}{
		"auto non-string":        {config.ReasoningModeAuto, `{"model":"smart/reas","reasoning_effort":5,"messages":[]}`},
		"auto whitespace":        {config.ReasoningModeAuto, `{"model":"smart/reas","reasoning_effort":"   ","messages":[]}`},
		"auto object effort":     {config.ReasoningModeAuto, `{"model":"smart/reas","reasoning":{"effort":{"x":1}},"messages":[]}`},
		"auto reasoning string":  {config.ReasoningModeAuto, `{"model":"smart/reas","reasoning":"high","messages":[]}`},
		"auto reasoning bool":    {config.ReasoningModeAuto, `{"model":"smart/reas","reasoning":true,"messages":[]}`},
		"fixed reasoning string": {config.ReasoningModeFixed, `{"model":"smart/reas","reasoning":"high","messages":[]}`},
		"fixed non-string":       {config.ReasoningModeFixed, `{"model":"smart/reas","reasoning_effort":true,"messages":[]}`},
		"auto valid+malformed":   {config.ReasoningModeAuto, `{"model":"smart/reas","reasoning_effort":"low","reasoning":{"effort":7},"messages":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			fixed := ""
			if tc.mode == config.ReasoningModeFixed {
				fixed = "high"
			}
			cfg := reasoningRouting(tc.mode, fixed, "", "")
			c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
			r := reasoningRouter(c, levels)
			_, handled, err := r.Execute(context.Background(), reasoningReq(tc.body), cfg, testDeps())
			if !handled {
				t.Fatalf("alias must stay handled")
			}
			wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
			if got := c.count(upstream.MethodHostModelExecute); got != 0 {
				t.Fatalf("malformed effort must not reach upstream: %d calls", got)
			}
		})
	}
}

func TestLegacyMalformedEffortIgnored(t *testing.T) {
	// Legacy never validates client input — even a malformed effort
	// forwards untouched (pre-feature contract).
	cfg := reasoningRouting("", "", "low", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := reasoningRouter(c, map[string][]string{"m-a": {"low"}, "m-b": {"low"}})
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":42,"messages":[]}`)
	if _, _, err := r.Execute(context.Background(), req, cfg, testDeps()); err != nil {
		t.Fatalf("legacy must not validate: %v", err)
	}
	body := execBody(t, c, 0)
	// Legacy stamps the per-target override; the malformed client value
	// is overwritten by the override stamp (pre-feature behavior).
	if body["reasoning_effort"] != "low" {
		t.Fatalf("legacy override stamp = %v", body["reasoning_effort"])
	}
}

// ---------------------------------------------------------------------------
// fixed mode
// ---------------------------------------------------------------------------

func TestFixedAbsentStampsFixedEffort(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeFixed, "high", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota")},
			okExecResponse(`{"model":"m-b"}`),
		},
	}}
	r := reasoningRouter(c, levels)
	if _, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	for i := 0; i < 2; i++ {
		if got := execBody(t, c, i)["reasoning_effort"]; got != "high" {
			t.Fatalf("attempt %d must stamp fixed effort, got %v", i, got)
		}
	}
}

func TestFixedClientMismatchRejected(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeFixed, "high", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"low","messages":[]}`)
	_, _, err := r.Execute(context.Background(), req, cfg, testDeps())
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	se := err.(*executor.StatusError)
	if !strings.Contains(se.Message, "high") {
		t.Fatalf("error must name the enforced level: %q", se.Message)
	}
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("mismatch must not reach upstream: %d calls", got)
	}
}

func TestFixedClientMatchPasses(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeFixed, "high", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := reasoningRouter(c, levels)
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":" HIGH ","messages":[]}`)
	if _, _, err := r.Execute(context.Background(), req, cfg, testDeps()); err != nil {
		t.Fatalf("matching client effort must pass: %v", err)
	}
	if got := execBody(t, c, 0)["reasoning_effort"]; got != "high" {
		t.Fatalf("canonical fixed effort expected, got %v", got)
	}
}

func TestFixedNotInIntersectionIs409(t *testing.T) {
	// fixed "max" is outside the shared {low,high} -> stale config.
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeFixed, "max", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	_, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps())
	wantStatusError(t, err, "fixed_effort_invalid", http.StatusConflict)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("stale fixed config must not reach upstream: %d calls", got)
	}
}

func TestFixedMissingMetadataIs409(t *testing.T) {
	// missing_data: the fixed effort can no longer be proven — the request
	// is rejected 409 fixed_effort_invalid BEFORE upstream even when the
	// client omits the effort (closeout §1: runtime gate for every non-ok
	// state). No level is stamped.
	levels := map[string][]string{}
	cfg := reasoningRouting(config.ReasoningModeFixed, "high", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	_, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps())
	wantStatusError(t, err, "fixed_effort_invalid", http.StatusConflict)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("missing_data fixed must not reach upstream: %d calls", got)
	}
	// A client-sent matching effort is rejected the same way (the state
	// gate runs before the membership check).
	_, _, err = r.Execute(context.Background(),
		reasoningReq(`{"model":"smart/reas","reasoning_effort":"high","messages":[]}`), cfg, testDeps())
	wantStatusError(t, err, "fixed_effort_invalid", http.StatusConflict)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("missing_data fixed must not reach upstream: %d calls", got)
	}
}

func TestFixedMissingMetadataRecovers(t *testing.T) {
	// The stored fixed config is NOT deleted when metadata is missing:
	// once the level set verifies again (state ok + member), the same
	// alias serves requests with the fixed effort stamped.
	levels := map[string][]string{"m-a": {"low", "high"}}
	vm := &config.VirtualModel{
		Alias: "reas", Enabled: true,
		ReasoningMode: config.ReasoningModeFixed, FixedEffort: "high",
		Targets: []config.RouteTarget{
			{Model: "m-a", Enabled: true},
			{Model: "m-b", Enabled: true},
		},
	}
	cfg := config.Routing{Enabled: true, VirtualModels: map[string]*config.VirtualModel{"reas": vm}}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return c.call },
		CheckBinding: checkBindingOK("inst-a"),
		Logf:         func(string, string, ...any) {},
		MetaFor: func(t config.RouteTarget) modelmeta.Meta {
			if lv, ok := levels[t.Model]; ok {
				return levelMeta(lv...)
			}
			return modelmeta.Meta{}
		},
	})
	// m-b has no metadata -> missing_data -> 409, zero upstream calls.
	_, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps())
	wantStatusError(t, err, "fixed_effort_invalid", http.StatusConflict)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("missing_data must not reach upstream: %d calls", got)
	}
	// Metadata refresh: m-b verifies [low high] -> state ok, "high" is a
	// member -> the SAME request now succeeds with the fixed stamp.
	levels["m-b"] = []string{"low", "high"}
	if _, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps()); err != nil {
		t.Fatalf("recovered fixed alias must serve: %v", err)
	}
	if got := execBody(t, c, 0)["reasoning_effort"]; got != "high" {
		t.Fatalf("recovered effort stamp = %v, want high", got)
	}
}

func TestFixedUnsupportedStateIs409(t *testing.T) {
	// A target with an authoritative EMPTY level set (known source, no
	// levels) makes the intersection "unsupported" -> fixed is rejected
	// 409 before upstream.
	levels := map[string][]string{
		"m-a": {"low", "high"},
		"m-b": {}, // LevelsSource=spec + empty set = confirmed unsupported
	}
	cfg := reasoningRouting(config.ReasoningModeFixed, "high", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	_, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps())
	wantStatusError(t, err, "fixed_effort_invalid", http.StatusConflict)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("unsupported fixed must not reach upstream: %d calls", got)
	}
}

func TestFixedEmptyIntersectionIs409(t *testing.T) {
	levels := map[string][]string{"m-a": {"low"}, "m-b": {"high"}}
	cfg := reasoningRouting(config.ReasoningModeFixed, "low", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	_, _, err := r.Execute(context.Background(), reasoningReq(baseBody), cfg, testDeps())
	wantStatusError(t, err, "fixed_effort_invalid", http.StatusConflict)
	if got := c.count(upstream.MethodHostModelExecute); got != 0 {
		t.Fatalf("empty intersection must not reach upstream: %d calls", got)
	}
}

// ---------------------------------------------------------------------------
// legacy mode (backward compatibility)
// ---------------------------------------------------------------------------

func TestLegacyPerTargetOverridesUnchanged(t *testing.T) {
	// No reasoning_mode + per-target overrides -> derived legacy: each
	// target stamps its own level; client effort is never validated.
	cfg := reasoningRouting("", "", "low", "max")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {
			{err: hostErr(429, "quota")},
			okExecResponse(`{"model":"m-b"}`),
		},
	}}
	r := reasoningRouter(c, map[string][]string{
		"m-a": {"low", "high"}, "m-b": {"low", "high"},
	})
	// Even a meaningless/conflicting client effort forwards untouched.
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"bogus","reasoning":{"effort":"other"},"messages":[]}`)
	if _, _, err := r.Execute(context.Background(), req, cfg, testDeps()); err != nil {
		t.Fatalf("legacy must never validate client effort: %v", err)
	}
	if got := execBody(t, c, 0)["reasoning_effort"]; got != "low" {
		t.Fatalf("target 1 override must stamp: %v", got)
	}
	if got := execBody(t, c, 1)["reasoning_effort"]; got != "max" {
		t.Fatalf("target 2 override must stamp: %v", got)
	}
	// Legacy does not clean the client's reasoning object.
	if _, ok := execBody(t, c, 0)["reasoning"]; !ok {
		t.Fatalf("legacy must leave the client reasoning object intact")
	}
}

func TestLegacyNoOverrideLeavesClientEffort(t *testing.T) {
	cfg := reasoningRouting("", "", "", "") // no overrides -> derived auto actually
	// Force legacy explicitly is impossible via config (legacy is derived);
	// an unset mode WITHOUT overrides is auto — covered above. Here we pin
	// the derived-legacy path via a single override on a disabled target:
	// EffectiveReasoningMode still sees the override -> legacy, and the
	// enabled target has no override so nothing is stamped.
	cfg = config.Routing{Enabled: true, VirtualModels: map[string]*config.VirtualModel{
		"reas": {
			Alias: "reas", Enabled: true,
			Targets: []config.RouteTarget{
				{Model: "m-a", Enabled: true},
				{Model: "m-b", Reasoning: "low", Enabled: false},
			},
		},
	}}
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {okExecResponse(`{"model":"m-a"}`)},
	}}
	r := reasoningRouter(c, map[string][]string{"m-a": {"low"}})
	if mode := config.EffectiveReasoningMode(cfg.VirtualModels["reas"]); mode != config.ReasoningModeLegacy {
		t.Fatalf("disabled-target override must still derive legacy, got %q", mode)
	}
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"high","messages":[]}`)
	if _, _, err := r.Execute(context.Background(), req, cfg, testDeps()); err != nil {
		t.Fatalf("execute: %v", err)
	}
	// No override on the enabled target -> client's own effort rides
	// through untouched (legacy passthrough).
	if got := execBody(t, c, 0)["reasoning_effort"]; got != "high" {
		t.Fatalf("client effort must pass through in legacy: %v", got)
	}
}

// ---------------------------------------------------------------------------
// streaming
// ---------------------------------------------------------------------------

func TestStreamValidationBeforeOpen(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{}}
	r := reasoningRouter(c, levels)
	sk := &sink{}
	req := reasoningReq(`{"model":"smart/reas","reasoning_effort":"nope","messages":[]}`)
	_, handled, err := r.ExecuteStream(context.Background(), req, "s1", sk, cfg, testDeps())
	if !handled {
		t.Fatalf("alias must stay handled")
	}
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	if got := c.count(upstream.MethodHostModelExecuteStream); got != 0 {
		t.Fatalf("invalid stream request must not open upstream: %d calls", got)
	}
	if payloads, closed, _ := sk.snapshot(); closed || len(payloads) > 0 {
		t.Fatalf("client stream must not be touched")
	}
}

func TestStreamFixedEffortStamped(t *testing.T) {
	levels := map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high"}}
	cfg := reasoningRouting(config.ReasoningModeFixed, "low", "", "")
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecuteStream: {streamOpen("hs-r")},
		upstream.MethodHostModelStreamRead: {
			{result: hostModelStreamReadResponse{Payload: []byte(`{"x":1}`), Done: true}},
		},
	}}
	sk := &sink{}
	r := reasoningRouter(c, levels)
	if _, _, err := r.ExecuteStream(context.Background(), reasoningReq(baseBody), "s1", sk, cfg, testDeps()); err != nil {
		t.Fatalf("stream: %v", err)
	}
	waitFor(t, sk.isClosed, "pump close")
	if got := streamBody(t, c, 0)["reasoning_effort"]; got != "low" {
		t.Fatalf("stream body must stamp fixed effort: %v", got)
	}
}

// ---------------------------------------------------------------------------
// status surface
// ---------------------------------------------------------------------------

func TestStatusReasoningSurface(t *testing.T) {
	// router.Status carries per-target reasoning metadata only; the
	// alias-level surface (mode/intersection/warnings) is merged by the
	// management layer (enrichRoutingViews) — covered in manage_test.
	cfg := config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"auto-alias": {
				Alias: "auto-alias", Enabled: true, ReasoningMode: config.ReasoningModeAuto,
				Targets: []config.RouteTarget{
					{Model: "m-a", Enabled: true},
					{Model: "m-b", Enabled: true},
				},
			},
		},
	}
	r := reasoningRouter(&scriptedCaller{byMeth: map[string][]scriptedResult{}},
		map[string][]string{"m-a": {"low", "high"}, "m-b": {"low", "high", "max"}})
	status := Status(cfg, r)

	auto := statusEntryFor(t, status, "auto-alias")
	ma := statusTargetFor(t, auto, "m-a")
	if ma["reasoning_state"] != "ok" || ma["reasoning_levels_source"] != "spec" {
		t.Fatalf("m-a level fields: %v", ma)
	}
	if lv, _ := ma["reasoning_levels"].([]string); len(lv) != 2 {
		t.Fatalf("m-a levels: %v", ma["reasoning_levels"])
	}
	mb := statusTargetFor(t, auto, "m-b")
	if lv, _ := mb["reasoning_levels"].([]string); len(lv) != 3 {
		t.Fatalf("m-b levels: %v", mb["reasoning_levels"])
	}
}

func TestStatusReasoningMissingAndUnsupported(t *testing.T) {
	cfg := config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"mix": {
				Alias: "mix", Enabled: true, ReasoningMode: config.ReasoningModeAuto,
				Targets: []config.RouteTarget{
					{Model: "known", Enabled: true},
					{Model: "unknown-model", Enabled: true},
					{Model: "no-levels", Enabled: true},
				},
			},
		},
	}
	r := New(Options{
		CallerFor:    func() upstream.Caller { return nil },
		CheckBinding: checkBindingOK("inst-a"),
		Logf:         func(string, string, ...any) {},
		MetaFor: func(t config.RouteTarget) modelmeta.Meta {
			switch t.Model {
			case "known":
				return levelMeta("low", "high")
			case "no-levels":
				return modelmeta.Meta{LevelsSource: modelmeta.SourceSpec} // known-empty
			default:
				return modelmeta.Meta{}
			}
		},
	})
	entry := statusEntryFor(t, Status(cfg, r), "mix")
	if statusTargetFor(t, entry, "unknown-model")["reasoning_state"] != "missing_data" {
		t.Fatalf("unknown source must be missing_data")
	}
	if statusTargetFor(t, entry, "no-levels")["reasoning_state"] != "unsupported" {
		t.Fatalf("known-empty must be unsupported")
	}
	// The alias-level verdict (unsupported wins over missing) is
	// exercised through the management enrichment tests in manage_test.
}

// TestReasoningCooldownDoesNotShrinkIntersection: cooldown/quota state
// is runtime health, not metadata — the intersection and validation
// ignore it (spec §3.4: a target only cooling down keeps its levels in
// the computation).
func TestReasoningCooldownDoesNotShrinkIntersection(t *testing.T) {
	c := &scriptedCaller{byMeth: map[string][]scriptedResult{
		upstream.MethodHostModelExecute: {{result: hostModelExecResponse{StatusCode: 200, Body: []byte(`{"ok":true}`)}}},
	}}
	r := reasoningRouter(c, map[string][]string{
		"m-a": {"low", "high"},
		"m-b": {"low", "high", "max"},
	})
	// Force m-a into cooldown far in the future — it will never serve.
	r.mu.Lock()
	r.cooldowns["m-a"] = &targetState{until: r.opts.Now().Add(3600e9), failures: 3}
	r.mu.Unlock()

	// Intersection still includes m-a's constraint: max is NOT valid
	// even though m-a is cooling down (m-b alone would allow it).
	rt := reasoningRouting(config.ReasoningModeAuto, "", "", "")
	_, handled, err := r.Execute(context.Background(), reasoningReq(`{"model":"smart/reas","reasoning_effort":"max"}`), rt, testDeps())
	if !handled || err == nil {
		t.Fatalf("want rejection, handled=%v err=%v", handled, err)
	}
	wantStatusError(t, err, "invalid_reasoning_effort", http.StatusBadRequest)
	if got := len(c.callsTo(upstream.MethodHostModelExecute)); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}

	// And a valid level still routes to the surviving target with the
	// effort intact.
	_, handled, err = r.Execute(context.Background(), reasoningReq(`{"model":"smart/reas","reasoning_effort":"high"}`), rt, testDeps())
	if err != nil || !handled {
		t.Fatalf("valid request failed: %v", err)
	}
	if got := execBody(t, c, 0)["reasoning_effort"]; got != "high" {
		t.Fatalf("effort = %v, want high", got)
	}
}
