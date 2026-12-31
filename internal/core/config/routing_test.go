package config

import (
	"encoding/json"
	"strings"
	"testing"
)

const routingBase = `
enabled: true
instances:
  prov-a:
    adapter: openai-chat
    base-url: http://127.0.0.1:9901
    allow-private-upstream: true
    keys: [k1]
    models: [m1]
  prov-b:
    adapter: openai-chat
    base-url: http://127.0.0.1:9902
    allow-private-upstream: true
    keys: [k2]
    models: [m2]
`

func TestRoutingAbsent(t *testing.T) {
	cfg, _, err := Parse([]byte(routingBase))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Routing.Enabled {
		t.Fatalf("routing should default to disabled when section absent")
	}
	if len(cfg.Routing.VirtualModels) != 0 {
		t.Fatalf("unexpected virtual models: %v", cfg.Routing.VirtualModels)
	}
}

func TestRoutingParses(t *testing.T) {
	doc := routingBase + `routing:
  virtual-models:
    coding-auto:
      display-name: "Coding Auto"
      targets:
        - {model: "prov-b/m2", reasoning: "low"}
        - {model: "prov-a/m1"}
    fast:
      enabled: false
      targets:
        - model: "prov-a/m1"
`
	cfg, issues, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	rt := cfg.Routing
	if !rt.Enabled {
		t.Fatalf("routing present should default enabled=true")
	}
	vm := rt.VirtualModels["coding-auto"]
	if vm == nil || !vm.Enabled {
		t.Fatalf("coding-auto missing/disabled: %+v", rt.VirtualModels)
	}
	if vm.DisplayName != "Coding Auto" {
		t.Fatalf("display-name: %q", vm.DisplayName)
	}
	if len(vm.Targets) != 2 || vm.Targets[0].Model != "prov-b/m2" || vm.Targets[0].Reasoning != "low" ||
		vm.Targets[1].Model != "prov-a/m1" || !vm.Targets[1].Enabled {
		t.Fatalf("targets: %+v", vm.Targets)
	}
	if fast := rt.VirtualModels["fast"]; fast == nil || fast.Enabled {
		t.Fatalf("fast should be present and disabled")
	}
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %+v", issues)
	}
}

func TestRoutingEnabledFlag(t *testing.T) {
	doc := routingBase + `routing:
  enabled: false
  virtual-models:
    x: {targets: [{model: "prov-a/m1"}]}
`
	cfg, _, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Routing.Enabled {
		t.Fatalf("routing.enabled=false must win over section presence")
	}
	if _, ok := cfg.Routing.EnabledAliases()["x"]; !ok {
		t.Fatalf("alias x should still be listed as enabled model (routing gate is separate)")
	}
}

func TestRoutingRejects(t *testing.T) {
	cases := map[string]string{
		"empty targets": `routing:
  virtual-models:
    a: {targets: []}
`,
		"empty model": `routing:
  virtual-models:
    a: {targets: [{reasoning: "low"}]}
`,
		"nested smart target": `routing:
  virtual-models:
    a: {targets: [{model: "prov-a/smart/b"}]}
`,
		"smart-prefixed target": `routing:
  virtual-models:
    a: {targets: [{model: "smart/b"}]}
`,
		"alias/instance collision": `routing:
  virtual-models:
    prov-a: {targets: [{model: "prov-b/m2"}]}
`,
		"alias/upstream-model collision": `routing:
  virtual-models:
    m1: {targets: [{model: "prov-b/m2"}]}
`,
		"bad alias charset": `routing:
  virtual-models:
    "a/b": {targets: [{model: "prov-a/m1"}]}
`,
		"bad reasoning": `routing:
  virtual-models:
    a: {targets: [{model: "prov-a/m1", reasoning: "way too long reasoning level name"}]}
`,
	}
	for name, routing := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := Parse([]byte(routingBase + routing))
			if err == nil {
				t.Fatalf("expected rejection")
			}
			if !strings.Contains(err.Error(), "routing") {
				t.Fatalf("error should name the routing field: %v", err)
			}
		})
	}
}

func TestRoutingDuplicateTargetWarns(t *testing.T) {
	doc := routingBase + `routing:
  virtual-models:
    a:
      targets:
        - {model: "prov-a/m1"}
        - {model: "prov-a/m1", reasoning: "high"}
`
	cfg, issues, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfg.Routing.VirtualModels["a"].Targets) != 1 {
		t.Fatalf("duplicate target should be dropped: %+v", cfg.Routing.VirtualModels["a"].Targets)
	}
	found := false
	for _, i := range issues {
		if strings.Contains(i.Message, "duplicate target") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected duplicate-target issue: %+v", issues)
	}
}

func TestRoutingTargetProvider(t *testing.T) {
	doc := routingBase + `routing:
  virtual-models:
    a:
      targets:
        - {model: "prov-b/m2", provider: "xai"}
        - {model: "prov-b/m2", provider: "grok"}
        - {model: "prov-a/m1"}
`
	cfg, issues, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	ts := cfg.Routing.VirtualModels["a"].Targets
	if len(ts) != 3 || ts[0].Provider != "xai" || ts[1].Provider != "grok" || ts[2].Provider != "" {
		t.Fatalf("providers: %+v", ts)
	}
	// Same model under two providers is NOT a duplicate (different
	// cooldown keys); an exact repeat still is.
	for _, i := range issues {
		if strings.Contains(i.Message, "duplicate target") {
			t.Fatalf("provider-distinct targets must not dedup: %+v", issues)
		}
	}
}

func TestRoutingTargetProviderRejects(t *testing.T) {
	cases := map[string]string{
		"bad provider charset": `routing:
  virtual-models:
    a: {targets: [{model: "prov-a/m1", provider: "not ok!"}]}
`,
		"provider smart": `routing:
  virtual-models:
    a: {targets: [{model: "prov-a/m1", provider: "smart"}]}
`,
	}
	for name, routing := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := Parse([]byte(routingBase + routing)); err == nil {
				t.Fatalf("expected rejection")
			}
		})
	}
	// Same model + same provider twice dedups on the cooldown key.
	doc := routingBase + `routing:
  virtual-models:
    a:
      targets:
        - {model: "prov-b/m2", provider: "xai"}
        - {model: "prov-b/m2", provider: "xai"}
`
	cfg, issues, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfg.Routing.VirtualModels["a"].Targets) != 1 {
		t.Fatalf("exact provider+model duplicate should drop: %+v", cfg.Routing.VirtualModels["a"].Targets)
	}
	found := false
	for _, i := range issues {
		if strings.Contains(i.Message, "duplicate target") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected duplicate issue: %+v", issues)
	}
}

func TestRoutingSpecRoundTrip(t *testing.T) {
	// Spec -> BuildRouting -> SpecOf preserves the declaration (overlay
	// persistence shape).
	spec := &RoutingSpec{
		VirtualModels: map[string]VirtualModelSpec{
			"a": {
				DisplayName: "A",
				Targets: []RouteTargetSpec{
					{Model: "prov-b/m2", Provider: "xai", Reasoning: "low"},
					{Model: "prov-a/m1", Disabled: true},
				},
			},
		},
	}
	cfg, _, err := Parse([]byte(routingBase))
	if err != nil {
		t.Fatalf("base parse: %v", err)
	}
	rt, iss, err := BuildRouting(spec, &cfg)
	if err != nil {
		t.Fatalf("BuildRouting: %v", err)
	}
	if len(iss) != 0 {
		t.Fatalf("issues: %+v", iss)
	}
	vm := rt.VirtualModels["a"]
	if !rt.Enabled || vm == nil || !vm.Enabled || len(vm.Targets) != 2 ||
		vm.Targets[0].Provider != "xai" || vm.Targets[1].Enabled {
		t.Fatalf("built routing: %+v", rt)
	}
	back := SpecOf(rt)
	if back == nil || back.Enabled == nil || !*back.Enabled {
		t.Fatalf("spec round-trip enabled: %+v", back)
	}
	vs := back.VirtualModels["a"]
	if vs.DisplayName != "A" || len(vs.Targets) != 2 ||
		vs.Targets[0].Provider != "xai" || vs.Targets[0].Reasoning != "low" ||
		!vs.Targets[1].Disabled {
		t.Fatalf("spec round-trip: %+v", vs)
	}
}

// TestRoutingSpecIndependentRoundTrip pins the fingerprint contract for
// routing.independent: SpecOf MUST keep emitting the flag —
// syncworker.routingFingerprint hashes SpecOf output, so dropping the key
// would make an independent toggle fingerprint-identical and skip the
// catalog republish that hands smart/* back to custom credentials (or
// takes it away under single-owner mode). The overlay WRITE path strips
// the key separately (Service.persistRoutingSpec) so the persisted spec
// never carries it — see TestMgmtOverlayRoutingIndependentBaseOnly.
func TestRoutingSpecIndependentRoundTrip(t *testing.T) {
	cfg, _, err := Parse([]byte(`enabled: true
instances:
  inst-a:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["ka-1"]
    models: ["m1"]
routing:
  enabled: true
  independent: true
  virtual-models:
    a:
      targets:
        - {model: "inst-a/m1"}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !cfg.Routing.Independent {
		t.Fatal("independent not parsed from base YAML")
	}
	spec := SpecOf(cfg.Routing)
	if spec == nil || spec.Independent == nil || !*spec.Independent {
		t.Fatalf("SpecOf must carry independent for fingerprint fidelity: %+v", spec)
	}
	raw, _ := json.Marshal(spec)
	if !strings.Contains(string(raw), `"independent":true`) {
		t.Fatalf("spec JSON missing independent: %s", raw)
	}
	// BuildRouting still honors the spec flag (the base-YAML parse path
	// feeds it through routingSpecFromRaw).
	rt, _, err := BuildRouting(spec, &cfg)
	if err != nil {
		t.Fatalf("BuildRouting: %v", err)
	}
	if !rt.Independent {
		t.Fatal("BuildRouting dropped independent")
	}
}
