package catalog

// metaview.go — the P03 metadata view (docs/P03_DESIGN.md §3).
//
// MetaView wraps a catalog Source with the committed config and the
// native host.model.catalog cache so TargetMeta can classify each
// routing target: native providers (a provider that is NOT a configured
// instance) resolve against NativeCatalog; custom targets (provider is
// an instance id) keep the discovery + spec path unchanged.
//
// The service passes ONE MetaView per resolution context — per request
// intersection, per status render, per publish pass — so a refresh
// landing mid-intersection can never mix two catalog generations
// (contract §2.4 snapshot semantics). Catalog functions that take a
// Source keep their signatures: MetaView IS a Source (Models/Sync/Stop
// delegate) and a Metadater (delegates to the wrapped source when it
// implements it).
//
// Non-MetaView sources keep the legacy TargetMeta behavior exactly —
// catalog unit tests and any caller without native data are unaffected.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// MetaView is a Source + native-catalog + config bundle. It is created
// per resolution context (cheap — three pointers) and never stored on
// the service, so every consumer sees one consistent generation.
type MetaView struct {
	src Source
	nc  *NativeCatalog
	cfg config.Config

	// notes collects diagnostic strings for ambiguous classifications
	// (a provider pin that names an instance — the instance wins and
	// the collision is recorded). Bounded by the number of distinct
	// targets in one config; read via NativeNotes.
	notes map[string]string
}

// NewMetaView wraps src with the native catalog and the config a
// resolution runs against. nc may be nil (native lookups then always
// miss — equivalent to a host without the callback).
//
// Note: src is always the bare catalog Source (the service passes
// s.catalog, never another MetaView) — no wrapper reuse branch exists:
// config.Config is not comparable, so "same view" cannot be detected
// cheaply, and stacking a MetaView would re-wrap the same source anyway
// (P03-R L2 — the old reuse branch was dead code that also mutated the
// passed-in view's config, a surprising side effect).
func NewMetaView(src Source, nc *NativeCatalog, cfg config.Config) *MetaView {
	return &MetaView{src: src, nc: nc, cfg: cfg}
}

// Source returns the wrapped catalog Source.
func (v *MetaView) Source() Source { return v.src }

// Native returns the wrapped NativeCatalog (may be nil).
func (v *MetaView) Native() *NativeCatalog { return v.nc }

// Config returns the config snapshot this view resolves against.
func (v *MetaView) Config() config.Config { return v.cfg }

// Models implements Source (delegates).
func (v *MetaView) Models(inst *config.Instance) []string {
	if v == nil || v.src == nil {
		return nil
	}
	return v.src.Models(inst)
}

// Sync implements Source (delegates).
func (v *MetaView) Sync(cfg config.Config) {
	if v != nil && v.src != nil {
		v.src.Sync(cfg)
	}
}

// Stop implements Source (delegates).
func (v *MetaView) Stop() {
	if v != nil && v.src != nil {
		v.src.Stop()
	}
}

// ModelMeta implements Metadater by delegating to the wrapped source
// when it is itself a Metadater; otherwise it reports no metadata so
// TargetMeta's discovery leg simply finds nothing (same as a plain
// non-Metadater Source).
func (v *MetaView) ModelMeta(instID, upstream string) ModelInfo {
	if v == nil {
		return ModelInfo{}
	}
	if m, ok := v.src.(Metadater); ok {
		return m.ModelMeta(instID, upstream)
	}
	return ModelInfo{}
}

// nativeLookup resolves one native target's metadata. provider is the
// native provider key; model is the WHOLE public model id (e.g.
// "devin/swe-2-1") — the host catalog is keyed by full id, not the
// prefix-stripped upstream name the spec/discovery legs use.
func (v *MetaView) nativeLookup(provider, model string) (modelmeta.Meta, bool) {
	if v == nil || v.nc == nil {
		return modelmeta.Meta{}, false
	}
	return v.nc.Lookup(provider, model)
}

// nativeModelKey renders the host-catalog lookup key for one NATIVE
// target (P03-R M2). The host catalog is keyed by the full public id
// ("devin/swe-2-1"), but a target may pin a native provider with a BARE
// model id ({model:"swe-2-1", provider:"devin"}) — the pin supplies the
// provider segment the model id lacks. Rules:
//
//   - model already carries the provider prefix ("devin/swe-2-1" under
//     provider "devin", pinned or unpinned) -> the model verbatim;
//   - model lacks the prefix -> provider + "/" + model.
//
// provider is the classifyTarget native key (already lowercased); the
// result is lowercased to match the catalog's normalized keys.
func nativeModelKey(provider, model string) string {
	model = strings.TrimSpace(model)
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return strings.ToLower(model)
	}
	if strings.HasPrefix(strings.ToLower(model), provider+"/") {
		return strings.ToLower(model)
	}
	return provider + "/" + strings.ToLower(model)
}

// isInstance reports whether id names a configured instance.
func (v *MetaView) isInstance(id string) bool {
	if v == nil {
		return false
	}
	_, ok := v.cfg.Instances[id]
	return ok
}

// classifyTarget decides how one routing target resolves (P03 contract
// §3.1):
//
//   - provider pin naming an existing instance -> CUSTOM (instance wins
//     on ambiguity with a same-named native provider; the collision is
//     noted for diagnostics).
//   - provider pin that is not an instance and not provider-hub ->
//     NATIVE with key = the pin; the whole model id is the catalog key.
//   - provider-hub pin or no pin -> split the model id on the first
//     "/": leading segment naming an instance -> CUSTOM; "smart" or
//     provider-hub -> CUSTOM (virtual/foreign ids are never native);
//     any other segment -> NATIVE with key = that segment.
//
// The returned native flag plus provider/model keys feed TargetMeta;
// legacy (non-MetaView) sources never reach this code.
func (v *MetaView) classifyTarget(t config.RouteTarget) (native bool, provider, model string) {
	pin := strings.TrimSpace(t.Provider)
	model = strings.TrimSpace(t.Model)
	if pin != "" && pin != ProviderID {
		if v.isInstance(pin) {
			v.noteAmbiguous(pin, model)
			// Instance wins on ambiguity. The pin names the serving
			// instance; a model id repeating the pin as its leading
			// segment strips it ("devin" on "devin/swe-2-1" ->
			// upstream "swe-2-1"), matching the legacy pin-strip rule.
			up := model
			if rest, ok := strings.CutPrefix(model, pin+"/"); ok {
				up = rest
			}
			return false, pin, up
		}
		// Non-instance pin -> native provider. The returned model is
		// the SPEC lookup name: strip the pin prefix when the model id
		// repeats it ("devin/swe-2-1" pinned "devin" -> spec key
		// "devin/swe-2-1" via provider+"swe-2-1"); a foreign pin keeps
		// the whole id as upstream (legacy semantics).
		up := model
		if rest, ok := strings.CutPrefix(model, pin+"/"); ok {
			up = rest
		}
		return true, strings.ToLower(pin), up
	}
	// Unpinned or provider-hub pin: the provider-hub pin is a pass-
	// through (its targets still name hub instances or native models),
	// so the first model segment decides — identical to unpinned.
	i := strings.IndexByte(model, '/')
	if i <= 0 {
		// No "/" — cannot determine a provider; treat as custom so the
		// legacy instance/spec path applies unchanged.
		return false, pin, model
	}
	seg := model[:i]
	up := model[i+1:]
	if seg == ProviderID || seg == "smart" || v.isInstance(seg) {
		// Instance/virtual leading segment: custom target, upstream is
		// the remainder (legacy split semantics).
		return false, seg, up
	}
	// Native: the leading segment IS the provider name embedded in the
	// model id, so the spec lookup strips it (provider+upstream ==
	// the full "seg/rest" key); the native catalog lookup keeps the
	// whole model id (targetMetaView reads t.Model for that).
	return true, strings.ToLower(seg), up
}

// noteAmbiguous records a provider-pin/instance collision once per
// (provider, model) pair. Diagnostics only — the classification
// already prefers the instance.
func (v *MetaView) noteAmbiguous(provider, model string) {
	if v.notes == nil {
		v.notes = map[string]string{}
	}
	key := provider + "\x00" + model
	if _, dup := v.notes[key]; !dup {
		v.notes[key] = "provider pin " + provider +
			" names a configured instance and a native provider; instance wins"
	}
}

// NativeNotes returns the ambiguity diagnostics collected during this
// view's resolutions (target key -> note). Read-only snapshot.
func (v *MetaView) NativeNotes() map[string]string {
	if v == nil || len(v.notes) == 0 {
		return nil
	}
	out := make(map[string]string, len(v.notes))
	for k, n := range v.notes {
		out[k] = n
	}
	return out
}

// metaViewFor extracts the MetaView from src when present. TargetMeta
// and friends call this once per resolution; a nil result means the
// legacy (non-native) path applies.
func metaViewFor(src Source) *MetaView {
	if v, ok := src.(*MetaView); ok {
		return v
	}
	return nil
}

// NativeMetaSignature renders the EFFECTIVE publish metadata of every
// enabled routing alias as a canonical string (P03-R H1/M1). It is the
// change signal that neither the routing-spec fingerprint nor the
// per-instance publish fingerprint can see: those cover config bytes,
// while this covers the metadata the publish pipeline actually resolves
// — per-target TargetMeta (override → spec → discovery/native runtime)
// plus the alias-level aggregates the published ModelInfo derives from
// (reasoning intersection and VirtualMeta).
//
// Scope is deliberately the PUBLISH surface: only enabled aliases and
// their enabled targets contribute — disabled targets/aliases publish
// nothing, so their metadata cannot stale-publish. The view must carry
// the same cfg being signed (the service passes s.metaView(cfg)).
// Deterministic: aliases and the per-alias target order are sorted/
// positional, so an unchanged config+metadata yields a byte-identical
// signature and no republish loop.
func NativeMetaSignature(cfg config.Config, view *MetaView) string {
	if !cfg.Routing.Enabled || len(cfg.Routing.VirtualModels) == 0 {
		return ""
	}
	aliases := make([]string, 0, len(cfg.Routing.VirtualModels))
	for alias, vm := range cfg.Routing.VirtualModels {
		if vm != nil && vm.Enabled {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	var b strings.Builder
	for _, alias := range aliases {
		vm := cfg.Routing.VirtualModels[alias]
		fmt.Fprintf(&b, "ALIAS:%s|mode:%s|fixed:%s|policy:%s|cw:%d|ob:%d\n",
			alias, config.EffectiveReasoningMode(vm), vm.FixedEffort,
			vm.ContextPolicy, vm.ContextWindow, vm.OutputBudget)
		for i, t := range vm.Targets {
			if !t.Enabled {
				continue
			}
			m := TargetMeta(t, view)
			fmt.Fprintf(&b, "T:%d|%s|%s|%d|%d|%v|%v|%v|%v|%v|%v|%v|%v|%v|%s\n",
				i, t.Model, t.Provider,
				m.ContextWindow, m.MaxOutput,
				m.ContextSource, m.MaxOutputSource,
				m.Tools, m.ToolsSource,
				m.Vision, m.VisionSource,
				m.Audio, m.AudioSource,
				m.LevelsSource, strings.Join(m.Levels, ","))
		}
		// Alias aggregates: published Thinking levels and context-policy
		// metadata are derived from the same TargetMeta set — hashing
		// them keeps the signature honest if the aggregation rules ever
		// change without a per-target field changing.
		res := ReasoningIntersection(vm, view)
		fmt.Fprintf(&b, "  RI:%s|%s|%s\n", res.State, strings.Join(res.Levels, ","), res.Reason)
		am := VirtualMeta(vm, view)
		fmt.Fprintf(&b, "  VM:%d|%d|%v|%v|%v|%v|%v|%v|%v|%v\n",
			am.ContextWindow, am.MaxOutput,
			am.ContextSource, am.MaxOutputSource,
			am.Tools, am.ToolsSource,
			am.Vision, am.VisionSource,
			am.Audio, am.AudioSource)
	}
	return b.String()
}
