// Package catalog publishes per-auth model lists. v0.1.0 serves the static
// models declared per instance in config plus any models embedded in a
// runtime-dropped credential file; dynamic upstream discovery (Task 2)
// implements the same Source interface.
package catalog

import (
	"sort"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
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
}

// Source resolves the upstream model list for one instance. Implementations
// must be safe for concurrent use and return copies (never shared slices).
// Task 2 adds a dynamic discovery Source behind this interface.
type Source interface {
	// Models returns the upstream model names published for inst.
	Models(inst *config.Instance) []string
}

// Static is the config-driven Source: models come straight from the
// instance declaration.
type Static struct{}

// Models implements Source.
func (Static) Models(inst *config.Instance) []string {
	out := make([]string, len(inst.Models))
	copy(out, inst.Models)
	return out
}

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

// ForAuth implements `model.for_auth`: the auth's instance is resolved from
// its attributes/metadata/storage (the same fields the executor sees), then
// only that instance's models are published — this is what keeps
// per-credential model scoping from laundering models across instances.
// Runtime-added keys may widen the list via the credential's models field.
func ForAuth(src Source, cfg config.Config, instanceID string, storageJSON []byte) []ModelInfo {
	inst := cfg.Instances[instanceID]
	if inst == nil {
		return nil
	}
	models := src.Models(inst)
	if extra := auth.ExtraModels(storageJSON); len(extra) > 0 {
		models = mergeStrings(models, extra)
	}
	out := make([]ModelInfo, 0, len(models))
	for _, m := range models {
		out = append(out, Info(inst, m))
	}
	return out
}

// All returns the full static catalog across instances (model.static is
// skipped by the host under executor_model_scope=oauth, but kept for
// debugging and manual probes).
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
			out = append(out, Info(inst, m))
		}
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
