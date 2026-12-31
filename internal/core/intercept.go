package core

import (
	"encoding/json"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// interceptMeta is the advertised metadata for one allowlisted virtual
// model, projected from catalog.VirtualMeta onto the /v1/models keys.
type interceptMeta struct {
	contextWindow int64
	maxOutput     int64
	tools         bool
	modalities    []string // advertised input modalities ("text" always)
	levels        []string
	// reasoningManaged marks aliases whose effective mode owns the
	// capabilities.reasoning / reasoning_levels keys (auto + fixed).
	// When such an alias stops advertising levels, injectInterceptMeta
	// EVICTS those keys from the entry — including keys a previous
	// intercept wrote — instead of merely not adding new ones. Legacy
	// aliases never manage the keys, so foreign-looking values on their
	// entries are left alone.
	reasoningManaged bool
}

// empty reports whether no metadata is known for the entry; such details
// are left byte-identical instead of being needlessly re-marshaled.
func (m interceptMeta) empty() bool {
	return m.contextWindow <= 0 && m.maxOutput <= 0 && !m.tools &&
		len(m.modalities) == 0 && len(m.levels) == 0
}

// InterceptResponse rewrites model-catalog responses on their way to the
// client (response.intercept_after). Enabled virtual aliases are
// enriched on their canonical "smart/<alias>" id: policy aliases get the
// resolved context/capability metadata, and auto/fixed aliases get the
// verified reasoning-level intersection (capabilities.reasoning +
// capabilities.reasoning_levels, mirrored top-level as
// supported_reasoning_levels for OMP auto-discovery, plus
// metadata.reasoning). Legacy aliases never get levels — the
// client cannot control per-target overrides. Every other model entry is
// left byte-identical, and an unrecognized body yields nil so the host
// keeps its current response.
//
// kind "model_list" covers both the OpenAI model directory and model
// detail responses. Older hosts send an empty Kind: the shape is then
// detected from the body (a data[] of id/object:"model" entries, or a
// detail object with id/object:"model"). sourceFormat is not needed for
// this decision today; keeping it in the signature leaves room for
// format-specific serializers without changing the dispatcher.
func (s *Service) InterceptResponse(kind, sourceFormat string, body []byte) (out []byte) {
	// A malformed body or an unexpected shape must never panic the RPC:
	// the host fuses a plugin whose interceptor panics.
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()

	cfg := s.current().Config
	if !cfg.Routing.Enabled {
		return nil
	}
	switch kind {
	case "model_list", "":
	default:
		return nil
	}
	_ = sourceFormat

	allow := interceptAllowlist(cfg, s.metaView(cfg))
	if len(allow) == 0 {
		return nil
	}
	return interceptCatalog(body, allow)
}

// interceptAllowlist maps the canonical virtual-model ids of enabled
// aliases to their advertised metadata. Policy aliases contribute the
// resolved context/capability metadata; auto/fixed aliases contribute
// the verified reasoning-level intersection. Legacy aliases and aliases
// with nothing verified to advertise are left out entirely.
func interceptAllowlist(cfg config.Config, src catalog.Source) map[string]interceptMeta {
	if !cfg.Routing.Enabled {
		return nil
	}
	out := make(map[string]interceptMeta)
	for alias, vm := range cfg.Routing.VirtualModels {
		if vm == nil || !vm.Enabled {
			continue
		}
		meta := interceptMeta{}
		if vm.ContextPolicy != config.ContextPolicyLegacy {
			chain := catalog.VirtualMeta(vm, src)
			meta.contextWindow = chain.ContextWindow
			meta.maxOutput = chain.MaxOutput
			meta.tools = chain.Tools
			meta.modalities = chain.InputModalities()
		}
		// Levels are advertised only for modes the client can actually
		// steer: auto (the verified intersection) and fixed (the single
		// configured effort — only while the intersection proves it).
		// Legacy never publishes levels — the client cannot control
		// per-target overrides (spec §4). reasoningManaged is set for
		// BOTH managed modes even when levels end up empty: that is what
		// lets injectInterceptMeta evict stale reasoning keys a previous
		// intercept wrote (metadata refresh, target edit, fixed effort
		// lost its membership).
		switch config.EffectiveReasoningMode(vm) {
		case config.ReasoningModeFixed:
			meta.reasoningManaged = true
			if res := catalog.ReasoningIntersection(vm, src); res.State == modelmeta.LevelStateOK &&
				modelmeta.HasLevel(res.Levels, vm.FixedEffort) {
				meta.levels = []string{vm.FixedEffort}
			}
		case config.ReasoningModeAuto:
			meta.reasoningManaged = true
			if res := catalog.ReasoningIntersection(vm, src); res.State == modelmeta.LevelStateOK {
				meta.levels = res.Levels
			}
		}
		if meta.empty() && !meta.reasoningManaged {
			continue
		}
		out[config.VirtualModelCanonicalID(alias)] = meta
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// interceptCatalog detects and rewrites one model catalog body. A list
// envelope is rewritten entry-by-entry so foreign entries keep their
// exact bytes; a model detail object is rewritten only when it belongs
// to the allowlist. Anything else returns nil.
func interceptCatalog(body []byte, allow map[string]interceptMeta) []byte {
	if len(body) == 0 {
		return nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil
	}
	if rawData, ok := envelope["data"]; ok {
		return interceptModelList(envelope, rawData, allow)
	}
	return interceptModelDetail(envelope, body, allow)
}

// interceptModelList injects metadata into allowlisted entries of a
// model list. Entries are handled as raw JSON: an untouched entry is
// never unmarshaled and re-marshaled, so foreign models stay
// byte-identical. No allowlisted entry means nil (the host keeps the
// original body).
func interceptModelList(envelope map[string]json.RawMessage, rawData json.RawMessage, allow map[string]interceptMeta) []byte {
	var entries []json.RawMessage
	if err := json.Unmarshal(rawData, &entries); err != nil {
		return nil
	}
	kept := make([]json.RawMessage, 0, len(entries))
	changed := false
	for _, raw := range entries {
		var probe struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			kept = append(kept, raw)
			continue
		}
		if probe.ID == "" || probe.Object != "model" {
			kept = append(kept, raw)
			continue
		}
		meta, ok := allow[probe.ID]
		if !ok {
			kept = append(kept, raw)
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(raw, &entry); err != nil {
			kept = append(kept, raw)
			continue
		}
		if !injectInterceptMeta(entry, meta) {
			// Allowlisted but nothing to inject or evict — keep the
			// original bytes instead of needlessly re-marshaling.
			kept = append(kept, raw)
			continue
		}
		next, err := json.Marshal(entry)
		if err != nil {
			return nil
		}
		kept = append(kept, next)
		changed = true
	}
	if !changed {
		return nil
	}
	nextData, err := json.Marshal(kept)
	if err != nil {
		return nil
	}
	envelope["data"] = nextData
	out, err := json.Marshal(envelope)
	if err != nil {
		return nil
	}
	return out
}

// interceptModelDetail enriches a single model object when its canonical
// id is allowlisted, so a direct /v1/models/smart/<alias> lookup reports
// the advertised metadata. Entries with nothing known to inject return
// nil so the host keeps the original bytes.
func interceptModelDetail(envelope map[string]json.RawMessage, body []byte, allow map[string]interceptMeta) []byte {
	var probe struct {
		ID     string `json:"id"`
		Object string `json:"object"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil
	}
	if probe.ID == "" || probe.Object != "model" {
		return nil
	}
	meta, ok := allow[probe.ID]
	if !ok || (meta.empty() && !meta.reasoningManaged) {
		return nil
	}
	var detail map[string]any
	if err := json.Unmarshal(body, &detail); err != nil {
		return nil
	}
	if !injectInterceptMeta(detail, meta) {
		// Nothing to inject or evict — the host keeps the original bytes.
		return nil
	}
	out, err := json.Marshal(detail)
	if err != nil {
		return nil
	}
	return out
}

// injectInterceptMeta writes the advertised keys, each only when the
// value is known (> 0 / capability true). Zero values are never set:
// unknown is not the same as zero, and clients read a missing key as
// unknown while a 0 would advertise "cannot accept anything". It
// reports whether the entry was actually modified — callers keep the
// original bytes (nil / raw entry) when nothing changed, so a managed
// alias with nothing to advertise or evict stays byte-identical.
func injectInterceptMeta(entry map[string]any, meta interceptMeta) bool {
	changed := false
	if meta.contextWindow > 0 {
		entry["context_window"] = meta.contextWindow
		entry["context_length"] = meta.contextWindow
		changed = true
	}
	if meta.maxOutput > 0 {
		entry["max_completion_tokens"] = meta.maxOutput
		entry["max_output_tokens"] = meta.maxOutput
		changed = true
	}
	if len(meta.modalities) > 0 {
		// Capability-aware clients (OpenCode plugin patches) read
		// modalities.input; OpenAI-only clients ignore the extra key.
		entry["modalities"] = map[string]any{
			"input":  meta.modalities,
			"output": []string{"text"},
		}
		changed = true
	}
	var caps map[string]any
	if existing, ok := entry["capabilities"].(map[string]any); ok {
		caps = existing
	}
	if meta.tools {
		entry["supported_parameters"] = []string{"tools", "tool_choice"}
		if caps == nil {
			caps = map[string]any{}
		}
		caps["function_calling"] = true
		caps["tool_choice"] = true
		changed = true
	}
	if len(meta.levels) > 0 {
		if caps == nil {
			caps = map[string]any{}
		}
		caps["reasoning"] = true
		// The concrete level list travels with the boolean: hosts that
		// understand reasoning_levels can offer exactly the verified
		// intersection instead of guessing. When levels are empty the
		// key is never written — an absent list means "unknown", not
		// "none supported".
		caps["reasoning_levels"] = append([]string(nil), meta.levels...)
		changed = true

		// OMP v19.9.0 auto-discovery (openai-models-list) reads the
		// top-level supported_reasoning_levels string list — the same
		// verified intersection, mirrored verbatim — and treats
		// metadata.reasoning as the reasoning marker. Both are additive:
		// clients that do not read them are unaffected. metadata.reasoning
		// is only set when absent so a host-provided value (true OR
		// false) is never overwritten; a non-object metadata is left
		// alone entirely.
		entry["supported_reasoning_levels"] = append([]string(nil), meta.levels...)
		if md, ok := entry["metadata"].(map[string]any); ok {
			if _, has := md["reasoning"]; !has {
				md["reasoning"] = true
				entry["metadata"] = md
			}
		} else if _, has := entry["metadata"]; !has {
			entry["metadata"] = map[string]any{"reasoning": true}
		}
	} else if meta.reasoningManaged {
		// Eviction: a managed-mode alias that no longer advertises
		// levels must not leave stale reasoning keys behind — the entry
		// may carry them from a previous intercept (metadata refresh,
		// target edit, fixed effort lost membership). Only the keys this
		// plugin owns are removed; every other capability survives, and
		// an emptied capabilities object is dropped entirely. Entries
		// that never carried the keys are left untouched. The OMP-facing
		// keys follow the same rule: supported_reasoning_levels is
		// plugin-owned outright (only this intercept writes it on
		// smart/*), while metadata.reasoning is removed only while it is
		// still `true` — a surviving `false`/non-boolean value is
		// host-provided and stays (the plugin never writes those).
		if _, stale := entry["supported_reasoning_levels"]; stale {
			delete(entry, "supported_reasoning_levels")
			changed = true
		}
		if md, ok := entry["metadata"].(map[string]any); ok {
			if v, isBool := md["reasoning"].(bool); isBool && v {
				delete(md, "reasoning")
				if len(md) == 0 {
					delete(entry, "metadata")
				} else {
					entry["metadata"] = md
				}
				changed = true
			}
		}
		if caps != nil {
			_, hadReasoning := caps["reasoning"]
			_, hadLevels := caps["reasoning_levels"]
			if hadReasoning || hadLevels {
				delete(caps, "reasoning")
				delete(caps, "reasoning_levels")
				if len(caps) == 0 {
					delete(entry, "capabilities")
					caps = nil
				}
				changed = true
			}
		}
	}
	if caps != nil {
		entry["capabilities"] = caps
	}
	return changed
}
