// Package catalog publishes per-auth model lists. Two Sources exist:
// Static (config-declared models only) and Dynamic (per-instance upstream
// discovery via providers.Adapter with atomic snapshots, a bounded refresh
// loop, last-known-good on errors and an on-change hook used to re-run
// model.for_auth through a credential re-save).
package catalog

import (
	"sort"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// ProviderID is kept identical to auth.ProviderID; importing it directly
// keeps catalog dependency-free of the service package.
const ProviderID = auth.ProviderID

// ModelInfo is the subset of pluginapi.ModelInfo the plugin emits. Public
// IDs have the form <instance>/<upstream-model>.
type ModelInfo struct {
	ID          string `json:"ID"`
	Object      string `json:"Object,omitempty"`
	Created     int64  `json:"Created,omitempty"`
	OwnedBy     string `json:"OwnedBy,omitempty"`
	DisplayName string `json:"DisplayName,omitempty"`
	Name        string `json:"Name,omitempty"`
	// ContextLength is the discovered combined context window
	// (0 = unknown; filled by adapters that can enrich, e.g. /api/show).
	ContextLength int64 `json:"ContextLength,omitempty"`
	// MaxCompletionTokens is the discovered maximum completion/output
	// token count (0 = unknown). Wire-mirrors pluginapi.ModelInfo.
	MaxCompletionTokens int64 `json:"MaxCompletionTokens,omitempty"`
	// InputTokenLimit is the maximum accepted input token count
	// (0 = unknown); filled with the context window when discovered.
	InputTokenLimit int64 `json:"InputTokenLimit,omitempty"`
	// OutputTokenLimit is the maximum generated output token count
	// (0 = unknown); filled with MaxCompletionTokens when discovered.
	OutputTokenLimit int64 `json:"OutputTokenLimit,omitempty"`
	// Capability surface mapped from discovery (tools/thinking/vision).
	SupportedParameters      []string         `json:"SupportedParameters,omitempty"`
	SupportedInputModalities []string         `json:"SupportedInputModalities,omitempty"`
	Thinking                 *ThinkingSupport `json:"Thinking,omitempty"`
	// CapabilitiesKnown marks a verified capability record: absent
	// tools/vision/audio then mean "known unsupported", not unknown.
	CapabilitiesKnown bool `json:"-"`
	// LevelsKnown marks a record authoritative about the reasoning-level
	// SET specifically (an empty set is then a confirmed negative, not
	// "unknown"). It is narrower than CapabilitiesKnown: an adapter may
	// verify tools/vision from a discovery document while its reasoning
	// levels stayed un-enriched (e.g. ollamacloud /api/show is
	// budget-capped, so models past the cap have CapabilitiesKnown but
	// LevelsKnown=false → missing_data, never a fabricated "unsupported").
	LevelsKnown bool `json:"-"`
}

// ThinkingSupport mirrors pluginapi.ThinkingSupport (subset).
type ThinkingSupport struct {
	Min            int      `json:"Min,omitempty"`
	Max            int      `json:"Max,omitempty"`
	ZeroAllowed    bool     `json:"ZeroAllowed,omitempty"`
	DynamicAllowed bool     `json:"DynamicAllowed,omitempty"`
	Levels         []string `json:"Levels,omitempty"`
}

// ThinkingLevelsPublished is the effort-level set advertised on models a
// routing target applies a reasoning override to (and on virtual aliases
// themselves). Verified against host v8.1.4: applyThinking strips
// reasoning_effort for models whose published ModelInfo has no Thinking
// support, so routing targets must declare levels or the override never
// reaches the upstream.
var ThinkingLevelsPublished = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// Source resolves the published upstream model names for one instance.
// Implementations must be safe for concurrent use and return copies
// (never shared slices).
type Source interface {
	// Models returns the upstream model names published for inst.
	Models(inst *config.Instance) []string
	// Sync starts/stops/restarts whatever the Source needs to track the
	// given config (no-op for Static).
	Sync(cfg config.Config)
	// Stop releases background work (no-op for Static).
	Stop()
}

// Static is the config-driven Source: models come straight from the
// instance declaration (used when discovery is unavailable, e.g. tests
// that inject a custom Source).
type Static struct{}

// Models implements Source.
func (Static) Models(inst *config.Instance) []string {
	out := make([]string, len(inst.Models))
	copy(out, inst.Models)
	return out
}

// Sync implements Source (no-op).
func (Static) Sync(config.Config) {}

// Stop implements Source (no-op).
func (Static) Stop() {}

// Info renders the public ModelInfo for one upstream model.
func Info(inst *config.Instance, upstream string) ModelInfo {
	return ModelInfo{
		ID:          inst.ID + "/" + upstream,
		Object:      "model",
		OwnedBy:     ProviderID,
		DisplayName: inst.ID + "/" + upstream,
		Name:        upstream,
	}
}

// ForAuth implements `model.for_auth`: the auth's instance is resolved
// upstream of this call; only that instance's models are published — this
// is what keeps per-credential model scoping from laundering models
// across instances. Runtime-added keys may widen the list via the
// credential's models field (applied after the source list).
//
// Smart-routing virtual aliases publish under the canonical
// "smart/<alias>" id on EVERY enabled instance's auth: routing resolves
// targets globally, so the id carries no instance prefix. The host
// registry dedupes the repeated identity across credentials.
func ForAuth(src Source, cfg config.Config, instanceID string, storageJSON []byte) []ModelInfo {
	inst := cfg.Instances[instanceID]
	if inst == nil {
		return nil
	}
	models := src.Models(inst)
	if extra := auth.ExtraModels(storageJSON); len(extra) > 0 {
		models = mergeStrings(models, extra)
	}
	reasoningShims := reasoningShim(cfg, src)
	out := make([]ModelInfo, 0, len(models))
	for _, m := range models {
		info := infoFor(src, inst, m)
		if info.Thinking == nil {
			if shim := reasoningShims[info.ID]; shim != nil {
				// Declare thinking levels so the host's thinking pipeline
				// forwards the router's reasoning_effort instead of
				// stripping it (applyThinking: modelInfo.Thinking == nil
				// && config present -> strip). Discovery records that
				// already declare Thinking always win — the shim only
				// fills the gap.
				info.Thinking = shim
			}
		}
		out = append(out, info)
	}
	// P02: under routing.independent the routing record — not any
	// instance credential — owns smart/* publication, so per-instance
	// lists skip the virtual aliases entirely.
	if !cfg.Routing.Independent {
		out = appendVirtualModels(out, cfg, inst, src)
	}
	return out
}

// ForAuthAliases renders the canonical "smart/<alias>" ModelInfo list
// for the P02 routing-record credential: exactly the enabled aliases,
// sorted, with the same per-alias metadata surface
// appendVirtualModels produces (Thinking by effective reasoning mode,
// context-policy meta via fillVirtualMeta). It is the single-owner
// counterpart of the per-instance publish — callers must already have
// verified the routing record and the independent flag.
func ForAuthAliases(cfg config.Config, src Source) []ModelInfo {
	if !cfg.Routing.Enabled {
		return nil
	}
	aliases := make([]string, 0, len(cfg.Routing.VirtualModels))
	for alias, vm := range cfg.Routing.VirtualModels {
		if vm != nil && vm.Enabled {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	out := make([]ModelInfo, 0, len(aliases))
	for _, alias := range aliases {
		out = append(out, virtualModelInfo(alias, cfg.Routing.VirtualModels[alias], src))
	}
	return out
}

// ReasoningIntersection computes the shared reasoning-effort set for one
// virtual alias: the intersection over every enabled target's verified
// metadata (docs/SMART_ROUTING_REASONING_PROMPT.md §3). It is the single
// computation shared by catalog publication, the /v1/models interceptor
// and the management status/preview surfaces — pure function of config +
// resolved metadata, never of health, quota or cooldown.
func ReasoningIntersection(vm *config.VirtualModel, src Source) modelmeta.LevelResult {
	if vm == nil {
		return modelmeta.IntersectLevels(nil)
	}
	inputs := make([]modelmeta.LevelTargetInput, 0, len(vm.Targets))
	for _, t := range vm.Targets {
		if !t.Enabled {
			continue
		}
		inputs = append(inputs, modelmeta.LevelTargetInput{
			Label: t.Model,
			Meta:  TargetMeta(t, src),
		})
	}
	return modelmeta.IntersectLevels(inputs)
}

// reasoningShim returns the Thinking declaration to apply to each public
// model id ("<inst>/<m>") that serves as a routing target of ANY enabled
// alias — every effective reasoning mode included. auto/fixed stamp the
// client/fixed effort into the target body through host-mediated execute,
// and the host strips reasoning_effort for models whose published
// ModelInfo carries no Thinking support, so the shim is required for all
// modes, not just legacy per-target overrides.
//
// Per target the resolved metadata (TargetMeta: override → spec →
// discovery) decides the level set: verified levels are published
// verbatim; when nothing verifiable exists the shim falls back to the
// 7-level host-compatibility declaration (ThinkingLevelsPublished);
// a target that CONFIRMS no effort-level support gets no declaration
// at all (shimForTarget returns nil).
// DynamicAllowed stays true in every shimmed case: it is a
// host-compatibility declaration so applyThinking keeps forwarding the
// effort, not a claim that every level is supported — host-side
// DynamicAllowed semantics are not verifiable in this environment.
// Disabled targets and targets of disabled aliases are excluded; a
// discovery record that already declares Thinking is never overridden
// (the caller applies the shim only when info.Thinking == nil).
func reasoningShim(cfg config.Config, src Source) map[string]*ThinkingSupport {
	if !cfg.Routing.Enabled {
		return nil
	}
	out := map[string]*ThinkingSupport{}
	for _, vm := range cfg.Routing.VirtualModels {
		if vm == nil || !vm.Enabled {
			continue
		}
		for _, t := range vm.Targets {
			if !t.Enabled {
				continue
			}
			if _, dup := out[t.Model]; dup {
				continue
			}
			out[t.Model] = shimForTarget(t, src)
		}
	}
	return out
}

// shimForTarget renders the Thinking declaration for one target: the
// verified level set when the metadata chain proves one; the 7-level
// host-compat fallback when support is UNKNOWN (unverifiable either
// way — the routed path still needs the declaration so the host does
// not strip a validated effort); and NO declaration when the target
// CONFIRMS it has no effort levels (a non-Unknown source asserting an
// empty set) — advertising the fallback there would fabricate
// capabilities the provider denied (closeout §3).
func shimForTarget(t config.RouteTarget, src Source) *ThinkingSupport {
	meta := TargetMeta(t, src)
	switch {
	case meta.LevelsSource != modelmeta.SourceUnknown && len(meta.Levels) > 0:
		return &ThinkingSupport{
			Levels:         append([]string(nil), meta.Levels...),
			DynamicAllowed: true,
		}
	case meta.LevelsSource != modelmeta.SourceUnknown:
		// Confirmed unsupported: LevelsSource is authoritative and the
		// set is empty. nil -> the caller publishes no Thinking at all.
		return nil
	default:
		return &ThinkingSupport{Levels: ThinkingLevelsPublished, DynamicAllowed: true}
	}
}

// appendVirtualModels appends the configured smart aliases (enabled
// routing only) to one instance's model list. Every alias publishes the
// canonical "smart/<alias>" id. Aliases carrying a context_policy
// additionally advertise the resolved chain metadata (context window,
// completion limit, tools/vision); policy-less aliases keep the
// pre-policy shape so pre-existing clients see no change.
//
// P02: skipped entirely when cfg.Routing.Independent is set — under
// independent mode the plugin-owned routing record is the single owner
// of smart/* and custom credentials publish only their own models.
func appendVirtualModels(out []ModelInfo, cfg config.Config, inst *config.Instance, src Source) []ModelInfo {
	if inst.Disabled || !cfg.Routing.Enabled || cfg.Routing.Independent {
		return out
	}
	aliases := make([]string, 0, len(cfg.Routing.VirtualModels))
	for alias, vm := range cfg.Routing.VirtualModels {
		if vm != nil && vm.Enabled {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		out = append(out, virtualModelInfo(alias, cfg.Routing.VirtualModels[alias], src))
	}
	return out
}

// virtualModelInfo renders the published ModelInfo for one enabled
// alias — the shared per-alias body of appendVirtualModels and
// ForAuthAliases so the record path and the legacy per-instance path
// emit byte-identical entries.
func virtualModelInfo(alias string, vm *config.VirtualModel, src Source) ModelInfo {
	name := config.VirtualModelCanonicalID(alias)
	info := ModelInfo{
		ID:      name,
		Object:  "model",
		OwnedBy: ProviderID,
		Name:    name,
	}
	// Reasoning advertisement follows the alias's effective mode
	// (SMART_ROUTING_REASONING_PROMPT.md §4):
	//   legacy — the pre-feature 7-level declaration stays verbatim so
	//     host applyThinking keeps forwarding per-target overrides.
	//   fixed — only the configured fixed effort is published, and
	//     only while the intersection is ok AND contains it; a
	//     non-ok state or a non-member effort publishes no levels
	//     (same contract as auto — the stored config may be stale
	//     after a metadata refresh and must not be advertised).
	//   auto  — the verified intersection across enabled targets; a
	//     non-ok state publishes no levels but still declares
	//     Thinking (DynamicAllowed) so a client-chosen
	//     reasoning_effort survives the host's thinking pass — this is
	//     a host-compatibility declaration, NOT evidence every target
	//     supports the level.
	switch config.EffectiveReasoningMode(vm) {
	case config.ReasoningModeLegacy:
		info.Thinking = &ThinkingSupport{Levels: ThinkingLevelsPublished, DynamicAllowed: true}
	case config.ReasoningModeFixed:
		if res := ReasoningIntersection(vm, src); res.State == modelmeta.LevelStateOK &&
			modelmeta.HasLevel(res.Levels, vm.FixedEffort) {
			info.Thinking = &ThinkingSupport{Levels: []string{vm.FixedEffort}, DynamicAllowed: false}
		} else {
			info.Thinking = &ThinkingSupport{DynamicAllowed: true}
		}
	default: // auto
		if res := ReasoningIntersection(vm, src); res.State == modelmeta.LevelStateOK {
			info.Thinking = &ThinkingSupport{Levels: res.Levels, DynamicAllowed: false}
		} else {
			info.Thinking = &ThinkingSupport{DynamicAllowed: true}
		}
	}
	info.DisplayName = info.ID
	if vm.DisplayName != "" {
		info.DisplayName = vm.DisplayName
	}
	if vm.ContextPolicy != config.ContextPolicyLegacy {
		fillVirtualMeta(&info, vm, src)
	}
	return info
}

// VirtualMeta resolves the metadata a virtual alias advertises for its
// context policy. Custom policy advertises the user-declared
// window/budget; safe/adaptive aggregate the enabled targets' resolved
// metadata (ResolveAlias: adaptive = max context chain, both = min known
// output). Capabilities follow the same chain intersection. Fields with
// no verified value stay zero — unknown is never guessed.
func VirtualMeta(vm *config.VirtualModel, src Source) modelmeta.Meta {
	targets := make([]modelmeta.Meta, 0, len(vm.Targets))
	for _, t := range vm.Targets {
		if !t.Enabled {
			continue
		}
		targets = append(targets, TargetMeta(t, src))
	}
	meta := modelmeta.ResolveAlias(vm.ContextPolicy, targets)
	if vm.ContextPolicy == config.ContextPolicyCustom {
		meta.ContextWindow = vm.ContextWindow
		meta.ContextSource = modelmeta.SourceOverride
		meta.MaxOutput = vm.OutputBudget
		meta.MaxOutputSource = modelmeta.SourceOverride
		meta.Confidence = "override"
	}
	return meta
}

// fillVirtualMeta copies the resolved alias metadata onto the published
// ModelInfo. Policy aliases always advertise modalities ("text" at
// minimum); tools and image/audio are added only when every target
// confirms them.
func fillVirtualMeta(info *ModelInfo, vm *config.VirtualModel, src Source) {
	meta := VirtualMeta(vm, src)
	info.ContextLength = meta.ContextWindow
	info.MaxCompletionTokens = meta.MaxOutput
	info.InputTokenLimit = meta.ContextWindow
	info.OutputTokenLimit = meta.MaxOutput
	if meta.Tools {
		info.SupportedParameters = []string{"tools", "tool_choice"}
	}
	if vm.ContextPolicy != config.ContextPolicyLegacy {
		info.SupportedInputModalities = meta.InputModalities()
	}
}

// TargetMeta resolves one routing target's metadata: per-target user
// overrides fill gaps first, then the embedded upstream-spec catalog,
// then runtime metadata — discovery (Metadater) for custom/instance
// targets, the host's native model catalog for native-provider targets
// (P03, docs/P03_DESIGN.md §3). Merge order stays low→high:
// override → spec → runtime, so a runtime-verified field always beats
// spec and spec beats nothing but overrides.
//
// Derivation has two shapes depending on whether src is a *MetaView
// (the service always passes one; plain Sources keep the pre-P03
// behavior bit-for-bit):
//
//	MetaView path — classifyTarget decides native vs custom:
//	  native  : provider = native key (pin or first model segment),
//	            catalog lookup uses the WHOLE model id; the spec leg
//	            uses the prefix-stripped name with provider-scoped
//	            exact matching only (a bare model-name spec hit must
//	            not leak across native providers — contract §3.2).
//	  custom  : provider = instance id, upstream = model minus the
//	            instance segment (legacy semantics), discovery leg via
//	            Metadater, spec keeps the model-only fallback.
//
//	Legacy path (plain Source) — unchanged: with no provider pin (or
//	the provider-hub pin) the model id splits on the first "/" into
//	instance + upstream name; a native-provider pin uses the provider
//	as the lookup key and the whole model id as upstream. When the pin
//	repeats the model id's own leading segment ("devin" on
//	"devin/swe-2-1") that segment is the serving instance naming
//	itself: it is stripped so the pin stays a no-op and the
//	spec/discovery lookups match the unpinned form.
func TargetMeta(t config.RouteTarget, src Source) modelmeta.Meta {
	if v := metaViewFor(src); v != nil {
		return targetMetaView(t, v)
	}
	return targetMetaLegacy(t, src)
}

// targetMetaView is the P03 resolution path: native targets consult
// the host catalog, custom targets keep discovery+spec. Overrides are
// applied first in both cases (per-target user values are the lowest
// merge source but still fill fields nothing else proves).
func targetMetaView(t config.RouteTarget, v *MetaView) modelmeta.Meta {
	native, provider, upstreamName := v.classifyTarget(t)

	// The native catalog is keyed by the WHOLE public model id
	// ("devin/swe-2-1"). A target pinned to a native provider with a
	// BARE model id ({model:"swe-2-1", provider:"devin"}) lacks the
	// provider segment — nativeModelKey prepends it (P03-R M2); a model
	// already carrying the prefix is used verbatim.
	nativeModel := ""
	if native {
		nativeModel = nativeModelKey(provider, t.Model)
	}

	override := modelmeta.Meta{}
	if t.ContextWindow > 0 {
		override.ContextWindow, override.ContextSource = t.ContextWindow, modelmeta.SourceOverride
	}
	if t.MaxOutput > 0 {
		override.MaxOutput, override.MaxOutputSource = t.MaxOutput, modelmeta.SourceOverride
	}

	var specLookup modelmeta.Lookup
	var catLookup modelmeta.Lookup
	if native {
		// Provider is known (a native key): exact "provider/model" spec
		// hits only — the model-only fallback is reserved for custom
		// targets whose provider is an instance id.
		specLookup = func(p, m string) modelmeta.Meta {
			return modelmeta.SpecForScoped(true, p, m)
		}
		// The native catalog is keyed by the WHOLE public model id.
		catLookup = func(_, _ string) modelmeta.Meta {
			if mm, ok := v.nativeLookup(provider, nativeModel); ok {
				return mm
			}
			return modelmeta.Meta{Confidence: "unknown"}
		}
	} else {
		specLookup = func(p, m string) modelmeta.Meta {
			return modelmeta.SpecFor(p, m)
		}
		if m, ok := v.src.(Metadater); ok && provider != "" && upstreamName != "" {
			inst, up := provider, upstreamName
			catLookup = func(_, _ string) modelmeta.Meta {
				return infoMeta(m.ModelMeta(inst, up))
			}
		}
	}
	return modelmeta.Resolve(provider, upstreamName, override, specLookup, catLookup)
}

// targetMetaLegacy is the pre-P03 resolution path, preserved verbatim
// for plain (non-MetaView) Sources — catalog unit tests and callers
// without a native catalog see identical behavior.
func targetMetaLegacy(t config.RouteTarget, src Source) modelmeta.Meta {
	provider := strings.TrimSpace(t.Provider)
	instID, upstreamName := provider, t.Model
	if provider != "" && strings.HasPrefix(t.Model, provider+"/") {
		upstreamName = t.Model[len(provider)+1:]
	}
	if provider == "" || provider == auth.ProviderID {
		if i := strings.IndexByte(t.Model, '/'); i > 0 {
			instID, upstreamName = t.Model[:i], t.Model[i+1:]
		} else {
			instID, upstreamName = t.Model, t.Model
		}
	}
	if provider == "" {
		provider = instID
	}
	override := modelmeta.Meta{}
	if t.ContextWindow > 0 {
		override.ContextWindow, override.ContextSource = t.ContextWindow, modelmeta.SourceOverride
	}
	if t.MaxOutput > 0 {
		override.MaxOutput, override.MaxOutputSource = t.MaxOutput, modelmeta.SourceOverride
	}
	var cat modelmeta.Lookup
	if m, ok := src.(Metadater); ok && instID != "" && upstreamName != "" {
		inst, up := instID, upstreamName
		cat = func(_, _ string) modelmeta.Meta { return infoMeta(m.ModelMeta(inst, up)) }
	}
	return modelmeta.Resolve(provider, upstreamName, override, modelmeta.SpecFor, cat)
}

// infoMeta maps a discovered ModelInfo onto modelmeta.Meta. Discovery
// records only assert capabilities when present, so false-valued caps
// stay Unknown rather than a fabricated "no". Real runtime data (as
// opposed to spec or config) is marked SourceRuntime.
func infoMeta(info ModelInfo) modelmeta.Meta {
	out := modelmeta.Meta{Confidence: "unknown"}
	if info.ID == "" {
		return out
	}
	if info.ContextLength > 0 {
		out.ContextWindow, out.ContextSource = info.ContextLength, modelmeta.SourceRuntime
	}
	if info.MaxCompletionTokens > 0 {
		out.MaxOutput, out.MaxOutputSource = info.MaxCompletionTokens, modelmeta.SourceRuntime
	}
	if info.CapabilitiesKnown {
		// Verified capability record: an absent tools/vision/audio flag is
		// a confirmed negative, not an unknown.
		out.ToolsSource = modelmeta.SourceRuntime
		out.VisionSource = modelmeta.SourceRuntime
		out.AudioSource = modelmeta.SourceRuntime
	}
	if info.LevelsKnown && (info.Thinking == nil || len(info.Thinking.Levels) == 0) {
		// The record is authoritative about the level SET specifically:
		// no Thinking / no levels asserts an authoritative EMPTY set
		// (LevelsSource=runtime, Levels=[]) so the level intersection
		// reports "unsupported" instead of "missing_data". This is gated
		// on LevelsKnown — NOT CapabilitiesKnown — because a record can
		// verify tools/vision while its reasoning levels stayed
		// un-enriched (ollamacloud /api/show is budget-capped).
		out.Levels = []string{}
		out.LevelsSource = modelmeta.SourceRuntime
	}
	for _, p := range info.SupportedParameters {
		if p == "tools" || p == "tool_choice" {
			out.Tools, out.ToolsSource = true, modelmeta.SourceRuntime
			break
		}
	}
	for _, m := range info.SupportedInputModalities {
		switch m {
		case "image":
			out.Vision, out.VisionSource = true, modelmeta.SourceRuntime
		case "audio":
			out.Audio, out.AudioSource = true, modelmeta.SourceRuntime
		}
	}
	if info.Thinking != nil && len(info.Thinking.Levels) > 0 {
		out.Levels = append([]string(nil), info.Thinking.Levels...)
		out.LevelsSource = modelmeta.SourceRuntime
	}
	out.Confidence = "verified"
	return out
}

// infoFor renders ModelInfo; Sources that know model capabilities may
// override via the Metadater interface (Dynamic does).
type Metadater interface {
	// ModelMeta returns the capability metadata discovered for (inst, upstream).
	ModelMeta(instID, upstream string) ModelInfo
}

func infoFor(src Source, inst *config.Instance, upstream string) ModelInfo {
	if meta, ok := src.(Metadater); ok {
		if info := meta.ModelMeta(inst.ID, upstream); info.ID != "" {
			return info
		}
	}
	return Info(inst, upstream)
}

// All returns the full published catalog across instances (model.static is
// skipped by the host under executor_model_scope=oauth, but kept for
// debugging and manual probes). Virtual aliases publish one canonical
// "smart/<alias>" id regardless of how many instances exist, so the final
// list keeps the first occurrence of each virtual id.
func All(src Source, cfg config.Config) []ModelInfo {
	ids := make([]string, 0, len(cfg.Instances))
	for id := range cfg.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]ModelInfo, 0)
	for _, id := range ids {
		inst := cfg.Instances[id]
		for _, m := range src.Models(inst) {
			out = append(out, infoFor(src, inst, m))
		}
		out = appendVirtualModels(out, cfg, inst, src)
	}
	if cfg.Routing.Independent {
		// P02 single-owner: under independent mode the routing record —
		// not any instance credential — publishes smart/*. All is the
		// debug surface, so it appends the alias set once to mirror what
		// the record's model.for_auth will emit.
		out = append(out, ForAuthAliases(cfg, src)...)
	}
	return dedupeVirtualModels(out)
}

// dedupeVirtualModels keeps the first occurrence of each canonical
// virtual id. Upstream model ids are scoped by instance prefix and stay
// untouched; only the instance-independent "smart/<alias>" ids repeat.
func dedupeVirtualModels(infos []ModelInfo) []ModelInfo {
	seen := make(map[string]struct{})
	out := infos[:0]
	for _, info := range infos {
		if strings.HasPrefix(info.ID, config.SmartModelPrefix) {
			if _, dup := seen[info.ID]; dup {
				continue
			}
			seen[info.ID] = struct{}{}
		}
		out = append(out, info)
	}
	return out
}

func mergeStrings(base, extra []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(base)+len(extra))
	for _, v := range append(append([]string{}, base...), extra...) {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// setEqual compares two string slices ignoring order.
func setEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, v := range a {
		seen[v]++
	}
	for _, v := range b {
		if seen[v] == 0 {
			return false
		}
		seen[v]--
	}
	return true
}
