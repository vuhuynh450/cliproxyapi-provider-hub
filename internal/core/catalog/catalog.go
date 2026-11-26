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
	// Capability surface mapped from discovery (tools/thinking/vision).
	SupportedParameters      []string         `json:"SupportedParameters,omitempty"`
	SupportedInputModalities []string         `json:"SupportedInputModalities,omitempty"`
	Thinking                 *ThinkingSupport `json:"Thinking,omitempty"`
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
// Smart-routing virtual aliases publish as "<inst>/smart/<alias>" on EVERY
// enabled instance's auth: routing resolves targets globally, the instance
// prefix only namespaces the public id.
func ForAuth(src Source, cfg config.Config, instanceID string, storageJSON []byte) []ModelInfo {
	inst := cfg.Instances[instanceID]
	if inst == nil {
		return nil
	}
	models := src.Models(inst)
	if extra := auth.ExtraModels(storageJSON); len(extra) > 0 {
		models = mergeStrings(models, extra)
	}
	reasoningTargets := reasoningTargetIDs(cfg)
	out := make([]ModelInfo, 0, len(models))
	for _, m := range models {
		info := infoFor(src, inst, m)
		if info.Thinking == nil && reasoningTargets[info.ID] {
			// Declare thinking levels so the host's thinking pipeline
			// forwards the router's reasoning_effort instead of
			// stripping it (applyThinking: modelInfo.Thinking == nil
			// && config present -> strip).
			info.Thinking = &ThinkingSupport{Levels: ThinkingLevelsPublished, DynamicAllowed: true}
		}
		out = append(out, info)
	}
	out = appendVirtualModels(out, cfg, inst)
	return out
}

// reasoningTargetIDs returns the set of public model ids ("<inst>/<m>")
// configured as routing targets carrying a reasoning override.
func reasoningTargetIDs(cfg config.Config) map[string]bool {
	if !cfg.Routing.Enabled {
		return nil
	}
	out := map[string]bool{}
	for _, vm := range cfg.Routing.VirtualModels {
		if vm == nil || !vm.Enabled {
			continue
		}
		for _, t := range vm.Targets {
			if t.Enabled && strings.TrimSpace(t.Reasoning) != "" {
				out[t.Model] = true
			}
		}
	}
	return out
}

// appendVirtualModels appends the configured smart aliases (enabled
// routing only) to one instance's model list.
func appendVirtualModels(out []ModelInfo, cfg config.Config, inst *config.Instance) []ModelInfo {
	if inst.Disabled || !cfg.Routing.Enabled {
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
		vm := cfg.Routing.VirtualModels[alias]
		name := config.SmartModelPrefix + alias
		info := ModelInfo{
			ID:      inst.ID + "/" + name,
			Object:  "model",
			OwnedBy: ProviderID,
			Name:    name,
			// Aliases are reasoning-aware by definition; declaring levels
			// also keeps a client-supplied reasoning_effort from being
			// stripped on the virtual model's own apply pass.
			Thinking: &ThinkingSupport{Levels: ThinkingLevelsPublished, DynamicAllowed: true},
		}
		info.DisplayName = info.ID
		if vm.DisplayName != "" {
			info.DisplayName = vm.DisplayName
		}
		out = append(out, info)
	}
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
			out = append(out, infoFor(src, inst, m))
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
