// Command Code account reads — the Balancer / UsageReporter /
// BalanceNormalizer surface (research doc §A, reference
// src/rates-usage/usage.ts).
//
// One Balance call runs the CLI's own /usage-overlay chain:
// GET /alpha/whoami?limits=1 first (identity + org scope), then the
// org-scoped legs /alpha/billing/subscriptions + /alpha/billing/credits +
// /alpha/usage/summary as one parallel wave. Only the Bearer header
// travels (verified: usage.ts getJson sends authorization alone — the
// spoof headers belong to /alpha/generate, not the billing reads).
//
// Degradation mirrors the reference (ADR-0011): every leg fails on its
// own. whoami is the identity leg — its failure fails the whole fetch so
// a connect-time plan lookup never silently reports an unscoped account.
// The other legs land absent in the composite document; connect's
// ccPlanIDFromBalance walks the same ladder (subscriptions →
// credits.credits.planId) so a missing subscriptions leg can still yield
// a plan. A chain with zero successful payload legs is an error, not an
// empty document.
package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

const (
	// ccBillingLegTimeout bounds one billing leg. The reference budgets
	// 25 s per leg (live legs answer in 8–18 s); the caller's shorter
	// deadline (e.g. the 10 s connect-time plan lookup) still wins.
	ccBillingLegTimeout = 25 * time.Second
	// ccPlan*Timeout budgets one leg of the plan chain (CC-4 §B). Live
	// measurements: whoami ~2 s, subscriptions ~6.7 s, credits ~1 s —
	// the plan chain's worst case (5+15+8 = 28 s) fits the caller's
	// 30 s ccPlanTimeout with headroom, unlike the old 10 s cap which
	// could cut a healthy subscriptions leg mid-flight.
	ccPlanWhoamiTimeout        = 5 * time.Second
	ccPlanSubscriptionsTimeout = 15 * time.Second
	ccPlanCreditsTimeout       = 8 * time.Second
	// ccEpochMsFloor is the seconds/milliseconds boundary for resetAt
	// epochs (reference EPOCH_MS_FLOOR, issue #241 unit rule): values
	// below it are seconds, anything else milliseconds; <=0 means the
	// window is idle.
	ccEpochMsFloor = 1e12
	// ccPlanScopeMaxAge bounds a cached whoami org scope: an answered
	// whoami is treated as stable for this long, then re-probed — org
	// scope changes rarely (a workspace move is an account event, not a
	// request cadence). It is also the lazy eviction horizon for keys
	// whose credential vanished without an explicit invalidate (file
	// deleted by hand), so planScope cannot grow unbounded keyed by
	// dead secret material.
	ccPlanScopeMaxAge = 30 * time.Minute
)

// Balance implements Balancer. The returned document is the composite
// {"whoami":...,"subscriptions":...,"credits":...,"usage":...,"errors":...}
// — the raw leg payloads verbatim under their chain names so both the
// connect-time plan extraction (subscriptions/credits ladder) and the
// quota view's BalanceNormalizer read one consistent document. Results
// — including failures — are cached per (base URL, key) for
// a.balanceTTL; a 429 leg extends the entry to its Retry-After (capped),
// same as ollamacloud.
func (a *commandCode) Balance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error) {
	return a.ccAuxCached(ctx, up, inst, key, &a.auxBalance, a.fetchCCBalance)
}

// Usage implements UsageReporter: GET /alpha/usage/summary for one
// credential, translated into the canonical usage document
// ({totals:{request_count,usage_usd,input_tokens,output_tokens}}) the
// quota path parses. Upstream reports cycle totals only — no per-model
// groups or time buckets — so Groups/Buckets are absent and the derived
// weekly window never materializes (no data to window, not a guess).
// Cached under the same per-(instance,key) rules as Balance.
func (a *commandCode) Usage(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error) {
	return a.ccAuxCached(ctx, up, inst, key, &a.auxUsage, a.fetchCCUsage)
}

// InvalidateBalance implements BalanceInvalidator: drop the cached
// balance, usage and whoami-scope entries of every credential on this
// instance so the quota view's force-refresh and the plan force-refresh
// re-read live.
func (a *commandCode) InvalidateBalance(inst *Instance) {
	prefix := BaseURL(inst) + "\x00"
	a.mu.Lock()
	for k := range a.auxBalance {
		if strings.HasPrefix(k, prefix) {
			delete(a.auxBalance, k)
		}
	}
	for k := range a.auxUsage {
		if strings.HasPrefix(k, prefix) {
			delete(a.auxUsage, k)
		}
	}
	for k := range a.planScope {
		if strings.HasPrefix(k, prefix) {
			delete(a.planScope, k)
		}
	}
	a.mu.Unlock()
}

// ccAuxCached is the shared cache seam for the account-level reads —
// same hit/miss/store semantics as ollamacloud.auxCached (a cached
// failure must not hammer the upstream).
func (a *commandCode) ccAuxCached(ctx context.Context, up upstream.Upstream, inst *Instance, key string, cache *map[string]balanceEntry, fetch func(context.Context, upstream.Upstream, *Instance, string) (json.RawMessage, error, time.Duration)) (json.RawMessage, error) {
	cacheKey := BaseURL(inst) + "\x00" + key
	a.mu.Lock()
	if e, ok := (*cache)[cacheKey]; ok {
		ttl := e.ttl
		if ttl <= 0 {
			ttl = a.balanceTTL
		}
		if time.Since(e.fetched) < ttl {
			raw, err := e.raw, e.err
			a.mu.Unlock()
			return raw, err
		}
	}
	a.mu.Unlock()

	raw, err, ttl := fetch(ctx, up, inst, key)
	a.mu.Lock()
	(*cache)[cacheKey] = balanceEntry{raw: raw, err: err, fetched: time.Now(), ttl: ttl}
	a.mu.Unlock()
	return raw, err
}

// ccBillingGet performs one authenticated GET on a /alpha billing path,
// bounded by the given leg timeout (the caller's shorter deadline still
// wins). Authorization is the only header — the reference sends nothing
// else on these endpoints.
func (a *commandCode) ccBillingGet(ctx context.Context, up upstream.Upstream, inst *Instance, key, path string, timeout time.Duration) (upstream.Response, error) {
	if up == nil {
		return upstream.Response{}, fmt.Errorf("no upstream transport configured")
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	if timeout <= 0 {
		timeout = ccBillingLegTimeout
	}
	callCtx, cancel := context.WithTimeout(callCtx, timeout)
	defer cancel()
	return up.Do(callCtx, upstream.Request{
		Method:  http.MethodGet,
		URL:     BaseURL(inst) + path,
		Headers: keyHeader(inst, key),
	})
}

// ccLegResult is one billing leg's outcome: the decoded object on a 2xx,
// the classified error otherwise, plus the Retry-After-derived TTL a 429
// wants the cache entry to live.
type ccLegResult struct {
	doc map[string]any
	err error
	ttl time.Duration
}

// ccLeg reads one path into a decoded JSON object. success===false in a
// 2xx body is a leg miss, not data (reference applyCredits/applySummary
// rule). A non-object body or non-2xx status degrades the leg; the 429
// case reports its Retry-After TTL for the cache entry.
func (a *commandCode) ccLeg(ctx context.Context, up upstream.Upstream, inst *Instance, key, path string) ccLegResult {
	resp, err := a.ccBillingGet(ctx, up, inst, key, path, ccBillingLegTimeout)
	if err != nil {
		return ccLegResult{err: err}
	}
	ttl := retryAfterTTL(resp)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return ccLegResult{err: fmt.Errorf("%s: status %d", path, resp.StatusCode), ttl: ttl}
	}
	var doc map[string]any
	if json.Unmarshal(resp.Body, &doc) != nil {
		return ccLegResult{err: fmt.Errorf("%s: invalid JSON", path), ttl: ttl}
	}
	if doc["success"] == false {
		return ccLegResult{err: fmt.Errorf("%s: success=false", path), ttl: ttl}
	}
	return ccLegResult{doc: doc, ttl: ttl}
}

// fetchCCBalance runs the billing chain and composes the raw document.
// whoami runs first so the other legs can carry its org scope; the wave
// then runs in parallel (the reference's latency fix — the CLI's
// sequential overlay cost ~42 s). Each leg's failure lands under
// "errors"; a chain where no leg produced a payload is a fetch error.
func (a *commandCode) fetchCCBalance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error, time.Duration) {
	whoami := a.ccLeg(ctx, up, inst, key, "/alpha/whoami?limits=1")
	if whoami.err != nil {
		return nil, whoami.err, whoami.ttl
	}
	orgID := ""
	if org, ok := whoami.doc["org"].(map[string]any); ok {
		orgID, _ = org["id"].(string)
	}
	scope := ""
	if orgID != "" {
		scope = "?orgId=" + orgID
	}

	type named struct {
		name string
		res  ccLegResult
	}
	wave := make(chan named, 3)
	go func() {
		wave <- named{"subscriptions", a.ccLeg(ctx, up, inst, key, "/alpha/billing/subscriptions"+scope)}
	}()
	go func() { wave <- named{"credits", a.ccLeg(ctx, up, inst, key, "/alpha/billing/credits"+scope)} }()
	go func() { wave <- named{"usage", a.ccLeg(ctx, up, inst, key, "/alpha/usage/summary"+scope)} }()

	doc := map[string]any{"whoami": whoami.doc}
	errs := map[string]string{}
	var ttl time.Duration
	landed := 0
	for range 3 {
		leg := <-wave
		if leg.res.err != nil {
			errs[leg.name] = leg.res.err.Error()
			if leg.res.ttl > ttl {
				ttl = leg.res.ttl
			}
			continue
		}
		doc[leg.name] = leg.res.doc
		landed++
	}
	if len(errs) > 0 {
		doc["errors"] = errs
	}
	if landed == 0 {
		return nil, fmt.Errorf("billing chain: all legs failed"), ttl
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err, 0
	}
	return json.RawMessage(raw), nil, ttl
}

// fetchCCUsage reads the cycle-totals summary and reshapes it into the
// canonical usage document (totals.{request_count,usage_usd,
// input_tokens,output_tokens}). totalMonthlyCredits is a billing-pool
// figure, not request usage — it belongs to the balance composite and is
// deliberately not mapped here.
func (a *commandCode) fetchCCUsage(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error, time.Duration) {
	leg := a.ccLeg(ctx, up, inst, key, "/alpha/usage/summary")
	if leg.err != nil {
		return nil, leg.err, leg.ttl
	}
	totals := map[string]any{}
	if v, ok := leg.doc["totalCount"].(float64); ok {
		totals["request_count"] = v
	}
	if v, ok := leg.doc["totalCost"].(float64); ok {
		totals["usage_usd"] = v
	}
	if v, ok := leg.doc["totalTokensIn"].(float64); ok {
		totals["input_tokens"] = v
	}
	if v, ok := leg.doc["totalTokensOut"].(float64); ok {
		totals["output_tokens"] = v
	}
	out := map[string]any{"totals": totals}
	if v, ok := leg.doc["periodBasis"].(string); ok && v != "" {
		out["period_basis"] = v // diagnostic pass-through; no UsageStats field
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err, 0
	}
	return json.RawMessage(raw), nil, 0
}

// --- Plan chain (PlanReporter) ----------------------------------------------
//
// The plan path deliberately does NOT reuse the Balance composite: naming
// a plan only needs whoami (org scope) → billing/subscriptions → the
// billing/credits planId fallback. The usage/summary leg never runs, and
// each leg carries its own budget so a slow subscriptions read cannot be
// cut by the overall caller deadline.

// ccPlanLeg reads one path into a decoded JSON object for the plan chain,
// reporting failures as *PlanError so callers can classify per-cause
// codes. leg is the short leg name ("whoami", "subscriptions",
// "credits") and timeout the leg's own budget.
func (a *commandCode) ccPlanLeg(ctx context.Context, up upstream.Upstream, inst *Instance, key, leg, path string, timeout time.Duration) (map[string]any, error) {
	resp, err := a.ccBillingGet(ctx, up, inst, key, path, timeout)
	if err != nil {
		return nil, &PlanError{Leg: leg, Status: 0, Timeout: errors.Is(err, context.DeadlineExceeded), Cause: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &PlanError{Leg: leg, Status: resp.StatusCode,
			Cause: fmt.Errorf("%s: status %d", path, resp.StatusCode)}
	}
	var doc map[string]any
	if json.Unmarshal(resp.Body, &doc) != nil {
		return nil, &PlanError{Leg: leg, Status: resp.StatusCode,
			Cause: fmt.Errorf("%s: invalid JSON", path)}
	}
	if doc["success"] == false {
		return nil, &PlanError{Leg: leg, Status: resp.StatusCode,
			Cause: fmt.Errorf("%s: success=false", path)}
	}
	return doc, nil
}

// ccPlanScopeEntry is one cached whoami org scope: the orgID answer (""
// for a verified personal account) and when it was learned, so entries
// can age out instead of living for the adapter's lifetime.
type ccPlanScopeEntry struct {
	orgID   string
	fetched time.Time
}

// ccPlanOrgScope returns the credential's cached whoami org scope for the
// plan chain, or (ok=false) when whoami has not run yet (or its answer
// aged past ccPlanScopeMaxAge) for this key. The read sweep also drops
// every aged entry: credentials removed out-of-band never get an explicit
// InvalidateCredential, so their entries would otherwise linger —
// unbounded map growth keyed by raw secret material.
func (a *commandCode) ccPlanOrgScope(inst *Instance, key string) (orgID string, cached bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, e := range a.planScope {
		if time.Since(e.fetched) > ccPlanScopeMaxAge {
			delete(a.planScope, k)
		}
	}
	e, ok := a.planScope[BaseURL(inst)+"\x00"+key]
	return e.orgID, ok
}

func (a *commandCode) ccPlanSetOrgScope(inst *Instance, key, orgID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.planScope[BaseURL(inst)+"\x00"+key] = ccPlanScopeEntry{orgID: orgID, fetched: time.Now()}
}

// InvalidateCredential implements CredentialInvalidator: drop exactly one
// credential's cached account reads (balance/usage composite + plan org
// scope) when it is removed — disconnect, keyset prune, instance
// deletion. Sibling credentials keep their caches; in-flight fetches are
// unaffected (their result simply re-caches, same as InvalidateBalance).
func (a *commandCode) InvalidateCredential(inst *Instance, key string) {
	if inst == nil || key == "" {
		return
	}
	cacheKey := BaseURL(inst) + "\x00" + key
	a.mu.Lock()
	delete(a.auxBalance, cacheKey)
	delete(a.auxUsage, cacheKey)
	delete(a.planScope, cacheKey)
	a.mu.Unlock()
}

// ccPlanFromSubscriptions extracts (planID, subStatus) from a decoded
// /alpha/billing/subscriptions body in either wire form: the CLI's
// {data:{...}} envelope or a bare {data:[...]} list. planID is returned
// only for a plan-bearing status (active/trialing/past_due); when no
// record carries one, subStatus reports the status of the FIRST
// subscription object seen ("" when the payload lists no subscription at
// all) so the caller can tell "subscription exists but inactive" from
// "no subscription answered".
func ccPlanFromSubscriptions(doc map[string]any) (planID, subStatus string) {
	if doc == nil {
		return "", ""
	}
	data, ok := doc["data"]
	if !ok || data == nil {
		data = doc // tolerate a bare record/list
	}
	return ccPlanFromSubData(data)
}

func ccPlanFromSubData(data any) (planID, subStatus string) {
	switch t := data.(type) {
	case []any:
		for _, item := range t {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if subStatus == "" {
				subStatus, _ = m["status"].(string)
			}
			if planID == "" && ccPlanBearingStatus(strings.ToLower(subStatusOf(m))) {
				if id := ccSubPlanID(m); id != "" {
					planID = id
				}
			}
		}
	case map[string]any:
		if _, has := t["status"]; has {
			subStatus, _ = t["status"].(string)
			if ccPlanBearingStatus(strings.ToLower(subStatus)) {
				planID = ccSubPlanID(t)
			}
			return planID, subStatus
		}
		if inner, ok := t["data"]; ok {
			return ccPlanFromSubData(inner)
		}
	}
	return planID, subStatus
}

func subStatusOf(m map[string]any) string {
	s, _ := m["status"].(string)
	return s
}

// ccSubPlanID reads the plan id off one subscription object
// (planId/plan_id/plan — the same tolerance connect's ladder applies).
func ccSubPlanID(m map[string]any) string {
	for _, k := range []string{"planId", "plan_id", "plan"} {
		if id, ok := m[k].(string); ok && id != "" {
			return id
		}
	}
	return ""
}

func ccPlanBearingStatus(status string) bool {
	switch status {
	case "active", "trialing", "past_due":
		return true
	}
	return false
}

// ccPlanIDFromCredits reads the planId fallback off a decoded
// /alpha/billing/credits body (credits.credits.planId — absent on live
// Go accounts, kept for plans that still report it).
func ccPlanIDFromCredits(doc map[string]any) string {
	if cr, ok := doc["credits"].(map[string]any); ok {
		return ccSubPlanID(cr)
	}
	return ""
}

// Plan implements PlanReporter: the plan-only billing chain. whoami
// resolves (and caches) the credential's org scope; a whoami failure
// degrades to the unscoped legs rather than failing the plan — the
// exception is a 401, which names a rejected credential and reports it
// outright. subscriptions is the primary source; the credits leg runs
// whenever it did not yield a plan id (failed or plan-less). When both
// legs fail, the most proximate leg's error wins — a whoami outage is
// already degraded past, only a credential rejection short-circuits.
func (a *commandCode) Plan(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (planID, subStatus string, err error) {
	orgID, scoped := a.ccPlanOrgScope(inst, key)
	if !scoped {
		doc, werr := a.ccPlanLeg(ctx, up, inst, key, "whoami", "/alpha/whoami?limits=1", ccPlanWhoamiTimeout)
		if werr == nil {
			if org, ok := doc["org"].(map[string]any); ok {
				orgID, _ = org["id"].(string)
			}
			a.ccPlanSetOrgScope(inst, key, orgID)
		} else {
			var pe *PlanError
			if errors.As(werr, &pe) && pe.Status == http.StatusUnauthorized {
				// A rejected credential cannot produce billing data —
				// surface it as-is instead of burning the billing legs.
				return "", "", werr
			}
			// Any other whoami failure caches nothing and degrades to
			// the unscoped legs — the plan may still resolve (personal
			// accounts answer billing without an org scope).
		}
	}
	scope := ""
	if orgID != "" {
		scope = "?orgId=" + orgID
	}

	var subsErr, creditsErr error
	subs, err := a.ccPlanLeg(ctx, up, inst, key, "subscriptions", "/alpha/billing/subscriptions"+scope, ccPlanSubscriptionsTimeout)
	if err == nil {
		planID, subStatus = ccPlanFromSubscriptions(subs)
	} else {
		subsErr = err
	}
	if planID == "" {
		credits, cerr := a.ccPlanLeg(ctx, up, inst, key, "credits", "/alpha/billing/credits"+scope, ccPlanCreditsTimeout)
		if cerr == nil {
			if id := ccPlanIDFromCredits(credits); id != "" {
				return id, "", nil // credits carry no subscription status
			}
		} else {
			creditsErr = cerr
		}
	}
	switch {
	case subsErr != nil:
		// The subscriptions leg answered later in the chain — its
		// failure is the proximate cause (a degraded whoami already
		// proved non-fatal once the chain proceeded past it).
		return "", "", subsErr
	case creditsErr != nil:
		return "", "", creditsErr
	}
	return planID, subStatus, nil
}

// --- NormalizeBalance -----------------------------------------------------

// ccWindowDoc is one {used,cap,resetAt} limit window; pointers keep "not
// sent" distinguishable from 0. `exceeded` and `limited` are
// render-only flags without a NormalizedBalance field — read for
// completeness, not surfaced.
type ccWindowDoc struct {
	Used    *float64 `json:"used"`
	Cap     *float64 `json:"cap"`
	ResetAt any      `json:"resetAt"`
}

// ccWindowToQuota derives the percent window the UI renders. Both used
// and cap are required — upstream never publishes a remaining percent,
// so the normalized figure is computed, not guessed (remaining =
// 100−used/cap·100, clamps applied). resetAt follows the reference epoch
// rule (ccEpochMsFloor): seconds below it, milliseconds above, non-positive
// or unparseable means the window does not report a reset time.
func ccWindowToQuota(w map[string]any) *QuotaWindow {
	var doc ccWindowDoc
	raw, err := json.Marshal(w)
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	if doc.Used == nil || doc.Cap == nil || *doc.Cap <= 0 {
		return nil
	}
	used := math.Max(0, *doc.Used)
	cap := *doc.Cap
	usedPct := math.Max(0, math.Min(100, used/cap*100))
	out := &QuotaWindow{
		RemainingPercent: math.Round((100-usedPct)*10) / 10,
		UsedPercent:      math.Round(usedPct*10) / 10,
	}
	if ms := ccToEpochMs(doc.ResetAt); ms > 0 {
		out.ResetsAt = time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339)
	}
	return out
}

// ccToEpochMs normalizes a resetAt/period value to epoch milliseconds:
// numbers below ccEpochMsFloor are seconds, larger are milliseconds;
// ISO strings parse as dates; 0/negative/unknown yields 0 (no reset).
func ccToEpochMs(v any) float64 {
	switch t := v.(type) {
	case float64:
		if t <= 0 {
			return 0
		}
		if t < ccEpochMsFloor {
			return t * 1000
		}
		return t
	case string:
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(t))
		if err != nil {
			return 0
		}
		return float64(ts.UnixMilli())
	}
	return 0
}

// NormalizeBalance implements BalanceNormalizer over the composite
// document fetchCCBalance builds:
//
//   - Session/Weekly: credits.windowLimits first, whoami.limits as the
//     whoami-carrying fallback — the credits leg is the live window source
//     (reference buildSnapshot reads windowLimits off the credits payload).
//   - Credits: credits.credits.{monthlyCredits,remainingMonthly} →
//     AllowanceUSD/BalanceUSD; UsedUSD is derived when both are present.
//     The period comes from the status-gated subscription record.
//   - Purchased: credits.credits.purchasedCredits → BalanceUSD, clamped
//     ≥0 (negative extra-credit balances are unreadable, reference rule).
//
// Absent or unparseable input yields nil pieces — nothing is fabricated.
func (a *commandCode) NormalizeBalance(raw json.RawMessage) *NormalizedBalance {
	var doc map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := &NormalizedBalance{}

	// Window limits: the credits leg's windowLimits win; whoami's limits
	// (?limits=1) stand in when the credits leg missed them.
	var windows map[string]any
	if cr, ok := doc["credits"].(map[string]any); ok {
		if wl, ok := cr["windowLimits"].(map[string]any); ok {
			windows = wl
		}
	}
	if windows == nil {
		if wa, ok := doc["whoami"].(map[string]any); ok {
			if lim, ok := wa["limits"].(map[string]any); ok {
				windows = lim
			}
		}
	}
	if windows != nil {
		if w, ok := windows["fiveHour"].(map[string]any); ok {
			out.Session = ccWindowToQuota(w)
		}
		if w, ok := windows["weekly"].(map[string]any); ok {
			out.Weekly = ccWindowToQuota(w)
		}
	}

	// Monthly credits + purchased pool.
	if cr, ok := doc["credits"].(map[string]any); ok {
		if inner, ok := cr["credits"].(map[string]any); ok {
			var allowance, remaining *float64
			if v, ok := inner["monthlyCredits"].(float64); ok {
				allowance = &v
			}
			if v, ok := inner["remainingMonthly"].(float64); ok {
				remaining = &v
			}
			if allowance != nil || remaining != nil {
				c := &CreditsQuota{}
				if remaining != nil {
					c.BalanceUSD = *remaining
				}
				if allowance != nil {
					c.AllowanceUSD = *allowance
					if *allowance > 0 && remaining != nil {
						// Round to cents like the ollama normalizer —
						// float subtraction leaves artifacts otherwise.
						c.UsedUSD = math.Round((*allowance-*remaining)*100) / 100
					}
				}
				out.Credits = c
			}
			if v, ok := inner["purchasedCredits"].(float64); ok {
				out.Purchased = &MoneyQuota{BalanceUSD: math.Max(0, v)}
			}
		}
	}

	// Billing period rides the subscription record when present.
	if out.Credits != nil {
		if sub, ok := doc["subscriptions"].(map[string]any); ok {
			if data, ok := sub["data"].(map[string]any); ok {
				if s, ok := data["currentPeriodStart"].(string); ok {
					out.Credits.PeriodFrom = s
				}
				if s, ok := data["currentPeriodEnd"].(string); ok {
					out.Credits.PeriodUntil = s
				}
			}
		}
	}
	return out
}
