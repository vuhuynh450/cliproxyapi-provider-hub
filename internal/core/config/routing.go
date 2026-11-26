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
type Routing struct {
	// Enabled gates the whole feature. When the routing: section is
	// present it defaults to true (writing virtual-models is intent);
	// absent entirely means off.
	Enabled bool
	// VirtualModels maps alias -> config. Slice order inside Targets is
	// the fallback priority.
	VirtualModels map[string]*VirtualModel
}

// VirtualModel is one routable alias ("smart/<alias>").
type VirtualModel struct {
	Alias       string
	DisplayName string
	Enabled     bool
	Targets     []RouteTarget
}

// RouteTarget is one fallback step: the real published model id
// ("<instance>/<upstream-model>" or a native provider model) and an
// optional reasoning override written into the forwarded body.
type RouteTarget struct {
	Model     string
	Reasoning string
	Enabled   bool
}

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
	Targets          []rawRouteTarget `yaml:"targets"`
}

type rawRouteTarget struct {
	Model     string `yaml:"model"`
	Reasoning string `yaml:"reasoning"`
	Enabled   *bool  `yaml:"enabled"`
}

// hasEntries reports whether any virtual model is defined (raw or merged).
func (r rawRouting) hasEntries() bool {
	return len(r.VirtualModels) > 0 || len(r.VirtualSnake) > 0
}

// buildRouting merges the raw YAML forms (kebab wins over snake on the
// same alias), applies defaults and validates. Validation failures reject
// the whole config document; duplicates degrade to warnings.
func buildRouting(r rawRouting, cfg *Config) (Routing, []Issue, error) {
	out := Routing{VirtualModels: map[string]*VirtualModel{}}
	var issues []Issue

	merged := map[string]rawVirtualModel{}
	for alias, vm := range r.VirtualSnake {
		merged[alias] = vm
	}
	for alias, vm := range r.VirtualModels {
		merged[alias] = vm // kebab-case wins
	}
	if len(merged) == 0 && !r.hasEntries() {
		return out, issues, nil
	}

	// Enabled defaults to true when the section exists; routing.enabled
	// alone (no models) also turns it on but routes nothing.
	out.Enabled = true
	if r.Enabled != nil {
		out.Enabled = *r.Enabled
	}

	for rawAlias, vm := range merged {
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
		displayName := vm.DisplayName
		if displayName == "" {
			displayName = vm.DisplayNameSnake
		}
		displayName = strings.TrimSpace(displayName)
		enabled := true
		if vm.Enabled != nil {
			enabled = *vm.Enabled
		}
		v := &VirtualModel{Alias: alias, DisplayName: displayName, Enabled: enabled}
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
			reasoning := strings.TrimSpace(rt.Reasoning)
			if reasoning != "" && (len(reasoning) > 32 || strings.ContainsAny(reasoning, " \t\r\n")) {
				return Routing{}, nil, fmt.Errorf("%s: invalid reasoning level %q", tfield, reasoning)
			}
			target := RouteTarget{Model: model, Reasoning: reasoning, Enabled: true}
			if rt.Enabled != nil {
				target.Enabled = *rt.Enabled
			}
			if _, dup := seenTargets[model]; dup {
				issues = append(issues, Issue{
					Field:   tfield,
					Message: fmt.Sprintf("duplicate target model %q — keeping first entry only", model),
				})
				continue
			}
			seenTargets[model] = struct{}{}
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
