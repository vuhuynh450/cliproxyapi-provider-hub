package config

import (
	"fmt"
	"strings"
)

// SmartModelPrefix namespaces virtual model aliases. The public model ID
// published on every instance credential is the canonical "smart/<alias>"
// (instance-independent); the router resolves it without an instance
// prefix. Instance-qualified "<inst>/smart/<alias>" ids are not virtual —
// they are treated as ordinary model ids.
const SmartModelPrefix = "smart/"

// Context policies accepted on a virtual-model alias (Adaptive Context
// Routing). The empty policy is the legacy default: no context gating and
// no metadata advertisement — pre-policy aliases behave exactly as before.
const (
	ContextPolicyLegacy   = ""
	ContextPolicySafe     = "safe"
	ContextPolicyAdaptive = "adaptive"
	ContextPolicyCustom   = "custom"
)

// Reasoning modes accepted on a virtual-model alias
// (SMART_ROUTING_REASONING_PROMPT.md §4). "" means unset: the effective
// mode is then derived — "legacy" when any enabled target carries a
// per-target reasoning override (pre-feature configs keep their exact
// behavior), "auto" otherwise.
const (
	ReasoningModeUnset = ""
	ReasoningModeAuto  = "auto"
	ReasoningModeFixed = "fixed"
	// ReasoningModeLegacy is never accepted as input: it is the derived
	// compatibility mode for configs that predate reasoning_mode.
	ReasoningModeLegacy = "legacy"
)

// EffectiveReasoningMode resolves the alias's reasoning mode: explicit
// auto/fixed win; an unset mode with at least one reasoning override on
// any target (enabled or not — the override exists in the document and
// would silently change meaning) degrades to legacy; otherwise auto.
func EffectiveReasoningMode(vm *VirtualModel) string {
	if vm == nil {
		return ReasoningModeAuto
	}
	if vm.ReasoningMode == ReasoningModeAuto || vm.ReasoningMode == ReasoningModeFixed {
		return vm.ReasoningMode
	}
	for _, t := range vm.Targets {
		if strings.TrimSpace(t.Reasoning) != "" {
			return ReasoningModeLegacy
		}
	}
	return ReasoningModeAuto
}

// Routing is the smart-routing section of the config document:
//
//	routing:
//	  enabled: true
//	  virtual-models:
//	    coding-auto:
//	      display-name: "Coding Auto"
//	      enabled: true
//	      reasoning-mode: "auto"      # "auto" | "fixed"; unset derives
//	      # fixed-effort: "high"      # required when reasoning-mode=fixed
//	      targets:
//	        - {model: "provider-b/m1", reasoning: "low"}
//	        - {model: "ollama-cloud/m2", reasoning: "max"}
//	        - {model: "m3", provider: "provider-hub"}
//
// Per-target reasoning overrides only take effect in the derived legacy
// mode (unset reasoning-mode + at least one override present); under
// auto/fixed they are inert and surface as warnings.
type Routing struct {
	// Enabled gates the whole feature. When the routing: section is
	// present it defaults to true (writing virtual-models is intent);
	// absent entirely means off.
	Enabled bool `json:"enabled"`
	// Independent is the P02 experimental flag: when true the plugin
	// mints a single plugin-owned routing record
	// (provider-hub.routing.json, kind="routing") that becomes the sole
	// publisher/executor-owner of smart/* — custom credentials stop
	// publishing aliases and may not execute them. Default OFF preserves
	// the v0.9.1 per-instance publish.
	//
	// Deployment-level: settable ONLY via the base YAML `routing:`
	// section. The overlay spec never persists it (stripped at the
	// persist boundary) and mergeOverlay always restores the base value,
	// so UI mutations can neither pin it ON nor silently clear it
	// (P05-FIX2). SpecOf still emits it because routingFingerprint
	// hashes SpecOf output — an independent toggle must change the
	// fingerprint or the catalog republish is skipped.
	Independent bool `json:"independent,omitempty"`
	// VirtualModels maps alias -> config. Slice order inside Targets is
	// the fallback priority.
	VirtualModels map[string]*VirtualModel `json:"virtual_models,omitempty"`
}

// VirtualModel is one routable alias ("smart/<alias>").
//
// ContextPolicy selects the context-gating behavior for the alias
// (ContextPolicy* constants; "" = legacy, no gate). ContextWindow is only
// meaningful under ContextPolicyCustom — it names the user-declared
// window the gate enforces. OutputBudget is the default output budget
// used when the client body does not declare one (allowed on every
// policy; > 0 when set, required on custom).
type VirtualModel struct {
	Alias         string `json:"alias"`
	DisplayName   string `json:"display_name,omitempty"`
	ContextPolicy string `json:"context_policy,omitempty"`
	ContextWindow int64  `json:"context_window,omitempty"`
	OutputBudget  int64  `json:"output_budget,omitempty"`
	// ReasoningMode selects how client reasoning effort is handled:
	// "auto" passes a validated client level through to every target,
	// "fixed" forces FixedEffort, "" derives legacy/auto (see
	// EffectiveReasoningMode).
	ReasoningMode string `json:"reasoning_mode,omitempty"`
	// FixedEffort is the single published+enforced effort level under
	// ReasoningModeFixed; invalid on every other mode.
	FixedEffort string        `json:"fixed_effort,omitempty"`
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
	// ContextWindow and MaxOutput are optional metadata overrides the
	// resolver picks up when upstream/discovery metadata is missing or
	// wrong (0 = no override).
	ContextWindow int64 `json:"context_window,omitempty"`
	MaxOutput     int64 `json:"max_output,omitempty"`
	Enabled       bool  `json:"enabled"`
}

// RoutingSpec is the transport-neutral routing declaration: the shape the
// management API accepts and the overlay persists (snake_case JSON).
// Enabled is a pointer so "absent" (default-on semantics inside a
// routing: section) is distinguishable from an explicit false.
type RoutingSpec struct {
	Enabled *bool `json:"enabled,omitempty"`
	// Independent is honored on the base-YAML parse path
	// (routingSpecFromRaw) and in SpecOf output for fingerprinting, but
	// the overlay never persists it: persistRoutingSpec strips the key
	// and mergeOverlay restores the base value (P05-FIX2).
	Independent   *bool                       `json:"independent,omitempty"`
	VirtualModels map[string]VirtualModelSpec `json:"virtual_models,omitempty"`
}

// VirtualModelSpec declares one alias inside a RoutingSpec.
type VirtualModelSpec struct {
	DisplayName   string `json:"display_name,omitempty"`
	ContextPolicy string `json:"context_policy,omitempty"`
	ContextWindow int64  `json:"context_window,omitempty"`
	OutputBudget  int64  `json:"output_budget,omitempty"`
	ReasoningMode string `json:"reasoning_mode,omitempty"`
	FixedEffort   string `json:"fixed_effort,omitempty"`
	Disabled      bool   `json:"disabled,omitempty"`

	Targets []RouteTargetSpec `json:"targets"`
}

// RouteTargetSpec declares one target inside a VirtualModelSpec.
type RouteTargetSpec struct {
	Model         string `json:"model"`
	Provider      string `json:"provider,omitempty"`
	Reasoning     string `json:"reasoning,omitempty"`
	ContextWindow int64  `json:"context_window,omitempty"`
	MaxOutput     int64  `json:"max_output,omitempty"`
	Disabled      bool   `json:"disabled,omitempty"`
}

// SpecOf renders the declarative spec for a built Routing. Two consumers
// with different contracts share this renderer:
//
//   - syncworker.routingFingerprint hashes the marshaled spec — the
//     output MUST reflect every publish-relevant field, including
//     Independent (an independent toggle changes what custom credentials
//     publish, so it must force a republish).
//   - Service.persistRoutingSpec strips Independent before writing the
//     overlay: the flag is deployment-level (base YAML only) and must
//     never be persisted into the UI-managed spec (P05-FIX2).
func SpecOf(r Routing) *RoutingSpec {
	if len(r.VirtualModels) == 0 && !r.Enabled {
		return nil
	}
	spec := &RoutingSpec{Enabled: boolPtr(r.Enabled)}
	// Independent is emitted only when true: false is the default and an
	// absent key round-trips to the same built value, keeping spec
	// documents free of noise for pre-P02 configs. Emission here serves
	// the fingerprint consumer; the overlay write path removes the key.
	if r.Independent {
		spec.Independent = boolPtr(true)
	}
	if len(r.VirtualModels) > 0 {
		spec.VirtualModels = map[string]VirtualModelSpec{}
	}
	for alias, vm := range r.VirtualModels {
		if vm == nil {
			continue
		}
		vs := VirtualModelSpec{
			DisplayName:   vm.DisplayName,
			ContextPolicy: vm.ContextPolicy,
			ContextWindow: vm.ContextWindow,
			OutputBudget:  vm.OutputBudget,
			ReasoningMode: vm.ReasoningMode,
			FixedEffort:   vm.FixedEffort,
			Disabled:      !vm.Enabled,
		}
		for _, t := range vm.Targets {
			vs.Targets = append(vs.Targets, RouteTargetSpec{
				Model: t.Model, Provider: t.Provider,
				Reasoning:     t.Reasoning,
				ContextWindow: t.ContextWindow, MaxOutput: t.MaxOutput,
				Disabled: !t.Enabled,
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
	Independent   *bool                      `yaml:"independent"`
	VirtualModels map[string]rawVirtualModel `yaml:"virtual-models"`
	VirtualSnake  map[string]rawVirtualModel `yaml:"virtual_models"`
}

type rawVirtualModel struct {
	DisplayName        string           `yaml:"display-name"`
	DisplayNameSnake   string           `yaml:"display_name"`
	ContextPolicy      string           `yaml:"context-policy"`
	ContextPolicySnake string           `yaml:"context_policy"`
	ContextWindow      *int64           `yaml:"context-window"`
	ContextWindowSnake *int64           `yaml:"context_window"`
	OutputBudget       *int64           `yaml:"output-budget"`
	OutputBudgetSnake  *int64           `yaml:"output_budget"`
	ReasoningMode      string           `yaml:"reasoning-mode"`
	ReasoningModeSnake string           `yaml:"reasoning_mode"`
	FixedEffort        string           `yaml:"fixed-effort"`
	FixedEffortSnake   string           `yaml:"fixed_effort"`
	Enabled            *bool            `yaml:"enabled"`
	Disabled           *bool            `yaml:"disabled"`
	Targets            []rawRouteTarget `yaml:"targets"`
}

type rawRouteTarget struct {
	Model              string `yaml:"model"`
	Provider           string `yaml:"provider"`
	Reasoning          string `yaml:"reasoning"`
	ContextWindow      *int64 `yaml:"context-window"`
	ContextWindowSnake *int64 `yaml:"context_window"`
	MaxOutput          *int64 `yaml:"max-output"`
	MaxOutputSnake     *int64 `yaml:"max_output"`
	Enabled            *bool  `yaml:"enabled"`
	Disabled           *bool  `yaml:"disabled"`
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
	if len(merged) == 0 && !r.hasEntries() && r.Independent == nil {
		return nil
	}
	spec := &RoutingSpec{Enabled: r.Enabled, Independent: r.Independent, VirtualModels: map[string]VirtualModelSpec{}}
	for alias, vm := range merged {
		vs := VirtualModelSpec{
			DisplayName:   vm.DisplayName,
			ContextPolicy: vm.ContextPolicy,
			ContextWindow: firstInt64(vm.ContextWindow, vm.ContextWindowSnake),
			OutputBudget:  firstInt64(vm.OutputBudget, vm.OutputBudgetSnake),
		}
		if vs.DisplayName == "" {
			vs.DisplayName = vm.DisplayNameSnake
		}
		if vs.ContextPolicy == "" {
			vs.ContextPolicy = vm.ContextPolicySnake
		}
		vs.ReasoningMode = vm.ReasoningMode
		if vs.ReasoningMode == "" {
			vs.ReasoningMode = vm.ReasoningModeSnake
		}
		vs.FixedEffort = vm.FixedEffort
		if vs.FixedEffort == "" {
			vs.FixedEffort = vm.FixedEffortSnake
		}
		if vm.Enabled != nil {
			vs.Disabled = !*vm.Enabled
		}
		if vm.Disabled != nil && *vm.Disabled {
			vs.Disabled = true
		}
		for _, rt := range vm.Targets {
			ts := RouteTargetSpec{
				Model: rt.Model, Provider: rt.Provider, Reasoning: rt.Reasoning,
				ContextWindow: firstInt64(rt.ContextWindow, rt.ContextWindowSnake),
				MaxOutput:     firstInt64(rt.MaxOutput, rt.MaxOutputSnake),
			}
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

// firstInt64 returns *a when set, else *b, else 0 — the kebab-case field
// is listed first so it wins over the snake_case alias like the rest of
// the raw-fold logic.
func firstInt64(a, b *int64) int64 {
	if a != nil {
		return *a
	}
	if b != nil {
		return *b
	}
	return 0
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
	out.Independent = spec.Independent != nil && *spec.Independent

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
		// publishes: the canonical "smart/<alias>" lookup could launder
		// a real model named identically — refuse the ambiguity.
		for id, inst := range cfg.Instances {
			for _, m := range inst.Models {
				if m == alias {
					return Routing{}, nil, fmt.Errorf("%s: alias collides with instance %s upstream model %q", field, id, m)
				}
			}
		}
		displayName := strings.TrimSpace(vm.DisplayName)
		// Context-policy contract (Adaptive Context Routing):
		//   ""       legacy — no gate; both override fields must stay 0.
		//   safe     eligibility: payload <= min context of the chain.
		//   adaptive per-target eligibility; output_budget may pre-declare
		//            the default client-side output budget.
		//   custom   user-set context_window + output_budget (window >=
		//            budget); context_window on any other policy is an
		//            error since it would silently mis-advertise.
		policy := strings.TrimSpace(vm.ContextPolicy)
		switch policy {
		case ContextPolicyLegacy, ContextPolicySafe, ContextPolicyAdaptive, ContextPolicyCustom:
		default:
			return Routing{}, nil, fmt.Errorf("%s: invalid context_policy %q (want %q, %q or %q)",
				field, vm.ContextPolicy, ContextPolicySafe, ContextPolicyAdaptive, ContextPolicyCustom)
		}
		if vm.ContextWindow < 0 {
			return Routing{}, nil, fmt.Errorf("%s: context_window must not be negative", field)
		}
		if vm.OutputBudget < 0 {
			return Routing{}, nil, fmt.Errorf("%s: output_budget must not be negative", field)
		}
		if vm.ContextWindow > 0 && policy != ContextPolicyCustom {
			return Routing{}, nil, fmt.Errorf("%s: context_window requires context_policy %q", field, ContextPolicyCustom)
		}
		if policy == ContextPolicyCustom {
			if vm.ContextWindow <= 0 {
				return Routing{}, nil, fmt.Errorf("%s: context_policy %q requires context_window > 0", field, ContextPolicyCustom)
			}
			if vm.OutputBudget <= 0 {
				return Routing{}, nil, fmt.Errorf("%s: context_policy %q requires output_budget > 0", field, ContextPolicyCustom)
			}
			if vm.ContextWindow < vm.OutputBudget {
				return Routing{}, nil, fmt.Errorf("%s: context_window must be >= output_budget", field)
			}
		}
		// Reasoning-mode contract (intersection-aware effort routing):
		//   ""      derived — legacy when any target carries a reasoning
		//           override, auto otherwise.
		//   auto    validated client level passes through to every target;
		//           per-target overrides are inert (warned, not erased).
		//   fixed   fixed_effort is the only published/applied level.
		mode := strings.TrimSpace(vm.ReasoningMode)
		switch mode {
		case ReasoningModeUnset, ReasoningModeAuto, ReasoningModeFixed:
		default:
			return Routing{}, nil, fmt.Errorf("%s: invalid reasoning_mode %q (want %q or %q)",
				field, vm.ReasoningMode, ReasoningModeAuto, ReasoningModeFixed)
		}
		fixedEffort := strings.TrimSpace(vm.FixedEffort)
		if fixedEffort != "" {
			if len(fixedEffort) > 32 || strings.ContainsAny(fixedEffort, " \t\r\n") {
				return Routing{}, nil, fmt.Errorf("%s: invalid fixed_effort %q", field, fixedEffort)
			}
			if mode != ReasoningModeFixed {
				return Routing{}, nil, fmt.Errorf("%s: fixed_effort requires reasoning_mode %q", field, ReasoningModeFixed)
			}
		}
		if mode == ReasoningModeFixed && fixedEffort == "" {
			return Routing{}, nil, fmt.Errorf("%s: reasoning_mode %q requires fixed_effort", field, ReasoningModeFixed)
		}
		v := &VirtualModel{
			Alias:         alias,
			DisplayName:   displayName,
			ContextPolicy: policy,
			ContextWindow: vm.ContextWindow,
			OutputBudget:  vm.OutputBudget,
			ReasoningMode: mode,
			FixedEffort:   strings.ToLower(fixedEffort),
			Enabled:       !vm.Disabled,
		}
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
			// REAL model id — never another virtual alias. The canonical
			// form is "smart/<alias>"; "<instance>/smart/<alias>"-shaped
			// ids are rejected too so a stale config can never embed an
			// old qualified virtual id.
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
			if rt.ContextWindow < 0 {
				return Routing{}, nil, fmt.Errorf("%s: context_window must not be negative", tfield)
			}
			if rt.MaxOutput < 0 {
				return Routing{}, nil, fmt.Errorf("%s: max_output must not be negative", tfield)
			}
			target := RouteTarget{
				Model: model, Provider: provider, Reasoning: reasoning,
				ContextWindow: rt.ContextWindow, MaxOutput: rt.MaxOutput,
				Enabled: !rt.Disabled,
			}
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
		// In auto/fixed mode the per-target overrides are inert: kept in
		// the document (never rewritten silently) but surfaced as a
		// warning so the conflict must be resolved deliberately.
		if mode != ReasoningModeUnset {
			for i, t := range v.Targets {
				if strings.TrimSpace(t.Reasoning) != "" {
					issues = append(issues, Issue{
						Field:   fmt.Sprintf("%s.targets[%d]", field, i),
						Message: fmt.Sprintf("reasoning override %q is inert under reasoning_mode %q — remove it or unset the mode", t.Reasoning, mode),
					})
				}
			}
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

// RoutingActive reports whether smart routing can actually serve: the
// section is enabled AND at least one alias is enabled. P02 uses it to
// decide when the routing record is the single owner of smart/*.
func (r Routing) Active() bool {
	if !r.Enabled {
		return false
	}
	for _, vm := range r.VirtualModels {
		if vm != nil && vm.Enabled {
			return true
		}
	}
	return false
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

// VirtualModelCanonicalID is the instance-independent public id of an
// alias ("smart/<alias>"): every enabled instance's auth registers the
// same identity, so callers address the alias without naming a backend.
func VirtualModelCanonicalID(alias string) string {
	return SmartModelPrefix + alias
}
