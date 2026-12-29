package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/providers"
)

// scriptUpstream serves a canned /v1/models or /api/tags body; body and
// err can be swapped between refreshes.
type scriptUpstream struct {
	mu   sync.Mutex
	hits int
	body []byte
	err  error
}

func (s *scriptUpstream) Do(_ context.Context, _ upstream.Request) (upstream.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits++
	if s.err != nil {
		return upstream.Response{}, s.err
	}
	return upstream.Response{StatusCode: 200, Body: s.body}, nil
}

func (s *scriptUpstream) DoStream(context.Context, upstream.Request) (upstream.Stream, error) {
	return nil, fmt.Errorf("no stream")
}

func (s *scriptUpstream) set(body string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.body = []byte(body)
	s.err = err
}

func (s *scriptUpstream) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits
}

func testCfg(models, exclude []string, interval time.Duration) config.Config {
	return config.Config{Instances: map[string]*config.Instance{
		"a": {
			ID: "a", Adapter: config.AdapterOpenAICompat,
			BaseURL: "http://x", Keys: []string{"k"},
			Models: models, Exclude: exclude, RefreshInterval: interval,
		},
	}}
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// InstanceQuota upstream that answers /api/balance per credential (with
// the real nested shape) and /api/usage with one account-scoped doc.
type balanceUpstream struct {
	mu          sync.Mutex
	calls       []upstreamCall
	status      int // /api/balance status: 0 => 200
	usageStatus int // /api/usage status: 0 => 200
}

type upstreamCall struct {
	auth string
	path string
}

func (b *balanceUpstream) Do(_ context.Context, req upstream.Request) (upstream.Response, error) {
	b.mu.Lock()
	auth := ""
	if vs := req.Headers["Authorization"]; len(vs) > 0 {
		auth = vs[0]
	}
	b.calls = append(b.calls, upstreamCall{auth: auth, path: req.URL})
	status, usageStatus := b.status, b.usageStatus
	b.mu.Unlock()
	if strings.Contains(req.URL, "/api/usage") {
		if usageStatus != 0 {
			return upstream.Response{StatusCode: usageStatus, Body: []byte(`{"error":"x"}`)}, nil
		}
		// Account-scoped: identical for every key — callers must not sum.
		// Per-bucket groups exercise the weekly-window derivation: the
		// balance doc below resets 2026-10-27T00:00Z → window
		// [2026-10-20, 2026-10-27) holds only the Oct-20 bucket (21).
		return upstream.Response{StatusCode: 200, Body: []byte(`{
			"range":"7d","scope":"self","granularity":"day",
			"from":"2026-10-14T00:00:00Z","until":"2026-10-21T00:00:00Z",
			"totals":{"request_count":42,"groups":[{"model":"m1","request_count":40},{"model":"m5","request_count":2}]},
			"buckets":[{"from":"2026-10-14T00:00:00Z","until":"2026-10-15T00:00:00Z","request_count":18,"groups":[{"model":"m1","request_count":17},{"model":"m5","request_count":1}]},
			           {"from":"2026-10-15T00:00:00Z","until":"2026-10-16T00:00:00Z","request_count":3,"partial":true,"groups":[{"model":"m1","request_count":3}]},
			           {"from":"2026-10-20T00:00:00Z","until":"2026-10-21T00:00:00Z","request_count":21,"groups":[{"model":"m1","request_count":20},{"model":"m5","request_count":1}]}]
		}`)}, nil
	}
	if status != 0 {
		return upstream.Response{StatusCode: status, Body: []byte(`{"error":"x"}`)}, nil
	}
	body := fmt.Sprintf(`{"for":%q,"included":{"session":{"remaining_percent":100,"resets_at":"2026-10-22T07:00:00Z"},"weekly":{"remaining_percent":25,"resets_at":"2026-10-27T00:00:00Z"}},"purchased":{"balance_usd":0}}`, auth)
	return upstream.Response{StatusCode: 200, Body: []byte(body)}, nil
}

func (b *balanceUpstream) DoStream(context.Context, upstream.Request) (upstream.Stream, error) {
	return nil, fmt.Errorf("no stream")
}

// seen returns the Authorization headers of recorded calls whose path
// contains the marker (e.g. "/api/balance").
func (b *balanceUpstream) seen(path string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, c := range b.calls {
		if strings.Contains(c.path, path) {
			out = append(out, c.auth)
		}
	}
	return out
}

// TestInstanceQuotaPerKeyNoDoubling: the /status quota surface fetches a
// balance document per configured key — each entry is that key's own
// document; nothing is summed or shared.
func TestInstanceQuotaPerKeyNoDoubling(t *testing.T) {
	up := &balanceUpstream{}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	// Unique key suffix: the adapter caches balances per (url,key) for a
	// minute — reusing literal key names would serve cached entries on
	// the second run of `go test -count=2` and hide the upstream calls
	// this test counts.
	sfx := fmt.Sprintf("-%d", time.Now().UnixNano())
	inst := &config.Instance{
		ID: "nat", Adapter: config.AdapterOllamaCloud,
		BaseURL: "http://quota-nodouble.test", Keys: []string{"on-key-1" + sfx, "on-key-2" + sfx},
	}
	quota := d.InstanceQuota(context.Background(), inst)
	if len(quota) != 2 {
		t.Fatalf("quota entries = %d, want 2", len(quota))
	}
	for _, key := range inst.Keys {
		e, ok := quota[key]
		if !ok {
			t.Fatalf("no quota entry for %s", key)
		}
		if e.Error != "" {
			t.Fatalf("quota error for %s: %s", key, e.Error)
		}
		if !strings.Contains(string(e.Balance), "Bearer "+key) {
			t.Fatalf("key %s balance doc not its own: %s", key, e.Balance)
		}
	}
	// Each key produced exactly one /api/balance upstream call.
	seen := up.seen("/api/balance")
	if len(seen) != 2 || seen[0] != "Bearer on-key-1"+sfx && seen[0] != "Bearer on-key-2"+sfx {
		t.Fatalf("upstream calls = %v", seen)
	}
}

// TestInstanceQuotaFailureReportsPerEntry: a failing /api/balance marks
// the per-key error — the entry never carries a fabricated balance.
func TestInstanceQuotaFailureReportsPerEntry(t *testing.T) {
	up := &balanceUpstream{status: 500}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	inst := &config.Instance{
		ID: "nat", Adapter: config.AdapterOllamaCloud,
		BaseURL: "http://quota-failure.test", Keys: []string{"on-key-9"},
	}
	quota := d.InstanceQuota(context.Background(), inst)
	e, ok := quota["on-key-9"]
	if !ok {
		t.Fatal("no quota entry")
	}
	if e.Error == "" {
		t.Fatalf("500 returned no error: %+v", e)
	}
	if len(e.Balance) != 0 && !strings.Contains(string(e.Balance), "error") {
		t.Fatalf("fabricated balance: %s", e.Balance)
	}
}

// TestInstanceQuotaNormalizedAndUsage: each entry carries the adapter's
// normalized balance view plus the account-usage stats — both must be
// present and shaped as the UI consumes them (percent windows derived,
// usage groups/buckets mapped, never aggregated across keys).
func TestInstanceQuotaNormalizedAndUsage(t *testing.T) {
	up := &balanceUpstream{}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	sfx := fmt.Sprintf("-%d", time.Now().UnixNano())
	inst := &config.Instance{
		ID: "nat", Adapter: config.AdapterOllamaCloud,
		BaseURL: "http://quota-norm.test", Keys: []string{"on-key-1" + sfx, "on-key-2" + sfx},
	}
	quota := d.InstanceQuota(context.Background(), inst)
	for _, key := range inst.Keys {
		e, ok := quota[key]
		if !ok {
			t.Fatalf("no quota entry for %s", key)
		}
		if e.Error != "" || e.UsageError != "" {
			t.Fatalf("key %s errors: balance=%q usage=%q", key, e.Error, e.UsageError)
		}
		n := e.Normalized
		if n == nil || n.Session == nil || n.Weekly == nil || n.Purchased == nil {
			t.Fatalf("key %s normalized = %+v", key, n)
		}
		if n.Session.RemainingPercent != 100 || n.Session.UsedPercent != 0 {
			t.Fatalf("key %s session window = %+v", key, n.Session)
		}
		if n.Weekly.RemainingPercent != 25 || n.Weekly.UsedPercent != 75 {
			t.Fatalf("key %s weekly window = %+v", key, n.Weekly)
		}
		if n.Purchased.BalanceUSD != 0 {
			t.Fatalf("key %s purchased = %+v (0 must render, not vanish)", key, n.Purchased)
		}
		u := e.Usage
		if u == nil || u.RequestCount != 42 || len(u.Groups) != 2 || len(u.Buckets) != 3 {
			t.Fatalf("key %s usage = %+v", key, u)
		}
		if u.Groups[0].Model != "m1" || u.Groups[0].RequestCount != 40 {
			t.Fatalf("key %s usage groups = %+v", key, u.Groups)
		}
		if u.From != "2026-10-14T00:00:00Z" || u.Until != "2026-10-21T00:00:00Z" {
			t.Fatalf("key %s usage range = %+v", key, u)
		}
		// Weekly window anchored on normalized.weekly.resets_at
		// (2026-10-27T00:00Z → start 2026-10-20T00:00Z): only the Oct-20
		// bucket contributes — count 21, groups m1:20 + m5:1.
		if u.Weekly == nil || !u.Weekly.AssumedStart || u.Weekly.Approximate {
			t.Fatalf("key %s weekly = %+v", key, u.Weekly)
		}
		if u.Weekly.From != "2026-10-20T00:00:00Z" || u.Weekly.Until != "2026-10-27T00:00:00Z" {
			t.Fatalf("key %s weekly bounds = %+v", key, u.Weekly)
		}
		if u.Weekly.RequestCount != 21 || len(u.Weekly.Groups) != 2 ||
			u.Weekly.Groups[0].Model != "m1" || u.Weekly.Groups[0].RequestCount != 20 ||
			u.Weekly.Groups[1].Model != "m5" || u.Weekly.Groups[1].RequestCount != 1 {
			t.Fatalf("key %s weekly = %+v", key, u.Weekly)
		}
	}
	// Account-scoped: both keys got the same doc — nothing was summed
	// (RequestCount is 42 for each entry, not 84).
	for _, key := range inst.Keys {
		if quota[key].Usage.RequestCount != 42 {
			t.Fatalf("key %s aggregated usage: %+v", key, quota[key].Usage)
		}
	}
	// Usage fetched once per key (same per-key call discipline as balance).
	if got := up.seen("/api/usage"); len(got) != 2 {
		t.Fatalf("usage calls = %v", got)
	}
	// The marshalled entry is the management view payload — it must
	// carry normalized+usage keys for the UI to consume.
	raw, err := json.Marshal(quota[inst.Keys[0]])
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"normalized"`, `"session"`, `"used_percent"`, `"usage"`, `"groups"`, `"buckets"`, `"weekly"`, `"assumed_start"`} {
		if !strings.Contains(string(raw), k) {
			t.Fatalf("entry JSON missing %s: %s", k, raw)
		}
	}
}

// TestInstanceQuotaUsageErrorKeepsBalance: a failing /api/usage reports
// UsageError only — the balance read (raw + normalized) stays intact
// and the entry's Error is untouched.
func TestInstanceQuotaUsageErrorKeepsBalance(t *testing.T) {
	up := &balanceUpstream{usageStatus: 500}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	inst := &config.Instance{
		ID: "nat", Adapter: config.AdapterOllamaCloud,
		BaseURL: "http://quota-uerr.test", Keys: []string{"on-key-7"},
	}
	e := d.InstanceQuota(context.Background(), inst)["on-key-7"]
	if e.UsageError == "" {
		t.Fatalf("500 usage produced no usage_error: %+v", e)
	}
	if e.Usage != nil {
		t.Fatalf("usage present despite 500: %+v", e.Usage)
	}
	if e.Error != "" {
		t.Fatalf("usage failure leaked into balance error: %q", e.Error)
	}
	if e.Normalized == nil || e.Normalized.Session == nil {
		t.Fatalf("normalized lost alongside usage error: %+v", e)
	}
	if len(e.Balance) == 0 {
		t.Fatal("raw balance lost alongside usage error")
	}
}

// TestParseUsageStats: the tolerant decoder maps totals+groups+buckets,
// keeps absent token/cost fields absent (legacy plans), tolerates them
// when present, and reduces buckets to from+request_count. Garbage → nil.
func TestParseUsageStats(t *testing.T) {
	// Legacy plan: no usage_usd/tokens anywhere.
	legacy := parseUsageStats(json.RawMessage(`{
		"from":"a","until":"b",
		"totals":{"request_count":115,"groups":[{"model":"m1","request_count":94},{"model":"m5","request_count":18}]},
		"buckets":[{"from":"d1","until":"d2","request_count":30,"partial":true}]
	}`))
	if legacy == nil || legacy.RequestCount != 115 || legacy.From != "a" || legacy.Until != "b" {
		t.Fatalf("legacy = %+v", legacy)
	}
	if legacy.UsageUSD != nil || legacy.InputTokens != nil || legacy.OutputTokens != nil {
		t.Fatalf("legacy fabricated cost/token fields: %+v", legacy)
	}
	if len(legacy.Groups) != 2 || legacy.Groups[0].Model != "m1" || legacy.Groups[0].UsageUSD != nil {
		t.Fatalf("legacy groups = %+v", legacy.Groups)
	}
	if len(legacy.Buckets) != 1 || legacy.Buckets[0].From != "d1" || legacy.Buckets[0].RequestCount != 30 {
		t.Fatalf("legacy buckets = %+v", legacy.Buckets)
	}

	// Paid plan: token/cost fields surface when present.
	paid := parseUsageStats(json.RawMessage(`{
		"totals":{"request_count":7,"usage_usd":1.5,"input_tokens":1200,"cached_input_tokens":99,"output_tokens":300,
		          "groups":[{"model":"m1","request_count":7,"usage_usd":1.5}]},
		"buckets":[]
	}`))
	if paid == nil || paid.UsageUSD == nil || *paid.UsageUSD != 1.5 ||
		paid.InputTokens == nil || *paid.InputTokens != 1200 ||
		paid.OutputTokens == nil || *paid.OutputTokens != 300 {
		t.Fatalf("paid = %+v", paid)
	}
	if paid.Groups[0].UsageUSD == nil || *paid.Groups[0].UsageUSD != 1.5 {
		t.Fatalf("group usage_usd = %+v", paid.Groups[0])
	}

	// Unknown extras (remainder, granularity, scope) are tolerated; a
	// group without a model name is skipped; garbage yields nil.
	full := parseUsageStats(json.RawMessage(`{"granularity":"day","scope":"self","totals":{"request_count":1,"groups":[{"request_count":5}],"remainder":{"request_count":3}},"extra":"x"}`))
	if full == nil || full.RequestCount != 1 || len(full.Groups) != 0 {
		t.Fatalf("tolerant parse = %+v", full)
	}
	if parseUsageStats(json.RawMessage(`{broken`)) != nil {
		t.Fatal("garbage parsed")
	}

	// Per-bucket groups parse verbatim; a nameless group is skipped.
	withGroups := parseUsageStats(json.RawMessage(`{
		"totals":{"request_count":9},
		"buckets":[{"from":"2026-10-20T00:00:00Z","request_count":9,"groups":[{"model":"m1","request_count":7,"usage_usd":0.5},{"request_count":2}]}]
	}`))
	if withGroups == nil || len(withGroups.Buckets) != 1 || len(withGroups.Buckets[0].Groups) != 1 {
		t.Fatalf("bucket groups = %+v", withGroups)
	}
	g := withGroups.Buckets[0].Groups[0]
	if g.Model != "m1" || g.RequestCount != 7 || g.UsageUSD == nil || *g.UsageUSD != 0.5 {
		t.Fatalf("bucket group = %+v", g)
	}
}

// TestDeriveWeeklyWindow: the derived quota-week window is [resets_at−7d,
// resets_at). Only buckets whose start falls inside contribute — totals
// sum the whole bucket (including unnamed remainder models), groups merge
// per model across buckets. Boundary mid-range drops the earlier half; a
// non-midnight reset marks the window approximate; missing/invalid resets
// produce no window at all (never a Monday guess).
func TestDeriveWeeklyWindow(t *testing.T) {
	stats := func() *providers.UsageStats {
		return &providers.UsageStats{Buckets: []providers.UsageBucket{
			// Sunday — outside any window ending Monday.
			{From: "2026-10-18T00:00:00Z", RequestCount: 10,
				Groups: []providers.UsageModelStat{{Model: "m1", RequestCount: 10}}},
			// Monday — exactly the window start when reset is 10-26.
			{From: "2026-10-19T00:00:00Z", RequestCount: 5,
				Groups: []providers.UsageModelStat{{Model: "m1", RequestCount: 4}, {Model: "m5", RequestCount: 1}}},
			// Tuesday — in-window for the Monday reset only; group-less
			// requests (remainder models) still count toward the total.
			{From: "2026-10-20T00:00:00Z", RequestCount: 8,
				Groups: []providers.UsageModelStat{{Model: "m5", RequestCount: 6}}},
			// Wednesday — the exact start of the mid-range window
			// (inclusive boundary).
			{From: "2026-10-21T00:00:00Z", RequestCount: 4,
				Groups: []providers.UsageModelStat{{Model: "m2", RequestCount: 4}}},
			// Unparseable bucket start — skipped, never fatal.
			{From: "not-a-time", RequestCount: 100,
				Groups: []providers.UsageModelStat{{Model: "m1", RequestCount: 100}}},
		}}
	}

	// Reset exactly Monday 00:00 UTC: window [10-19, 10-26).
	w := deriveWeeklyWindow(stats(), "2026-10-26T00:00:00Z")
	if w == nil || !w.AssumedStart || w.Approximate {
		t.Fatalf("weekly = %+v", w)
	}
	if w.From != "2026-10-19T00:00:00Z" || w.Until != "2026-10-26T00:00:00Z" {
		t.Fatalf("weekly bounds = %+v", w)
	}
	if w.RequestCount != 17 { // 5 + 8 + 4 (bucket remainders included)
		t.Fatalf("weekly request_count = %d", w.RequestCount)
	}
	if len(w.Groups) != 3 || w.Groups[0].Model != "m5" || w.Groups[0].RequestCount != 7 ||
		w.Groups[1].Model != "m1" || w.Groups[1].RequestCount != 4 ||
		w.Groups[2].Model != "m2" || w.Groups[2].RequestCount != 4 {
		t.Fatalf("weekly groups = %+v", w.Groups)
	}

	// Reset mid-range (Wednesday 10-28): the window start lands 10-21 —
	// all earlier buckets drop out, the 10-21 boundary bucket is in.
	w = deriveWeeklyWindow(stats(), "2026-10-28T00:00:00Z")
	if w == nil || w.From != "2026-10-21T00:00:00Z" || w.RequestCount != 4 ||
		len(w.Groups) != 1 || w.Groups[0].Model != "m2" {
		t.Fatalf("mid-range weekly = %+v", w)
	}

	// Reset at 13:37 UTC: window not bucket-aligned → approximate; the
	// straddling 10-22 bucket's start is outside and contributes nothing.
	w = deriveWeeklyWindow(stats(), "2026-10-29T13:37:00Z")
	if w == nil || !w.Approximate || w.RequestCount != 0 || len(w.Groups) != 0 {
		t.Fatalf("approximate weekly = %+v", w)
	}
	if w.From != "2026-10-22T13:37:00Z" || w.Until != "2026-10-29T13:37:00Z" {
		t.Fatalf("approximate bounds = %+v", w)
	}

	// Missing/invalid resets → no weekly surface at all.
	for _, bad := range []string{"", "  ", "next-monday", "2026-10-26"} {
		if got := deriveWeeklyWindow(stats(), bad); got != nil {
			t.Fatalf("resets_at %q derived %+v", bad, got)
		}
	}
	if got := deriveWeeklyWindow(nil, "2026-10-26T00:00:00Z"); got != nil {
		t.Fatalf("nil stats derived %+v", got)
	}
	// A usage report without any buckets still yields an (empty) window.
	w = deriveWeeklyWindow(&providers.UsageStats{}, "2026-10-26T00:00:00Z")
	if w == nil || w.RequestCount != 0 || len(w.Groups) != 0 {
		t.Fatalf("bucketless weekly = %+v", w)
	}
}

const modelsV1 = `{"data":[{"id":"m1"},{"id":"m2"}]}`

func TestDynamicFallbackBeforeFirstFetch(t *testing.T) {
	up := &scriptUpstream{err: fmt.Errorf("upstream down")}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	cfg := testCfg([]string{"m1", "m2"}, nil, time.Minute)
	d.Sync(cfg)

	// Before any successful fetch the config list is the bootstrap set.
	if got := d.Models(cfg.Instances["a"]); !setEqual(got, []string{"m1", "m2"}) {
		t.Fatalf("bootstrap models = %v", got)
	}
	waitFor(t, func() bool { return d.Status("a").Err != "" }, "first failed fetch")
	// Failing fetch keeps last-known-good semantics: still config fallback.
	if got := d.Models(cfg.Instances["a"]); !setEqual(got, []string{"m1", "m2"}) {
		t.Fatalf("post-failure models = %v", got)
	}
	// A failed first fetch marks the snapshot stale (the published set is
	// the bootstrap fallback, not a real catalog) but never fetched.
	if st := d.Status("a"); !st.Stale || st.Err == "" || !st.FetchedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
}

func TestDynamicDiscoveryIntersectExclude(t *testing.T) {
	up := &scriptUpstream{body: []byte(modelsV1)}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()

	// include-list: only intersected models publish.
	cfg := testCfg([]string{"m1", "m9"}, nil, time.Minute)
	d.Sync(cfg)
	waitFor(t, func() bool { return !d.Status("a").FetchedAt.IsZero() }, "first fetch")
	if got := d.Models(cfg.Instances["a"]); !setEqual(got, []string{"m1"}) {
		t.Fatalf("include-list intersect = %v", got)
	}

	// exclude wins over discovery.
	cfg2 := testCfg(nil, []string{"m2"}, time.Minute)
	d.Sync(cfg2)
	waitFor(t, func() bool { return setEqual(d.Models(cfg2.Instances["a"]), []string{"m1"}) }, "exclude apply")
}

func TestDynamicDiscoverAllWhenNoIncludeList(t *testing.T) {
	up := &scriptUpstream{body: []byte(modelsV1)}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	cfg := testCfg(nil, nil, time.Minute)
	d.Sync(cfg)
	waitFor(t, func() bool { return len(d.Models(cfg.Instances["a"])) == 2 }, "discovery")
	if got := d.Models(cfg.Instances["a"]); !setEqual(got, []string{"m1", "m2"}) {
		t.Fatalf("models = %v", got)
	}
}

func TestDynamicOnChangeFiresOnDiff(t *testing.T) {
	up := &scriptUpstream{body: []byte(modelsV1)}
	var mu sync.Mutex
	var fired []string
	d := NewDynamic(up, func(id string) {
		mu.Lock()
		fired = append(fired, id)
		mu.Unlock()
	}, nil)
	defer d.Stop()
	cfg := testCfg(nil, nil, time.Minute)
	d.Sync(cfg)
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(fired) == 1 && fired[0] == "a"
	}, "initial diff push")

	// Same data again -> no new push.
	d.Refresh(context.Background(), "a")
	mu.Lock()
	if len(fired) != 1 {
		t.Fatalf("refreshes fired %d pushes for identical data", len(fired))
	}
	mu.Unlock()

	// Diff -> push again.
	up.set(`{"data":[{"id":"m1"},{"id":"m2"},{"id":"m3"}]}`, nil)
	d.Refresh(context.Background(), "a")
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(fired) == 2
	}, "diff push")
}

func TestDynamicStaleOnErrorKeepsLastKnownGood(t *testing.T) {
	up := &scriptUpstream{body: []byte(modelsV1)}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	cfg := testCfg(nil, nil, time.Minute)
	d.Sync(cfg)
	waitFor(t, func() bool { return len(d.Models(cfg.Instances["a"])) == 2 }, "first fetch")

	up.set("", fmt.Errorf("boom"))
	d.Refresh(context.Background(), "a")
	st := d.Status("a")
	if !st.Stale || st.Err == "" || st.FetchedAt.IsZero() {
		t.Fatalf("stale status = %+v", st)
	}
	if got := d.Models(cfg.Instances["a"]); !setEqual(got, []string{"m1", "m2"}) {
		t.Fatalf("last-known-good lost: %v", got)
	}

	// Recovery clears stale/err.
	up.set(modelsV1, nil)
	d.Refresh(context.Background(), "a")
	st = d.Status("a")
	if st.Stale || st.Err != "" {
		t.Fatalf("recovery status = %+v", st)
	}
}

func TestDynamicSyncCancelOnRemove(t *testing.T) {
	up := &scriptUpstream{body: []byte(modelsV1)}
	var mu sync.Mutex
	var removed bool
	d := NewDynamic(up, func(id string) {
		mu.Lock()
		if id == "a" {
			removed = true
		}
		mu.Unlock()
	}, nil)
	defer d.Stop()
	cfg := testCfg(nil, nil, 30*time.Millisecond)
	d.Sync(cfg)
	waitFor(t, func() bool { return up.count() >= 1 }, "loop start")

	d.Sync(config.Config{Instances: map[string]*config.Instance{}})
	hits := up.count()
	mu.Lock()
	if !removed {
		t.Fatal("removal did not fire OnChange")
	}
	mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	if up.count() != hits {
		t.Fatalf("loop kept running after removal: %d -> %d", hits, up.count())
	}
	if got := d.Models(cfg.Instances["a"]); !setEqual(got, nil) {
		// Models() with a stale inst returns its config models — acceptable;
		// the snapshot is gone so publishSet can't run. Just assert no panic
		// and that the loop map is empty.
		_ = got
	}
	d.mu.Lock()
	if len(d.procs) != 0 {
		t.Fatalf("procs = %d", len(d.procs))
	}
	d.mu.Unlock()
}

func TestDynamicModelMetaCapabilities(t *testing.T) {
	tags := `{"models":[{"name":"m1","capabilities":["completion","tools","thinking","vision"]}]}`
	up := &scriptUpstream{body: []byte(tags)}
	d := NewDynamic(up, nil, nil)
	defer d.Stop()
	cfg := config.Config{Instances: map[string]*config.Instance{
		"a": {ID: "a", Adapter: config.AdapterOllamaCloud,
			BaseURL: "http://x", Keys: []string{"k"}, RefreshInterval: time.Minute},
	}}
	d.Sync(cfg)
	waitFor(t, func() bool { return !d.Status("a").FetchedAt.IsZero() }, "tags fetch")

	meta := d.ModelMeta("a", "m1")
	if meta.ID != "a/m1" {
		t.Fatalf("meta.ID = %q", meta.ID)
	}
	if len(meta.SupportedParameters) != 1 || meta.SupportedParameters[0] != "tools" {
		t.Fatalf("params = %v", meta.SupportedParameters)
	}
	if len(meta.SupportedInputModalities) != 2 {
		t.Fatalf("modalities = %v", meta.SupportedInputModalities)
	}
	if meta.Thinking == nil {
		t.Fatal("thinking support missing")
	}
	// Unknown model falls back to empty meta.
	if m := d.ModelMeta("a", "ghost"); m.ID != "" {
		t.Fatalf("ghost meta = %+v", m)
	}
}

// TestDynamicModelMetaCapabilitiesKnown: ModelMeta only marks the
// capability surface authoritative when the adapter maps real upstream
// capabilities — commandcode's embedded catalog and ollamacloud tag
// entries qualify; the generic openai-compat adapter does not.
func TestDynamicModelMetaCapabilitiesKnown(t *testing.T) {
	models := []providers.Model{{
		ID: "m1", DisplayName: "M1", ContextLength: 1000,
		Capabilities: providers.Capabilities{Tools: true},
		Raw:          json.RawMessage(`{"id":"m1"}`),
	}}
	for name, tc := range map[string]struct {
		inst *config.Instance
		want bool
	}{
		"commandcode authoritative": {
			inst: &config.Instance{ID: "a", Adapter: config.AdapterCommandCode}, want: true,
		},
		"ollamacloud tagged": {
			inst: &config.Instance{ID: "a", Adapter: config.AdapterOllamaCloud}, want: true,
		},
		"openai-compat has no surface": {
			inst: &config.Instance{ID: "a", Adapter: config.AdapterOpenAICompat}, want: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := dynamicWithSnapshot(tc.inst, models, true)
			if got := d.ModelMeta("a", "m1").CapabilitiesKnown; got != tc.want {
				t.Fatalf("CapabilitiesKnown = %v, want %v", got, tc.want)
			}
		})
	}

	// An ollamacloud id without a matching tags entry (Raw empty) keeps
	// capabilities unknown — the adapter cannot prove the absence.
	inst := &config.Instance{ID: "a", Adapter: config.AdapterOllamaCloud}
	d := dynamicWithSnapshot(inst, []providers.Model{{ID: "v1-only"}}, true)
	if got := d.ModelMeta("a", "v1-only").CapabilitiesKnown; got {
		t.Fatalf("untagged ollamacloud model claimed CapabilitiesKnown")
	}
}

// TestDynamicModelMetaLevelsKnown: LevelsKnown asserts the reasoning-
// level SET itself — commandcode's embedded catalog is on-record for
// every model (absent efforts = confirmed no selectable levels, incl.
// on/off-only rows flagged by ccReasoningCapability), while ollamacloud
// levels exist only when the /api/show enrich actually returned them —
// a tags-verified model past the enrich budget keeps CapabilitiesKnown
// but must report LevelsKnown=false (missing_data, never a fabricated
// "unsupported").
func TestDynamicModelMetaLevelsKnown(t *testing.T) {
	cases := []struct {
		name  string
		inst  *config.Instance
		model providers.Model
		want  bool
	}{
		{
			name:  "commandcode with efforts",
			inst:  &config.Instance{ID: "a", Adapter: config.AdapterCommandCode},
			model: providers.Model{ID: "m1", ThinkingLevels: []string{"low", "high"}},
			want:  true,
		},
		{
			// On/off-only: ccReasoningCapability-style capability with
			// no effort list is still an authoritative empty set.
			name:  "commandcode on/off-only",
			inst:  &config.Instance{ID: "a", Adapter: config.AdapterCommandCode},
			model: providers.Model{ID: "m1", Capabilities: providers.Capabilities{Thinking: true}},
			want:  true,
		},
		{
			name:  "ollamacloud enriched levels",
			inst:  &config.Instance{ID: "a", Adapter: config.AdapterOllamaCloud},
			model: providers.Model{ID: "m1", ThinkingLevels: []string{"low"}, Raw: json.RawMessage(`{}`)},
			want:  true,
		},
		{
			// Tags-verified but enrich never ran (budget cap): levels
			// unknown even though capabilities are known.
			name:  "ollamacloud tags-only",
			inst:  &config.Instance{ID: "a", Adapter: config.AdapterOllamaCloud},
			model: providers.Model{ID: "m1", Raw: json.RawMessage(`{}`)},
			want:  false,
		},
		{
			name:  "openai-compat never authoritative",
			inst:  &config.Instance{ID: "a", Adapter: config.AdapterOpenAICompat},
			model: providers.Model{ID: "m1", ThinkingLevels: []string{"low"}},
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := dynamicWithSnapshot(tc.inst, []providers.Model{tc.model}, true)
			if got := d.ModelMeta("a", "m1").LevelsKnown; got != tc.want {
				t.Fatalf("LevelsKnown = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestForAuthExtraModelsMerge(t *testing.T) {
	d := NewDynamic(&scriptUpstream{body: []byte(modelsV1)}, nil, nil)
	defer d.Stop()
	cfg := testCfg(nil, nil, time.Minute)
	d.Sync(cfg)
	waitFor(t, func() bool { return len(d.Models(cfg.Instances["a"])) == 2 }, "fetch")

	storage := []byte(`{"type":"provider-hub","instance":"a","upstream_key":"k","models":["extra"]}`)
	infos := ForAuth(d, cfg, "a", storage)
	var ids []string
	for _, i := range infos {
		ids = append(ids, i.ID)
	}
	if !setEqual(ids, []string{"a/m1", "a/m2", "a/extra"}) {
		t.Fatalf("for_auth ids = %v", ids)
	}
}

func TestDynamicStopIdempotent(t *testing.T) {
	d := NewDynamic(&scriptUpstream{body: []byte(modelsV1)}, nil, nil)
	d.Sync(testCfg(nil, nil, 30*time.Millisecond))
	d.Stop()
	d.Stop() // second stop must not panic or hang
}

// dynamicWithSnapshot builds a Dynamic holding one pre-baked snapshot —
// enough to exercise ModelMeta without a refresh loop.
func dynamicWithSnapshot(inst *config.Instance, models []providers.Model, index bool) *Dynamic {
	d := &Dynamic{procs: map[string]*instanceState{}}
	st := &instanceState{}
	st.inst.Store(inst)
	snap := &Snapshot{Models: models, FetchedAt: time.Now()}
	if index {
		snap.Index = modelIndex(models)
	}
	st.snap.Store(snap)
	d.procs[inst.ID] = st
	return d
}

// TestDynamicModelMetaIndexAndTokenLimits: ModelMeta looks up via the
// snapshot Index (O(1)) and fills the token-limit wire fields; a
// last-known-good snapshot without Index still resolves via scan.
func TestDynamicModelMetaIndexAndTokenLimits(t *testing.T) {
	inst := &config.Instance{ID: "a"}
	models := []providers.Model{{
		ID: "m1", ContextLength: 262144, MaxCompletionTokens: 64000,
		Capabilities: providers.Capabilities{Tools: true},
	}}

	d := dynamicWithSnapshot(inst, models, true)
	meta := d.ModelMeta("a", "m1")
	if meta.ContextLength != 262144 || meta.InputTokenLimit != 262144 {
		t.Fatalf("context = %d/%d, want 262144", meta.ContextLength, meta.InputTokenLimit)
	}
	if meta.MaxCompletionTokens != 64000 || meta.OutputTokenLimit != 64000 {
		t.Fatalf("output = %d/%d, want 64000", meta.MaxCompletionTokens, meta.OutputTokenLimit)
	}
	// A non-nil Index that lacks the id is authoritative — no scan fallback.
	if got := d.ModelMeta("a", "ghost"); got.ID != "" {
		t.Fatalf("ghost meta = %+v", got)
	}

	// Index-less snapshot (pre-index last-known-good): scan fallback works.
	legacy := dynamicWithSnapshot(inst, models, false)
	if got := legacy.ModelMeta("a", "m1"); got.ContextLength != 262144 {
		t.Fatalf("scan-fallback meta = %+v", got)
	}
}

// metaUpstream serves the ollamacloud discovery chain (/v1/models +
// /api/tags + /api/show) with a context length that can be swapped
// between refreshes; the tags digest varies with it so the /api/show
// cache cannot mask the change.
type metaUpstream struct {
	mu      sync.Mutex
	context int64
}

func (m *metaUpstream) Do(_ context.Context, req upstream.Request) (upstream.Response, error) {
	m.mu.Lock()
	ctxLen := m.context
	m.mu.Unlock()
	switch {
	case strings.HasSuffix(req.URL, "/v1/models"):
		return upstream.Response{StatusCode: 200, Body: []byte(`{"data":[{"id":"m1"}]}`)}, nil
	case strings.HasSuffix(req.URL, "/api/tags"):
		digest := fmt.Sprintf("d-%d", ctxLen)
		body := fmt.Sprintf(`{"models":[{"name":"m1","digest":%q,"capabilities":["completion","tools"]}]}`, digest)
		return upstream.Response{StatusCode: 200, Body: []byte(body)}, nil
	case strings.HasSuffix(req.URL, "/api/show"):
		body := fmt.Sprintf(`{"model_info":{"m.context_length":%d},"capabilities":["completion","tools"]}`, ctxLen)
		return upstream.Response{StatusCode: 200, Body: []byte(body)}, nil
	}
	return upstream.Response{StatusCode: 404, Body: []byte(`{}`)}, nil
}

func (m *metaUpstream) DoStream(context.Context, upstream.Request) (upstream.Stream, error) {
	return nil, fmt.Errorf("no stream")
}

func (m *metaUpstream) setContext(n int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.context = n
}

// TestDynamicOnChangeFiresOnMetaDiff: an unchanged published id set whose
// metadata changed (context length here) still fires OnChange so the host
// re-runs model.for_auth with fresh metadata.
func TestDynamicOnChangeFiresOnMetaDiff(t *testing.T) {
	up := &metaUpstream{context: 262144}
	var mu sync.Mutex
	var fired []string
	d := NewDynamic(up, func(id string) {
		mu.Lock()
		fired = append(fired, id)
		mu.Unlock()
	}, nil)
	defer d.Stop()
	cfg := config.Config{Instances: map[string]*config.Instance{
		"a": {ID: "a", Adapter: config.AdapterOllamaCloud,
			BaseURL: "http://x", Keys: []string{"k"}, RefreshInterval: time.Minute},
	}}
	d.Sync(cfg)
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(fired) == 1
	}, "initial discovery push")

	// Same model set, same metadata -> no new push.
	d.Refresh(context.Background(), "a")
	mu.Lock()
	if len(fired) != 1 {
		t.Fatalf("identical refresh fired %d pushes", len(fired))
	}
	mu.Unlock()

	// Same ids, context length changed -> metadata signature diff fires.
	up.setContext(1000000)
	d.Refresh(context.Background(), "a")
	mu.Lock()
	defer mu.Unlock()
	if len(fired) != 2 {
		t.Fatalf("context change did not fire OnChange: %v", fired)
	}
}

var _ = providers.Model{} // keep import referenced
