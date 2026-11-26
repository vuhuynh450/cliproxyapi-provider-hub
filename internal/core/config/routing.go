package config

import (
	"fmt"
	"strings"
)

// SmartModelPrefix namespaces virtual model aliases. The public model ID
// published on each instance is "<instance>/smart/<alias>"; the executor
// detects the "smart/" remainder after stripping the instance prefix.
const SmartModelPrefix = "smart/"

// Routing is the smart-routing section of the config document:
//
//	routing:
//	  enabled: true
//	  virtual-models:
//	    coding-auto:
//	      display-name: "Coding Auto"
//	      enabled: true
//	      targets:
//	        - {model: "provider-b/m1", reasoning: "low"}
//	        - {model: "ollama-cloud/m2", reasoning: "max"}
//	        - {model: "m3", provider: "provider-hub"}
type Routing struct {
	// Enabled gates the whole feature. When the routing: section is
	// present it defaults to true (writing virtual-models is intent);
	// absent entirely means off.
	Enabled bool `json:"enabled"`
	// VirtualModels maps alias -> config. Slice order inside Targets is
	// the fallback priority.
	VirtualModels map[string]*VirtualModel `json:"virtual_models,omitempty"`
}

// VirtualModel is one routable alias ("smart/<alias>").
type VirtualModel struct {
	Alias       string        `json:"alias"`
	DisplayName string        `json:"display_name,omitempty"`
	Enabled     bool          `json:"enabled"`
	Targets     []RouteTarget `json:"targets,omitempty"`
}

// RouteTarget is one fallback step: the real published model id
// ("<instance>/<upstream-model>" or a native provider model) and an
// optional reasoning override written into the forwarded body.
//
// Provider optionally pins the nested execution to one host provider
// (forwarded as forced_provider on host.model.execute). It also keys the
// shared cooldown table: failures on (provider, model) are tracked
// together while the same model under a different provider stays healthy.
type RouteTarget struct {
	Model     string `json:"model"`
	Provider  string `json:"provider,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	Enabled   bool   `json:"enabled"`
}

// RoutingSpec is the transport-neutral routing declaration: the shape the
// management API accepts and the overlay persists (snake_case JSON).
// Enabled is a pointer so "absent" (default-on semantics inside a
// routing: section) is distinguishable from an explicit false.
type RoutingSpec struct {
	Enabled       *bool                       `json:"enabled,omitempty"`
	VirtualModels map[string]VirtualModelSpec `json:"virtual_models,omitempty"`
}

// VirtualModelSpec declares one alias inside a RoutingSpec.
type VirtualModelSpec struct {
	DisplayName string            `json:"display_name,omitempty"`
	Disabled    bool              `json:"disabled,omitempty"`
	Targets     []RouteTargetSpec `json:"targets"`
}

// RouteTargetSpec declares one target inside a VirtualModelSpec.
type RouteTargetSpec struct {
	Model     string `json:"model"`
	Provider  string `json:"provider,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
}

// SpecOf renders the declarative spec for a built Routing (overlay
// persistence / management view round-trip).
func SpecOf(r Routing) *RoutingSpec {
	if len(r.VirtualModels) == 0 && !r.Enabled {
		return nil
	}
	spec := &RoutingSpec{Enabled: boolPtr(r.Enabled)}
	if len(r.VirtualModels) > 0 {
		spec.VirtualModels = map[string]VirtualModelSpec{}
	}
	for alias, vm := range r.VirtualModels {
		if vm == nil {
			continue
		}
		vs := VirtualModelSpec{DisplayName: vm.DisplayName, Disabled: !vm.Enabled}
		for _, t := range vm.Targets {
			vs.Targets = append(vs.Targets, RouteTargetSpec{
				Model: t.Model, Provider: t.Provider,
				Reasoning: t.Reasoning, Disabled: !t.Enabled,
			})
		}
		spec.VirtualModels[alias] = vs
	}
	return spec
}

func boolPtr(v bool) *bool { return &v }

// rawRouting mirrors the YAML `routing:` key; accepts both kebab-case and
// snake_case sub-keys like the rest of the config surface.
type rawRouting struct {
	Enabled       *bool                      `yaml:"enabled"`
	VirtualModels map[string]rawVirtualModel `yaml:"virtual-models"`
	VirtualSnake  map[string]rawVirtualModel `yaml:"virtual_models"`
}

type rawVirtualModel struct {
	DisplayName      string           `yaml:"display-name"`
	DisplayNameSnake string           `yaml:"display_name"`
	Enabled          *bool            `yaml:"enabled"`
	Disabled         *bool            `yaml:"disabled"`
	Targets          []rawRouteTarget `yaml:"targets"`
}

type rawRouteTarget struct {
	Model     string `yaml:"model"`
	Provider  string `yaml:"provider"`
	Reasoning string `yaml:"reasoning"`
	Enabled   *bool  `yaml:"enabled"`
	Disabled  *bool  `yaml:"disabled"`
}

// hasEntries reports whether any virtual model is defined (raw or merged).
func (r rawRouting) hasEntries() bool {
	return len(r.VirtualModels) > 0 || len(r.VirtualSnake) > 0
}

// routingSpecFromRaw folds the raw YAML forms into a RoutingSpec
// (kebab-case wins over snake_case on the same alias; an absent section
// yields nil).
func routingSpecFromRaw(r rawRouting) *RoutingSpec {
	merged := map[string]rawVirtualModel{}
	for alias, vm := range r.VirtualSnake {
		merged[alias] = vm
	}
	for alias, vm := range r.VirtualModels {
		merged[alias] = vm // kebab-case wins
	}
	if len(merged) == 0 && !r.hasEntries() {
		return nil
	}
	spec := &RoutingSpec{Enabled: r.Enabled, VirtualModels: map[string]VirtualModelSpec{}}
	for alias, vm := range merged {
		vs := VirtualModelSpec{DisplayName: vm.DisplayName}
		if vs.DisplayName == "" {
			vs.DisplayName = vm.DisplayNameSnake
		}
		if vm.Enabled != nil {
			vs.Disabled = !*vm.Enabled
		}
		if vm.Disabled != nil && *vm.Disabled {
			vs.Disabled = true
		}
		for _, rt := range vm.Targets {
			ts := RouteTargetSpec{Model: rt.Model, Provider: rt.Provider, Reasoning: rt.Reasoning}
			if rt.Enabled != nil {
				ts.Disabled = !*rt.Enabled
			}
			if rt.Disabled != nil && *rt.Disabled {
				ts.Disabled = true
			}
			vs.Targets = append(vs.Targets, ts)
		}
		spec.VirtualModels[alias] = vs
	}
	return spec
}

// buildRouting compiles the YAML routing section (spec form after raw
// folding) — see BuildRouting for the validation contract.
func buildRouting(r rawRouting, cfg *Config) (Routing, []Issue, error) {
	spec := routingSpecFromRaw(r)
	if spec == nil {
		return Routing{VirtualModels: map[string]*VirtualModel{}}, nil, nil
	}
	return BuildRouting(spec, cfg)
}

// BuildRouting validates a RoutingSpec (defaults: enabled=true inside a
// routing section, per-alias/target enabled=true), resolving it against
// cfg's instance/model tables. Validation failures are fatal to the
// caller's document; duplicates degrade to warnings.
func BuildRouting(spec *RoutingSpec, cfg *Config) (Routing, []Issue, error) {
	out := Routing{VirtualModels: map[string]*VirtualModel{}}
	var issues []Issue
	if spec == nil {
		return out, issues, nil
	}
	out.Enabled = true
	if spec.Enabled != nil {
		out.Enabled = *spec.Enabled
	}

	for rawAlias, vm := range spec.VirtualModels {
		alias := strings.TrimSpace(rawAlias)
		field := "routing.virtual-models." + rawAlias
		if err := validateInstanceID(alias); err != nil {
			return Routing{}, nil, fmt.Errorf("%s: invalid alias: %v", field, err)
		}
		if _, clash := cfg.Instances[alias]; clash {
			return Routing{}, nil, fmt.Errorf("%s: alias collides with instance id %q", field, alias)
		}
		// An alias must not shadow an upstream model any instance
		// publishes (the alias would prefix-match "<instance>/smart/<x>"
		// anyway, but a bare "smart/<alias>" lookup could launder a real
		// model named identically — refuse the ambiguity).
		for id, inst := range cfg.Instances {
			for _, m := range inst.Models {
				if m == alias {
					return Routing{}, nil, fmt.Errorf("%s: alias collides with instance %s upstream model %q", field, id, m)
				}
			}
		}
		displayName := strings.TrimSpace(vm.DisplayName)
		v := &VirtualModel{Alias: alias, DisplayName: displayName, Enabled: !vm.Disabled}
		if len(vm.Targets) == 0 {
			return Routing{}, nil, fmt.Errorf("%s: targets must not be empty", field)
		}
		seenTargets := map[string]struct{}{}
		for i, rt := range vm.Targets {
			tfield := fmt.Sprintf("%s.targets[%d]", field, i)
			model := strings.TrimSpace(rt.Model)
			if model == "" {
				return Routing{}, nil, fmt.Errorf("%s: model must not be empty", tfield)
			}
			// Nested/self-recursion guard: a target must resolve to a
			// REAL model id — never another virtual alias, which only ever
			// appears as "smart/<alias>" or "<instance>/smart/<alias>".
			if strings.HasPrefix(model, SmartModelPrefix) ||
				strings.Contains(model, "/"+SmartModelPrefix) ||
				firstSegment(model) == "smart" {
				return Routing{}, nil, fmt.Errorf("%s: target %q is a virtual model (nested aliases are not allowed)", tfield, model)
			}
			provider := strings.TrimSpace(rt.Provider)
			if provider != "" {
				if err := validateInstanceID(provider); err != nil {
					return Routing{}, nil, fmt.Errorf("%s: invalid provider %q: %v", tfield, provider, err)
				}
				if provider == "smart" {
					return Routing{}, nil, fmt.Errorf("%s: invalid provider %q", tfield, provider)
				}
			}
			reasoning := strings.TrimSpace(rt.Reasoning)
			if reasoning != "" && (len(reasoning) > 32 || strings.ContainsAny(reasoning, " \t\r\n")) {
				return Routing{}, nil, fmt.Errorf("%s: invalid reasoning level %q", tfield, reasoning)
			}
			target := RouteTarget{Model: model, Provider: provider, Reasoning: reasoning, Enabled: !rt.Disabled}
			// Dedup on the cooldown key: the same model under two
			// providers is a legitimate pair; an exact duplicate is noise.
			dedupKey := provider + "\x00" + model
			if _, dup := seenTargets[dedupKey]; dup {
				issues = append(issues, Issue{
					Field:   tfield,
					Message: fmt.Sprintf("duplicate target model %q — keeping first entry only", model),
				})
				continue
			}
			seenTargets[dedupKey] = struct{}{}
			v.Targets = append(v.Targets, target)
		}
		if _, exists := out.VirtualModels[alias]; exists {
			return Routing{}, nil, fmt.Errorf("%s: duplicate alias", field)
		}
		out.VirtualModels[alias] = v
	}
	return out, issues, nil
}

// firstSegment returns the model id's first "/"-separated segment.
func firstSegment(model string) string {
	if i := strings.IndexByte(model, '/'); i >= 0 {
		return model[:i]
	}
	return model
}

// EnabledAliases returns the set of enabled virtual-model aliases.
func (r Routing) EnabledAliases() map[string]struct{} {
	out := make(map[string]struct{}, len(r.VirtualModels))
	for alias, vm := range r.VirtualModels {
		if vm != nil && vm.Enabled {
			out[alias] = struct{}{}
		}
	}
	return out
}

// VirtualModelInfo renders the publishable model id for an alias under
// one instance prefix: "<inst>/smart/<alias>".
func VirtualModelID(instanceID, alias string) string {
	return instanceID + "/" + SmartModelPrefix + alias
}
