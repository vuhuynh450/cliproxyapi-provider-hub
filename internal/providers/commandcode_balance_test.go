package providers

// Balance/Usage coverage for the commandcode billing chain. Response
// bodies mirror the POC mock fixtures (poc/mocks/main.go) — the live
// verified envelope shapes: whoami {user,org,limits?}, subscriptions
// {data:{planId,status,...}}, credits {credits:{...},windowLimits:{...}},
// summary flat totals.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ccBillFake serves the /alpha billing reads by path; bodies come from a
// per-path table so each test composes exactly the legs it wants.
type ccBillFake struct {
	mu     sync.Mutex
	paths  []string
	serve  map[string]func() (int, string, map[string][]string)
	stream func(n int, req upstream.Request) (upstream.Stream, error)
}

// reqKey normalizes a request URL to "path?query" (host agnostic).
func reqKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.RawQuery != "" {
		return u.Path + "?" + u.RawQuery
	}
	return u.Path
}

func (f *ccBillFake) Do(_ context.Context, req upstream.Request) (upstream.Response, error) {
	key := reqKey(req.URL)
	f.mu.Lock()
	f.paths = append(f.paths, key)
	h, ok := f.serve[key]
	f.mu.Unlock()
	if !ok {
		return upstream.Response{StatusCode: 404, Body: []byte(`{"error":{"type":"not_found","message":"no such endpoint"}}`)}, nil
	}
	status, body, headers := h()
	return upstream.Response{StatusCode: status, Headers: headers, Body: []byte(body)}, nil
}

func (f *ccBillFake) DoStream(_ context.Context, req upstream.Request) (upstream.Stream, error) {
	if f.stream != nil {
		return f.stream(0, req)
	}
	return nil, fmt.Errorf("cc test: unexpected stream request")
}

func (f *ccBillFake) hits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.paths...)
}

func ccJSON(s string) func() (int, string, map[string][]string) {
	return func() (int, string, map[string][]string) { return 200, s, nil }
}

// ccFullChain is the POC mock's happy path: pro plan, populated windows
// and credits, flat summary totals.
func ccFullChain(started time.Time) map[string]func() (int, string, map[string][]string) {
	fh := started.Add(5 * time.Hour).UnixMilli()
	wk := started.Add(6 * 24 * time.Hour).UnixMilli()
	return map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1": ccJSON(fmt.Sprintf(`{
			"success":true,
			"user":{"id":"u_mock_1","userName":"poc-cc-user"},
			"org":{"id":"org_mock_1"},
			"limits":{"limited":false,
				"fiveHour":{"used":1.5,"cap":50,"resetAt":%d},
				"weekly":{"used":6,"cap":300,"resetAt":%d}}}`, fh, wk)),
		"/alpha/billing/subscriptions?orgId=org_mock_1": ccJSON(`{
			"success":true,
			"data":{"planId":"individual-pro-v1","status":"active",
				"currentPeriodStart":"2026-10-01T00:00:00Z",
				"currentPeriodEnd":"2026-11-01T00:00:00Z"}}`),
		"/alpha/billing/credits?orgId=org_mock_1": ccJSON(fmt.Sprintf(`{
			"success":true,
			"credits":{"planId":"individual-pro-v1","monthlyCredits":400,
				"remainingMonthly":317.5,"extraCredits":0,"purchasedCredits":0},
			"windowLimits":{"limited":false,
				"fiveHour":{"used":1.5,"cap":50,"resetAt":%d},
				"weekly":{"used":6,"cap":300,"resetAt":%d}}}`, fh, wk)),
		"/alpha/usage/summary?orgId=org_mock_1": ccJSON(`{
			"success":true,"periodBasis":"billing-period",
			"totalCount":137,"totalTokensIn":550000,"totalTokensOut":89000,
			"totalTokens":639000,"totalCost":12.34,"totalMonthlyCredits":82.5}`),
		// UsageReporter runs standalone (no whoami first), so the summary
		// leg is unscoped — same totals upstream (reference: the scoped and
		// unscoped summaries were measured identical).
		"/alpha/usage/summary": ccJSON(`{
			"success":true,"periodBasis":"billing-period",
			"totalCount":137,"totalTokensIn":550000,"totalTokensOut":89000,
			"totalTokens":639000,"totalCost":12.34,"totalMonthlyCredits":82.5}`),
	}
}

func TestCCBalanceFullChain(t *testing.T) {
	started := time.Now()
	fake := &ccBillFake{serve: ccFullChain(started)}
	a := newCommandCode()
	inst := ccInst("http://cc.test", false)
	inst.ID = "cc-bal"

	raw, err := a.Balance(context.Background(), fake, inst, "user_key_1")
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("composite doc not JSON: %s", raw)
	}
	for _, leg := range []string{"whoami", "subscriptions", "credits", "usage"} {
		if doc[leg] == nil {
			t.Fatalf("composite missing %s leg: %s", leg, raw)
		}
	}
	// Org scope must flow from whoami onto the wave legs.
	paths := fake.hits()
	wantScope := map[string]bool{
		"/alpha/billing/subscriptions?orgId=org_mock_1": true,
		"/alpha/billing/credits?orgId=org_mock_1":       true,
		"/alpha/usage/summary?orgId=org_mock_1":         true,
	}
	for _, p := range paths[1:] { // paths[0] is whoami
		if !wantScope[p] {
			t.Fatalf("unscoped/unknown wave leg: %q (all: %v)", p, paths)
		}
	}
	if paths[0] != "/alpha/whoami?limits=1" {
		t.Fatalf("whoami did not run first: %v", paths)
	}

	// Plan extraction compatibility: the composite exposes the exact
	// ladder legs connect's ccPlanIDFromBalance walks
	// (subscriptions.data.planId status-gated → credits.credits.planId).
	sub := doc["subscriptions"].(map[string]any)["data"].(map[string]any)
	if sub["planId"] != "individual-pro-v1" || sub["status"] != "active" {
		t.Fatalf("subscription record = %v", sub)
	}
	if ccNormalizePlan(sub["planId"].(string)) != "pro" {
		t.Fatalf("plan normalize: %v", sub["planId"])
	}

	// Normalized view: windows percent-derived, credits + period,
	// purchased pool.
	nb := a.NormalizeBalance(raw)
	if nb == nil || nb.Session == nil || nb.Weekly == nil {
		t.Fatalf("normalized windows missing: %+v", nb)
	}
	if nb.Session.UsedPercent != 3 || nb.Session.RemainingPercent != 97 {
		t.Fatalf("session window = %+v", nb.Session)
	}
	if nb.Weekly.UsedPercent != 2 || nb.Weekly.RemainingPercent != 98 {
		t.Fatalf("weekly window = %+v", nb.Weekly)
	}
	if nb.Weekly.ResetsAt != started.Add(6*24*time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("weekly resets_at = %q", nb.Weekly.ResetsAt)
	}
	if nb.Credits == nil || nb.Credits.AllowanceUSD != 400 || nb.Credits.BalanceUSD != 317.5 || nb.Credits.UsedUSD != 82.5 {
		t.Fatalf("credits = %+v", nb.Credits)
	}
	if nb.Credits.PeriodFrom != "2026-10-01T00:00:00Z" || nb.Credits.PeriodUntil != "2026-11-01T00:00:00Z" {
		t.Fatalf("period = %+v", nb.Credits)
	}
	if nb.Purchased == nil || nb.Purchased.BalanceUSD != 0 {
		t.Fatalf("purchased = %+v", nb.Purchased)
	}
}

func TestCCBalanceSubscriptionsMissingFallsBackToCredits(t *testing.T) {
	started := time.Now()
	serve := ccFullChain(started)
	delete(serve, "/alpha/billing/subscriptions?orgId=org_mock_1") // 404
	a := newCommandCode()
	inst := ccInst("http://cc.test", false)

	fake := &ccBillFake{serve: serve}
	raw, err := a.Balance(context.Background(), fake, inst, "k")
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("composite doc not JSON: %s", raw)
	}
	if doc["subscriptions"] != nil {
		t.Fatalf("failed leg must be absent, not null: %s", raw)
	}
	errs := doc["errors"].(map[string]any)
	if !strings.Contains(errs["subscriptions"].(string), "404") {
		t.Fatalf("errors leg = %v", errs)
	}
	// credits.credits.planId is the ladder's second leg.
	if got := doc["credits"].(map[string]any)["credits"].(map[string]any)["planId"]; got != "individual-pro-v1" {
		t.Fatalf("credits planId = %v", got)
	}
	// Normalized still renders from the landed legs.
	if nb := a.NormalizeBalance(raw); nb == nil || nb.Session == nil {
		t.Fatalf("normalized = %+v", nb)
	}
}

func TestCCBalanceWhoami401FailsWholeChain(t *testing.T) {
	fake := &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1": func() (int, string, map[string][]string) {
			return 401, `{"error":{"type":"authentication_error","message":"invalid api key"}}`, nil
		},
	}}
	a := newCommandCode()
	inst := ccInst("http://cc.test", false)
	if _, err := a.Balance(context.Background(), fake, inst, "bad-key"); err == nil {
		t.Fatal("whoami 401 must fail the chain")
	} else if !strings.Contains(err.Error(), "whoami") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	// The wave must never start on a dead identity leg.
	for _, p := range fake.hits() {
		if p != "/alpha/whoami?limits=1" {
			t.Fatalf("billing leg ran after whoami failure: %v", fake.hits())
		}
	}
}

func TestCCBalanceAllWaveLegsFailedIsError(t *testing.T) {
	fake := &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1": ccJSON(`{"success":true,"user":{"id":"u1"}}`),
	}}
	a := newCommandCode()
	inst := ccInst("http://cc.test", false)
	if _, err := a.Balance(context.Background(), fake, inst, "k"); err == nil {
		t.Fatal("all-failed wave must error, not ship an empty doc")
	}
}

func TestCCBalanceCacheTTLAndInvalidator(t *testing.T) {
	started := time.Now()
	fake := &ccBillFake{serve: ccFullChain(started)}
	a := newCommandCode()
	inst := ccInst("http://cc.test", false)
	inst.ID = "cc-bal"

	for i := range 2 {
		if _, err := a.Balance(context.Background(), fake, inst, "k"); err != nil {
			t.Fatalf("Balance %d: %v", i, err)
		}
		if _, err := a.Usage(context.Background(), fake, inst, "k"); err != nil {
			t.Fatalf("Usage %d: %v", i, err)
		}
	}
	// Two Balance calls = 4 hits (whoami + 3 wave legs), cached second
	// round adds none; Usage adds one summary hit, also cached.
	if got := len(fake.hits()); got != 5 {
		t.Fatalf("hits = %d, want 5 (cached second round): %v", got, fake.hits())
	}
	a.InvalidateBalance(inst)
	if _, err := a.Balance(context.Background(), fake, inst, "k"); err != nil {
		t.Fatalf("Balance after invalidate: %v", err)
	}
	if _, err := a.Usage(context.Background(), fake, inst, "k"); err != nil {
		t.Fatalf("Usage after invalidate: %v", err)
	}
	if got := len(fake.hits()); got != 10 {
		t.Fatalf("hits after invalidate = %d, want 10: %v", got, fake.hits())
	}
}

func TestCCBalance429HonorsRetryAfter(t *testing.T) {
	started := time.Now()
	serve := ccFullChain(started)
	var once sync.Once
	orig := serve["/alpha/billing/credits?orgId=org_mock_1"]
	serve["/alpha/billing/credits?orgId=org_mock_1"] = func() (int, string, map[string][]string) {
		var throttled bool
		once.Do(func() { throttled = true })
		if throttled {
			return 429, `{"error":{"message":"slow down"}}`, map[string][]string{"Retry-After": {"1"}}
		}
		return orig()
	}
	fake := &ccBillFake{serve: serve}
	a := newCommandCode()
	inst := ccInst("http://cc.test", false)

	raw, err := a.Balance(context.Background(), fake, inst, "k")
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc["credits"] != nil {
		t.Fatalf("throttled credits leg must be absent: %s", raw)
	}
	if !strings.Contains(doc["errors"].(map[string]any)["credits"].(string), "429") {
		t.Fatalf("errors = %v", doc["errors"])
	}
	// The 429's Retry-After pins the whole composite entry; the second
	// call inside the window must serve from cache (still one throttled
	// leg total) rather than hammering the endpoint again.
	if _, err := a.Balance(context.Background(), fake, inst, "k"); err != nil {
		t.Fatalf("cached Balance: %v", err)
	}
	count := 0
	for _, p := range fake.hits() {
		if strings.HasPrefix(p, "/alpha/billing/credits") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("credits leg hits = %d, want 1 (Retry-After pinned cache)", count)
	}
}

func TestCCUsageNormalizesToCanonicalTotals(t *testing.T) {
	started := time.Now()
	fake := &ccBillFake{serve: ccFullChain(started)}
	a := newCommandCode()
	inst := ccInst("http://cc.test", false)
	raw, err := a.Usage(context.Background(), fake, inst, "k")
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	var doc struct {
		Totals struct {
			RequestCount int      `json:"request_count"`
			UsageUSD     *float64 `json:"usage_usd"`
			InputTokens  *float64 `json:"input_tokens"`
			OutputTokens *float64 `json:"output_tokens"`
		} `json:"totals"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("usage doc = %s", raw)
	}
	if doc.Totals.RequestCount != 137 || doc.Totals.UsageUSD == nil || *doc.Totals.UsageUSD != 12.34 ||
		doc.Totals.InputTokens == nil || *doc.Totals.InputTokens != 550000 ||
		doc.Totals.OutputTokens == nil || *doc.Totals.OutputTokens != 89000 {
		t.Fatalf("totals = %+v", doc.Totals)
	}
}

func TestCCInterfacesImplemented(t *testing.T) {
	a := Lookup("commandcode")
	if _, ok := a.(Balancer); !ok {
		t.Fatal("commandcode does not implement Balancer")
	}
	if _, ok := a.(BalanceNormalizer); !ok {
		t.Fatal("commandcode does not implement BalanceNormalizer")
	}
	if _, ok := a.(BalanceInvalidator); !ok {
		t.Fatal("commandcode does not implement BalanceInvalidator")
	}
	if _, ok := a.(UsageReporter); !ok {
		t.Fatal("commandcode does not implement UsageReporter")
	}
}
