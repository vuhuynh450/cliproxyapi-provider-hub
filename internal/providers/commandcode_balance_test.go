package providers

// Balance/Usage coverage for the commandcode billing chain. Response
// bodies mirror the POC mock fixtures (poc/mocks/main.go) — the live
// verified envelope shapes: whoami {user,org,limits?}, subscriptions
// {data:{planId,status,...}}, credits {credits:{...},windowLimits:{...}},
// summary flat totals.

import (
	"context"
	"encoding/json"
	"errors"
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
// deadlines records the per-request context deadline the caller gave each
// leg — the plan chain's per-leg timeout budget asserts on it.
type ccBillFake struct {
	mu        sync.Mutex
	paths     []string
	deadlines map[string]time.Duration
	serve     map[string]func() (int, string, map[string][]string)
	stream    func(n int, req upstream.Request) (upstream.Stream, error)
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

func (f *ccBillFake) Do(ctx context.Context, req upstream.Request) (upstream.Response, error) {
	key := reqKey(req.URL)
	f.mu.Lock()
	f.paths = append(f.paths, key)
	if dl, ok := ctx.Deadline(); ok {
		if f.deadlines == nil {
			f.deadlines = map[string]time.Duration{}
		}
		f.deadlines[key] = time.Until(dl)
	}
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

// deadline reports the caller-side remaining budget captured when the
// given leg was last requested (zero when the leg never ran).
func (f *ccBillFake) deadline(key string) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deadlines[key]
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
		// Real-shape credits: no planId on live accounts (CC-4 live
		// verification) — freeCredits/thresholds/sandboxAccess present,
		// remainingMonthly kept for quota rendering.
		"/alpha/billing/credits?orgId=org_mock_1": ccJSON(fmt.Sprintf(`{
			"success":true,
			"credits":{"monthlyCredits":400,"remainingMonthly":317.5,
				"purchasedCredits":0,"freeCredits":0,
				"belowThreshold":false,"creditThreshold":0},
			"windowLimits":{"limited":false,
				"fiveHour":{"used":1.5,"cap":50,"resetAt":%d},
				"weekly":{"used":6,"cap":300,"resetAt":%d}},
			"sandboxAccess":false}`, fh, wk)),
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
	// Re-inject credits.credits.planId — the fallback leg plans that
	// still report it use (the real-shape fixture carries none).
	serve["/alpha/billing/credits?orgId=org_mock_1"] = ccJSON(`{
		"success":true,
		"credits":{"planId":"individual-pro-v1","monthlyCredits":400,
			"remainingMonthly":317.5,"purchasedCredits":0}}`)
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
	if _, ok := a.(CredentialInvalidator); !ok {
		t.Fatal("commandcode does not implement CredentialInvalidator")
	}
	if _, ok := a.(UsageReporter); !ok {
		t.Fatal("commandcode does not implement UsageReporter")
	}
	if _, ok := a.(PlanReporter); !ok {
		t.Fatal("commandcode does not implement PlanReporter")
	}
}

// TestPlanScopeEviction (review M1): removing a credential drops its
// cached whoami scope immediately via InvalidateCredential — the next
// Plan re-runs whoami instead of reusing the dead key's answer — and
// scope entries are age-bounded, so keys whose credential vanished
// without an explicit invalidate (file deleted by hand, external prune)
// cannot park in planScope forever.
func TestPlanScopeEviction(t *testing.T) {
	whoami := `{"success":true,"user":{"id":"u-1"},"org":null}`
	subs := `{"success":true,"data":{"status":"active","planId":"individual-go-v1"}}`
	credits := `{"success":true,"credits":{}}`
	inst := ccInst("", false)

	// Two credentials resolve their plans: each whoami caches a scope.
	f1 := ccPlanFixture(whoami, subs, credits)
	a := newCommandCode()
	for _, key := range []string{"user_gone", "user_stay"} {
		if _, _, err := a.Plan(context.Background(), f1, inst, key); err != nil {
			t.Fatalf("seed Plan(%s): %v", key, err)
		}
	}
	if len(a.planScope) != 2 {
		t.Fatalf("planScope = %d entries, want 2", len(a.planScope))
	}

	// Credential removed → its entries are deleted outright (secret
	// material must not linger keyed in the map), and the next Plan
	// for that key pays for whoami again.
	a.InvalidateCredential(inst, "user_gone")
	if _, ok := a.planScope[BaseURL(inst)+"\x00user_gone"]; ok {
		t.Fatal("removed credential's scope entry still cached")
	}
	f2 := ccPlanFixture(whoami, subs, credits)
	if _, _, err := a.Plan(context.Background(), f2, inst, "user_gone"); err != nil {
		t.Fatalf("re-Plan: %v", err)
	}
	if got := countHits(f2.hits(), "/alpha/whoami"); got != 1 {
		t.Fatalf("whoami hits after invalidate = %d, want 1", got)
	}
	// A second key's entry survives the single-credential drop; the
	// aux caches drop only their own entry too.
	if _, ok := a.planScope[BaseURL(inst)+"\x00user_stay"]; !ok {
		t.Fatal("sibling credential's scope evicted by InvalidateCredential")
	}
	a.auxBalance[BaseURL(inst)+"\x00user_gone"] = balanceEntry{fetched: time.Now()}
	a.InvalidateCredential(inst, "user_gone")
	if _, ok := a.auxBalance[BaseURL(inst)+"\x00user_gone"]; ok {
		t.Fatal("removed credential's balance entry still cached")
	}

	// Aged-out entries: an old answer expires (whoami re-runs) and the
	// read sweep reclaims it — the lazy-eviction horizon for keys whose
	// removal nobody reported.
	a.planScope[BaseURL(inst)+"\x00stale"] = ccPlanScopeEntry{orgID: "org_old", fetched: time.Now().Add(-2 * ccPlanScopeMaxAge)}
	a.planScope[BaseURL(inst)+"\x00other"] = ccPlanScopeEntry{orgID: "org_x", fetched: time.Now().Add(-2 * ccPlanScopeMaxAge)}
	if orgID, cached := a.ccPlanOrgScope(inst, "stale"); cached || orgID != "" {
		t.Fatalf("aged scope served: (%q,%v)", orgID, cached)
	}
	if _, ok := a.planScope[BaseURL(inst)+"\x00other"]; ok {
		t.Fatal("read sweep left an aged scope entry")
	}
}

// --- Plan chain (PlanReporter) --------------------------------------------
//
// The plan path is the CC-4 fix surface: whoami → subscriptions → credits
// fallback only; usage/summary never runs. Bodies are the live-verified
// shapes (whoami org:null / org:{id}, data-object subscription envelope,
// credits without planId).

// ccPlanFake builds a three-leg plan-chain fixture. whoamiBody answers
// the identity leg (org shape decides the subscriptions query scope);
// subBody answers the subscriptions envelope; creditsBody the fallback.
func ccPlanFixture(whoami, subs, credits string) *ccBillFake {
	return &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1":       ccJSON(whoami),
		"/alpha/billing/subscriptions": ccJSON(subs),
		"/alpha/billing/credits":       ccJSON(credits),
	}}
}

func countHits(paths []string, prefix string) int {
	n := 0
	for _, p := range paths {
		if strings.HasPrefix(p, prefix) {
			n++
		}
	}
	return n
}

// TestPlanChainHappyPath: the plan resolves off the subscriptions leg,
// the usage/summary endpoint is never touched, and each leg ran under
// its own budget (whoami ≤ 5s, subscriptions ≤ 15s — the 6.7s live leg
// that the old 10s overall cap could have cut).
func TestPlanChainHappyPath(t *testing.T) {
	fake := ccPlanFixture(
		`{"success":true,"user":{"id":"u-1"},"org":null}`,
		`{"success":true,"data":{"id":"s1","status":"active","orgId":null,"planId":"individual-pro-v1"}}`,
		`{"success":true,"credits":{"monthlyCredits":400},"sandboxAccess":false}`)
	a := newCommandCode()
	inst := ccInst("", false)

	planID, subStatus, err := a.Plan(context.Background(), fake, inst, "k")
	if err != nil || planID != "individual-pro-v1" || subStatus != "active" {
		t.Fatalf("Plan = (%q,%q,%v)", planID, subStatus, err)
	}
	paths := fake.hits()
	if countHits(paths, "/alpha/usage/") != 0 {
		t.Fatalf("plan chain must never run usage/summary: %v", paths)
	}
	if countHits(paths, "/alpha/billing/credits") != 0 {
		t.Fatalf("credits fallback ran despite a resolved subscription: %v", paths)
	}
	if got := fake.deadline("/alpha/whoami?limits=1"); got <= 0 || got > ccPlanWhoamiTimeout {
		t.Fatalf("whoami budget = %v, want ≤ %v", got, ccPlanWhoamiTimeout)
	}
	if got := fake.deadline("/alpha/billing/subscriptions"); got <= 0 || got > ccPlanSubscriptionsTimeout {
		t.Fatalf("subscriptions budget = %v, want ≤ %v", got, ccPlanSubscriptionsTimeout)
	}
}

// TestPlanGoV1Alias: the live-verified individual-go-v1 SKU resolves via
// the subscriptions leg (the regression that produced no_plan). Unknown
// SKUs still surface the raw id — never guessed.
func TestPlanGoV1Alias(t *testing.T) {
	if got := ccNormalizePlan("individual-go-v1"); got != "go" {
		t.Fatalf("alias individual-go-v1 = %q, want go", got)
	}
	fake := ccPlanFixture(
		`{"success":true,"org":null}`,
		`{"success":true,"data":{"status":"active","planId":"individual-go-v1"}}`,
		`{"success":true,"credits":{}}`)
	a := newCommandCode()
	if planID, _, err := a.Plan(context.Background(), fake, ccInst("", false), "k"); err != nil ||
		planID != "individual-go-v1" {
		t.Fatalf("Plan go-v1 = (%q,%v)", planID, err)
	}
}

// TestPlanOrgScopeCached: an answered whoami caches the org scope —
// including the explicit no-org answer — so a second Plan skips whoami
// entirely (reference #245).
func TestPlanOrgScopeCached(t *testing.T) {
	fake := ccPlanFixture(
		`{"success":true,"org":null}`,
		`{"success":true,"data":{"status":"active","planId":"individual-go-v1"}}`,
		`{"success":true,"credits":{}}`)
	a := newCommandCode()
	inst := ccInst("", false)

	for i := 0; i < 2; i++ {
		if _, _, err := a.Plan(context.Background(), fake, inst, "k"); err != nil {
			t.Fatalf("Plan %d: %v", i, err)
		}
	}
	if got := countHits(fake.hits(), "/alpha/whoami"); got != 1 {
		t.Fatalf("whoami hits = %d, want 1 (scope cached)", got)
	}
	if got := countHits(fake.hits(), "/alpha/billing/subscriptions"); got != 2 {
		t.Fatalf("subscriptions hits = %d, want 2", got)
	}
	// A different credential gets its own whoami.
	fake2 := &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1":                   ccJSON(`{"success":true,"org":{"id":"org_9"}}`),
		"/alpha/billing/subscriptions?orgId=org_9": ccJSON(`{"success":true,"data":{"status":"active","planId":"individual-pro-v1"}}`),
		"/alpha/billing/subscriptions":             ccJSON(`{"success":true,"data":{}}`),
	}}
	for i := 0; i < 2; i++ {
		pid, _, err := a.Plan(context.Background(), fake2, inst, "k2")
		if err != nil || pid != "individual-pro-v1" {
			t.Fatalf("scoped Plan %d = (%q,%v)", i, pid, err)
		}
	}
	if countHits(fake2.hits(), "/alpha/whoami") != 1 ||
		countHits(fake2.hits(), "/alpha/billing/subscriptions?orgId=org_9") != 2 {
		t.Fatalf("org-scoped hits wrong: %v", fake2.hits())
	}
}

// TestPlanWhoamiFailDegradesUnscoped: a failed whoami (non-401) caches
// nothing and the chain retries it while still resolving unscoped —
// personal accounts answer billing without an org scope.
func TestPlanWhoamiFailDegradesUnscoped(t *testing.T) {
	var whoamiCalls int
	var mu sync.Mutex
	fake := &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1": func() (int, string, map[string][]string) {
			mu.Lock()
			defer mu.Unlock()
			whoamiCalls++
			return 503, `{"error":"down"}`, nil
		},
		"/alpha/billing/subscriptions": ccJSON(`{"success":true,"data":{"status":"active","planId":"individual-go-v1"}}`),
		"/alpha/billing/credits":       ccJSON(`{"success":true,"credits":{}}`),
	}}
	a := newCommandCode()
	inst := ccInst("", false)
	for i := 0; i < 2; i++ {
		pid, _, err := a.Plan(context.Background(), fake, inst, "k")
		if err != nil || pid != "individual-go-v1" {
			t.Fatalf("Plan %d = (%q,%v)", i, pid, err)
		}
	}
	if whoamiCalls != 2 {
		t.Fatalf("whoami calls = %d, want 2 (failure caches nothing)", whoamiCalls)
	}
}

// TestPlanWhoami401ShortCircuits: a rejected credential answers
// immediately — billing legs must not run.
func TestPlanWhoami401ShortCircuits(t *testing.T) {
	fake := &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1": func() (int, string, map[string][]string) {
			return 401, `{"error":{"type":"authentication_error"}}`, nil
		},
	}}
	a := newCommandCode()
	_, _, err := a.Plan(context.Background(), fake, ccInst("", false), "bad-key")
	var pe *PlanError
	if err == nil || !errors.As(err, &pe) || pe.Leg != "whoami" || pe.Status != 401 {
		t.Fatalf("Plan err = %v", err)
	}
	for _, p := range fake.hits() {
		if p != "/alpha/whoami?limits=1" {
			t.Fatalf("billing leg ran after whoami 401: %v", fake.hits())
		}
	}
}

// TestPlanCreditsFallback: a plan-less subscription record defers to
// credits.credits.planId.
func TestPlanCreditsFallback(t *testing.T) {
	fake := ccPlanFixture(
		`{"success":true,"org":null}`,
		`{"success":true,"data":{"status":"active"}}`,
		`{"success":true,"credits":{"planId":"individual-pro-v1"}}`)
	a := newCommandCode()
	pid, _, err := a.Plan(context.Background(), fake, ccInst("", false), "k")
	if err != nil || pid != "individual-pro-v1" {
		t.Fatalf("Plan = (%q,%v)", pid, err)
	}
}

// TestPlanInactiveAndMissing: a non-bearing subscription status reports
// it (subscription_inactive at the caller), an empty data object reports
// nothing (subscription_missing).
func TestPlanInactiveAndMissing(t *testing.T) {
	a := newCommandCode()

	fake := ccPlanFixture(
		`{"success":true,"org":null}`,
		`{"success":true,"data":{"status":"canceled","planId":"individual-go-v1"}}`,
		`{"success":true,"credits":{}}`)
	pid, st, err := a.Plan(context.Background(), fake, ccInst("", false), "k")
	if err != nil || pid != "" || st != "canceled" {
		t.Fatalf("inactive = (%q,%q,%v)", pid, st, err)
	}

	fake2 := ccPlanFixture(
		`{"success":true,"org":null}`,
		`{"success":true,"data":{}}`,
		`{"success":true,"credits":{}}`)
	pid, st, err = a.Plan(context.Background(), fake2, ccInst("", false), "k")
	if err != nil || pid != "" || st != "" {
		t.Fatalf("missing = (%q,%q,%v)", pid, st, err)
	}
}

// TestPlanProximateError: when both billing legs fail the subscriptions
// error wins — it answered later in the chain. A plan-less subscriptions
// answer defers to the credits leg's failure instead.
func TestPlanProximateError(t *testing.T) {
	a := newCommandCode()
	inst := ccInst("", false)

	both := &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1": ccJSON(`{"success":true,"org":null}`),
		"/alpha/billing/subscriptions": func() (int, string, map[string][]string) {
			return 503, `{"error":"down"}`, nil
		},
		"/alpha/billing/credits": func() (int, string, map[string][]string) {
			return 429, `{"error":"slow"}`, nil
		},
	}}
	_, _, err := a.Plan(context.Background(), both, inst, "k")
	var pe *PlanError
	if err == nil || !errors.As(err, &pe) || pe.Leg != "subscriptions" || pe.Status != 503 {
		t.Fatalf("both-failed err = %v", err)
	}

	creditsOnly := &ccBillFake{serve: map[string]func() (int, string, map[string][]string){
		"/alpha/whoami?limits=1":       ccJSON(`{"success":true,"org":null}`),
		"/alpha/billing/subscriptions": ccJSON(`{"success":true,"data":{"status":"active"}}`),
		"/alpha/billing/credits": func() (int, string, map[string][]string) {
			return 500, `{"error":"down"}`, nil
		},
	}}
	_, _, err = a.Plan(context.Background(), creditsOnly, inst, "k")
	pe = nil
	if err == nil || !errors.As(err, &pe) || pe.Leg != "credits" || pe.Status != 500 {
		t.Fatalf("credits-failed err = %v", err)
	}
}
