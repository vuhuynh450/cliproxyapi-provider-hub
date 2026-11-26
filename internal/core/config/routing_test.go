package config

import (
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
