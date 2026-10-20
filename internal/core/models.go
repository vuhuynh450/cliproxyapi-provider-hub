package core

import (
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
)

// StaticModels implements `model.static`. With executor_model_scope=oauth
// the host skips this call entirely; it returns the full catalog anyway
// for debugging, because per-auth scoping comes from ModelsForAuth.
func (s *Service) StaticModels() []catalog.ModelInfo {
	return catalog.All(s.catalog, s.current().Config)
}

// ModelsForAuth implements `model.for_auth`: the auth's instance is
// resolved from its attributes/metadata/storage (the same fields the
// executor sees), then only that instance's models are published — this is
// what keeps per-credential model scoping from laundering models across
// instances.
func (s *Service) ModelsForAuth(metadata map[string]any, attributes map[string]string, storageJSON []byte) ModelResult {
	instanceID := executor.ResolveInstanceID(attributes, metadata, storageJSON)
	if instanceID == "" {
		return ModelResult{Provider: ProviderID}
	}
	snap := s.current()
	if inst := snap.Config.Instances[instanceID]; inst == nil || inst.Disabled {
		// Instance removed from config or disabled: publish nothing; the
		// credential becomes invisible to model-bound requests
		// (defense-in-depth — a host-registered foreign credential for a
		// deleted instance must surface zero models).
		s.logf("warn", "provider-hub: model.for_auth references unavailable instance %q", instanceID)
		return ModelResult{Provider: ProviderID}
	}
	return ModelResult{
		Provider: ProviderID,
		Models:   catalog.ForAuth(s.catalog, snap.Config, instanceID, storageJSON),
	}
}

// ModelResult mirrors pluginapi.ModelResponse on the wire (Provider +
// Models, PascalCase).
type ModelResult struct {
	Provider string              `json:"Provider"`
	Models   []catalog.ModelInfo `json:"Models"`
}
