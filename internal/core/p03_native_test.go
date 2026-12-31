package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// p03HostCatalogEntries is the faithful host.model.catalog payload for
// the P03 service-level tests — the same ground-truth table as
// catalog/nativecat_test.go (docs/P03_DESIGN.md §1.2), plus the future
// spec-less id devin/swe-2-5-future.
func p03HostCatalogEntries() []map[string]any {
	entry := func(id string, ctxLen, maxOut int64, modalities []string, levels []string) map[string]any {
		return map[string]any{
			"id": id, "object": "model", "owned_by": "devin",
			"providers":                  []string{"devin"},
			"context_length":             ctxLen,
			"max_completion_tokens":      maxOut,
			"supported_parameters":       []string{"tools", "tool_choice"},
			"supported_input_modalities": modalities,
			"thinking":                   map[string]any{"levels": levels},
		}
	}
	return []map[string]any{
		entry("devin/swe-2-1", 262144, 65536, []string{"text", "image"},
			[]string{"low", "medium", "high", "xhigh", "max"}),
		entry("devin/swe-2", 262000, 128000, []string{"text", "image"},
			[]string{"medium", "high", "max"}),
		entry("devin/swe-2-flash", 262144, 131072, []string{"text"},
			[]string{"medium", "high", "max"}),
		entry("devin/deepseek-v4-1-flash-1214", 1048576, 384000, []string{"text", "image"},
			[]string{"none", "low", "high", "max"}),
		entry("devin/swe-2-5-future", 524288, 131072, []string{"text"},
			[]string{"low", "high"}),
	}
}

// p03CatalogCaller answers host.model.catalog for the fake host and
// counts calls; every other method returns (nil, nil) so unrelated
// host.model.* traffic fails softly.
type p03CatalogCaller struct {
	mu       sync.Mutex
	entries  []map[string]any
	calls    int
	failWith error
}

func (c *p03CatalogCaller) call(method string, payload any) (json.RawMessage, error) {
	if method != "host.model.catalog" {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.failWith != nil {
		return nil, c.failWith
	}
	var req struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if payload != nil {
		raw, _ := json.Marshal(payload)
		_ = json.Unmarshal(raw, &req)
	}
	var models []map[string]any
	for _, e := range c.entries {
		providers, _ := e["providers"].([]string)
		match := req.Provider == ""
		for _, p := range providers {
			if p == req.Provider {
				match = true
			}
		}
		if !match {
			continue
		}
		if req.Model != "" && e["id"] != req.Model {
			continue
		}
		models = append(models, e)
	}
	if models == nil {
		models = []map[string]any{}
	}
	out, _ := json.Marshal(map[string]any{"models": models})
	return out, nil
}

func (c *p03CatalogCaller) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// p03RoutingYAML is the contract fixture: three native devin targets
// whose measured levels intersect to {high, max}, plus the flash alias.
const p03RoutingYAML = `enabled: true
routing:
  enabled: true
  virtual-models:
    vhcoding:
      enabled: true
      reasoning-mode: "auto"
      targets:
        - {model: "devin/swe-2-1", enabled: true}
        - {model: "devin/swe-2", enabled: true}
        - {model: "devin/deepseek-v4-1-flash-1214", enabled: true}
    vhcoding-flash:
      enabled: true
      reasoning-mode: "auto"
      targets:
        - {model: "devin/swe-2-flash", enabled: true}
`

// newP03Service builds a service whose host answers host.model.catalog
// with the faithful fixture. routing.independent stays OFF (default):
// the per-instance publish path still exercises metaView through
// model.for_auth, and no routing record is required.
func newP03Service(t *testing.T) (*Service, *fakeHost, *p03CatalogCaller) {
	t.Helper()
	host := newFakeHost(t)
	caller := &p03CatalogCaller{entries: p03HostCatalogEntries()}
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		return caller.call(method, payload)
	}
	s := New(host, "test", Options{SkipMint: true, SkipCatalogPush: true})
	return s, host, caller
}

// p03Configure configures the service; Configure waits for the full
// sync pass, whose tail already ran the native refresh — so the cache
// is warm when this returns. The extra nativeTick is a no-op safety
// for tests that bypass Configure.
func p03Configure(t *testing.T, s *Service) {
	t.Helper()
	if err := s.Configure([]byte(p03RoutingYAML), true); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	s.syncw.nativeTick()
}

// p03DrainSync waits until the sync worker is truly idle: no pending
// desired-state AND the highest completed generation covers the highest
// enqueued one (lastDone >= syncGen). Pending==false alone is NOT
// enough — a job already dequeued for execution reads as not-pending
// while still mid-pass.
func p03DrainSync(t *testing.T, s *Service) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !s.syncw.status().Pending && s.syncw.lastDone.Load() >= s.syncGen.Load() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("sync worker did not drain")
}

// p03SetNativeClock installs a controllable clock on the service's
// native catalog so tests can cross the TTL deterministically.
func p03SetNativeClock(s *Service) *atomic.Int64 {
	var nowNs atomic.Int64
	nowNs.Store(time.Now().UnixNano())
	s.nativecat.SetClock(func() time.Time {
		return time.Unix(0, nowNs.Load()).UTC()
	})
	return &nowNs
}

// TestP03NativeMetadataResolves: MetaFor on a native target returns the
// host-catalog runtime metadata — context, output and levels — without
// any embedded spec dependency (devin/swe-2-5-future has none).
func TestP03NativeMetadataResolves(t *testing.T) {
	s, _, caller := newP03Service(t)
	p03Configure(t, s)

	got := s.MetaFor(config.RouteTarget{Model: "devin/swe-2-5-future", Enabled: true})
	if got.ContextWindow != 524288 || got.ContextSource != modelmeta.SourceRuntime {
		t.Fatalf("future ctx = %d/%v, want 524288/runtime", got.ContextWindow, got.ContextSource)
	}
	if got.MaxOutput != 131072 || got.MaxOutputSource != modelmeta.SourceRuntime {
		t.Fatalf("future out = %d/%v", got.MaxOutput, got.MaxOutputSource)
	}
	if got.LevelsSource != modelmeta.SourceRuntime || len(got.Levels) != 2 {
		t.Fatalf("future levels = %v/%v", got.Levels, got.LevelsSource)
	}
	if caller.callCount() == 0 {
		t.Fatal("host.model.catalog was never called")
	}
}

// TestP03IntersectionFromNativeCatalog: the auto alias intersection
// over the three devin targets must equal the host-verified
// {high, max} — the contract §3 fixture — proving end-to-end native
// resolution through the router's MetaForView path, not spec tables.
func TestP03IntersectionFromNativeCatalog(t *testing.T) {
	s, _, _ := newP03Service(t)
	p03Configure(t, s)

	snap := s.current()
	view := s.metaView(snap.Config)
	vm := snap.Config.Routing.VirtualModels["vhcoding"]
	if vm == nil {
		t.Fatal("vhcoding alias missing")
	}
	res := catalog.ReasoningIntersection(vm, view)
	if res.State != modelmeta.LevelStateOK {
		t.Fatalf("intersection = %s %v (%s)", res.State, res.Levels, res.Reason)
	}
	want := []string{"high", "max"}
	if len(res.Levels) != len(want) {
		t.Fatalf("levels = %v, want %v", res.Levels, want)
	}
	for i := range want {
		if res.Levels[i] != want[i] {
			t.Fatalf("levels = %v, want %v", res.Levels, want)
		}
	}
}

// TestP03FlashAliasLevels: swe-2-flash alone intersects to
// {medium, high, max} per the measured table.
func TestP03FlashAliasLevels(t *testing.T) {
	s, _, _ := newP03Service(t)
	p03Configure(t, s)
	snap := s.current()
	view := s.metaView(snap.Config)
	vm := snap.Config.Routing.VirtualModels["vhcoding-flash"]
	if vm == nil {
		t.Fatal("vhcoding-flash alias missing")
	}
	res := catalog.ReasoningIntersection(vm, view)
	want := []string{"medium", "high", "max"}
	if res.State != modelmeta.LevelStateOK || len(res.Levels) != len(want) {
		t.Fatalf("flash = %s %v (%s)", res.State, res.Levels, res.Reason)
	}
	for i := range want {
		if res.Levels[i] != want[i] {
			t.Fatalf("flash levels = %v, want %v", res.Levels, want)
		}
	}
}

// TestP03StatusSurfacesNativeState: /status exposes the native catalog
// provider states without breaking the old shape.
func TestP03StatusSurfacesNativeState(t *testing.T) {
	s, _, _ := newP03Service(t)
	p03Configure(t, s)
	payload := s.statusPayload()
	nc, ok := payload["catalog_native"].(map[string]catalog.NativeStatus)
	if !ok {
		t.Fatalf("status lacks catalog_native: %v", payload["catalog_native"])
	}
	devin, ok := nc["devin"]
	if !ok {
		t.Fatalf("catalog_native lacks devin: %v", nc)
	}
	if devin.State != catalog.NativeStateOK {
		t.Fatalf("devin state = %v", devin.State)
	}
	if devin.Models != 5 {
		t.Fatalf("devin models = %d, want 5", devin.Models)
	}
}

// TestP03PublishInvalidationOnMetadataChange: when a refresh changes
// the served content of a provider an enabled target uses, republish
// work is scheduled — and an identical refresh schedules nothing
// (loop-safe, compare-based).
func TestP03PublishInvalidationOnMetadataChange(t *testing.T) {
	s, _, caller := newP03Service(t)
	nowNs := p03SetNativeClock(s)
	p03Configure(t, s)
	before := s.nativeRepublishes.Load()

	// Identical refresh past TTL: RefreshDue refetches but the content
	// signature is unchanged -> no republish.
	nowNs.Add(int64(6 * time.Minute))
	s.syncw.nativeTick()
	if s.nativeRepublishes.Load() != before {
		t.Fatal("identical metadata must not schedule republish")
	}

	// Mutate the host catalog: swe-2-1 drops "max".
	caller.mu.Lock()
	for _, e := range caller.entries {
		if e["id"] == "devin/swe-2-1" {
			e["thinking"] = map[string]any{"levels": []string{"low", "medium", "high", "xhigh"}}
		}
	}
	caller.mu.Unlock()
	nowNs.Add(int64(6 * time.Minute))
	s.syncw.nativeTick()
	if s.nativeRepublishes.Load() <= before {
		t.Fatal("metadata change must schedule republish")
	}
}

// TestP03FixedEffortRecoversWithMetadata: contract group 6 — a fixed
// effort outside the intersection is unverifiable while metadata lacks
// it, and recovers once the catalog serves it again.
func TestP03FixedEffortRecoversWithMetadata(t *testing.T) {
	s, _, caller := newP03Service(t)
	nowNs := p03SetNativeClock(s)

	yaml := `enabled: true
routing:
  enabled: true
  virtual-models:
    fixed-alias:
      enabled: true
      reasoning-mode: "fixed"
      fixed-effort: "xhigh"
      targets:
        - {model: "devin/swe-2", enabled: true}
`
	if err := s.Configure([]byte(yaml), true); err != nil {
		t.Fatalf("Configure fixed draft: %v", err)
	}
	s.syncw.nativeTick()

	snap := s.current()
	vm := snap.Config.Routing.VirtualModels["fixed-alias"]
	if vm == nil {
		t.Fatal("fixed-alias missing")
	}
	res := catalog.ReasoningIntersection(vm, s.metaView(snap.Config))
	// devin/swe-2 levels = medium/high/max — xhigh is NOT a member.
	if res.State != modelmeta.LevelStateOK || modelmeta.HasLevel(res.Levels, "xhigh") {
		t.Fatalf("before refresh = %s %v, want ok without xhigh", res.State, res.Levels)
	}

	// Host adds xhigh to swe-2 -> refresh -> membership recovers.
	caller.mu.Lock()
	for _, e := range caller.entries {
		if e["id"] == "devin/swe-2" {
			e["thinking"] = map[string]any{"levels": []string{"medium", "high", "xhigh", "max"}}
		}
	}
	caller.mu.Unlock()
	nowNs.Add(int64(6 * time.Minute))
	s.syncw.nativeTick()

	snap = s.current()
	res = catalog.ReasoningIntersection(vm, s.metaView(snap.Config))
	if res.State != modelmeta.LevelStateOK || !modelmeta.HasLevel(res.Levels, "xhigh") {
		t.Fatalf("after refresh = %s %v, want ok with xhigh", res.State, res.Levels)
	}
}

// TestP03IndependentRecordOwnsRepublish: contract group 5 — under
// routing.independent the plugin-owned routing record is the publish
// owner: a native metadata change must bump its catalog_rev (host
// re-runs model.for_auth), while an identical refresh bumps nothing.
func TestP03IndependentRecordOwnsRepublish(t *testing.T) {
	host := newFakeHost(t)
	host.canonical = false // preserve catalog_rev like the real host
	caller := &p03CatalogCaller{entries: p03HostCatalogEntries()}
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		return caller.call(method, payload)
	}
	s := New(host, "test", Options{}) // skipMint OFF: record writes happen
	// Seed one file so host.auth.list yields an entry — auth-dir
	// discovery needs a non-empty listing (same constraint the rrt
	// fixtures work around by writing credentials first).
	if err := os.WriteFile(filepath.Join(host.authDir, "seed.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	nowNs := p03SetNativeClock(s)

	yaml := `enabled: true
routing:
  enabled: true
  independent: true
  virtual-models:
    vhcoding:
      enabled: true
      reasoning-mode: "auto"
      targets:
        - {model: "devin/swe-2-1", enabled: true}
`
	if err := s.Configure([]byte(yaml), true); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	s.syncw.nativeTick()
	// Drain any invalidation push the configure pass enqueued (native
	// refresh inside the full pass can schedule one) so rev1 is a clean
	// baseline.
	p03DrainSync(t, s)

	recPath := filepath.Join(host.authDir, auth.RoutingFileName)
	revOf := func() uint64 {
		raw, err := os.ReadFile(recPath)
		if err != nil {
			t.Fatalf("routing record missing: %v", err)
		}
		rec, err := auth.ParseRoutingRecord(raw, s.sec.All())
		if err != nil {
			t.Fatalf("parse record: %v", err)
		}
		return rec.CatalogRev
	}
	rev1 := revOf()

	// Identical refresh past TTL: no content change -> no republish.
	nowNs.Add(int64(6 * time.Minute))
	s.syncw.nativeTick()
	if got := revOf(); got != rev1 {
		t.Fatalf("identical refresh bumped catalog_rev %d -> %d", rev1, got)
	}

	// Real metadata change -> invalidation push -> record restamp.
	caller.mu.Lock()
	for _, e := range caller.entries {
		if e["id"] == "devin/swe-2-1" {
			e["thinking"] = map[string]any{"levels": []string{"low", "medium", "high"}}
		}
	}
	caller.mu.Unlock()
	nowNs.Add(int64(6 * time.Minute))
	s.syncw.nativeTick()
	// The invalidation enqueues a push job; drain it deterministically.
	p03DrainSync(t, s)
	if got := revOf(); got <= rev1 {
		t.Fatalf("metadata change did not bump catalog_rev (still %d)", got)
	}
}

// p03RepublishService builds a service with mint + catalog push ENABLED
// (newP03Service disables both, which would mask publish invalidation):
// the native catalog still answers host.model.catalog faithfully.
func p03RepublishService(t *testing.T) (*Service, *fakeHost, *p03CatalogCaller) {
	t.Helper()
	host := newFakeHost(t)
	caller := &p03CatalogCaller{entries: p03HostCatalogEntries()}
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		return caller.call(method, payload)
	}
	s := New(host, "test", Options{})
	// Seed one file so host.auth.list yields an entry — auth-dir
	// discovery needs a non-empty listing (same constraint the rrt
	// fixtures work around).
	if err := os.WriteFile(filepath.Join(host.authDir, "seed.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, host, caller
}

// p03RepublishYAML is p03RepublishService's routing fixture PLUS one
// enabled instance — invalidation pushes need an enabled instance (or
// the independent record) to observe a catalog_rev write.
const p03RepublishYAML = `enabled: true
instances:
  a:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["k1"]
routing:
  enabled: true
  virtual-models:
    vhcoding:
      enabled: true
      reasoning-mode: "auto"
      targets:
        - {model: "devin/swe-2-1", enabled: true}
`

// p03MutateSwe21 drops "max" from devin/swe-2-1's thinking levels — a
// real effective-metadata change for the only enabled target.
func p03MutateSwe21(caller *p03CatalogCaller) {
	caller.mu.Lock()
	defer caller.mu.Unlock()
	for _, e := range caller.entries {
		if e["id"] == "devin/swe-2-1" {
			e["thinking"] = map[string]any{"levels": []string{"low", "medium", "high", "xhigh"}}
		}
	}
}

// TestP03CoalescedInvalidation_fullPassRepublishes is the P03-R H1
// regression (oracle-confirmed chain): a publish invalidation push
// enqueued by a native refresh must survive COALESCING. Deterministic
// interleave via the postInvalidationHook white-box hook:
//
//  1. Configure baseline: fingerprints cached at salt S1.
//  2. Host metadata mutates; a native tick refreshes, bumps the
//     effective-metadata salt to S2 and enqueues invalidation push J.
//     The hook fires while J is still pending and enqueues full pass F
//     — J is covered (dropped) by F.
//  3. F's pass: pushAllEnabledCatalogs compares fingerprints. With the
//     fix the stored fingerprints carry S1 while the salt is S2 -> the
//     pass ITSELF republishes (the lost push no longer matters).
//     Without the fix fingerprints match -> zero auth writes -> the
//     host keeps serving the stale metadata forever.
//
// RED before the fix: saves delta == 0. GREEN after: >= 2 (one push
// job's two catalog sweeps).
//
// P03-R2: the hook runs OUTSIDE metaMu (refreshNativeCatalog releases
// the lock before invoking it), so Configure inside the hook no longer
// deadlocks against the worker — the test completes in milliseconds
// instead of burning the 30s syncWaiter timeout on a degenerate pass.
func TestP03CoalescedInvalidation_fullPassRepublishes(t *testing.T) {
	s, host, caller := p03RepublishService(t)
	nowNs := p03SetNativeClock(s)
	if err := s.Configure([]byte(p03RepublishYAML), true); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	s.syncw.nativeTick()
	p03DrainSync(t, s)

	// Baseline quiesced: identical config performs no auth writes.
	savesBase := host.saveCount()

	// Mutate host metadata, then drive the invalidation inside a native
	// tick. The hook enqueues the covering full pass while the
	// invalidation push is still pending — coalescing is guaranteed,
	// never racy.
	p03MutateSwe21(caller)
	nowNs.Add(int64(6 * time.Minute))
	var once sync.Once
	s.postInvalidationHook = func() {
		once.Do(func() {
			if err := s.Configure([]byte(p03RepublishYAML), true); err != nil {
				t.Errorf("covering Configure: %v", err)
			}
		})
	}
	s.syncw.nativeTick()
	p03DrainSync(t, s)
	s.postInvalidationHook = nil

	// The invalidation was definitely scheduled (metadata changed) and
	// definitely coalesced away (a newer full pass covered it).
	if s.nativeRepublishes.Load() == 0 {
		t.Fatal("invalidation was never scheduled — test did not exercise the bug")
	}
	delta := host.saveCount() - savesBase
	if delta < 2 {
		t.Fatalf("coalesced invalidation lost: only %d auth saves — the covering full pass skipped republish on a stale fingerprint", delta)
	}

	// Loop safety: the NEXT identical Configure must not republish —
	// the salt is stable once metadata stops changing.
	savesAfter := host.saveCount()
	if err := s.Configure([]byte(p03RepublishYAML), true); err != nil {
		t.Fatalf("Configure repeat: %v", err)
	}
	p03DrainSync(t, s)
	if got := host.saveCount() - savesAfter; got != 0 {
		t.Fatalf("identical reload performed %d auth saves — republish loop", got)
	}
}

// TestP03VanishedModelStaysNegativeAcrossGenerations is the P03-R H2
// service-level regression (oracle probe: gen3 levelsSource=unknown):
// a native model that disappears must stay a confirmed-negative across
// EVERY later successful fetch — the spec fallback must never resurrect
// it. Only an explicit reappearance clears the tombstone.
func TestP03VanishedModelStaysNegativeAcrossGenerations(t *testing.T) {
	s, _, caller := p03RepublishService(t)
	nowNs := p03SetNativeClock(s)
	if err := s.Configure([]byte(p03RepublishYAML), true); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	s.syncw.nativeTick()
	p03DrainSync(t, s)

	assertNegative := func(gen string) {
		t.Helper()
		got := s.MetaFor(config.RouteTarget{Model: "devin/swe-2-1", Enabled: true})
		if got.LevelsSource != modelmeta.SourceRuntime || len(got.Levels) != 0 {
			t.Fatalf("%s: vanished target meta = %v/%v — spec resurrected a confirmed withdrawal",
				gen, got.Levels, got.LevelsSource)
		}
		if got.ContextSource != modelmeta.SourceRuntime || got.ContextWindow != 0 {
			t.Fatalf("%s: vanished ctx = %d/%v", gen, got.ContextWindow, got.ContextSource)
		}
	}

	// Host drops swe-2-1 entirely; catalog stays non-empty.
	caller.mu.Lock()
	kept := caller.entries[:0]
	for _, e := range caller.entries {
		if e["id"] != "devin/swe-2-1" {
			kept = append(kept, e)
		}
	}
	caller.entries = kept
	caller.mu.Unlock()

	// Gen N: withdrawal confirmed.
	nowNs.Add(int64(6 * time.Minute))
	s.syncw.nativeTick()
	p03DrainSync(t, s)
	assertNegative("gen N")

	// Gen N+1 and N+2: still absent — tombstone must persist (the old
	// code lost it here: gone rebuilt from the previous generation
	// only, so a twice-absent model fell through to spec).
	for i := 0; i < 2; i++ {
		nowNs.Add(int64(6 * time.Minute))
		s.syncw.nativeTick()
		p03DrainSync(t, s)
		assertNegative(fmt.Sprintf("gen N+%d", i+2))
	}
}

// TestP03NativeFetchCountStable: repeated ticks inside TTL issue zero
// additional host.model.catalog calls (refresh is TTL-gated,
// loop-safe).
func TestP03NativeFetchCountStable(t *testing.T) {
	s, _, caller := newP03Service(t)
	p03Configure(t, s)
	n := caller.callCount()
	if n == 0 {
		t.Fatal("catalog never fetched")
	}
	for i := 0; i < 3; i++ {
		s.syncw.nativeTick()
	}
	if caller.callCount() != n {
		t.Fatalf("catalog calls grew inside TTL: %d -> %d", n, caller.callCount())
	}
}

// TestP03NativeCatalogUnsupportedDegrades: a host without the callback
// classifies the provider unsupported-callback and resolution falls
// back to spec — swe-2-1 still resolves via its embedded spec entry.
func TestP03NativeCatalogUnsupportedDegrades(t *testing.T) {
	host := newFakeHost(t)
	caller := &p03CatalogCaller{failWith: &upstream.HostError{
		Method: "host.model.catalog", Code: "host_call_failed",
		Message: "unsupported host callback host.model.catalog",
	}}
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		return caller.call(method, payload)
	}
	s := New(host, "test", Options{SkipMint: true, SkipCatalogPush: true})
	p03SetNativeClock(s)
	p03Configure(t, s)

	payload := s.statusPayload()
	nc, _ := payload["catalog_native"].(map[string]catalog.NativeStatus)
	if nc["devin"].State != catalog.NativeStateUnsupported {
		t.Fatalf("devin state = %v, want unsupported", nc["devin"].State)
	}
	// Spec fallback still serves devin/swe-2-1 (exact spec entry).
	got := s.MetaFor(config.RouteTarget{Model: "devin/swe-2-1", Enabled: true})
	if got.ContextSource != modelmeta.SourceSpec || got.ContextWindow != 262144 {
		t.Fatalf("spec fallback = %d/%v", got.ContextWindow, got.ContextSource)
	}
}

// p03IndependentYAML is the independent-mode record fixture: routing ON,
// independent ON, zero custom instances — the plugin-owned routing
// record is the ONLY smart/* owner, so the record leg of publish
// invalidation carries the whole freshness signal.
const p03IndependentYAML = `enabled: true
routing:
  enabled: true
  independent: true
  virtual-models:
    vhcoding:
      enabled: true
      reasoning-mode: "auto"
      targets:
        - {model: "devin/swe-2-1", enabled: true}
`

// p03RecordRev reads catalog_rev of the plugin-owned routing record.
func p03RecordRev(t *testing.T, s *Service, host *fakeHost) uint64 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(host.authDir, auth.RoutingFileName))
	if err != nil {
		t.Fatalf("routing record missing: %v", err)
	}
	rec, err := auth.ParseRoutingRecord(raw, s.sec.All())
	if err != nil {
		t.Fatalf("parse record: %v", err)
	}
	return rec.CatalogRev
}

// TestP03IndependentRecordLegCoalescedInvalidation is the P03-R2 H1
// record-leg regression (oracle probe: catalog_rev flat after a
// coalesced invalidation under independent:true). The invalidation push
// job J enqueued by a native metadata refresh is COVERED by a full pass
// F enqueued while J is still pending — J never runs, so its
// touchRoutingRecord tail never fires. F's own syncRoutingRecord must
// therefore detect the metadata-salt drift and restamp the record
// itself; otherwise the host never re-runs model.for_auth for the
// record and smart/* serves stale metadata forever.
//
// Interleave is deterministic via postInvalidationHook: it runs on the
// worker goroutine while J is pending and enqueues F directly
// (enqueueFullSync — NOT Configure, which would deadlock: the hook runs
// under metaMu pre-fix and Configure's waitSync would wait on the very
// worker running the hook).
//
// RED before the fix: recordNeedsWrite compares only the UNSALTED spec
// fingerprint — identical routing spec -> no rewrite -> catalog_rev
// flat. GREEN after: the record carries meta_salt and a salt mismatch
// forces the restamp even when spec_fp is unchanged.
func TestP03IndependentRecordLegCoalescedInvalidation(t *testing.T) {
	s, host, caller := p03RepublishService(t)
	// The routing record is not a credential: the real host preserves
	// unknown fields on auth.save, so the fake must store it verbatim
	// (same constraint as rrtNewHost / TestP03IndependentRecordOwnsRepublish).
	host.canonical = false
	nowNs := p03SetNativeClock(s)
	if err := s.Configure([]byte(p03IndependentYAML), true); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	s.syncw.nativeTick()
	p03DrainSync(t, s)
	rev1 := p03RecordRev(t, s, host)

	// Metadata change + TTL expiry -> invalidation push J enqueued.
	// The hook enqueues covering full pass F while J is pending.
	p03MutateSwe21(caller)
	nowNs.Add(int64(6 * time.Minute))
	var once sync.Once
	s.postInvalidationHook = func() {
		once.Do(func() {
			s.enqueueFullSync(s.current().Config, config.Config{})
		})
	}
	s.syncw.nativeTick()
	s.postInvalidationHook = nil
	p03DrainSync(t, s)

	if s.nativeRepublishes.Load() == 0 {
		t.Fatal("invalidation was never scheduled — test did not exercise the bug")
	}
	if got := p03RecordRev(t, s, host); got <= rev1 {
		t.Fatalf("coalesced invalidation lost on record leg: catalog_rev %d -> %d (host keeps stale smart/* metadata)", rev1, got)
	}

	// Loop safety: an identical later pass must NOT restamp again —
	// the salt is stable once metadata stops changing.
	rev2 := p03RecordRev(t, s, host)
	if err := s.Configure([]byte(p03IndependentYAML), true); err != nil {
		t.Fatalf("Configure repeat: %v", err)
	}
	p03DrainSync(t, s)
	if got := p03RecordRev(t, s, host); got != rev2 {
		t.Fatalf("identical reload restamped record: catalog_rev %d -> %d — republish loop", rev2, got)
	}
}
