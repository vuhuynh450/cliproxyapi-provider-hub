package core

import (
	"encoding/json"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// interceptMeta is the advertised metadata for one allowlisted virtual
// model, projected from catalog.VirtualMeta onto the /v1/models keys.
type interceptMeta struct {
	contextWindow int64
	maxOutput     int64
	tools         bool
	modalities    []string // advertised input modalities ("text" always)
	levels        []string
}

// empty reports whether no metadata is known for the entry; such details
// are left byte-identical instead of being needlessly re-marshaled.
func (m interceptMeta) empty() bool {
	return m.contextWindow <= 0 && m.maxOutput <= 0 && !m.tools &&
		len(m.modalities) == 0 && len(m.levels) == 0
}

// InterceptResponse rewrites model-catalog responses on their way to the
// client (response.intercept_after). Enabled virtual aliases that carry a
// context policy are enriched on their canonical "smart/<alias>" id;
// every other model entry is left byte-identical, and an unrecognized
// body yields nil so the host keeps its current response.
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

	allow := interceptAllowlist(cfg, s.catalog)
	if len(allow) == 0 {
		return nil
	}
	return interceptCatalog(body, allow)
}

// interceptAllowlist maps the canonical virtual-model ids of policy
// aliases to their advertised metadata. Policy-less aliases publish no
// metadata and are not part of the allowlist.
func interceptAllowlist(cfg config.Config, src catalog.Source) map[string]interceptMeta {
	if !cfg.Routing.Enabled {
		return nil
	}
	out := make(map[string]interceptMeta)
	for alias, vm := range cfg.Routing.VirtualModels {
		if vm == nil || !vm.Enabled ||
			vm.ContextPolicy == config.ContextPolicyLegacy {
			continue
		}
		meta := catalog.VirtualMeta(vm, src)
		out[config.VirtualModelCanonicalID(alias)] = interceptMeta{
			contextWindow: meta.ContextWindow,
			maxOutput:     meta.MaxOutput,
			tools:         meta.Tools,
			modalities:    meta.InputModalities(),
			levels:        meta.Levels,
		}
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
		injectInterceptMeta(entry, meta)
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
	if !ok || meta.empty() {
		return nil
	}
	var detail map[string]any
	if err := json.Unmarshal(body, &detail); err != nil {
		return nil
	}
	injectInterceptMeta(detail, meta)
	out, err := json.Marshal(detail)
	if err != nil {
		return nil
	}
	return out
}

// injectInterceptMeta writes the advertised keys, each only when the
// value is known (> 0 / capability true). Zero values are never set:
// unknown is not the same as zero, and clients read a missing key as
// unknown while a 0 would advertise "cannot accept anything".
func injectInterceptMeta(entry map[string]any, meta interceptMeta) {
	if meta.contextWindow > 0 {
		entry["context_window"] = meta.contextWindow
		entry["context_length"] = meta.contextWindow
	}
	if meta.maxOutput > 0 {
		entry["max_completion_tokens"] = meta.maxOutput
		entry["max_output_tokens"] = meta.maxOutput
	}
	if len(meta.modalities) > 0 {
		// Capability-aware clients (OpenCode plugin patches) read
		// modalities.input; OpenAI-only clients ignore the extra key.
		entry["modalities"] = map[string]any{
			"input":  meta.modalities,
			"output": []string{"text"},
		}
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
	}
	if len(meta.levels) > 0 {
		if caps == nil {
			caps = map[string]any{}
		}
		caps["reasoning"] = true
	}
	if caps != nil {
		entry["capabilities"] = caps
	}
}
