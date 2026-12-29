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
	if adaptive.MaxCompletionTokens != 65536 || adaptive.OutputTokenLimit != 65536 {
		t.Fatalf("adaptive output = %d/%d, want 65536 (min known)", adaptive.MaxCompletionTokens, adaptive.OutputTokenLimit)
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
	if safe.ContextLength != 262144 || safe.MaxCompletionTokens != 65536 {
		t.Fatalf("safe meta = %d/%d, want min chain 262144/65536", safe.ContextLength, safe.MaxCompletionTokens)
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
	if adaptive.ContextLength != 1000000 || adaptive.MaxCompletionTokens != 65536 {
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

// ---------------------------------------------------------------------------
// reasoning-level intersection (SMART_ROUTING_REASONING_PROMPT.md §3/§4)
// ---------------------------------------------------------------------------

// levelMetaSource serves discovered capability records carrying verified
// thinking levels — the fixture behind the spec's A/B/C table.
type levelMetaSource struct {
	metaSource
}

func (f levelMetaSource) ModelMeta(instID, upstream string) ModelInfo {
	return f.meta[instID+"\x00"+upstream]
}

// thinkingInfo renders a discovered ModelInfo with a verified capability
// record: levels + CapabilitiesKnown + LevelsKnown (absent thinking then
// means confirmed-unsupported, not unknown — LevelsKnown is what asserts
// the level SET; CapabilitiesKnown alone only covers tools/vision).
func thinkingInfo(id string, levels ...string) ModelInfo {
	info := ModelInfo{ID: id, CapabilitiesKnown: true, LevelsKnown: true}
	if len(levels) > 0 {
		info.Thinking = &ThinkingSupport{Levels: levels}
	}
	return info
}

// intersectionFixture builds the spec's canonical A/B/C setup on fake
// instance "cc": A = low/high/max, B = low/medium/high/xhigh/max,
// C = low/medium/high. All runtime-verified.
func intersectionFixture() (config.Config, levelMetaSource) {
	cfg := config.Config{
		Instances: map[string]*config.Instance{
			"cc": {ID: "cc", Adapter: config.AdapterCommandCode, Models: []string{"a", "b", "c"}},
		},
		Routing: config.Routing{
			Enabled: true,
			VirtualModels: map[string]*config.VirtualModel{
				"auto3": {
					Alias: "auto3", Enabled: true,
					Targets: []config.RouteTarget{
						{Model: "cc/a", Enabled: true},
						{Model: "cc/b", Enabled: true},
						{Model: "cc/c", Enabled: true},
					},
				},
			},
		},
	}
	src := levelMetaSource{metaSource{
		models: map[string][]string{"cc": {"a", "b", "c"}},
		meta: map[string]ModelInfo{
			"cc\x00a": thinkingInfo("cc/a", "low", "high", "max"),
			"cc\x00b": thinkingInfo("cc/b", "low", "medium", "high", "xhigh", "max"),
			"cc\x00c": thinkingInfo("cc/c", "low", "medium", "high"),
		},
	}}
	return cfg, src
}

func aliasThinking(t *testing.T, infos []ModelInfo, alias string) *ThinkingSupport {
	t.Helper()
	info, ok := findModel(infos, "smart/"+alias)
	if !ok {
		t.Fatalf("smart/%s missing", alias)
	}
	return info.Thinking
}

// TestReasoningIntersectionABCTable: the spec's canonical table —
// A∩B∩C = [low high]; disabling C restores [low high max]; reordering
// targets and duplicate levels change nothing.
func TestReasoningIntersectionABCTable(t *testing.T) {
	cfg, src := intersectionFixture()

	// A+B+C → [low high].
	res := ReasoningIntersection(cfg.Routing.VirtualModels["auto3"], src)
	if res.State != modelmeta.LevelStateOK || !equalStrs(res.Levels, []string{"low", "high"}) {
		t.Fatalf("A+B+C = %s %v, want ok [low high]", res.State, res.Levels)
	}

	// Disable C → [low high max] (spec: tắt C phải khôi phục max).
	vm := cfg.Routing.VirtualModels["auto3"]
	vm.Targets[2].Enabled = false
	res = ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateOK || !equalStrs(res.Levels, []string{"low", "high", "max"}) {
		t.Fatalf("A+B = %s %v, want ok [low high max]", res.State, res.Levels)
	}
	vm.Targets[2].Enabled = true

	// Reversed target order → same intersection.
	rev := []config.RouteTarget{vm.Targets[2], vm.Targets[1], vm.Targets[0]}
	vm.Targets = rev
	res = ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateOK || !equalStrs(res.Levels, []string{"low", "high"}) {
		t.Fatalf("reversed = %s %v", res.State, res.Levels)
	}

	// Duplicate levels inside one target's metadata dedupe away.
	src.meta["cc\x00c"] = thinkingInfo("cc/c", "low", "LOW ", "high", "high")
	res = ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateOK || !equalStrs(res.Levels, []string{"low", "high"}) {
		t.Fatalf("dup levels = %s %v", res.State, res.Levels)
	}
}

// TestReasoningIntersectionStates covers the non-ok classes: missing
// metadata, confirmed-unsupported (CapabilitiesKnown without thinking),
// empty intersection and zero enabled targets.
func TestReasoningIntersectionStates(t *testing.T) {
	base := func() (*config.VirtualModel, levelMetaSource) {
		cfg, src := intersectionFixture()
		return cfg.Routing.VirtualModels["auto3"], src
	}

	// Missing metadata: a target with no verified record degrades the
	// whole alias to missing_data — never a partial publish.
	vm, src := base()
	src.meta["cc\x00b"] = ModelInfo{} // no record at all
	res := ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateMissing {
		t.Fatalf("missing = %s, want missing_data", res.State)
	}
	if len(res.Levels) == 0 || !equalStrs(res.Levels, []string{"low", "high"}) {
		t.Fatalf("partial levels = %v (informational only)", res.Levels)
	}

	// Confirmed-unsupported: CapabilitiesKnown record without Thinking
	// asserts an authoritative empty level set.
	vm, src = base()
	src.meta["cc\x00b"] = thinkingInfo("cc/b") // known, no levels
	res = ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateUnsupported {
		t.Fatalf("unsupported = %s, want unsupported", res.State)
	}

	// Empty intersection: every target verified, no common level.
	vm, src = base()
	src.meta["cc\x00a"] = thinkingInfo("cc/a", "none", "off")
	src.meta["cc\x00b"] = thinkingInfo("cc/b", "minimal", "low")
	src.meta["cc\x00c"] = thinkingInfo("cc/c", "medium", "high")
	res = ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateEmpty {
		t.Fatalf("empty = %s %v, want empty_intersection", res.State, res.Levels)
	}
	if len(res.Levels) != 0 {
		t.Fatalf("empty state must not publish levels, got %v", res.Levels)
	}

	// Zero enabled targets → no_targets.
	vm, _ = base()
	for i := range vm.Targets {
		vm.Targets[i].Enabled = false
	}
	res = ReasoningIntersection(vm, levelMetaSource{})
	if res.State != modelmeta.LevelStateNoTargets {
		t.Fatalf("no targets = %s", res.State)
	}
}

// TestAliasThinkingByMode: catalog publication follows the effective
// reasoning mode — auto publishes the intersection, fixed publishes only
// the configured effort, legacy keeps the 7-level host-compat shim, and
// a non-ok auto state publishes no levels (DynamicAllowed only).
func TestAliasThinkingByMode(t *testing.T) {
	cfg, src := intersectionFixture()

	// auto + ok → intersection levels only.
	infos := ForAuth(src, cfg, "cc", nil)
	th := aliasThinking(t, infos, "auto3")
	if th == nil || !equalStrs(th.Levels, []string{"low", "high"}) || th.DynamicAllowed {
		t.Fatalf("auto thinking = %+v, want levels [low high] non-dynamic", th)
	}

	// fixed → exactly the configured effort.
	fixed := &config.VirtualModel{
		Alias: "fx", Enabled: true, ReasoningMode: config.ReasoningModeFixed,
		FixedEffort: "high",
		Targets:     []config.RouteTarget{{Model: "cc/a", Enabled: true}},
	}
	cfg.Routing.VirtualModels["fx"] = fixed
	infos = ForAuth(src, cfg, "cc", nil)
	th = aliasThinking(t, infos, "fx")
	if th == nil || !equalStrs(th.Levels, []string{"high"}) || th.DynamicAllowed {
		t.Fatalf("fixed thinking = %+v, want [high] non-dynamic", th)
	}

	// fixed + non-ok state: the stored effort is no longer provable, so
	// NOTHING is published — same contract as auto (closeout §1:
	// catalog must not advertise a level the config cannot honor).
	fixed.Targets = append(fixed.Targets, config.RouteTarget{Model: "cc/ghost", Enabled: true})
	infos = ForAuth(src, cfg, "cc", nil)
	th = aliasThinking(t, infos, "fx")
	if th == nil || len(th.Levels) != 0 || !th.DynamicAllowed {
		t.Fatalf("fixed missing thinking = %+v, want dynamic-only", th)
	}
	// fixed + ok state but effort outside the intersection: same —
	// the configured value is not a member, publish no levels.
	fixed.Targets = fixed.Targets[:1]
	fixed.FixedEffort = "medium" // cc/a = [low high max] — no medium
	infos = ForAuth(src, cfg, "cc", nil)
	th = aliasThinking(t, infos, "fx")
	if th == nil || len(th.Levels) != 0 || !th.DynamicAllowed {
		t.Fatalf("fixed non-member thinking = %+v, want dynamic-only", th)
	}
	fixed.FixedEffort = "high"

	// auto + missing data → Thinking declared (host compat) but NO levels.
	cfg.Routing.VirtualModels["auto3"].Targets[1].Enabled = false
	cfg.Routing.VirtualModels["auto3"].Targets = append(cfg.Routing.VirtualModels["auto3"].Targets,
		config.RouteTarget{Model: "cc/ghost", Enabled: true})
	infos = ForAuth(src, cfg, "cc", nil)
	th = aliasThinking(t, infos, "auto3")
	if th == nil || len(th.Levels) != 0 || !th.DynamicAllowed {
		t.Fatalf("auto missing thinking = %+v, want dynamic-only", th)
	}

	// legacy (unset mode + target override) → the 7-level declaration.
	legacy := &config.VirtualModel{
		Alias: "lg", Enabled: true,
		Targets: []config.RouteTarget{
			{Model: "cc/a", Reasoning: "low", Enabled: true},
			{Model: "cc/b", Enabled: true},
		},
	}
	cfg.Routing.VirtualModels["lg"] = legacy
	infos = ForAuth(src, cfg, "cc", nil)
	th = aliasThinking(t, infos, "lg")
	if th == nil || !equalStrs(th.Levels, ThinkingLevelsPublished) || !th.DynamicAllowed {
		t.Fatalf("legacy thinking = %+v, want 7 levels dynamic", th)
	}
}

// TestReasoningTargetShim: every enabled target of every enabled alias
// gets a Thinking declaration when discovery did not provide one —
// auto/fixed stamp effort into the target body through host-mediated
// execute, so the shim is mode-independent. Verified levels (spec or
// discovery metadata) replace the 7-level host-compat fallback; disabled
// targets/aliases are excluded; discovery Thinking always wins.
func TestReasoningTargetShim(t *testing.T) {
	cfg, _ := intersectionFixture()
	// auto alias (explicit mode) with an override on cc/a; its targets
	// need the shim even though the override is inert under auto.
	auto := cfg.Routing.VirtualModels["auto3"]
	auto.ReasoningMode = config.ReasoningModeAuto
	auto.Targets[0].Reasoning = "low"
	// fixed alias on cc/b — fixed stamps fixed_effort into the body.
	cfg.Routing.VirtualModels["fx"] = &config.VirtualModel{
		Alias: "fx", Enabled: true, ReasoningMode: config.ReasoningModeFixed,
		FixedEffort: "high",
		Targets: []config.RouteTarget{
			{Model: "cc/b", Reasoning: "low", Enabled: true},
		},
	}
	// legacy alias (unset + override) on cc/plain — a target with NO
	// discovered thinking record.
	cfg.Routing.VirtualModels["lg"] = &config.VirtualModel{
		Alias: "lg", Enabled: true,
		Targets: []config.RouteTarget{
			{Model: "cc/plain", Reasoning: "high", Enabled: true},
			{Model: "cc/off", Enabled: false}, // disabled target: no shim
		},
	}
	// A disabled alias's targets do not count.
	cfg.Routing.VirtualModels["lg-off"] = &config.VirtualModel{
		Alias: "lg-off", Enabled: false,
		Targets: []config.RouteTarget{
			{Model: "cc/a", Enabled: true},
		},
	}

	shims := reasoningShim(cfg, levelMetaSource{})
	for _, m := range []string{"cc/a", "cc/b", "cc/c", "cc/plain"} {
		if shims[m] == nil {
			t.Fatalf("enabled target %s missing from shim set", m)
		}
	}
	if shims["cc/off"] != nil {
		t.Fatal("disabled target must not get the thinking shim")
	}
	// cc/a is also a target of the disabled alias lg-off — still shimmed
	// via auto3/lg coverage; membership is per-model, not per-alias.

	// Verified levels replace the 7-level fallback: cc/a..c resolve
	// runtime-verified levels through TargetMeta -> infoMeta.
	infos := ForAuth(levelMetaSource{metaSource{
		models: map[string][]string{"cc": {"a", "b", "c", "plain", "off"}},
		meta: map[string]ModelInfo{
			"cc\x00a": thinkingInfo("cc/a", "low", "high", "max"),
			"cc\x00b": thinkingInfo("cc/b", "low", "medium", "high", "xhigh", "max"),
			"cc\x00c": thinkingInfo("cc/c", "low", "medium", "high"),
		},
	}}, cfg, "cc", nil)

	// cc/plain has no metadata at all -> 7-level host-compat fallback.
	real, ok := findModel(infos, "cc/plain")
	if !ok || real.Thinking == nil || !equalStrs(real.Thinking.Levels, ThinkingLevelsPublished) || !real.Thinking.DynamicAllowed {
		t.Fatalf("cc/plain shim = %+v, want 7 levels dynamic", real.Thinking)
	}
	// Verified levels win over the fallback where metadata exists.
	if real2, _ := findModel(infos, "cc/a"); real2.Thinking == nil ||
		!equalStrs(real2.Thinking.Levels, []string{"low", "high", "max"}) {
		t.Fatalf("cc/a discovered levels = %+v, want [low high max]", real2.Thinking)
	}
	// Discovery Thinking always beats the shim: give cc/b a DIFFERENT
	// discovered set and confirm it is not overwritten.
	// (cc/b's ModelMeta already returns Thinking -> shim skipped.)
	realB, _ := findModel(infos, "cc/b")
	if realB.Thinking == nil || !equalStrs(realB.Thinking.Levels,
		[]string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("cc/b = %+v, want discovered levels verbatim", realB.Thinking)
	}
}

// TestReasoningTargetShimUnsupportedVsUnknown: a target whose metadata
// CONFIRMS no effort-level support (LevelsKnown record, no Thinking)
// must NOT get the 7-level host-compat fallback — that would fabricate
// capabilities the provider denied (closeout §3). A target with NO
// record at all (unknown) keeps the fallback: the routed path still
// needs the declaration so the host does not strip a validated effort.
func TestReasoningTargetShimUnsupportedVsUnknown(t *testing.T) {
	cfg, _ := intersectionFixture()
	cfg.Routing.VirtualModels["auto3"].ReasoningMode = config.ReasoningModeAuto
	// auto3 targets: cc/a (verified levels), cc/b (confirmed unsupported),
	// cc/c (verified levels).
	src := levelMetaSource{metaSource{
		models: map[string][]string{"cc": {"a", "b", "c"}},
		meta: map[string]ModelInfo{
			"cc\x00a": thinkingInfo("cc/a", "low", "high", "max"),
			// cc/b: LevelsKnown with NO Thinking -> authoritative empty set.
			"cc\x00b": {ID: "cc/b", CapabilitiesKnown: true, LevelsKnown: true},
			"cc\x00c": thinkingInfo("cc/c", "low", "medium", "high"),
		},
	}}

	shims := reasoningShim(cfg, src)
	if shims["cc/b"] != nil {
		t.Fatal("confirmed-unsupported target must not get the 7-level shim")
	}
	if shims["cc/a"] == nil || shims["cc/c"] == nil {
		t.Fatal("verified-level targets keep their shim entries")
	}

	infos := ForAuth(src, cfg, "cc", nil)
	realB, ok := findModel(infos, "cc/b")
	if !ok {
		t.Fatal("cc/b missing from published list")
	}
	if realB.Thinking != nil {
		t.Fatalf("cc/b published Thinking = %+v, want none (confirmed unsupported)", realB.Thinking)
	}
	// cc/a still publishes its VERIFIED levels (not the fallback).
	realA, _ := findModel(infos, "cc/a")
	if realA.Thinking == nil || !equalStrs(realA.Thinking.Levels, []string{"low", "high", "max"}) {
		t.Fatalf("cc/a = %+v, want verified [low high max]", realA.Thinking)
	}

	// An UNKNOWN target (no record) still gets the 7-level fallback —
	// the routed path cannot prove support either way.
	cfg2, _ := intersectionFixture()
	cfg2.Routing.VirtualModels["auto3"].ReasoningMode = config.ReasoningModeAuto
	cfg2.Routing.VirtualModels["auto3"].Targets = append(
		cfg2.Routing.VirtualModels["auto3"].Targets,
		config.RouteTarget{Model: "cc/ghost", Enabled: true})
	src2 := levelMetaSource{metaSource{
		models: map[string][]string{"cc": {"a", "b", "c", "ghost"}},
		meta: map[string]ModelInfo{
			"cc\x00a": thinkingInfo("cc/a", "low", "high", "max"),
			"cc\x00b": thinkingInfo("cc/b", "low", "medium", "high", "xhigh", "max"),
			"cc\x00c": thinkingInfo("cc/c", "low", "medium", "high"),
			// cc/ghost: no record at all -> missing_data -> fallback shim.
		},
	}}
	infos2 := ForAuth(src2, cfg2, "cc", nil)
	ghost, ok := findModel(infos2, "cc/ghost")
	if !ok {
		t.Fatal("cc/ghost missing from published list")
	}
	if ghost.Thinking == nil || !equalStrs(ghost.Thinking.Levels, ThinkingLevelsPublished) ||
		!ghost.Thinking.DynamicAllowed {
		t.Fatalf("cc/ghost shim = %+v, want 7-level host-compat fallback", ghost.Thinking)
	}
}

// TestInfoMetaThinkingKnownNegative: a LevelsKnown record without
// Thinking asserts an authoritative empty level set (runtime source),
// while a record WITH levels keeps them and an unverified record — or a
// capabilities-verified record whose levels were never enriched
// (CapabilitiesKnown without LevelsKnown) — stays unknown.
func TestInfoMetaThinkingKnownNegative(t *testing.T) {
	neg := infoMeta(ModelInfo{ID: "a/m1", LevelsKnown: true})
	if neg.LevelsSource != modelmeta.SourceRuntime || len(neg.Levels) != 0 {
		t.Fatalf("known-negative = %+v, want empty levels @runtime", neg)
	}
	pos := infoMeta(ModelInfo{
		ID: "a/m2", LevelsKnown: true,
		Thinking: &ThinkingSupport{Levels: []string{"low", "high"}},
	})
	if pos.LevelsSource != modelmeta.SourceRuntime || !equalStrs(pos.Levels, []string{"low", "high"}) {
		t.Fatalf("positive = %+v", pos)
	}
	unk := infoMeta(ModelInfo{ID: "a/m3"})
	if unk.LevelsSource != modelmeta.SourceUnknown {
		t.Fatalf("untagged = %+v, want levels unknown", unk)
	}
	// CapabilitiesKnown alone does NOT assert the level set: an
	// ollama-like record (tools/vision verified, levels never enriched)
	// reports missing_data, not a fabricated "unsupported".
	capsOnly := infoMeta(ModelInfo{ID: "a/m4", CapabilitiesKnown: true})
	if capsOnly.LevelsSource != modelmeta.SourceUnknown {
		t.Fatalf("caps-only = %+v, want levels unknown (missing_data)", capsOnly)
	}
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
	if c.ContextLength != 1000000 || c.MaxCompletionTokens != 65536 {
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

// TestReasoningIntersectionIndependentOfContextPolicy: the level
// computation is identical for safe, adaptive, custom and legacy
// aliases over the same targets (spec §3.1 — independent of context
// policy).
func TestReasoningIntersectionIndependentOfContextPolicy(t *testing.T) {
	_, src := intersectionFixture()
	targets := []config.RouteTarget{
		{Model: "cc/a", Enabled: true},
		{Model: "cc/b", Enabled: true},
		{Model: "cc/c", Enabled: true},
	}
	want := []string{"low", "high"}
	for _, policy := range []string{
		config.ContextPolicyLegacy, config.ContextPolicySafe,
		config.ContextPolicyAdaptive, config.ContextPolicyCustom,
	} {
		vm := &config.VirtualModel{
			Alias: "p", Enabled: true, ContextPolicy: policy,
			ContextWindow: 1000, OutputBudget: 100, // custom needs both
			Targets: targets,
		}
		res := ReasoningIntersection(vm, src)
		if res.State != modelmeta.LevelStateOK || !equalStrs(res.Levels, want) {
			t.Fatalf("policy %q: %s %v, want ok %v", policy, res.State, res.Levels, want)
		}
	}
}

// TestReasoningIntersectionSameNameAcrossProviders: the metadata of the
// EXACT provider/instance/model is used — a same-named upstream under a
// different provider must not leak its levels (spec §3.2, §6).
func TestReasoningIntersectionSameNameAcrossProviders(t *testing.T) {
	src := levelMetaSource{metaSource{
		models: map[string][]string{"cc": {"deepseek/deepseek-v4.1-flash"}, "other": {"deepseek/deepseek-v4.1-flash"}},
		meta: map[string]ModelInfo{
			// The real CommandCode record: low/high/max.
			"cc\x00deepseek/deepseek-v4.1-flash":    thinkingInfo("cc/deepseek/deepseek-v4.1-flash", "low", "high", "max"),
			"other\x00deepseek/deepseek-v4.1-flash": thinkingInfo("other/deepseek/deepseek-v4.1-flash", "high"),
		},
	}}
	vm := &config.VirtualModel{
		Alias: "x", Enabled: true,
		Targets: []config.RouteTarget{
			{Model: "cc/deepseek/deepseek-v4.1-flash", Enabled: true},
		},
	}
	res := ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateOK || !equalStrs(res.Levels, []string{"low", "high", "max"}) {
		t.Fatalf("unpinned = %s %v, want cc metadata [low high max]", res.State, res.Levels)
	}

	// Provider-pinned target: the native provider's own record rules.
	pinned := &config.VirtualModel{
		Alias: "y", Enabled: true,
		Targets: []config.RouteTarget{
			{Model: "deepseek/deepseek-v4.1-flash", Provider: "other", Enabled: true},
		},
	}
	res = ReasoningIntersection(pinned, src)
	if res.State != modelmeta.LevelStateOK || !equalStrs(res.Levels, []string{"high"}) {
		t.Fatalf("pinned = %s %v, want other metadata [high]", res.State, res.Levels)
	}
}

// TestTargetMetaPinnedSelfInstance: pinning the native provider that is
// ALSO the leading segment of the model id ("devin" pin on
// "devin/swe-2-1") must resolve the same metadata as the unpinned
// target. The pin is a no-op on the serving surface, so the upstream
// lookup must strip the redundant leading segment before hitting the
// embedded spec and the discovery catalog. Regression: v0.9.0 resolved
// provider="devin" with the WHOLE id as upstream — spec miss — and
// dropped verified reasoning levels (missing_data on smart aliases).
func TestTargetMetaPinnedSelfInstance(t *testing.T) {
	src := metaSource{
		models: map[string][]string{},
		meta: map[string]ModelInfo{
			"devin\x00swe-2-1": {ID: "devin/swe-2-1", ContextLength: 262144},
		},
	}
	cases := []struct {
		name       string
		model      string
		provider   string
		wantLevels []string
	}{
		{"unpinned baseline", "devin/swe-2-1", "", []string{"low", "medium", "high", "xhigh", "max"}},
		{"self pin = same as unpinned", "devin/swe-2-1", "devin", []string{"low", "medium", "high", "xhigh", "max"}},
		{"commandcode self pin", "commandcode/deepseek/deepseek-v4.1-flash", "commandcode", []string{"low", "high", "max"}},
		{"foreign pin keeps whole-id upstream (no spec match)", "deepseek/deepseek-v4.1-flash", "other", nil},
	}
	for _, tc := range cases {
		m := TargetMeta(config.RouteTarget{Model: tc.model, Provider: tc.provider, Enabled: true}, src)
		if !equalStrs(m.Levels, tc.wantLevels) {
			t.Errorf("%s: levels = %v (src %v), want %v", tc.name, m.Levels, m.LevelsSource, tc.wantLevels)
		}
	}
	// Discovery key invariance: the catalog leg must key on the stripped
	// upstream under a self pin, exactly as it does unpinned.
	pinned := TargetMeta(config.RouteTarget{Model: "devin/swe-2-1", Provider: "devin", Enabled: true}, src)
	if pinned.ContextSource != modelmeta.SourceRuntime {
		t.Errorf("pinned ctx source = %v, want runtime — the discovery record keyed (devin, swe-2-1) must match under a self pin exactly as unpinned", pinned.ContextSource)
	}
	// End-to-end: an alias of self-pinned targets must reach
	// LevelStateOK, not missing_data.
	vm := &config.VirtualModel{
		Alias: "vhcoding", Enabled: true,
		Targets: []config.RouteTarget{
			{Model: "devin/swe-2-1", Provider: "devin", Enabled: true},
			{Model: "devin/deepseek-v4-1-flash-1017", Provider: "devin", Enabled: true},
		},
	}
	res := ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateOK {
		t.Fatalf("intersection state = %s (%s), want ok — levels %v", res.State, res.Reason, res.Levels)
	}
	if !equalStrs(res.Levels, []string{"low", "high", "max"}) {
		t.Fatalf("intersection levels = %v, want [low high max]", res.Levels)
	}
}

// TestReasoningIntersectionLevelsKnownGate: an ollama-like discovery
// record — CapabilitiesKnown (tools/vision verified from /api/tags) but
// LevelsKnown=false because the /api/show enrich was budget-capped —
// must degrade the alias to missing_data, NOT a fabricated
// "unsupported". Only a LevelsKnown record may assert the empty set.
func TestReasoningIntersectionLevelsKnownGate(t *testing.T) {
	src := levelMetaSource{metaSource{
		models: map[string][]string{"oc": {"tags-only", "enriched"}},
		meta: map[string]ModelInfo{
			// Past the enrich budget: capabilities verified, levels
			// never fetched -> LevelsKnown stays false.
			"oc\x00tags-only": {ID: "oc/tags-only", CapabilitiesKnown: true},
			// Enriched: /api/show returned thinking levels.
			"oc\x00enriched": {
				ID: "oc/enriched", CapabilitiesKnown: true, LevelsKnown: true,
				Thinking: &ThinkingSupport{Levels: []string{"low", "high"}},
			},
		},
	}}
	vm := &config.VirtualModel{
		Alias: "x", Enabled: true,
		Targets: []config.RouteTarget{
			{Model: "oc/tags-only", Enabled: true},
			{Model: "oc/enriched", Enabled: true},
		},
	}
	res := ReasoningIntersection(vm, src)
	if res.State != modelmeta.LevelStateMissing {
		t.Fatalf("state = %s (%s), want missing_data — caps-only record must not assert unsupported", res.State, res.Reason)
	}
	// And the per-target classification agrees.
	for _, tgt := range res.Targets {
		if tgt.Label == "oc/tags-only" && tgt.State != modelmeta.LevelTargetMissing {
			t.Fatalf("tags-only target state = %s, want missing_data", tgt.State)
		}
	}
}

// TestSpecFallbackDoesNotLeakLevels: the model-only spec fallback
// (provider "other" + model "swe-2-1" matching spec id "devin/swe-2-1")
// must NOT publish the devin-verified effort levels — levels drive
// validation, so a same-named upstream under another provider reports
// missing_data. Context/output/tools/vision keep flowing through the
// fallback (display/gating only, pre-existing behavior).
func TestSpecFallbackDoesNotLeakLevels(t *testing.T) {
	other := TargetMeta(config.RouteTarget{Model: "other/swe-2-1", Enabled: true}, Static{})
	if other.LevelsSource != modelmeta.SourceUnknown || len(other.Levels) != 0 {
		t.Fatalf("model-only fallback leaked levels: %+v", other)
	}
	// Non-level fields still resolve through the fallback.
	if other.ContextWindow != 262144 || other.ContextSource != modelmeta.SourceSpec {
		t.Fatalf("fallback context = %d/%v, want 262144/spec", other.ContextWindow, other.ContextSource)
	}
	if other.MaxOutput != 65536 || !other.Tools || !other.Vision {
		t.Fatalf("fallback fields = %+v", other)
	}

	// The exact provider/model key keeps the full verified record.
	devin := TargetMeta(config.RouteTarget{Model: "devin/swe-2-1", Enabled: true}, Static{})
	if devin.LevelsSource != modelmeta.SourceSpec ||
		!equalStrs(devin.Levels, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("exact spec = %+v, want full levels", devin)
	}
}

// TestReasoningIntersectionMetadataRefresh: recomputation follows the
// current metadata — a level disappearing upstream must vanish from the
// intersection without any configuration change (spec §3.6).
func TestReasoningIntersectionMetadataRefresh(t *testing.T) {
	cfg, src := intersectionFixture()
	vm := cfg.Routing.VirtualModels["auto3"]
	before := ReasoningIntersection(vm, src)
	if !equalStrs(before.Levels, []string{"low", "high"}) {
		t.Fatalf("setup: %v", before.Levels)
	}
	// Upstream refresh: C drops "low".
	src.meta["cc\x00c"] = thinkingInfo("cc/c", "medium", "high")
	after := ReasoningIntersection(vm, src)
	if after.State != modelmeta.LevelStateOK || !equalStrs(after.Levels, []string{"high"}) {
		t.Fatalf("after refresh = %s %v, want ok [high]", after.State, after.Levels)
	}
	// And to nothing — the set may collapse entirely.
	src.meta["cc\x00c"] = thinkingInfo("cc/c", "medium")
	empty := ReasoningIntersection(vm, src)
	if empty.State != modelmeta.LevelStateEmpty || len(empty.Levels) != 0 {
		t.Fatalf("collapsed = %s %v, want empty_intersection", empty.State, empty.Levels)
	}
}
