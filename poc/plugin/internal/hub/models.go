package hub

import (
	"encoding/json"
	"strings"
)

// ModelInfo is the subset of pluginapi.ModelInfo the plugin emits. Public IDs
// have the form <instance>/<upstream-model>.
type ModelInfo struct {
	ID          string `json:"ID"`
	Object      string `json:"Object,omitempty"`
	Created     int64  `json:"Created,omitempty"`
	OwnedBy     string `json:"OwnedBy,omitempty"`
	DisplayName string `json:"DisplayName,omitempty"`
	Name        string `json:"Name,omitempty"`
}

func modelInfoFor(inst *Instance, upstream string) ModelInfo {
	return ModelInfo{
		ID:          inst.ID + "/" + upstream,
		Object:      "model",
		OwnedBy:     ProviderID,
		DisplayName: inst.ID + "/" + upstream,
		Name:        upstream,
	}
}

// StaticModels implements `model.static`. With executor_model_scope=oauth the
// host skips this call entirely; it returns the full catalog anyway for
// debugging, because per-auth scoping comes from ModelsForAuth.
func (s *Service) StaticModels() []ModelInfo {
	snap := s.current()
	ids := make([]string, 0, len(snap.Config.Instances))
	for id := range snap.Config.Instances {
		ids = append(ids, id)
	}
	sortStrings(ids)
	out := make([]ModelInfo, 0)
	for _, id := range ids {
		inst := snap.Config.Instances[id]
		for _, m := range inst.Models {
			out = append(out, modelInfoFor(inst, m))
		}
	}
	return out
}

// ModelsForAuth implements `model.for_auth`: the auth's instance is resolved
// from its attributes/metadata/storage (the same fields the executor sees),
// then only that instance's models are published — this is what keeps
// per-credential model scoping from laundering models across instances.
func (s *Service) ModelsForAuth(metadata map[string]any, attributes map[string]string, storageJSON []byte) (modelResult, error) {
	instanceID := resolveInstanceID(attributes, metadata, storageJSON)
	if instanceID == "" {
		return modelResult{Provider: ProviderID}, nil
	}
	snap := s.current()
	inst := snap.Config.Instances[instanceID]
	if inst == nil {
		// Instance removed from config: publish nothing; the credential becomes
		// invisible to model-bound requests (defense-in-depth, contract §7.9).
		s.logf("warn", "provider-hub: model.for_auth references unknown instance %q", instanceID)
		return modelResult{Provider: ProviderID}, nil
	}
	models := inst.Models
	// Runtime-added keys may widen the model list via the auth file.
	if extra := authFileModels(storageJSON); len(extra) > 0 {
		models = mergeStrings(models, extra)
	}
	out := make([]ModelInfo, 0, len(models))
	for _, m := range models {
		out = append(out, modelInfoFor(inst, m))
	}
	return modelResult{Provider: ProviderID, Models: out}, nil
}

type modelResult struct {
	Provider string      `json:"Provider"`
	Models   []ModelInfo `json:"Models"`
}

// resolveInstanceID prefers Attributes (immutable, set by auth.parse), then
// Metadata, then the credential storage document.
func resolveInstanceID(attributes map[string]string, metadata map[string]any, storageJSON []byte) string {
	if v := strings.TrimSpace(attributes["instance"]); v != "" {
		return v
	}
	if v, ok := metadata["instance"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	var doc authFile
	if len(storageJSON) > 0 && json.Unmarshal(storageJSON, &doc) == nil {
		if v := strings.TrimSpace(doc.Instance); v != "" {
			return v
		}
	}
	return ""
}

// resolveUpstreamKey extracts the credential the same way: storage document
// first (it is the authoritative copy), then attributes/metadata.
func resolveUpstreamKey(attributes map[string]string, metadata map[string]any, storageJSON []byte) string {
	var doc authFile
	if len(storageJSON) > 0 && json.Unmarshal(storageJSON, &doc) == nil {
		if v := strings.TrimSpace(doc.UpstreamKey); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(attributes["upstream_key"]); v != "" {
		return v
	}
	if v, ok := metadata["upstream_key"].(string); ok {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func authFileModels(storageJSON []byte) []string {
	var doc authFile
	if len(storageJSON) == 0 || json.Unmarshal(storageJSON, &doc) != nil {
		return nil
	}
	out := make([]string, 0, len(doc.Models))
	for _, m := range doc.Models {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// resolveSig extracts the credential binding signature from the storage doc.
func resolveSig(storageJSON []byte) string {
	var doc authFile
	if len(storageJSON) == 0 || json.Unmarshal(storageJSON, &doc) != nil {
		return ""
	}
	return strings.TrimSpace(doc.Sig)
}

func mergeStrings(base, extra []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(base)+len(extra))
	for _, v := range append(append([]string{}, base...), extra...) {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
