package core

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// interceptService builds a service with one enabled instance ("cliproxy")
// and the given routing section, without going through YAML parsing.
func interceptService(t *testing.T, routing config.Routing) *Service {
	t.Helper()
	s := New(newFakeHost(t), "test", Options{Catalog: catalog.Static{}, SkipMint: true})
	s.snap.Store(&snapshot{Config: config.Config{
		Enabled: true,
		Instances: map[string]*config.Instance{
			"cliproxy": {
				ID:      "cliproxy",
				Adapter: "openai-chat",
				BaseURL: "http://127.0.0.1:9901",
				Keys:    []string{"k1"},
				Models:  []string{"m1"},
			},
		},
		Routing: routing,
	}})
	return s
}

// interceptRouting: an adaptive alias with SWE (262144/64000) + DeepSeek
// (1000000/393216) override targets, a custom alias, a legacy alias and a
// disabled alias. Adaptive advertises max context = 1M, min output = 65536
// (spec wins over target overrides by design — overrides only fill gaps).
func interceptRouting() config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"vhcoding": {
				Alias: "vhcoding", Enabled: true, ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{
					{Model: "devin/swe-2-1", ContextWindow: 262144, MaxOutput: 64000, Enabled: true},
					{Model: "commandcode/deepseek/deepseek-v4.1-flash", ContextWindow: 1000000, MaxOutput: 393216, Enabled: true},
				},
			},
			"bigctx": {
				Alias: "bigctx", Enabled: true, ContextPolicy: config.ContextPolicyCustom,
				ContextWindow: 500000, OutputBudget: 32000,
				Targets: []config.RouteTarget{{Model: "acme/m1", Enabled: true}},
			},
			"legacy": {
				Alias: "legacy", Enabled: true, // empty policy = legacy
				Targets: []config.RouteTarget{{Model: "acme/m1", Enabled: true}},
			},
			"off": {
				Alias: "off", Enabled: false, ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{{Model: "acme/m1", Enabled: true}},
			},
		},
	}
}

// metaCatalog is a catalog.Source that also implements Metadater —
// the fixture behind reasoning-level interception tests.
type metaCatalog struct {
	models []string
	meta   map[string]catalog.ModelInfo // "inst\x00upstream" -> ModelInfo
}

func (f *metaCatalog) Models(inst *config.Instance) []string {
	if len(f.models) > 0 {
		return append([]string(nil), f.models...)
	}
	return append([]string(nil), inst.Models...)
}
func (f *metaCatalog) Sync(config.Config) {}
func (f *metaCatalog) Stop()              {}
func (f *metaCatalog) ModelMeta(instID, upstream string) catalog.ModelInfo {
	return f.meta[instID+"\x00"+upstream]
}

func thinkingInfo(id string, levels ...string) catalog.ModelInfo {
	info := catalog.ModelInfo{ID: id, CapabilitiesKnown: true, LevelsKnown: true}
	if len(levels) > 0 {
		info.Thinking = &catalog.ThinkingSupport{Levels: levels}
	}
	return info
}

// reasoningService builds a service whose catalog serves verified
// thinking levels for hub/m1 ([low high]) and hub/m2 ([high max]).
func reasoningService(t *testing.T, routing config.Routing) (*Service, *metaCatalog) {
	t.Helper()
	cat := &metaCatalog{
		meta: map[string]catalog.ModelInfo{
			"cliproxy\x00m1": {
				ID:                "cliproxy/m1",
				CapabilitiesKnown: true,
				LevelsKnown:       true,
				ContextLength:     200000,
				Thinking:          &catalog.ThinkingSupport{Levels: []string{"low", "high"}},
			},
			"cliproxy\x00m2": {
				ID:                "cliproxy/m2",
				CapabilitiesKnown: true,
				LevelsKnown:       true,
				ContextLength:     100000,
				Thinking:          &catalog.ThinkingSupport{Levels: []string{"high", "max"}},
			},
		},
	}
	s := New(newFakeHost(t), "test", Options{Catalog: cat, SkipMint: true})
	s.snap.Store(&snapshot{Config: config.Config{
		Enabled: true,
		Instances: map[string]*config.Instance{
			"cliproxy": {
				ID:      "cliproxy",
				Adapter: "openai-chat",
				BaseURL: "http://127.0.0.1:9901",
				Keys:    []string{"k1"},
				Models:  []string{"m1", "m2"},
			},
		},
		Routing: routing,
	}})
	return s, cat
}

// reasoningRouting: an auto alias (m1∩m2 = [high]), a fixed alias
// (effort high), a legacy-policy alias with no mode (unset → auto since
// no overrides) and a legacy-override alias (unset + reasoning → legacy).
func reasoningRouting() config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"auto": {
				Alias: "auto", Enabled: true,
				Targets: []config.RouteTarget{
					{Model: "cliproxy/m1", Enabled: true},
					{Model: "cliproxy/m2", Enabled: true},
				},
			},
			"fixed": {
				Alias: "fixed", Enabled: true,
				ReasoningMode: config.ReasoningModeFixed, FixedEffort: "high",
				Targets: []config.RouteTarget{
					{Model: "cliproxy/m1", Enabled: true},
				},
			},
			"pol": {
				Alias: "pol", Enabled: true, ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{
					{Model: "cliproxy/m1", Enabled: true},
					{Model: "cliproxy/m2", Enabled: true},
				},
			},
			"lgovr": {
				Alias: "lgovr", Enabled: true,
				Targets: []config.RouteTarget{
					{Model: "cliproxy/m1", Reasoning: "low", Enabled: true},
				},
			},
			"missing": {
				Alias: "missing", Enabled: true,
				Targets: []config.RouteTarget{
					{Model: "cliproxy/m1", Enabled: true},
					{Model: "cliproxy/ghost", Enabled: true},
				},
			},
			"off": {
				Alias: "off", Enabled: false,
				Targets: []config.RouteTarget{{Model: "cliproxy/m1", Enabled: true}},
			},
		},
	}
}

// interceptEntry decodes one data[] entry for assertions.
func interceptEntry(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var entry map[string]any
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("entry unmarshal: %v", err)
	}
	return entry
}

func capsOf(t *testing.T, entry map[string]any) map[string]any {
	t.Helper()
	caps, _ := entry["capabilities"].(map[string]any)
	return caps
}

func levelsOf(t *testing.T, caps map[string]any) []string {
	t.Helper()
	raw, ok := caps["reasoning_levels"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// TestInterceptReasoningLevels: auto aliases advertise the verified
// intersection via capabilities.reasoning + reasoning_levels on both
// list and detail shapes; fixed advertises only its configured effort;
// legacy-override aliases never get levels; a missing-metadata alias
// gets no reasoning keys at all; foreign entries stay byte-identical.
func TestInterceptReasoningLevels(t *testing.T) {
	s, _ := reasoningService(t, reasoningRouting())
	foreign := `{"id":"foreign/model","object":"model","created":9,"owned_by":"other"}`
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/auto","object":"model"},` +
		`{"id":"smart/fixed","object":"model"},` +
		`{"id":"smart/pol","object":"model"},` +
		`{"id":"smart/lgovr","object":"model"},` +
		`{"id":"smart/missing","object":"model"},` +
		`{"id":"smart/off","object":"model"},` +
		foreign +
		`]}`)

	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewritten body")
	}
	_, entries := catalogEntries(t, out)
	if len(entries) != 7 {
		t.Fatalf("entries = %d, want 7", len(entries))
	}

	// auto: m1∩m2 = [high].
	auto := interceptEntry(t, entries[0])
	caps := capsOf(t, auto)
	if caps["reasoning"] != true {
		t.Fatalf("auto caps = %v", caps)
	}
	if got := levelsOf(t, caps); !equalStrs(got, []string{"high"}) {
		t.Fatalf("auto levels = %v, want [high]", got)
	}

	// fixed: only the configured effort.
	fx := interceptEntry(t, entries[1])
	fcaps := capsOf(t, fx)
	if fcaps["reasoning"] != true || !equalStrs(levelsOf(t, fcaps), []string{"high"}) {
		t.Fatalf("fixed caps = %v", fcaps)
	}

	// policy alias (auto effective): levels + context metadata merge.
	pol := interceptEntry(t, entries[2])
	pcaps := capsOf(t, pol)
	if pcaps["reasoning"] != true || !equalStrs(levelsOf(t, pcaps), []string{"high"}) {
		t.Fatalf("pol caps = %v", pcaps)
	}
	if got := mustNumber(t, pol, "context_window"); got <= 0 {
		t.Fatalf("pol lost context metadata: %v", pol)
	}

	// legacy-override alias: NO reasoning keys — the client cannot
	// control per-target overrides (spec §4).
	lg := interceptEntry(t, entries[3])
	lcaps := capsOf(t, lg)
	if _, ok := lcaps["reasoning"]; ok {
		t.Fatalf("legacy alias advertised reasoning: %v", lcaps)
	}
	if _, ok := lcaps["reasoning_levels"]; ok {
		t.Fatalf("legacy alias advertised reasoning_levels: %v", lcaps)
	}

	// missing-data auto alias: entry may still be rewritten for other
	// reasons, but reasoning keys must be absent.
	miss := interceptEntry(t, entries[4])
	mcaps := capsOf(t, miss)
	if _, ok := mcaps["reasoning"]; ok {
		t.Fatalf("missing alias advertised reasoning: %v", mcaps)
	}
	if _, ok := mcaps["reasoning_levels"]; ok {
		t.Fatalf("missing alias advertised reasoning_levels: %v", mcaps)
	}

	// disabled alias: untouched (not allowlisted) — byte-identical.
	if string(entries[5]) != `{"id":"smart/off","object":"model"}` {
		t.Fatalf("disabled alias entry changed: %s", entries[5])
	}

	// Foreign entry: byte-identical.
	if !bytes.Equal(entries[6], json.RawMessage(foreign)) {
		t.Fatalf("foreign entry changed: %s", entries[6])
	}
}

// TestInterceptOMPReasoningFields: OMP v19.9.0 auto-discovery reads
// supported_reasoning_levels (top-level string list) and
// metadata.reasoning from /v1/models entries — the plugin mirrors the
// SAME verified intersection it already publishes under
// capabilities.reasoning_levels, and nothing else. Entries without
// publishable levels (legacy-override, missing-data) get neither key;
// foreign entries keep whatever they carry byte-identical.
func TestInterceptOMPReasoningFields(t *testing.T) {
	s, _ := reasoningService(t, reasoningRouting())
	foreign := `{"id":"foreign/model","object":"model","supported_reasoning_levels":["low","high"],"metadata":{"reasoning":true,"other":1}}`
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/auto","object":"model"},` +
		`{"id":"smart/fixed","object":"model"},` +
		`{"id":"smart/pol","object":"model"},` +
		`{"id":"smart/lgovr","object":"model"},` +
		`{"id":"smart/missing","object":"model"},` +
		foreign +
		`]}`)

	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewritten body")
	}
	_, entries := catalogEntries(t, out)
	if len(entries) != 6 {
		t.Fatalf("entries = %d, want 6", len(entries))
	}

	assertOMPFields := func(name string, entry map[string]any, want []string) {
		t.Helper()
		raw, ok := entry["supported_reasoning_levels"].([]any)
		if !ok {
			t.Fatalf("%s: supported_reasoning_levels missing: %v", name, entry)
		}
		got := make([]string, 0, len(raw))
		for _, v := range raw {
			s, _ := v.(string)
			got = append(got, s)
		}
		if !equalStrs(got, want) {
			t.Fatalf("%s: supported_reasoning_levels = %v, want %v", name, got, want)
		}
		md, _ := entry["metadata"].(map[string]any)
		if md["reasoning"] != true {
			t.Fatalf("%s: metadata.reasoning = %v, want true", name, md)
		}
		// The OMP list must mirror capabilities.reasoning_levels exactly.
		if !equalStrs(levelsOf(t, capsOf(t, entry)), want) {
			t.Fatalf("%s: capabilities.reasoning_levels diverged from OMP list", name)
		}
	}
	assertNoOMPFields := func(name string, entry map[string]any) {
		t.Helper()
		if _, ok := entry["supported_reasoning_levels"]; ok {
			t.Fatalf("%s: unexpected supported_reasoning_levels: %v", name, entry["supported_reasoning_levels"])
		}
		if md, ok := entry["metadata"].(map[string]any); ok {
			if _, has := md["reasoning"]; has {
				t.Fatalf("%s: unexpected metadata.reasoning: %v", name, md)
			}
		}
	}

	// auto + fixed + policy alias (auto effective): intersection [high].
	assertOMPFields("auto", interceptEntry(t, entries[0]), []string{"high"})
	assertOMPFields("fixed", interceptEntry(t, entries[1]), []string{"high"})
	assertOMPFields("pol", interceptEntry(t, entries[2]), []string{"high"})

	// Legacy-override alias: never publishes levels -> no OMP keys.
	assertNoOMPFields("lgovr", interceptEntry(t, entries[3]))
	// Missing-data auto alias: managed but nothing verified -> no keys
	// (absent means unknown, never an empty/misleading ladder).
	assertNoOMPFields("missing", interceptEntry(t, entries[4]))

	// Foreign entry: byte-identical — its own OMP fields are not ours.
	if !bytes.Equal(entries[5], json.RawMessage(foreign)) {
		t.Fatalf("foreign entry changed: %s", entries[5])
	}
}

// TestInterceptReasoningEviction: when the intersection loses its last
// verified level (metadata refresh drops thinking), the reasoning keys
// must disappear from the rewritten output — stale levels are never
// served (spec §3.6). The test feeds the FIRST intercept's own output
// back in as the next input: the stale keys the plugin itself wrote
// must be evicted, not just absent-on-a-clean-body.
func TestInterceptReasoningEviction(t *testing.T) {
	s, cat := reasoningService(t, reasoningRouting())
	body := []byte(`{"object":"list","data":[{"id":"smart/pol","object":"model"}]}`)

	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewrite with levels")
	}
	_, entries := catalogEntries(t, out)
	caps := capsOf(t, interceptEntry(t, entries[0]))
	if caps["reasoning"] != true || !equalStrs(levelsOf(t, caps), []string{"high"}) {
		t.Fatalf("pre-eviction caps = %v", caps)
	}

	// Metadata refresh: m2 loses its thinking record entirely → the
	// intersection degrades to missing_data and no levels are advertised.
	// Feed the PREVIOUS output back in — the stale reasoning keys it
	// carries must be removed, not survive because nothing new is added.
	delete(cat.meta, "cliproxy\x00m2")
	out = s.InterceptResponse("model_list", "openai", out)
	if out == nil {
		t.Fatal("expected rewrite (context metadata still advertised)")
	}
	_, entries = catalogEntries(t, out)
	entry := interceptEntry(t, entries[0])
	mcaps := capsOf(t, entry)
	if _, ok := mcaps["reasoning"]; ok {
		t.Fatalf("stale reasoning survived eviction: %v", mcaps)
	}
	if _, ok := mcaps["reasoning_levels"]; ok {
		t.Fatalf("stale reasoning_levels survived eviction: %v", mcaps)
	}
	// Context metadata still flows — only the reasoning claim is gone.
	if got := mustNumber(t, entry, "context_window"); got != 200000 {
		t.Fatalf("context_window = %v, want 200000", got)
	}
}

// TestInterceptReasoningEvictionEmptyMeta: an alias with NO other
// advertised metadata (policy-less auto alias) still gets its stale
// reasoning keys evicted — the meta.empty() shortcut must not skip the
// cleanup (closeout §3). Foreign entries and unrelated capabilities
// stay byte-identical.
func TestInterceptReasoningEvictionEmptyMeta(t *testing.T) {
	s, cat := reasoningService(t, reasoningRouting())
	foreign := `{"id":"foreign/model","object":"model","capabilities":{"reasoning":true,"reasoning_levels":["low"],"other":1}}`
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/auto","object":"model"},` +
		foreign +
		`]}`)

	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewrite with levels")
	}
	_, entries := catalogEntries(t, out)
	acaps := capsOf(t, interceptEntry(t, entries[0]))
	if acaps["reasoning"] != true || !equalStrs(levelsOf(t, acaps), []string{"high"}) {
		t.Fatalf("pre-eviction auto caps = %v", acaps)
	}
	// OMP-facing fields are published alongside the capabilities pair.
	if _, ok := interceptEntry(t, entries[0])["supported_reasoning_levels"]; !ok {
		t.Fatal("pre-eviction missing supported_reasoning_levels")
	}

	// Refresh: m2 loses its record -> auto's intersection degrades to
	// missing_data; the alias has no policy metadata, so after eviction
	// there is NOTHING left to advertise — the entry must still be
	// rewritten (keys removed), not skipped by meta.empty().
	delete(cat.meta, "cliproxy\x00m2")
	out = s.InterceptResponse("model_list", "openai", out)
	if out == nil {
		t.Fatal("expected rewrite for reasoning-key eviction")
	}
	_, entries = catalogEntries(t, out)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	auto := interceptEntry(t, entries[0])
	acaps = capsOf(t, auto)
	if _, ok := acaps["reasoning"]; ok {
		t.Fatalf("stale reasoning survived empty-meta eviction: %v", acaps)
	}
	if _, ok := acaps["reasoning_levels"]; ok {
		t.Fatalf("stale reasoning_levels survived empty-meta eviction: %v", acaps)
	}
	// The OMP-facing keys must be evicted under the same rule — a stale
	// supported_reasoning_levels would keep advertising a dead ladder.
	if _, ok := auto["supported_reasoning_levels"]; ok {
		t.Fatalf("stale supported_reasoning_levels survived eviction: %v", auto["supported_reasoning_levels"])
	}
	if md, ok := auto["metadata"].(map[string]any); ok {
		if _, has := md["reasoning"]; has {
			t.Fatalf("stale metadata.reasoning survived eviction: %v", md)
		}
	}
	// The emptied capabilities object is dropped entirely.
	if _, ok := auto["capabilities"]; ok {
		t.Fatalf("empty capabilities object kept: %v", auto["capabilities"])
	}
	// Same for metadata: the plugin-created {"reasoning":true} object is
	// dropped once its only key is evicted.
	if _, ok := auto["metadata"]; ok {
		t.Fatalf("empty metadata object kept: %v", auto["metadata"])
	}
	// Foreign entry: byte-identical — its own reasoning keys are not
	// ours to touch.
	if !bytes.Equal(entries[1], json.RawMessage(foreign)) {
		t.Fatalf("foreign entry changed: %s", entries[1])
	}
}

// TestInterceptReasoningEvictionFixedLosesLevel: a fixed alias whose
// configured effort leaves the provable intersection stops advertising
// reasoning_levels — and evicts keys a previous intercept wrote. Other
// capability fields on the same entry survive.
func TestInterceptReasoningEvictionFixedLosesLevel(t *testing.T) {
	s, cat := reasoningService(t, reasoningRouting())
	// smart/fixed carries fixed_effort=high over cliproxy/m1=[low high].
	// Give the entry a pre-existing foreign capability to prove it is
	// preserved through eviction.
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/fixed","object":"model","capabilities":{"vision":true}}` +
		`]}`)

	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewrite with fixed level")
	}
	_, entries := catalogEntries(t, out)
	fcaps := capsOf(t, interceptEntry(t, entries[0]))
	if fcaps["reasoning"] != true || !equalStrs(levelsOf(t, fcaps), []string{"high"}) {
		t.Fatalf("pre-eviction fixed caps = %v", fcaps)
	}
	if fcaps["vision"] != true {
		t.Fatalf("pre-existing capability lost: %v", fcaps)
	}

	// Refresh: m1 drops "high" -> intersection [low] no longer proves
	// the fixed effort -> nothing may be published.
	cat.meta["cliproxy\x00m1"] = catalog.ModelInfo{
		ID: "cliproxy/m1", CapabilitiesKnown: true, LevelsKnown: true,
		ContextLength: 200000,
		Thinking:      &catalog.ThinkingSupport{Levels: []string{"low"}},
	}
	out = s.InterceptResponse("model_list", "openai", out)
	if out == nil {
		t.Fatal("expected rewrite for fixed-level eviction")
	}
	_, entries = catalogEntries(t, out)
	fentry := interceptEntry(t, entries[0])
	fcaps = capsOf(t, fentry)
	if _, ok := fcaps["reasoning"]; ok {
		t.Fatalf("stale fixed reasoning survived: %v", fcaps)
	}
	if _, ok := fcaps["reasoning_levels"]; ok {
		t.Fatalf("stale fixed reasoning_levels survived: %v", fcaps)
	}
	if fcaps["vision"] != true {
		t.Fatalf("unrelated capability evicted: %v", fcaps)
	}
}

// TestInterceptReasoningEvictionDetail: the detail-object path applies
// the same eviction — including the case where the alias has no other
// metadata to advertise (meta.empty() must not skip cleanup).
func TestInterceptReasoningEvictionDetail(t *testing.T) {
	s, cat := reasoningService(t, reasoningRouting())
	detail := []byte(`{"id":"smart/auto","object":"model"}`)

	out := s.InterceptResponse("model_list", "openai", detail)
	if out == nil {
		t.Fatal("expected detail rewrite with levels")
	}
	var d map[string]any
	if err := json.Unmarshal(out, &d); err != nil {
		t.Fatalf("detail unmarshal: %v", err)
	}
	if capsOf(t, d)["reasoning"] != true {
		t.Fatalf("pre-eviction detail caps = %v", d["capabilities"])
	}

	delete(cat.meta, "cliproxy\x00m2")
	out = s.InterceptResponse("model_list", "openai", out)
	if out == nil {
		t.Fatal("expected detail rewrite for eviction (meta.empty bypass)")
	}
	var d2 map[string]any
	if err := json.Unmarshal(out, &d2); err != nil {
		t.Fatalf("detail unmarshal: %v", err)
	}
	dcaps := capsOf(t, d2)
	if _, ok := dcaps["reasoning"]; ok {
		t.Fatalf("stale detail reasoning survived: %v", dcaps)
	}
	if _, ok := dcaps["reasoning_levels"]; ok {
		t.Fatalf("stale detail reasoning_levels survived: %v", dcaps)
	}
	if _, ok := d2["capabilities"]; ok {
		t.Fatalf("empty capabilities kept on detail: %v", d2["capabilities"])
	}
}

// TestInterceptReasoningDetail: the detail-object path injects the same
// reasoning contract for an allowlisted alias id.
func TestInterceptReasoningDetail(t *testing.T) {
	s, _ := reasoningService(t, reasoningRouting())
	out := s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"smart/auto","object":"model"}`))
	if out == nil {
		t.Fatal("expected rewritten detail")
	}
	var detail map[string]any
	if err := json.Unmarshal(out, &detail); err != nil {
		t.Fatalf("detail unmarshal: %v", err)
	}
	caps := capsOf(t, detail)
	if caps["reasoning"] != true || !equalStrs(levelsOf(t, caps), []string{"high"}) {
		t.Fatalf("detail caps = %v", caps)
	}
	// A legacy-override alias detail carries no reasoning keys.
	out = s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"smart/lgovr","object":"model"}`))
	if out != nil {
		// lgovr has no policy metadata and no levels → nothing to inject.
		t.Fatalf("legacy detail = %s, want nil", out)
	}
}

// catalogEntries splits a list body back into the top-level envelope and
// the raw data[] entries for byte-level comparison.
func catalogEntries(t *testing.T, body []byte) (map[string]json.RawMessage, []json.RawMessage) {
	t.Helper()
	var env map[string]json.RawMessage
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("envelope unmarshal: %v", err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(env["data"], &entries); err != nil {
		t.Fatalf("data unmarshal: %v", err)
	}
	return env, entries
}

func mustNumber(t *testing.T, entry map[string]any, key string) float64 {
	t.Helper()
	v, ok := entry[key]
	if !ok {
		t.Fatalf("entry missing %q: %v", key, entry)
	}
	n, ok := v.(float64)
	if !ok {
		t.Fatalf("entry %q = %v, want number", key, v)
	}
	return n
}

// TestInterceptModelList covers the canonical-only contract: the
// canonical "smart/<alias>" entry of a policy alias is enriched in place;
// instance-qualified "<inst>/smart/<alias>" entries are ordinary foreign
// ids now (kept byte-identical, never hidden); a canonical entry of a
// policy-less alias and a disabled alias stay untouched; a foreign model
// stays byte-identical.
func TestInterceptModelList(t *testing.T) {
	s := interceptService(t, interceptRouting())
	foreign := `{"id":"foreign/model","object":"model","created":9,"owned_by":"other"}`
	qualified := `{"id":"cliproxy/smart/vhcoding","object":"model","created":2,"owned_by":"provider-hub"}`
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/vhcoding","object":"model","created":1,"owned_by":"provider-hub"},` +
		foreign + `,` +
		qualified + `,` +
		`{"id":"cliproxy/smart/legacy","object":"model","created":3,"owned_by":"provider-hub"},` +
		`{"id":"smart/legacy","object":"model","created":4,"owned_by":"provider-hub"},` +
		`{"id":"cliproxy/smart/off","object":"model","created":5,"owned_by":"provider-hub"}` +
		`]}`)

	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewritten body")
	}
	_, entries := catalogEntries(t, out)
	// Nothing is hidden anymore: only the canonical entry is rewritten.
	if len(entries) != 6 {
		t.Fatalf("entries = %d, want 6", len(entries))
	}

	// Canonical virtual id: adaptive => context = max chain (1M), output
	// = min known (64K); both targets support tools (spec), so parameters
	// and capabilities are advertised too.
	var virtual map[string]any
	if err := json.Unmarshal(entries[0], &virtual); err != nil {
		t.Fatalf("virtual entry unmarshal: %v", err)
	}
	if got := mustNumber(t, virtual, "context_window"); got != 1000000 {
		t.Fatalf("context_window = %v, want 1e6", got)
	}
	if got := mustNumber(t, virtual, "context_length"); got != 1000000 {
		t.Fatalf("context_length = %v, want 1e6", got)
	}
	if got := mustNumber(t, virtual, "max_completion_tokens"); got != 65536 {
		t.Fatalf("max_completion_tokens = %v, want 65536", got)
	}
	if got := mustNumber(t, virtual, "max_output_tokens"); got != 65536 {
		t.Fatalf("max_output_tokens = %v, want 65536", got)
	}
	params, _ := virtual["supported_parameters"].([]any)
	if len(params) != 2 || params[0] != "tools" || params[1] != "tool_choice" {
		t.Fatalf("supported_parameters = %v, want [tools tool_choice]", virtual["supported_parameters"])
	}
	caps, _ := virtual["capabilities"].(map[string]any)
	if caps["function_calling"] != true || caps["tool_choice"] != true {
		t.Fatalf("capabilities = %v, want function_calling+tool_choice", virtual["capabilities"])
	}
	// vhcoding is an auto-mode alias: its targets resolve spec-verified
	// levels (devin/swe-2-1 ∩ commandcode/deepseek-v4.1-flash =
	// [low high max]), so reasoning + reasoning_levels are advertised.
	if caps["reasoning"] != true {
		t.Fatalf("auto alias missing reasoning capability: %v", caps)
	}
	if lv, _ := caps["reasoning_levels"].([]any); len(lv) != 3 ||
		lv[0] != "low" || lv[1] != "high" || lv[2] != "max" {
		t.Fatalf("reasoning_levels = %v, want [low high max]", caps["reasoning_levels"])
	}
	// Untouched fields of the virtual entry survive the rewrite.
	if virtual["owned_by"] != "provider-hub" || virtual["created"] != float64(1) {
		t.Fatalf("virtual entry fields lost: %v", virtual)
	}

	// Foreign model: byte-identical.
	if !bytes.Equal(entries[1], json.RawMessage(foreign)) {
		t.Fatalf("foreign entry changed: %s", entries[1])
	}

	// Instance-qualified "smart" ids are no longer special: byte-identical.
	if !bytes.Equal(entries[2], json.RawMessage(qualified)) {
		t.Fatalf("qualified smart entry changed: %s", entries[2])
	}

	// Qualified policy-less/disabled + canonical policy-less alias: no
	// enrichment.
	for i, name := range map[int]string{3: "qualified legacy", 4: "smart/legacy", 5: "qualified off"} {
		var entry map[string]any
		if err := json.Unmarshal(entries[i], &entry); err != nil {
			t.Fatalf("%s entry unmarshal: %v", name, err)
		}
		if _, ok := entry["context_window"]; ok {
			t.Fatalf("%s alias got context_window: %v", name, entry)
		}
	}
}

// TestInterceptModelListNoMatch: a catalog without allowlisted entries
// returns nil so the host keeps its original body.
func TestInterceptModelListNoMatch(t *testing.T) {
	s := interceptService(t, interceptRouting())
	body := []byte(`{"object":"list","data":[{"id":"foreign/model","object":"model"}]}`)
	if out := s.InterceptResponse("model_list", "openai", body); out != nil {
		t.Fatalf("expected nil, got %s", out)
	}
}

// TestInterceptModelDetail: detail objects for a virtual alias are
// enriched on the canonical "smart/<alias>" id only. Instance-qualified
// ids, a policy-less canonical id and a foreign detail are left alone
// (nil -> host keeps the original bytes).
func TestInterceptModelDetail(t *testing.T) {
	s := interceptService(t, interceptRouting())

	out := s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"smart/vhcoding","object":"model","created":1,"owned_by":"provider-hub"}`))
	if out == nil {
		t.Fatalf("expected rewritten detail body")
	}
	var detail map[string]any
	if err := json.Unmarshal(out, &detail); err != nil {
		t.Fatalf("detail unmarshal: %v", err)
	}
	if got := mustNumber(t, detail, "context_length"); got != 1000000 {
		t.Fatalf("detail context_length = %v, want 1e6", got)
	}
	if detail["id"] != "smart/vhcoding" {
		t.Fatalf("detail id changed: %v", detail)
	}

	// Instance-qualified ids are not allowlisted.
	out = s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"cliproxy/smart/vhcoding","object":"model"}`))
	if out != nil {
		t.Fatalf("qualified detail = %s, want nil", out)
	}

	// A canonical id on a policy-less alias has nothing to inject — the
	// original body is kept byte-identical.
	out = s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"smart/legacy","object":"model"}`))
	if out != nil {
		t.Fatalf("policy-less canonical detail = %s, want nil", out)
	}

	out = s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"foreign/model","object":"model"}`))
	if out != nil {
		t.Fatalf("foreign detail = %s, want nil", out)
	}
}

// TestInterceptCustomPolicy: a custom alias advertises the user-declared
// window/budget (not chain-derived values) on its canonical id.
func TestInterceptCustomPolicy(t *testing.T) {
	s := interceptService(t, interceptRouting())
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/bigctx","object":"model"},` +
		`{"id":"cliproxy/smart/bigctx","object":"model"}` +
		`]}`)
	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewritten body")
	}
	_, entries := catalogEntries(t, out)
	// The qualified entry is an ordinary id now: kept, untouched.
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	var entry map[string]any
	if err := json.Unmarshal(entries[0], &entry); err != nil {
		t.Fatalf("entry unmarshal: %v", err)
	}
	if got := mustNumber(t, entry, "context_window"); got != 500000 {
		t.Fatalf("custom context_window = %v, want 500000", got)
	}
	if got := mustNumber(t, entry, "max_completion_tokens"); got != 32000 {
		t.Fatalf("custom max_completion_tokens = %v, want 32000", got)
	}
	// Unknown-chain target: no capability keys are guessed.
	if _, ok := entry["supported_parameters"]; ok {
		t.Fatalf("unsupported capability advertised: %v", entry["supported_parameters"])
	}
	if _, ok := entry["capabilities"]; ok {
		t.Fatalf("unsupported capability advertised: %v", entry["capabilities"])
	}
}

// TestInterceptKindFallback: an empty Kind (older host) is handled via
// body shape detection; a non-catalog kind is ignored.
func TestInterceptKindFallback(t *testing.T) {
	s := interceptService(t, interceptRouting())
	listBody := []byte(`{"object":"list","data":[{"id":"smart/vhcoding","object":"model"}]}`)

	if out := s.InterceptResponse("", "openai", listBody); out == nil {
		t.Fatal("empty kind: expected detected + rewritten body")
	}
	if out := s.InterceptResponse("execution", "openai", listBody); out != nil {
		t.Fatalf("execution kind = %s, want nil", out)
	}
	// Unknown Kind + non-catalog shape is left alone.
	if out := s.InterceptResponse("", "openai", []byte(`{"object":"list","data":[{"name":"x"}]}`)); out != nil {
		t.Fatalf("non-catalog body = %s, want nil", out)
	}
	// Detail shape also detected without a Kind.
	if out := s.InterceptResponse("", "openai",
		[]byte(`{"id":"smart/vhcoding","object":"model"}`)); out == nil {
		t.Fatal("empty kind: expected detail detected + rewritten")
	}
}

// TestInterceptRoutingDisabled: routing disabled -> never rewrite.
func TestInterceptRoutingDisabled(t *testing.T) {
	rt := interceptRouting()
	rt.Enabled = false
	s := interceptService(t, rt)
	body := []byte(`{"object":"list","data":[{"id":"smart/vhcoding","object":"model"}]}`)
	if out := s.InterceptResponse("model_list", "openai", body); out != nil {
		t.Fatalf("disabled routing = %s, want nil", out)
	}
}

// TestInterceptMalformedBodies: garbage in must never panic and must
// return nil so the host serves the original response.
func TestInterceptMalformedBodies(t *testing.T) {
	s := interceptService(t, interceptRouting())
	for name, body := range map[string][]byte{
		"nil":       nil,
		"empty":     {},
		"not json":  []byte(`not json`),
		"truncated": []byte(`{"data": [`),
		"array":     []byte(`[1,2,3]`),
		"string":    []byte(`"x"`),
		"number":    []byte(`42`),
		"data str":  []byte(`{"data":"x"}`),
		"data obj":  []byte(`{"data":{}}`),
		"data num":  []byte(`{"data":7}`),
		"entry num": []byte(`{"data":[7,"s",null]}`),
		"id num":    []byte(`{"data":[{"id":1,"object":"model"}]}`),
		"obj array": []byte(`{"data":[{"id":"smart/vhcoding","object":["model"]}]}`),
	} {
		if out := s.InterceptResponse("model_list", "openai", body); out != nil {
			t.Fatalf("%s: = %s, want nil", name, out)
		}
		if out := s.InterceptResponse("", "openai", body); out != nil {
			t.Fatalf("%s (kindless): = %s, want nil", name, out)
		}
	}
}
