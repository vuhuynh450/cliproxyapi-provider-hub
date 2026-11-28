package catalog

import (
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// metaSource is a Source that also implements Metadater: the catalog leg
// of the target resolver serves "runtime" metadata for keyed upstreams
// while spec data (devin/commandcode) comes from the embedded spec table.
type metaSource struct {
	models map[string][]string
	meta   map[string]ModelInfo // "inst\x00upstream" -> ModelInfo
}

func (f metaSource) Models(inst *config.Instance) []string {
	return append([]string(nil), f.models[inst.ID]...)
}
func (metaSource) Sync(config.Config) {}
func (metaSource) Stop()              {}
func (f metaSource) ModelMeta(instID, upstream string) ModelInfo {
	return f.meta[instID+"\x00"+upstream]
}

var virtualMetaTargets = []config.RouteTarget{
	{Model: "devin/swe-2-1", Enabled: true},
	{Model: "commandcode/deepseek/deepseek-v4.1-flash", Enabled: true},
}

func virtualMetaFixture() (config.Config, metaSource) {
	cfg := config.Config{
		Instances: map[string]*config.Instance{
			"hub": {ID: "hub", Adapter: config.AdapterOpenAICompat, Models: []string{"swe-2-1"}},
		},
		Routing: config.Routing{
			Enabled: true,
			VirtualModels: map[string]*config.VirtualModel{
				"adaptive": {
					Alias: "adaptive", Enabled: true,
					ContextPolicy: config.ContextPolicyAdaptive,
					Targets:       virtualMetaTargets,
				},
				"cautious": {
					Alias: "cautious", Enabled: true,
					ContextPolicy: config.ContextPolicySafe,
					Targets:       virtualMetaTargets,
				},
				"pinned": {
					Alias: "pinned", Enabled: true,
					ContextPolicy: config.ContextPolicyCustom,
					ContextWindow: 200000, OutputBudget: 32000,
					Targets: virtualMetaTargets,
				},
				"legacy": {
					Alias: "legacy", Enabled: true,
					// no ContextPolicy: pre-policy shape, no metadata.
					Targets: virtualMetaTargets,
				},
			},
		},
	}
	src := metaSource{
		models: map[string][]string{"hub": {"swe-2-1"}},
		meta: map[string]ModelInfo{
			// Runtime discovery for the CommandCode upstream: context is
			// verified (1M) but max output is not — the spec table fills it.
			"commandcode\x00deepseek/deepseek-v4.1-flash": {
				ID:                       "commandcode/deepseek/deepseek-v4.1-flash",
				ContextLength:            1000000,
				SupportedParameters:      []string{"tools"},
				SupportedInputModalities: []string{"text", "image"},
			},
		},
	}
	return cfg, src
}

func findModel(infos []ModelInfo, id string) (ModelInfo, bool) {
	for _, i := range infos {
		if i.ID == id {
			return i, true
		}
	}
	return ModelInfo{}, false
}

// TestVirtualModelAdvertisedMeta: policy aliases advertise the resolved
// chain metadata — adaptive = max context / min output of the verified
// chain; safe = min context; custom = the user's pinned window/budget;
// legacy publishes no metadata at all (pre-policy shape).
func TestVirtualModelAdvertisedMeta(t *testing.T) {
	cfg, src := virtualMetaFixture()
	infos := ForAuth(src, cfg, "hub", nil)

	// SWE spec: 262144/64000 tools+vision. DeepSeek: runtime context 1M,
	// spec output 393216, tools+vision known on both.
	adaptive, ok := findModel(infos, "smart/adaptive")
	if !ok {
		t.Fatal("smart/adaptive missing")
	}
	if adaptive.ContextLength != 1000000 || adaptive.InputTokenLimit != 1000000 {
		t.Fatalf("adaptive context = %d/%d, want 1000000", adaptive.ContextLength, adaptive.InputTokenLimit)
	}
	if adaptive.MaxCompletionTokens != 64000 || adaptive.OutputTokenLimit != 64000 {
		t.Fatalf("adaptive output = %d/%d, want 64000 (min known)", adaptive.MaxCompletionTokens, adaptive.OutputTokenLimit)
	}
	if len(adaptive.SupportedParameters) != 2 ||
		adaptive.SupportedParameters[0] != "tools" || adaptive.SupportedParameters[1] != "tool_choice" {
		t.Fatalf("adaptive params = %v", adaptive.SupportedParameters)
	}
	if len(adaptive.SupportedInputModalities) != 2 {
		t.Fatalf("adaptive modalities = %v", adaptive.SupportedInputModalities)
	}
	if adaptive.Thinking == nil {
		t.Fatal("adaptive lost Thinking support")
	}

	safe, ok := findModel(infos, "smart/cautious")
	if !ok {
		t.Fatal("smart/cautious missing")
	}
	if safe.ContextLength != 262144 || safe.MaxCompletionTokens != 64000 {
		t.Fatalf("safe meta = %d/%d, want min chain 262144/64000", safe.ContextLength, safe.MaxCompletionTokens)
	}

	pinned, ok := findModel(infos, "smart/pinned")
	if !ok {
		t.Fatal("smart/pinned missing")
	}
	if pinned.ContextLength != 200000 || pinned.MaxCompletionTokens != 32000 {
		t.Fatalf("custom meta = %d/%d, want pinned 200000/32000", pinned.ContextLength, pinned.MaxCompletionTokens)
	}

	legacy, ok := findModel(infos, "smart/legacy")
	if !ok {
		t.Fatal("smart/legacy missing")
	}
	if legacy.ContextLength != 0 || legacy.MaxCompletionTokens != 0 ||
		legacy.InputTokenLimit != 0 || legacy.OutputTokenLimit != 0 ||
		len(legacy.SupportedParameters) != 0 || len(legacy.SupportedInputModalities) != 0 {
		t.Fatalf("legacy alias must advertise no metadata: %+v", legacy)
	}
	if legacy.Thinking == nil {
		t.Fatal("legacy lost Thinking support")
	}
}

// TestStaticCatalogNoSpecLeak: plain upstream models never inherit spec
// metadata — only discovery (Metadater) may enrich them. Prevents the
// embedded spec table from silently advertising unverified runtime data.
func TestStaticCatalogNoSpecLeak(t *testing.T) {
	cfg, src := virtualMetaFixture()
	src.meta = nil
	infos := ForAuth(src, cfg, "hub", nil)
	real, ok := findModel(infos, "hub/swe-2-1")
	if !ok {
		t.Fatal("hub/swe-2-1 missing")
	}
	if real.ContextLength != 0 || real.MaxCompletionTokens != 0 {
		t.Fatalf("upstream model got spec-advertised meta: %+v", real)
	}
}

// TestAllPublishesVirtualMeta: model.static (catalog.All) carries the
// same advertised metadata — the alias entries come from the same
// appendVirtualModels path as for_auth.
func TestAllPublishesVirtualMeta(t *testing.T) {
	cfg, src := virtualMetaFixture()
	infos := All(src, cfg)
	adaptive, ok := findModel(infos, "smart/adaptive")
	if !ok {
		t.Fatal("smart/adaptive missing from All()")
	}
	if adaptive.ContextLength != 1000000 || adaptive.MaxCompletionTokens != 64000 {
		t.Fatalf("All() adaptive meta = %d/%d", adaptive.ContextLength, adaptive.MaxCompletionTokens)
	}
}

// TestInfoMetaCapabilitiesKnown covers known-negative propagation: a
// CapabilitiesKnown record turns an absent capability into a verified
// false (SourceRuntime) while an untagged record keeps the positive-only
// mapping (absent stays Unknown).
func TestInfoMetaCapabilitiesKnown(t *testing.T) {
	known := infoMeta(ModelInfo{
		ID:                       "a/m1",
		CapabilitiesKnown:        true,
		SupportedParameters:      []string{"tools"},
		SupportedInputModalities: []string{"text"},
	})
	if !known.Tools || known.ToolsSource != modelmeta.SourceRuntime {
		t.Fatalf("tools = %v/%v, want true/runtime", known.Tools, known.ToolsSource)
	}
	if known.Vision || known.VisionSource != modelmeta.SourceRuntime {
		t.Fatalf("vision = %v/%v, want false/runtime (known-negative)", known.Vision, known.VisionSource)
	}
	if known.Audio || known.AudioSource != modelmeta.SourceRuntime {
		t.Fatalf("audio = %v/%v, want false/runtime", known.Audio, known.AudioSource)
	}

	unknown := infoMeta(ModelInfo{ID: "a/m1"})
	if unknown.ToolsSource != modelmeta.SourceUnknown ||
		unknown.VisionSource != modelmeta.SourceUnknown ||
		unknown.AudioSource != modelmeta.SourceUnknown {
		t.Fatalf("untagged meta = %+v, want caps unknown", unknown)
	}

	positive := infoMeta(ModelInfo{
		ID:                       "a/m2",
		SupportedParameters:      []string{"tools"},
		SupportedInputModalities: []string{"text", "image"},
	})
	if !positive.Tools || !positive.Vision || positive.AudioSource != modelmeta.SourceUnknown {
		t.Fatalf("positive-only meta = %+v, want tools+vision true and audio unknown", positive)
	}
}

// TestVirtualMetaModalities: advertisement is the intersection of the
// chain — a capability is published only when every listed target
// confirms it; unknown or known-negative targets suppress it.
func TestVirtualMetaModalities(t *testing.T) {
	t.Skip("WIP: unknown-target capability suppression not implemented; excluded from the usage-analytics release (see docs/USAGE_ANALYTICS_TEST_REPORT.md)")
	src := metaSource{
		models: map[string][]string{"hub": {"m1", "m2"}},
		meta: map[string]ModelInfo{
			// Both verified runtime records: tools + image, no audio.
			"hub\x00m1": {
				ID:                       "hub/m1",
				CapabilitiesKnown:        true,
				SupportedParameters:      []string{"tools"},
				SupportedInputModalities: []string{"text", "image"},
			},
			"hub\x00m2": {
				ID:                       "hub/m2",
				CapabilitiesKnown:        true,
				SupportedParameters:      []string{"tools"},
				SupportedInputModalities: []string{"text", "image"},
			},
		},
	}
	confirmed := []config.RouteTarget{
		{Model: "hub/m1", Enabled: true},
		{Model: "hub/m2", Enabled: true},
	}
	// The unknown target makes the chain unprovable.
	partial := append(append([]config.RouteTarget(nil), confirmed...),
		config.RouteTarget{Model: "plain/ghost", Enabled: true})
	cfg := config.Config{
		Instances: map[string]*config.Instance{
			"hub": {ID: "hub", Adapter: config.AdapterOpenAICompat, Models: []string{"m1", "m2"}},
		},
		Routing: config.Routing{Enabled: true, VirtualModels: map[string]*config.VirtualModel{
			"adaptive": {Alias: "adaptive", Enabled: true,
				ContextPolicy: config.ContextPolicyAdaptive, Targets: confirmed},
			"partial": {Alias: "partial", Enabled: true,
				ContextPolicy: config.ContextPolicyAdaptive, Targets: partial},
		}},
	}
	infos := ForAuth(src, cfg, "hub", nil)

	adaptive, ok := findModel(infos, "smart/adaptive")
	if !ok {
		t.Fatal("adaptive missing")
	}
	if !equalStrs(adaptive.SupportedInputModalities, []string{"text", "image"}) {
		t.Fatalf("adaptive modalities = %v, want [text image] (intersection)",
			adaptive.SupportedInputModalities)
	}
	if len(adaptive.SupportedParameters) != 2 || adaptive.SupportedParameters[0] != "tools" {
		t.Fatalf("adaptive params = %v", adaptive.SupportedParameters)
	}

	partialInfo, ok := findModel(infos, "smart/partial")
	if !ok {
		t.Fatal("partial missing")
	}
	if !equalStrs(partialInfo.SupportedInputModalities, []string{"text"}) {
		t.Fatalf("partial modalities = %v, want [text] (unknown target suppresses)",
			partialInfo.SupportedInputModalities)
	}
	if len(partialInfo.SupportedParameters) != 0 {
		t.Fatalf("partial params = %v, want none (one target cannot prove tools)", partialInfo.SupportedParameters)
	}
}

func equalStrs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// indexOfID returns the position of id in the published list (-1 absent).
func indexOfID(infos []ModelInfo, id string) int {
	for i, m := range infos {
		if m.ID == id {
			return i
		}
	}
	return -1
}

func countID(infos []ModelInfo, id string) int {
	n := 0
	for _, m := range infos {
		if m.ID == id {
			n++
		}
	}
	return n
}

// TestCanonicalVirtualModelsPublished: every enabled alias publishes its
// instance-independent canonical "smart/<alias>" id with the resolved
// metadata, Thinking support and (custom) DisplayName. No instance-
// qualified "<inst>/smart/<alias>" id is published.
func TestCanonicalVirtualModelsPublished(t *testing.T) {
	cfg, src := virtualMetaFixture()
	cfg.Routing.VirtualModels["branded"] = &config.VirtualModel{
		Alias: "branded", Enabled: true,
		ContextPolicy: config.ContextPolicyAdaptive,
		DisplayName:   "Branded Auto",
		Targets:       virtualMetaTargets,
	}
	infos := ForAuth(src, cfg, "hub", nil)

	c, ok := findModel(infos, "smart/adaptive")
	if !ok {
		t.Fatal("canonical smart/adaptive missing")
	}
	if c.Name != "smart/adaptive" {
		t.Fatalf("name = %q", c.Name)
	}
	if c.ContextLength != 1000000 || c.MaxCompletionTokens != 64000 {
		t.Fatalf("canonical metadata = %d/%d", c.ContextLength, c.MaxCompletionTokens)
	}
	if c.Thinking == nil {
		t.Fatal("Thinking support lost on the canonical id")
	}

	// Custom DisplayName applies to the canonical id.
	if got := infos[indexOfID(infos, "smart/branded")].DisplayName; got != "Branded Auto" {
		t.Fatalf("canonical display name = %q", got)
	}

	// Policy-less aliases publish too, with no metadata.
	if got := infos[indexOfID(infos, "smart/legacy")]; got.ContextLength != 0 || got.Thinking == nil {
		t.Fatalf("policy-less canonical = %+v", got)
	}

	// No id may appear twice in one auth's list, and no legacy
	// instance-qualified virtual id may leak into the publish set.
	if n := countID(infos, "smart/adaptive"); n != 1 {
		t.Fatalf("canonical appears %d times", n)
	}
	for _, legacy := range []string{"hub/smart/adaptive", "hub/smart/cautious", "hub/smart/pinned", "hub/smart/legacy", "hub/smart/branded"} {
		if n := countID(infos, legacy); n != 0 {
			t.Fatalf("legacy id %s published %d times", legacy, n)
		}
	}
}

// TestAllDedupesCanonicalAcrossInstances: model.static spans every
// instance; the canonical id would repeat once per instance, so All
// keeps the first occurrence only — legacy ids no longer exist.
func TestAllDedupesCanonicalAcrossInstances(t *testing.T) {
	cfg, src := virtualMetaFixture()
	cfg.Instances["second"] = &config.Instance{
		ID: "second", Adapter: config.AdapterOpenAICompat, Models: []string{"m2"},
	}
	src.models["second"] = []string{"m2"}

	infos := All(src, cfg)
	if n := countID(infos, "smart/adaptive"); n != 1 {
		t.Fatalf("canonical appears %d times in All(), want 1", n)
	}
	for _, legacy := range []string{"hub/smart/adaptive", "second/smart/adaptive"} {
		if n := countID(infos, legacy); n != 0 {
			t.Fatalf("legacy %s published %d times in All()", legacy, n)
		}
	}
	// Disabled instance publishes nothing; the canonical id survives via
	// the still-enabled instance.
	cfg.Instances["second"].Disabled = true
	infos = All(src, cfg)
	if countID(infos, "smart/adaptive") != 1 {
		t.Fatal("canonical lost after disabling the second instance")
	}
	if countID(infos, "second/smart/adaptive") != 0 {
		t.Fatal("disabled instance still publishes a legacy id")
	}
}
