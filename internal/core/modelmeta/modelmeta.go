// Package modelmeta resolves per-model metadata (context window, max
// output, reasoning levels, tools/vision support) for Adaptive Context
// Routing. Sources merge field-by-field with fixed priority:
// runtime verified > catalog > spec > user override > unknown
// (docs/ADAPTIVE_CONTEXT_PLAN.md §6.1). Anything unverifiable stays
// Unknown — values are never guessed from model names.
package modelmeta

import "strings"

// Source ranks where a metadata field came from; higher wins in Merge.
type Source uint8

const (
	SourceUnknown  Source = iota // no data
	SourceOverride               // user override per target
	SourceSpec                   // embedded upstream-spec catalog
	SourceCatalog                // Provider Hub dynamic catalog
	SourceRuntime                // host-verified runtime metadata
)

// String renders the Source for logs/events.
func (s Source) String() string {
	switch s {
	case SourceOverride:
		return "override"
	case SourceSpec:
		return "spec"
	case SourceCatalog:
		return "catalog"
	case SourceRuntime:
		return "runtime"
	default:
		return "unknown"
	}
}

// Meta is the resolved metadata for one provider/model. Every value
// field carries its own Source so records from different origins merge
// per field instead of whole-record.
type Meta struct {
	ContextWindow   int64
	ContextSource   Source
	MaxOutput       int64
	MaxOutputSource Source
	Tools           bool
	ToolsSource     Source
	Vision          bool
	VisionSource    Source
	Audio           bool
	AudioSource     Source
	Levels          []string
	LevelsSource    Source
	// Confidence is the highest contributing source rendered as
	// "verified"|"catalog"|"spec"|"override"|"unknown".
	Confidence string
}

// InputModalities renders the advertised input modality list. "text" is
// always present; image/audio are added when the resolved metadata
// confirms them. A nil/zero Meta therefore still advertises text.
func (m Meta) InputModalities() []string {
	out := []string{"text"}
	if m.Vision {
		out = append(out, "image")
	}
	if m.Audio {
		out = append(out, "audio")
	}
	return out
}

// OutputModalities renders the advertised output modality list (text).
func (m Meta) OutputModalities() []string {
	return []string{"text"}
}

// Lookup resolves metadata for one provider/model from a single source.
// A missing model returns Meta{} (all sources Unknown).
type Lookup func(provider, model string) Meta

// highestSource returns the strongest Source across m's fields.
func highestSource(m Meta) Source {
	s := m.ContextSource
	for _, c := range [...]Source{m.MaxOutputSource, m.ToolsSource, m.VisionSource, m.AudioSource, m.LevelsSource} {
		if c > s {
			s = c
		}
	}
	return s
}

// confidenceOf renders a Source as the Confidence label (runtime reads
// as "verified").
func confidenceOf(s Source) string {
	if s == SourceRuntime {
		return "verified"
	}
	return s.String()
}

// Merge combines two records field-by-field: for each field, when
// higher's Source is not Unknown its value and source win, otherwise
// lower's are kept. Levels taken from higher are cloned so inputs are
// never aliased.
func Merge(lower, higher Meta) Meta {
	out := lower
	out.Levels = cloneLevels(lower.Levels)
	if higher.ContextSource != SourceUnknown {
		out.ContextWindow, out.ContextSource = higher.ContextWindow, higher.ContextSource
	}
	if higher.MaxOutputSource != SourceUnknown {
		out.MaxOutput, out.MaxOutputSource = higher.MaxOutput, higher.MaxOutputSource
	}
	if higher.ToolsSource != SourceUnknown {
		out.Tools, out.ToolsSource = higher.Tools, higher.ToolsSource
	}
	if higher.VisionSource != SourceUnknown {
		out.Vision, out.VisionSource = higher.Vision, higher.VisionSource
	}
	if higher.AudioSource != SourceUnknown {
		out.Audio, out.AudioSource = higher.Audio, higher.AudioSource
	}
	if higher.LevelsSource != SourceUnknown {
		out.Levels, out.LevelsSource = cloneLevels(higher.Levels), higher.LevelsSource
	}
	out.Confidence = confidenceOf(highestSource(out))
	return out
}

// cloneLevels returns an independent copy (nil stays nil).
func cloneLevels(levels []string) []string {
	if levels == nil {
		return nil
	}
	return append([]string(nil), levels...)
}

// Resolve merges sources from lowest to highest priority. overrides is
// the lowest source; lookups are applied in the order given (callers
// pass spec, then catalog, then runtime). Nil lookups are skipped.
func Resolve(provider, model string, overrides Meta, lookups ...Lookup) Meta {
	out := overrides
	out.Levels = cloneLevels(overrides.Levels)
	for _, lk := range lookups {
		if lk == nil {
			continue
		}
		out = Merge(out, lk(provider, model))
	}
	out.Confidence = confidenceOf(highestSource(out))
	return out
}

// ResolveAlias computes the metadata a virtual model advertises for a
// context policy:
//
//	adaptive: context = max known, output = min known max output.
//	safe:     context = min known, output = min known.
//	custom (and anything else): zero Meta — the caller applies values.
//
// Tools/vision are advertised only when every known target supports them
// (conservative); targets with Unknown fields never raise values. Each
// aggregated field keeps the contributing source (weakest contributor
// for the AND-ed booleans).
func ResolveAlias(policy string, targets []Meta) Meta {
	if policy != "adaptive" && policy != "safe" {
		return Meta{Confidence: "unknown"}
	}
	var out Meta
	ctxKnown, outKnown := false, false
	var ctxVal, outVal int64
	var ctxSrc, outSrc Source
	toolsSeen, visionSeen, audioSeen := 0, 0, 0
	toolsAll, visionAll, audioAll := true, true, true
	toolsSrc, visionSrc, audioSrc := SourceRuntime, SourceRuntime, SourceRuntime
	for _, t := range targets {
		if t.ContextSource != SourceUnknown {
			better := !ctxKnown ||
				(policy == "adaptive" && t.ContextWindow > ctxVal) ||
				(policy == "safe" && t.ContextWindow < ctxVal)
			if better {
				ctxKnown, ctxVal, ctxSrc = true, t.ContextWindow, t.ContextSource
			}
		}
		if t.MaxOutputSource != SourceUnknown && (!outKnown || t.MaxOutput < outVal) {
			outKnown, outVal, outSrc = true, t.MaxOutput, t.MaxOutputSource
		}
		if t.ToolsSource != SourceUnknown {
			toolsSeen++
			if !t.Tools {
				toolsAll = false
			}
			if t.ToolsSource < toolsSrc {
				toolsSrc = t.ToolsSource
			}
		}
		if t.VisionSource != SourceUnknown {
			visionSeen++
			if !t.Vision {
				visionAll = false
			}
			if t.VisionSource < visionSrc {
				visionSrc = t.VisionSource
			}
		}
		if t.AudioSource != SourceUnknown {
			audioSeen++
			if !t.Audio {
				audioAll = false
			}
			if t.AudioSource < audioSrc {
				audioSrc = t.AudioSource
			}
		}
	}
	if ctxKnown {
		out.ContextWindow, out.ContextSource = ctxVal, ctxSrc
	}
	if outKnown {
		out.MaxOutput, out.MaxOutputSource = outVal, outSrc
	}
	if toolsSeen > 0 {
		out.Tools, out.ToolsSource = toolsAll, toolsSrc
	}
	if visionSeen > 0 {
		out.Vision, out.VisionSource = visionAll, visionSrc
	}
	if audioSeen > 0 {
		out.Audio, out.AudioSource = audioAll, audioSrc
	}
	out.Confidence = confidenceOf(highestSource(out))
	return out
}

// specEntry is one verified upstream-spec record — data with
// provenance, not model-specific logic.
type specEntry struct {
	id            string // "provider/model" or a model-only key
	contextWindow int64
	maxOutput     int64
	levels        []string
	tools         bool
	vision        bool
	audio         bool
	source        string
	verifiedAt    string
}

// specIndex maps the full "provider/model" id and the model-only key
// (id minus its first segment) to the entry. Exact ids win over
// model-only fallsbacks.
var specIndex = func() map[string]specEntry {
	idx := make(map[string]specEntry, 2*len(specs))
	for _, e := range specs {
		idx[e.id] = e
		if i := strings.IndexByte(e.id, '/'); i >= 0 {
			k := e.id[i+1:]
			if _, dup := idx[k]; !dup {
				idx[k] = e
			}
		}
	}
	return idx
}()

// SpecFor returns the embedded upstream-spec entry for provider/model
// (zero Meta with Confidence "unknown" when absent). It matches the
// exact "provider/model" key first, then the model-only key.
//
// The model-only fallback deliberately withholds Levels/LevelsSource:
// a spec entry is verified for "provider/model" (or the model-only key
// its own id produced), so an unrelated provider serving a same-named
// upstream must not inherit its effort-level set — levels now drive
// validation (intersection/fixed-effort), and fabricating them would
// publish levels the target never advertised.
func SpecFor(provider, model string) Meta {
	e, ok := specIndex[provider+"/"+model]
	exact := ok
	if !ok {
		e, ok = specIndex[model]
	}
	if !ok {
		return Meta{Confidence: "unknown"}
	}
	return specMeta(e, exact)
}

// SpecForScoped is SpecFor with an explicit scope flag. When
// nativeScoped is true the caller KNOWS the provider is a native
// host-catalog key (P03), so only an exact "provider/model" spec hit
// counts — a bare model-name match against a spec entry verified for a
// DIFFERENT provider must not leak context, output, modalities or
// levels across native providers (contract §3.2). When false the
// behavior is identical to SpecFor (custom targets: provider is an
// instance id and the model-only fallback still applies).
func SpecForScoped(nativeScoped bool, provider, model string) Meta {
	if !nativeScoped {
		return SpecFor(provider, model)
	}
	e, ok := specIndex[provider+"/"+model]
	if !ok {
		return Meta{Confidence: "unknown"}
	}
	return specMeta(e, true)
}

// specMeta renders one spec entry into Meta. exact=false (a model-only
// fallback hit) withholds Levels/LevelsSource: the entry was verified
// for a different provider, so its effort-level set must not leak
// across providers. Context/output/tools/vision keep flowing through
// the fallback: those fields only feed display and context gating,
// where a best-effort spec value beats an empty one (pre-existing
// behavior, unchanged).
func specMeta(e specEntry, exact bool) Meta {
	m := Meta{
		Tools:        e.tools,
		ToolsSource:  SourceSpec,
		Vision:       e.vision,
		VisionSource: SourceSpec,
		Confidence:   "spec",
	}
	if e.audio {
		m.Audio, m.AudioSource = true, SourceSpec
	}
	if e.contextWindow > 0 {
		m.ContextWindow, m.ContextSource = e.contextWindow, SourceSpec
	}
	if e.maxOutput > 0 {
		m.MaxOutput, m.MaxOutputSource = e.maxOutput, SourceSpec
	}
	if exact && len(e.levels) > 0 {
		m.Levels, m.LevelsSource = cloneLevels(e.levels), SourceSpec
	}
	return m
}
