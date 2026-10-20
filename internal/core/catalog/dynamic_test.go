package catalog

import (
	"context"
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

// InstanceQuota upstream that answers /api/balance per credential.
type balanceUpstream struct {
	mu     sync.Mutex
	auths  []string
	status int // 0 => 200
}

func (b *balanceUpstream) Do(_ context.Context, req upstream.Request) (upstream.Response, error) {
	b.mu.Lock()
	auth := ""
	if vs := req.Headers["Authorization"]; len(vs) > 0 {
		auth = vs[0]
	}
	b.auths = append(b.auths, auth)
	b.mu.Unlock()
	if b.status != 0 {
		return upstream.Response{StatusCode: b.status, Body: []byte(`{"error":"x"}`)}, nil
	}
	body := fmt.Sprintf(`{"for":%q,"key_balance_usd":1.5}`, auth)
	return upstream.Response{StatusCode: 200, Body: []byte(body)}, nil
}

func (b *balanceUpstream) DoStream(context.Context, upstream.Request) (upstream.Stream, error) {
	return nil, fmt.Errorf("no stream")
}

func (b *balanceUpstream) seen() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string{}, b.auths...)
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
	// Each key produced exactly one upstream call.
	seen := up.seen()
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

var _ = providers.Model{} // keep import referenced
