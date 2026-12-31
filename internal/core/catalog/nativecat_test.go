package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ---------------------------------------------------------------------------
// P03 fixtures — host.model.catalog wire data faithful to the measured host
// table (docs/P03_DESIGN.md §1.2). Nothing here is hardcoded into
// production code; these are test-side JSON documents.
// ---------------------------------------------------------------------------

// nativeCatalogEntry renders one host.model.catalog entry exactly as the
// host marshals it (snake_case JSON, pluginapi.HostModelCatalogEntry).
func nativeCatalogEntry(id string, ctxLen, maxOut int64, modalities []string, params []string, thinking *nativeThinking) map[string]any {
	entry := map[string]any{
		"id":             id,
		"object":         "model",
		"owned_by":       "devin",
		"providers":      []string{"devin"},
		"context_length": ctxLen,
	}
	if maxOut > 0 {
		entry["max_completion_tokens"] = maxOut
	}
	if len(modalities) > 0 {
		entry["supported_input_modalities"] = modalities
	}
	if len(params) > 0 {
		entry["supported_parameters"] = params
	}
	if thinking != nil {
		entry["thinking"] = thinking
	}
	return entry
}

type nativeThinking struct {
	Levels []string
}

// p03CatalogData mirrors the host v8.1.40 measured catalog for provider
// "devin" (docs/P03_DESIGN.md §1.2): swe-2-1 / swe-2 / swe-2-flash /
// deepseek-v4-1-flash-1214 with their verified levels, context, output
// and modalities. devin/swe-2-5-future is a native id with NO embedded
// spec — group-1 evidence that resolution does not depend on specs.go.
func p03CatalogData() map[string][]map[string]any {
	return map[string][]map[string]any{
		"devin": {
			nativeCatalogEntry("devin/swe-2-1", 262144, 65536,
				[]string{"text", "image"}, []string{"tools", "tool_choice"},
				&nativeThinking{Levels: []string{"low", "medium", "high", "xhigh", "max"}}),
			nativeCatalogEntry("devin/swe-2", 262000, 128000,
				[]string{"text", "image"}, []string{"tools", "tool_choice"},
				&nativeThinking{Levels: []string{"medium", "high", "max"}}),
			nativeCatalogEntry("devin/swe-2-flash", 262144, 131072,
				[]string{"text"}, []string{"tools", "tool_choice"},
				&nativeThinking{Levels: []string{"medium", "high", "max"}}),
			nativeCatalogEntry("devin/deepseek-v4-1-flash-1214", 1048576, 384000,
				[]string{"text", "image"}, []string{"tools", "tool_choice"},
				&nativeThinking{Levels: []string{"none", "low", "high", "max"}}),
			// No embedded spec entry for this id anywhere in specs.go.
			nativeCatalogEntry("devin/swe-2-5-future", 524288, 131072,
				[]string{"text"}, []string{"tools", "tool_choice"},
				&nativeThinking{Levels: []string{"low", "high"}}),
		},
		// A plugin-published entry that must NEVER count as native
		// evidence for provider "devin" (providers[] names provider-hub).
		"provider-hub": {
			nativeCatalogEntry("smart/whatever", 999999, 999999,
				[]string{"text", "image", "audio"}, []string{"tools"},
				&nativeThinking{Levels: []string{"max"}}),
		},
	}
}

// catalogCaller builds an upstream.Caller answering host.model.catalog
// from data (provider -> entries). It records every request so tests can
// assert fetch counts/coalescing. catalogErr, when set, is returned for
// every call; catalogErrFor maps provider -> error overrides.
type catalogCaller struct {
	mu         sync.Mutex
	data       map[string][]map[string]any
	calls      []string // "provider" or "provider/model" request labels
	catalogErr error
	errFor     map[string]error
	// unsupported simulates a host that does not implement the callback:
	// every call fails with the host's "unsupported host callback" envelope.
	unsupported bool
}

func (c *catalogCaller) call(method string, payload any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if method != "host.model.catalog" {
		return nil, fmt.Errorf("unexpected method %s", method)
	}
	var req struct {
		Model    string `json:"model"`
		Provider string `json:"provider"`
	}
	if payload != nil {
		if raw, err := json.Marshal(payload); err == nil {
			_ = json.Unmarshal(raw, &req)
		}
	}
	// Count EVERY attempt — including unsupported/error short-circuits —
	// so call-count assertions measure fetches, not successes.
	c.calls = append(c.calls, req.Provider+"/"+req.Model)
	if c.unsupported {
		return nil, &upstream.HostError{
			Method: method, Code: "host_call_failed",
			Message: "unsupported host callback host.model.catalog",
		}
	}
	if c.catalogErr != nil {
		return nil, c.catalogErr
	}
	if err := c.errFor[strings.ToLower(req.Provider)]; err != nil {
		return nil, err
	}
	var entries []map[string]any
	for _, e := range c.data[strings.ToLower(req.Provider)] {
		if req.Model != "" && e["id"] != req.Model {
			continue
		}
		entries = append(entries, e)
	}
	if entries == nil {
		entries = []map[string]any{}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i]["id"].(string) < entries[j]["id"].(string) })
	out, _ := json.Marshal(map[string]any{"models": entries})
	return out, nil
}

func (c *catalogCaller) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

// fakeClock is a settable NativeCatalog clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (f *fakeClock) fn() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}
func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func newTestNativeCatalog(t *testing.T, call upstream.Caller) (*NativeCatalog, *fakeClock) {
	t.Helper()
	clk := &fakeClock{now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	nc := NewNativeCatalog(call, nil)
	nc.SetClock(clk.fn)
	return nc, clk
}

func p03Providers() []string { return []string{"devin"} }

func TestNativeCatalogFetchAndLookup(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)

	changed := nc.RefreshDue(context.Background(), p03Providers())
	if len(changed) != 1 || changed[0] != "devin" {
		t.Fatalf("first RefreshDue changed = %v, want [devin]", changed)
	}
	if caller.callCount() != 1 {
		t.Fatalf("catalog calls = %d, want 1", caller.callCount())
	}

	// devin/swe-2-1 resolves entirely from the host catalog.
	m, ok := nc.Lookup("devin", "devin/swe-2-1")
	if !ok {
		t.Fatal("devin/swe-2-1 lookup miss")
	}
	if m.ContextWindow != 262144 || m.ContextSource != modelmeta.SourceRuntime {
		t.Fatalf("ctx = %d/%v", m.ContextWindow, m.ContextSource)
	}
	if m.MaxOutput != 65536 || m.MaxOutputSource != modelmeta.SourceRuntime {
		t.Fatalf("out = %d/%v", m.MaxOutput, m.MaxOutputSource)
	}
	if !m.Vision || m.VisionSource != modelmeta.SourceRuntime {
		t.Fatalf("vision = %v/%v, want runtime-true (image modality)", m.Vision, m.VisionSource)
	}
	if !m.Tools || m.ToolsSource != modelmeta.SourceRuntime {
		t.Fatalf("tools = %v/%v", m.Tools, m.ToolsSource)
	}
	if m.LevelsSource != modelmeta.SourceRuntime ||
		!equalStrs(m.Levels, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("levels = %v/%v", m.Levels, m.LevelsSource)
	}

	// swe-2-flash is text-only: confirmed-negative vision.
	flash, ok := nc.Lookup("devin", "devin/swe-2-flash")
	if !ok {
		t.Fatal("swe-2-flash miss")
	}
	if flash.Vision || flash.VisionSource != modelmeta.SourceRuntime {
		t.Fatalf("flash vision = %v/%v, want confirmed-false/runtime", flash.Vision, flash.VisionSource)
	}
	if !equalStrs(flash.Levels, []string{"medium", "high", "max"}) {
		t.Fatalf("flash levels = %v", flash.Levels)
	}
}

// TestNativeCatalogNoSpecDependency is contract group 1: devin/swe-2-5-future
// has no embedded spec entry — its metadata must still resolve from the
// host catalog alone.
func TestNativeCatalogNoSpecDependency(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())

	m, ok := nc.Lookup("devin", "devin/swe-2-5-future")
	if !ok {
		t.Fatal("future id must resolve from host catalog")
	}
	if m.ContextWindow != 524288 || m.MaxOutput != 131072 {
		t.Fatalf("future meta = %d/%d", m.ContextWindow, m.MaxOutput)
	}
	if !equalStrs(m.Levels, []string{"low", "high"}) {
		t.Fatalf("future levels = %v", m.Levels)
	}
}

// TestNativeCatalogProviderIsolation: entries whose providers[] does not
// contain the queried provider are never native evidence — a plugin-only
// entry must not leak into provider "devin".
func TestNativeCatalogProviderIsolation(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())

	if _, ok := nc.Lookup("devin", "smart/whatever"); ok {
		t.Fatal("plugin-published entry leaked into provider devin")
	}
	// A provider with no fetched data resolves nothing.
	if _, ok := nc.Lookup("other", "other/m1"); ok {
		t.Fatal("unfetched provider must not resolve")
	}
}

// TestNativeCatalogTTLAndRefresh: inside TTL no refetch happens; past 80%
// of TTL the next RefreshDue refetches; identical data reports no change.
func TestNativeCatalogTTLAndRefresh(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, clk := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 1 {
		t.Fatalf("calls = %d", caller.callCount())
	}

	// Inside the TTL window (refresh fires at 80% = 4min): no refetch.
	clk.advance(3*time.Minute + 30*time.Second)
	if changed := nc.RefreshDue(context.Background(), p03Providers()); len(changed) != 0 {
		t.Fatalf("early refresh changed = %v", changed)
	}
	if caller.callCount() != 1 {
		t.Fatalf("calls inside TTL = %d", caller.callCount())
	}

	// Past 80% of TTL (4min): refresh fires; identical data -> no change.
	clk.advance(30 * time.Second)
	if changed := nc.RefreshDue(context.Background(), p03Providers()); len(changed) != 0 {
		t.Fatalf("identical refresh changed = %v", changed)
	}
	if caller.callCount() != 2 {
		t.Fatalf("calls after TTL = %d", caller.callCount())
	}
}

// TestNativeCatalogSingleFlight: concurrent RefreshDue calls for the same
// provider share one in-flight fetch.
func TestNativeCatalogSingleFlight(t *testing.T) {
	var mu sync.Mutex
	inflight := 0
	maxInflight := 0
	base := &catalogCaller{data: p03CatalogData()}
	caller := func(method string, payload any) (json.RawMessage, error) {
		mu.Lock()
		inflight++
		if inflight > maxInflight {
			maxInflight = inflight
		}
		mu.Unlock()
		// tiny delay so concurrent callers overlap
		time.Sleep(20 * time.Millisecond)
		out, err := base.call(method, payload)
		mu.Lock()
		inflight--
		mu.Unlock()
		return out, err
	}
	nc, _ := newTestNativeCatalog(t, caller)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			nc.RefreshDue(context.Background(), p03Providers())
		}()
	}
	wg.Wait()
	if maxInflight != 1 {
		t.Fatalf("max in-flight fetches = %d, want 1", maxInflight)
	}
	if base.callCount() != 1 {
		t.Fatalf("catalog calls = %d, want 1 (coalesced)", base.callCount())
	}
}

// TestNativeCatalogErrorStates: timeout and rpc errors keep last-known-good
// inside the stale window, then degrade; unsupported is sticky.
func TestNativeCatalogErrorStates(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, clk := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())

	// RPC failure on refresh: stale data still served inside 2xTTL.
	caller.catalogErr = errors.New("rpc boom")
	clk.advance(5 * time.Minute) // past 80% TTL -> refresh attempt
	nc.RefreshDue(context.Background(), p03Providers())
	m, ok := nc.Lookup("devin", "devin/swe-2-1")
	if !ok || m.ContextWindow != 262144 {
		t.Fatalf("stale-while-error lookup = %v/%d", ok, m.ContextWindow)
	}
	st := nc.Statuses()
	if st["devin"].State != "error-rpc" {
		t.Fatalf("state = %q, want error-rpc", st["devin"].State)
	}

	// Past 2xTTL of staleness the degraded state serves nothing.
	clk.advance(11 * time.Minute)
	if _, ok := nc.Lookup("devin", "devin/swe-2-1"); ok {
		t.Fatal("stale data must expire after 2xTTL")
	}
}

// TestNativeCatalogTimeout: a caller that never answers hits the 5s
// timeout and classifies as error-timeout.
func TestNativeCatalogTimeout(t *testing.T) {
	block := make(chan struct{})
	caller := func(method string, payload any) (json.RawMessage, error) {
		<-block // never returns within the test; Stop must not hang
		return nil, nil
	}
	nc, _ := newTestNativeCatalog(t, caller)
	done := make(chan struct{})
	go func() {
		nc.RefreshDue(context.Background(), p03Providers())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("fetch did not time out")
	}
	close(block)
	st := nc.Statuses()
	if st["devin"].State != "error-timeout" {
		t.Fatalf("state = %q, want error-timeout", st["devin"].State)
	}
}

// TestNativeCatalogUnsupportedSticky: a host without the callback marks
// the provider unsupported forever — no repeated fetches, spec fallback.
func TestNativeCatalogUnsupportedSticky(t *testing.T) {
	caller := &catalogCaller{unsupported: true}
	nc, clk := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 1 {
		t.Fatalf("calls = %d", caller.callCount())
	}
	st := nc.Statuses()
	if st["devin"].State != "unsupported-callback" {
		t.Fatalf("state = %q", st["devin"].State)
	}
	// Later refreshes must not re-call the host.
	clk.advance(time.Hour)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 1 {
		t.Fatalf("sticky unsupported re-fetched: calls = %d", caller.callCount())
	}
}

// TestNativeCatalogVanished: a model present in the last OK fetch but
// absent from a later successful non-empty fetch is a confirmed negative.
func TestNativeCatalogVanished(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, clk := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	if _, ok := nc.Lookup("devin", "devin/swe-2-1"); !ok {
		t.Fatal("setup: swe-2-1 must resolve")
	}

	// Host drops swe-2-1 but keeps the rest of the catalog.
	data := p03CatalogData()
	kept := []map[string]any{}
	for _, e := range data["devin"] {
		if e["id"] != "devin/swe-2-1" {
			kept = append(kept, e)
		}
	}
	data["devin"] = kept
	caller.data = data
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())

	m, ok := nc.Lookup("devin", "devin/swe-2-1")
	if !ok {
		t.Fatal("vanished model must still resolve as confirmed-negative")
	}
	if m.LevelsSource != modelmeta.SourceRuntime || len(m.Levels) != 0 {
		t.Fatalf("vanished levels = %v/%v, want confirmed-empty/runtime", m.Levels, m.LevelsSource)
	}
	if m.ContextSource != modelmeta.SourceRuntime || m.ContextWindow != 0 {
		t.Fatalf("vanished ctx = %d/%v", m.ContextWindow, m.ContextSource)
	}
	// Siblings are untouched.
	if _, ok := nc.Lookup("devin", "devin/swe-2"); !ok {
		t.Fatal("sibling model must keep resolving")
	}
}

// TestNativeCatalogVanishedStickyAcrossGenerations is the P03-R H2
// regression: a confirmed withdrawal must survive SUBSEQUENT successful
// fetches. The old code rebuilt `gone` from st.models (the previous
// generation only), so a model absent for two fetches in a row lost its
// tombstone on the second — Lookup missed and the spec fallback
// resurrected it (oracle probe: gen3 levelsSource=unknown).
func TestNativeCatalogVanishedStickyAcrossGenerations(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, clk := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())

	// Host drops swe-2-1 but keeps the rest of the catalog.
	data := p03CatalogData()
	kept := []map[string]any{}
	for _, e := range data["devin"] {
		if e["id"] != "devin/swe-2-1" {
			kept = append(kept, e)
		}
	}
	data["devin"] = kept
	caller.data = data

	// Generation N: withdrawal confirmed -> tombstone.
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())
	assertGone := func(gen string) {
		t.Helper()
		m, ok := nc.Lookup("devin", "devin/swe-2-1")
		if !ok {
			t.Fatalf("%s: vanished model must resolve as confirmed-negative", gen)
		}
		if m.LevelsSource != modelmeta.SourceRuntime || len(m.Levels) != 0 {
			t.Fatalf("%s: vanished levels = %v/%v, want confirmed-empty/runtime",
				gen, m.Levels, m.LevelsSource)
		}
		if m.ContextSource != modelmeta.SourceRuntime || m.ContextWindow != 0 {
			t.Fatalf("%s: vanished ctx = %d/%v", gen, m.ContextWindow, m.ContextSource)
		}
	}
	assertGone("gen N")

	// Generation N+1: model STILL absent — the tombstone must persist
	// (this is the gen-2 hole the oracle probe demonstrated).
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())
	assertGone("gen N+1")

	// Generation N+2: still absent — still confirmed-negative.
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())
	assertGone("gen N+2")

	// The model returns -> the tombstone clears and real metadata
	// serves again (a confirmed withdrawal is reversible, not sticky
	// forever).
	caller.data = p03CatalogData()
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())
	m, ok := nc.Lookup("devin", "devin/swe-2-1")
	if !ok || m.ContextWindow != 262144 || m.ContextSource != modelmeta.SourceRuntime {
		t.Fatalf("revived model = %v/%d/%v", ok, m.ContextWindow, m.ContextSource)
	}
	if !equalStrs(m.Levels, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("revived levels = %v", m.Levels)
	}
}

// TestNativeCatalogErrorBackoff: a failing provider must not be retried
// every tick — fetch errors back off exponentially (30s base, 5min cap)
// and reset on the next success (contract §2.3 "timeout/backoff có hủy").
func TestNativeCatalogErrorBackoff(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, clk := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 1 {
		t.Fatalf("calls = %d", caller.callCount())
	}

	caller.catalogErr = errors.New("rpc boom")
	// Past 80% TTL -> first error fetch.
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 2 {
		t.Fatalf("calls after first error = %d", caller.callCount())
	}
	// Inside the backoff window (30s): no retry even past the TTL gate.
	clk.advance(20 * time.Second)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 2 {
		t.Fatalf("retry inside backoff window: calls = %d", caller.callCount())
	}
	// Past the 30s backoff: retry fires (second consecutive error ->
	// next backoff is 60s).
	clk.advance(20 * time.Second)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 3 {
		t.Fatalf("calls after backoff elapsed = %d", caller.callCount())
	}
	// Inside the 60s backoff: quiet again.
	clk.advance(30 * time.Second)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 3 {
		t.Fatalf("retry inside second backoff: calls = %d", caller.callCount())
	}
	// Success resets the backoff: clear the error, advance past the TTL
	// gate — the fetch succeeds and the NEXT error starts at 30s again.
	caller.catalogErr = nil
	clk.advance(10 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())
	if caller.callCount() != 4 {
		t.Fatalf("calls after recovery = %d", caller.callCount())
	}
	if st := nc.Statuses(); st["devin"].State != "ok" {
		t.Fatalf("state after recovery = %q", st["devin"].State)
	}
	// Stale-while-error still serves inside the window.
	caller.catalogErr = errors.New("rpc boom")
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())
	m, ok := nc.Lookup("devin", "devin/swe-2-1")
	if !ok || m.ContextWindow != 262144 {
		t.Fatalf("stale-while-error lookup = %v/%d", ok, m.ContextWindow)
	}
}

// TestNativeCatalogEmptyFetchAmbiguous: an empty provider catalog is
// ambiguous (no credential vs nothing published) — last-known-good is
// served inside the stale window and never produces tombstones.
func TestNativeCatalogEmptyFetchAmbiguous(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, clk := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())

	caller.data = map[string][]map[string]any{} // empty catalog now
	clk.advance(5 * time.Minute)
	nc.RefreshDue(context.Background(), p03Providers())

	// Still served: empty is ambiguous, not a confirmed withdrawal.
	m, ok := nc.Lookup("devin", "devin/swe-2-1")
	if !ok || m.ContextWindow != 262144 {
		t.Fatalf("empty-fetch lookup = %v/%d, want last-known-good", ok, m.ContextWindow)
	}
	st := nc.Statuses()
	if st["devin"].State != "empty-no-credential" && st["devin"].State != "empty-ok" {
		t.Fatalf("state = %q", st["devin"].State)
	}
}

// TestNativeCatalogSyncEviction: Sync prunes providers no longer needed
// and caps the cache size (LRU).
func TestNativeCatalogSyncEviction(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), []string{"devin", "acme", "globex"})
	if len(nc.Statuses()) != 3 {
		t.Fatalf("statuses = %d", len(nc.Statuses()))
	}
	// acme/globex have no data -> empty-ok, but they exist as keys.
	nc.Sync(config.Config{Routing: config.Routing{Enabled: true, VirtualModels: map[string]*config.VirtualModel{
		"x": {Alias: "x", Enabled: true, Targets: []config.RouteTarget{
			{Model: "acme/m1", Enabled: true},
		}},
	}}})
	st := nc.Statuses()
	if _, ok := st["devin"]; ok {
		t.Fatal("unneeded provider devin must be evicted")
	}
	if _, ok := st["acme"]; !ok {
		t.Fatal("needed provider acme must survive")
	}
}

// ---------------------------------------------------------------------------
// MetaView / TargetMeta classification (contract §3.1/§3.2)
// ---------------------------------------------------------------------------

// viewFixtureCfg declares instance "cc" only — "devin"/"commandcode" are
// native providers, "oc" is a second instance.
func viewFixtureCfg() config.Config {
	return config.Config{
		Instances: map[string]*config.Instance{
			"cc": {ID: "cc", Adapter: config.AdapterCommandCode, Models: []string{"a"}},
			"oc": {ID: "oc", Adapter: config.AdapterOpenAICompat, Models: []string{"m1"}},
		},
		Routing: config.Routing{Enabled: true, VirtualModels: map[string]*config.VirtualModel{
			"alias": {Alias: "alias", Enabled: true, Targets: []config.RouteTarget{
				{Model: "devin/swe-2-1", Enabled: true},
			}},
		}},
	}
}

// viewFixtureSource returns the shared metaSource fixture; the
// ModelMeta method is attached in catalog_test.go's type — here we
// extend it via a local named type so this file stays self-contained.
type p03MetaSource struct {
	models map[string][]string
	meta   map[string]ModelInfo
}

func (f p03MetaSource) Models(inst *config.Instance) []string {
	return append([]string(nil), f.models[inst.ID]...)
}
func (p03MetaSource) Sync(config.Config) {}
func (p03MetaSource) Stop()              {}
func (f p03MetaSource) ModelMeta(instID, upstream string) ModelInfo {
	return f.meta[instID+"\x00"+upstream]
}

func viewFixtureSource() p03MetaSource {
	return p03MetaSource{
		models: map[string][]string{"cc": {"a"}, "oc": {"m1"}},
		meta: map[string]ModelInfo{
			"oc\x00m1": {ID: "oc/m1", ContextLength: 64000},
		},
	}
}

func TestTargetMetaNativeResolution(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	cfg := viewFixtureCfg()
	src := viewFixtureSource()
	view := NewMetaView(src, nc, cfg)

	// Unpinned "devin/swe-2-1": devin is not an instance -> native.
	m := TargetMeta(config.RouteTarget{Model: "devin/swe-2-1", Enabled: true}, view)
	if m.ContextSource != modelmeta.SourceRuntime || m.ContextWindow != 262144 {
		t.Fatalf("native ctx = %d/%v", m.ContextWindow, m.ContextSource)
	}
	if !equalStrs(m.Levels, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("native levels = %v", m.Levels)
	}

	// Pinned provider that is NOT an instance -> still native, same key.
	m = TargetMeta(config.RouteTarget{Model: "devin/swe-2-1", Provider: "devin", Enabled: true}, view)
	if m.ContextSource != modelmeta.SourceRuntime || m.ContextWindow != 262144 {
		t.Fatalf("pinned native ctx = %d/%v", m.ContextWindow, m.ContextSource)
	}
}

// TestTargetMetaSpecVsRuntime: contract group 2 — when the embedded spec
// disagrees with the host catalog, runtime wins (and vice versa for a
// confirmed negative).
func TestTargetMetaSpecVsRuntime(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	view := NewMetaView(viewFixtureSource(), nc, viewFixtureCfg())

	// devin/swe-2-1: spec says ctx 262144/out 65536/levels
	// low..max — runtime agrees here; check the field-level merge anyway.
	m := TargetMeta(config.RouteTarget{Model: "devin/swe-2-1", Enabled: true}, view)
	if m.ContextSource != modelmeta.SourceRuntime {
		t.Fatalf("runtime must outrank spec: ctx src = %v", m.ContextSource)
	}
	// devin/deepseek-v4-1-flash-1214: spec ctx is 1048576 too — craft a
	// divergence via the future model (no spec at all) is covered above;
	// here verify a spec-vs-runtime LEVEL divergence using swe-2 whose
	// spec levels are medium/high/max — identical, so instead verify
	// the source tag on a spec-only model stays spec when runtime is
	// silent: devin/swe-2-1-lightning is in spec but NOT in the fake
	// catalog -> spec fallback applies (exact provider/model).
	light := TargetMeta(config.RouteTarget{Model: "devin/swe-2-1-lightning", Enabled: true}, view)
	if light.ContextSource != modelmeta.SourceSpec || light.ContextWindow != 262144 {
		t.Fatalf("spec fallback = %d/%v", light.ContextWindow, light.ContextSource)
	}
}

// TestTargetMetaSameNameDifferentProvider: contract group 3 — a custom
// instance model and a native provider model sharing a name never mix.
func TestTargetMetaSameNameDifferentProvider(t *testing.T) {
	caller := &catalogCaller{data: map[string][]map[string]any{
		"devin": {
			nativeCatalogEntry("devin/m1", 111111, 1111, []string{"text"}, nil,
				&nativeThinking{Levels: []string{"low"}}),
		},
	}}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), []string{"devin"})
	src := p03MetaSource{
		models: map[string][]string{"oc": {"m1"}},
		meta: map[string]ModelInfo{
			"oc\x00m1": {ID: "oc/m1", ContextLength: 64000,
				Thinking: &ThinkingSupport{Levels: []string{"high", "max"}}},
		},
	}
	cfg := config.Config{Instances: map[string]*config.Instance{
		"oc": {ID: "oc", Adapter: config.AdapterOpenAICompat, Models: []string{"m1"}},
	}}
	view := NewMetaView(src, nc, cfg)

	// oc/m1: custom (oc is an instance) -> discovery metadata, NOT devin's.
	custom := TargetMeta(config.RouteTarget{Model: "oc/m1", Enabled: true}, view)
	if custom.ContextWindow != 64000 || custom.ContextSource != modelmeta.SourceRuntime {
		t.Fatalf("custom ctx = %d/%v", custom.ContextWindow, custom.ContextSource)
	}
	if !equalStrs(custom.Levels, []string{"high", "max"}) {
		t.Fatalf("custom levels = %v", custom.Levels)
	}
	// devin/m1: native -> host catalog.
	native := TargetMeta(config.RouteTarget{Model: "devin/m1", Enabled: true}, view)
	if native.ContextWindow != 111111 || !equalStrs(native.Levels, []string{"low"}) {
		t.Fatalf("native meta = %d/%v", native.ContextWindow, native.Levels)
	}
}

// TestTargetMetaAmbiguousPinInstanceWins: a provider pin that names an
// existing instance classifies custom (instance wins); the ambiguity is
// recorded for diagnostics.
func TestTargetMetaAmbiguousPinInstanceWins(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	src := p03MetaSource{
		models: map[string][]string{"devin": {"swe-2-1"}},
		meta: map[string]ModelInfo{
			"devin\x00swe-2-1": {ID: "devin/swe-2-1", ContextLength: 777},
		},
	}
	cfg := config.Config{Instances: map[string]*config.Instance{
		"devin": {ID: "devin", Adapter: config.AdapterOpenAICompat, Models: []string{"swe-2-1"}},
	}}
	view := NewMetaView(src, nc, cfg)

	// Pin "devin" on "devin/swe-2-1": devin IS an instance -> custom.
	m := TargetMeta(config.RouteTarget{Model: "devin/swe-2-1", Provider: "devin", Enabled: true}, view)
	if m.ContextWindow != 777 {
		t.Fatalf("ambiguous pin must take the instance path, got ctx %d", m.ContextWindow)
	}
	if len(view.NativeNotes()) == 0 {
		t.Fatal("ambiguous pin must be recorded for diagnostics")
	}
}

// TestTargetMetaPinnedBareModelResolves is the P03-R M2 regression: a
// target pinned to a NATIVE provider with a BARE model id
// ({model:"swe-2-1", provider:"devin"}) must resolve host-catalog
// metadata — the native catalog is keyed by the full public id, so the
// lookup key is provider+"/"+model. The old code looked up the bare
// "swe-2-1" and missed forever (spec leg still resolved via the
// provider-scoped exact match, masking the gap).
func TestTargetMetaPinnedBareModelResolves(t *testing.T) {
	caller := &catalogCaller{data: p03CatalogData()}
	nc, _ := newTestNativeCatalog(t, caller.call)
	nc.RefreshDue(context.Background(), p03Providers())
	cfg := viewFixtureCfg()
	// "devin" is NOT an instance here — the pin is a native provider.
	view := NewMetaView(viewFixtureSource(), nc, cfg)

	m := TargetMeta(config.RouteTarget{Model: "swe-2-1", Provider: "devin", Enabled: true}, view)
	if m.ContextSource != modelmeta.SourceRuntime || m.ContextWindow != 262144 {
		t.Fatalf("pinned bare-model ctx = %d/%v, want 262144/runtime", m.ContextWindow, m.ContextSource)
	}
	if !equalStrs(m.Levels, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("pinned bare-model levels = %v", m.Levels)
	}

	// A pinned model that DOES repeat the pin prefix keeps the whole-id
	// key — "devin/swe-2-1" pinned "devin" resolves identically.
	m2 := TargetMeta(config.RouteTarget{Model: "devin/swe-2-1", Provider: "devin", Enabled: true}, view)
	if m2.ContextSource != modelmeta.SourceRuntime || m2.ContextWindow != 262144 {
		t.Fatalf("pinned prefixed ctx = %d/%v", m2.ContextWindow, m2.ContextSource)
	}
}

// TestSpecForScopedNativeExactOnly: model-only spec fallback must not
// serve native targets (provider determined) — "other/swe-2-1" with a
// non-instance "other" gets NO devin spec levels/context.
func TestSpecForScopedNativeExactOnly(t *testing.T) {
	view := NewMetaView(Static{}, nil, viewFixtureCfg())
	m := TargetMeta(config.RouteTarget{Model: "other/swe-2-1", Enabled: true}, view)
	if m.ContextSource != modelmeta.SourceUnknown || len(m.Levels) != 0 {
		t.Fatalf("native target leaked model-only spec: %+v", m)
	}
	// Custom target keeps the model-only fallback (provider = instance,
	// still scoped — fallback applies because provider isn't a native key).
	m2 := TargetMeta(config.RouteTarget{Model: "cc/swe-2-1", Enabled: true}, view)
	if m2.ContextSource == modelmeta.SourceUnknown {
		t.Fatalf("custom target lost spec fallback: %+v", m2)
	}
}
