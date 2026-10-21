package providers

// Task 2.2-backend: normalized balance DTO (both upstream `included`
// shapes) + account usage reporting. Covers every mapping rule, the
// 429/Retry-After cache extension, shared TTL/invalidation between the
// balance and usage caches, and the no-aggregation guarantee for
// account-scoped usage documents.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

func normalizer(t *testing.T) BalanceNormalizer {
	t.Helper()
	n, ok := Lookup(config.AdapterOllamaCloud).(BalanceNormalizer)
	if !ok {
		t.Fatal("ollamacloud does not implement BalanceNormalizer")
	}
	return n
}

// TestNormalizeBalanceLegacyShape: legacy `included` windows carry
// remaining_percent verbatim; used_percent is its clamped complement.
func TestNormalizeBalanceLegacyShape(t *testing.T) {
	n := normalizer(t)
	nb := n.NormalizeBalance(json.RawMessage(`{
		"included":{"session":{"remaining_percent":100,"resets_at":"2026-10-22T07:00:00Z"},
		            "weekly":{"remaining_percent":25.5,"resets_at":"2026-10-27T00:00:00Z"}},
		"purchased":{"balance_usd":0}}`))
	if nb == nil || nb.Session == nil || nb.Weekly == nil {
		t.Fatalf("normalized = %+v", nb)
	}
	if nb.Session.RemainingPercent != 100 || nb.Session.UsedPercent != 0 {
		t.Fatalf("session = %+v (remaining 100 must mean used 0)", nb.Session)
	}
	if nb.Session.ResetsAt != "2026-10-22T07:00:00Z" {
		t.Fatalf("session resets_at = %q", nb.Session.ResetsAt)
	}
	if nb.Weekly.RemainingPercent != 25.5 || nb.Weekly.UsedPercent != 74.5 {
		t.Fatalf("weekly = %+v", nb.Weekly)
	}
	// purchased.balance_usd:0 is a real value — rendered, not omitted.
	if nb.Purchased == nil || nb.Purchased.BalanceUSD != 0 {
		t.Fatalf("purchased = %+v", nb.Purchased)
	}
	if nb.Credits != nil {
		t.Fatalf("legacy shape grew credits: %+v", nb.Credits)
	}
}

// TestNormalizeBalanceCreditsShape: the credits plan maps `included`'s
// flat USD fields + period; used_usd is allowance-balance.
func TestNormalizeBalanceCreditsShape(t *testing.T) {
	n := normalizer(t)
	nb := n.NormalizeBalance(json.RawMessage(`{
		"included":{"balance_usd":9.75,"allowance_usd":10,
		            "period":{"from":"2026-10-01T00:00:00Z","until":"2026-11-01T00:00:00Z"}},
		"purchased":{"balance_usd":3.5}}`))
	if nb == nil || nb.Credits == nil {
		t.Fatalf("normalized = %+v", nb)
	}
	c := nb.Credits
	if c.AllowanceUSD != 10 || c.BalanceUSD != 9.75 || c.UsedUSD != 0.25 {
		t.Fatalf("credits = %+v", c)
	}
	if c.PeriodFrom != "2026-10-01T00:00:00Z" || c.PeriodUntil != "2026-11-01T00:00:00Z" {
		t.Fatalf("credits period = %+v", c)
	}
	if nb.Session != nil || nb.Weekly != nil {
		t.Fatalf("credits shape grew windows: %+v", nb)
	}
	if nb.Purchased == nil || nb.Purchased.BalanceUSD != 3.5 {
		t.Fatalf("purchased = %+v", nb.Purchased)
	}
}

// TestNormalizeBalanceAbsentStaysAbsent: fields upstream omits stay nil
// (never fabricated); missing session/weekly/credits/purchased each
// produce a still-valid partial view.
func TestNormalizeBalanceAbsentStaysAbsent(t *testing.T) {
	n := normalizer(t)
	for name, tc := range map[string]struct {
		doc      string
		session  bool
		weekly   bool
		credits  bool
		purchase bool
	}{
		"missing session":   {doc: `{"included":{"weekly":{"remaining_percent":50}}}`, weekly: true},
		"missing weekly":    {doc: `{"included":{"session":{"remaining_percent":50}}}`, session: true},
		"missing purchased": {doc: `{"included":{"session":{"remaining_percent":50}}}`, session: true},
		"empty included":    {doc: `{"included":{},"purchased":{"balance_usd":2}}`, purchase: true},
		"empty session obj": {doc: `{"included":{"session":{}},"purchased":{"balance_usd":1}}`, purchase: true},
		"only purchased":    {doc: `{"purchased":{"balance_usd":0}}`, purchase: true},
	} {
		t.Run(name, func(t *testing.T) {
			nb := n.NormalizeBalance(json.RawMessage(tc.doc))
			if nb == nil {
				t.Fatal("nil for parseable doc")
			}
			if (nb.Session != nil) != tc.session || (nb.Weekly != nil) != tc.weekly ||
				(nb.Credits != nil) != tc.credits || (nb.Purchased != nil) != tc.purchase {
				t.Fatalf("normalized = %+v", nb)
			}
		})
	}
}

// TestNormalizeBalanceGarbage: unparseable input normalizes to nil so
// callers skip the field — never a zero-filled document. A valid JSON
// scalar the doc shape does not expect yields an empty view, still with
// no fabricated fields.
func TestNormalizeBalanceGarbage(t *testing.T) {
	n := normalizer(t)
	// Invalid JSON or a JSON scalar the document shape cannot accept.
	for _, raw := range []string{`{broken`, ``, `"str"`, `42`} {
		if nb := n.NormalizeBalance(json.RawMessage(raw)); nb != nil {
			t.Fatalf("raw %q normalized to %+v", raw, nb)
		}
	}
	// Valid JSON with no recognizable fields stays field-less.
	if nb := n.NormalizeBalance(json.RawMessage(`null`)); nb != nil &&
		(nb.Session != nil || nb.Weekly != nil || nb.Credits != nil || nb.Purchased != nil) {
		t.Fatalf("null fabricated fields: %+v", nb)
	}
}

// TestNormalizeBalanceClampsAndRounds: out-of-range remaining_percent is
// clamped into 0..100 and used_percent is rounded to one decimal.
func TestNormalizeBalanceClampsAndRounds(t *testing.T) {
	n := normalizer(t)
	nb := n.NormalizeBalance(json.RawMessage(`{"included":{"session":{"remaining_percent":150},"weekly":{"remaining_percent":-10}}}`))
	if nb.Session.RemainingPercent != 100 || nb.Session.UsedPercent != 0 {
		t.Fatalf("clamp high: %+v", nb.Session)
	}
	if nb.Weekly.RemainingPercent != 0 || nb.Weekly.UsedPercent != 100 {
		t.Fatalf("clamp low: %+v", nb.Weekly)
	}
	nb = n.NormalizeBalance(json.RawMessage(`{"included":{"session":{"remaining_percent":33.333}}}`))
	if nb.Session.UsedPercent != 66.7 {
		t.Fatalf("round: %+v", nb.Session)
	}
}

// usageSrv serves the real account-scoped /api/usage shape.
func usageSrv(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *int32) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/usage" {
			t.Errorf("unexpected path %s", r.URL.Path)
			return
		}
		atomic.AddInt32(&calls, 1)
		handler(w, r)
	}))
	return srv, &calls
}

func usageReporter(t *testing.T) UsageReporter {
	t.Helper()
	u, ok := Lookup(config.AdapterOllamaCloud).(UsageReporter)
	if !ok {
		t.Fatal("ollamacloud does not implement UsageReporter")
	}
	return u
}

// TestUsageFetchAndCache: Usage hits /api/usage with the documented
// range/group_by params and the credential's Bearer header; the result
// caches for the balance TTL (second call does not re-hit upstream).
func TestUsageFetchAndCache(t *testing.T) {
	resetOllamaCloud(t)
	srv, calls := usageSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer on-key-1" {
			t.Errorf("usage auth = %q", r.Header.Get("Authorization"))
		}
		if got := r.URL.Query().Get("range"); got != "7d" {
			t.Errorf("range = %q", got)
		}
		if got := r.URL.Query().Get("group_by"); got != "model" {
			t.Errorf("group_by = %q", got)
		}
		fmt.Fprint(w, `{"range":"7d","totals":{"request_count":3,"groups":[{"model":"m1","request_count":3}]},"buckets":[]}`)
	})
	defer srv.Close()

	u := usageReporter(t)
	inst := cloudInst(srv.URL)
	raw, err := u.Usage(context.Background(), upstream.NewDirect(nil), inst, "on-key-1")
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if !strings.Contains(string(raw), `"request_count":3`) {
		t.Fatalf("usage doc = %s", raw)
	}
	if _, err := u.Usage(context.Background(), upstream.NewDirect(nil), inst, "on-key-1"); err != nil {
		t.Fatalf("Usage #2: %v", err)
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("usage calls = %d (cache miss)", n)
	}
}

// TestUsageAccountScopedNoAggregation: two keys of one account receive
// identical usage documents; each entry keeps its own copy — nothing is
// summed or merged server-side.
func TestUsageAccountScopedNoAggregation(t *testing.T) {
	resetOllamaCloud(t)
	srv, calls := usageSrv(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"range":"7d","totals":{"request_count":115}}`)
	})
	defer srv.Close()

	u := usageReporter(t)
	inst := twoKeyInst(srv.URL)
	var docs []json.RawMessage
	for _, k := range inst.Keys {
		raw, err := u.Usage(context.Background(), upstream.NewDirect(nil), inst, k)
		if err != nil {
			t.Fatalf("Usage(%s): %v", k, err)
		}
		docs = append(docs, raw)
	}
	if string(docs[0]) != string(docs[1]) {
		t.Fatalf("same account produced divergent usage docs: %s vs %s", docs[0], docs[1])
	}
	if n := atomic.LoadInt32(calls); n != 2 {
		t.Fatalf("usage calls = %d, want 2 (one per key)", n)
	}
}

// TestUsageFailureModes: errors surface as errors (never a fabricated
// doc) and carry the status code.
func TestUsageFailureModes(t *testing.T) {
	resetOllamaCloud(t)
	srv, _ := usageSrv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer srv.Close()
	_, err := usageReporter(t).Usage(context.Background(), upstream.NewDirect(nil), cloudInst(srv.URL), "on-key-1")
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("500 usage err = %v", err)
	}
	if _, err := usageReporter(t).Usage(context.Background(), nil, cloudInst("http://x"), "on-key-1"); err == nil {
		t.Fatal("nil transport accepted")
	}
}

// TestInvalidateBalanceClearsBothCaches: the invalidation hook drops the
// usage cache alongside the balance cache so a forced quota refresh
// re-fetches both surfaces.
func TestInvalidateBalanceClearsBothCaches(t *testing.T) {
	resetOllamaCloud(t)
	var balanceCalls, usageCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/balance":
			atomic.AddInt32(&balanceCalls, 1)
			fmt.Fprint(w, `{"included":{"session":{"remaining_percent":100}}}`)
		case "/api/usage":
			atomic.AddInt32(&usageCalls, 1)
			fmt.Fprint(w, `{"range":"7d","totals":{"request_count":1}}`)
		default:
			t.Errorf("path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	adapter, _ := Lookup(config.AdapterOllamaCloud).(*ollamaCloud)
	inst := cloudInst(srv.URL)
	up := upstream.NewDirect(nil)
	if _, err := adapter.Balance(context.Background(), up, inst, "on-key-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Usage(context.Background(), up, inst, "on-key-1"); err != nil {
		t.Fatal(err)
	}
	// Cached: repeat calls hit nothing.
	if _, err := adapter.Balance(context.Background(), up, inst, "on-key-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Usage(context.Background(), up, inst, "on-key-1"); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&balanceCalls) != 1 || atomic.LoadInt32(&usageCalls) != 1 {
		t.Fatalf("cache missed: balance=%d usage=%d", balanceCalls, usageCalls)
	}
	adapter.InvalidateBalance(inst)
	if _, err := adapter.Balance(context.Background(), up, inst, "on-key-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Usage(context.Background(), up, inst, "on-key-1"); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&balanceCalls) != 2 || atomic.LoadInt32(&usageCalls) != 2 {
		t.Fatalf("invalidate left cache entries: balance=%d usage=%d", balanceCalls, usageCalls)
	}
}

// TestBalance429RetryAfterTTL: a 429 carrying Retry-After extends the
// cached error's lifetime beyond the default TTL — an immediate re-read
// must not hit upstream even after the normal TTL would have expired.
func TestBalance429RetryAfterTTL(t *testing.T) {
	resetOllamaCloud(t)
	srv, calls := balanceSrv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	defer srv.Close()

	a, _ := Lookup(config.AdapterOllamaCloud).(*ollamaCloud)
	defer func() {
		a.mu.Lock()
		a.balanceTTL = time.Minute
		a.mu.Unlock()
	}()
	// Shrink the default TTL below Retry-After: only the extended TTL
	// keeps the error cached at the second read.
	a.mu.Lock()
	a.balanceTTL = 30 * time.Millisecond
	a.mu.Unlock()

	b := Balancer(a)
	inst := twoKeyInst(srv.URL)
	up := upstream.NewDirect(nil)
	if _, err := b.Balance(context.Background(), up, inst, "on-key-1"); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("429 err = %v", err)
	}
	time.Sleep(80 * time.Millisecond) // default TTL expired, Retry-After not
	if _, err := b.Balance(context.Background(), up, inst, "on-key-1"); err == nil {
		t.Fatal("post-default-TTL re-fetch fabricated a balance")
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("Retry-After TTL ignored: %d upstream calls", n)
	}
}

// TestUsage429RetryAfterTTL: the usage cache honors Retry-After too.
func TestUsage429RetryAfterTTL(t *testing.T) {
	resetOllamaCloud(t)
	srv, calls := usageSrv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	defer srv.Close()

	a, _ := Lookup(config.AdapterOllamaCloud).(*ollamaCloud)
	defer func() {
		a.mu.Lock()
		a.balanceTTL = time.Minute
		a.mu.Unlock()
	}()
	a.mu.Lock()
	a.balanceTTL = 30 * time.Millisecond
	a.mu.Unlock()

	u := usageReporter(t)
	inst := cloudInst(srv.URL)
	up := upstream.NewDirect(nil)
	if _, err := u.Usage(context.Background(), up, inst, "on-key-1"); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("429 usage err = %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if _, err := u.Usage(context.Background(), up, inst, "on-key-1"); err == nil {
		t.Fatal("post-default-TTL usage re-fetch fabricated a doc")
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("usage Retry-After TTL ignored: %d calls", n)
	}
}

// TestRetryAfterTTLHeader: header parsing honors seconds, caps at 5m,
// and yields no override for non-429/absent/malformed inputs.
func TestRetryAfterTTLHeader(t *testing.T) {
	resp := func(code int, ra string) upstream.Response {
		h := map[string][]string{}
		if ra != "" {
			h["Retry-After"] = []string{ra}
		}
		return upstream.Response{StatusCode: code, Headers: h}
	}
	for name, tc := range map[string]struct {
		resp upstream.Response
		want time.Duration
	}{
		"429 + 30s":     {resp(429, "30"), 30 * time.Second},
		"429 + cap":     {resp(429, "9999"), retryAfterCap},
		"429 no header": {resp(429, ""), 0},
		"429 junk":      {resp(429, "soon"), 0},
		"429 zero":      {resp(429, "0"), 0},
		"503 + header":  {resp(503, "30"), 0},
		"200 + header":  {resp(200, "30"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := retryAfterTTL(tc.resp); got != tc.want {
				t.Fatalf("retryAfterTTL = %v, want %v", got, tc.want)
			}
		})
	}
}
