package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func validYAML() string {
	return `enabled: true
priority: 10
instances:
  ollama-cloud:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["oc-key-1", "oc-key-2"]
    models: ["m1", "m2"]
  provider-b:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9902"
    allow-private-upstream: true
    keys: ["pb-key-1"]
    models: ["m1"]
`
}

func TestParseValid(t *testing.T) {
	cfg, issues, err := Parse([]byte(validYAML()))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %+v", issues)
	}
	if !cfg.Enabled || cfg.Priority != 10 {
		t.Fatalf("enabled/priority = %v/%d", cfg.Enabled, cfg.Priority)
	}
	inst := cfg.Instances["ollama-cloud"]
	if inst == nil {
		t.Fatal("ollama-cloud missing")
	}
	if inst.BaseURL != "http://127.0.0.1:9901" {
		t.Fatalf("base-url = %q", inst.BaseURL)
	}
	if len(inst.Keys) != 2 || len(inst.Models) != 2 {
		t.Fatalf("keys/models = %v/%v", inst.Keys, inst.Models)
	}
	if _, ok := inst.KeySet["oc-key-1"]; !ok {
		t.Fatal("KeySet missing oc-key-1")
	}
}

func TestParseEmpty(t *testing.T) {
	for _, doc := range []string{"", "  \n", "enabled: true\n"} {
		cfg, _, err := Parse([]byte(doc))
		if err != nil {
			t.Fatalf("Parse(%q): %v", doc, err)
		}
		if len(cfg.Instances) != 0 {
			t.Fatalf("Parse(%q): instances = %v", doc, cfg.Instances)
		}
	}
}

func TestParseSnakeCaseBaseURL(t *testing.T) {
	doc := `instances:
  inst:
    base_url: "https://example.com:1234/path/"
    allow_private_upstream: true
    keys: ["k"]
    models: ["m"]
`
	cfg, _, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := cfg.Instances["inst"].BaseURL; got != "https://example.com:1234/path" {
		t.Fatalf("base_url normalized = %q", got)
	}
}

func TestParseDefaultAdapter(t *testing.T) {
	doc := `instances:
  inst:
    base-url: "https://x"
    keys: ["k"]
    models: ["m"]
`
	cfg, _, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Instances["inst"].Adapter != AdapterOpenAICompat {
		t.Fatalf("adapter = %q", cfg.Instances["inst"].Adapter)
	}
}

func TestParseHubAdapterOverride(t *testing.T) {
	doc := `instances:
  a:
    adapter: openai-chat
    hub-adapter: ollamacloud
    base-url: "https://x"
    keys: ["k"]
`
	cfg, _, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Instances["a"].Adapter != AdapterOllamaCloud {
		t.Fatalf("hub-adapter override = %q", cfg.Instances["a"].Adapter)
	}
	// snake_case variant.
	doc = strings.Replace(doc, "hub-adapter", "hub_adapter", 1)
	cfg, _, err = Parse([]byte(doc))
	if err != nil || cfg.Instances["a"].Adapter != AdapterOllamaCloud {
		t.Fatalf("hub_adapter = %q, err=%v", cfg.Instances["a"].Adapter, err)
	}
}

func TestParseOllamaCloudDefaultBaseURL(t *testing.T) {
	doc := `instances:
  a:
    adapter: ollamacloud
    keys: ["k"]
`
	cfg, _, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := cfg.Instances["a"].BaseURL; got != "https://ollama.com" {
		t.Fatalf("default base-url = %q", got)
	}
	// Other adapters still require an explicit base-url.
	doc = `instances:
  b:
    adapter: openai-compat
    keys: ["k"]
`
	if _, _, err := Parse([]byte(doc)); err == nil {
		t.Fatal("openai-compat accepted without base-url")
	}
}

func TestParseInvalid(t *testing.T) {
	cases := map[string]string{
		"bad yaml":         "instances: [unclosed",
		"explicit empty":   "instances: {}\n",
		"bad instance id":  "instances:\n  'bad/id':\n    base-url: http://x\n    keys: [k]\n    models: [m]\n",
		"unknown adapter":  "instances:\n  a:\n    adapter: grpc\n    base-url: http://x\n    keys: [k]\n    models: [m]\n",
		"missing base-url": "instances:\n  a:\n    keys: [k]\n    models: [m]\n",
		"bad scheme":       "instances:\n  a:\n    base-url: 'ftp://x'\n    keys: [k]\n    models: [m]\n",
		"creds in url":     "instances:\n  a:\n    base-url: 'http://u:p@x'\n    keys: [k]\n    models: [m]\n",
		"query in url":     "instances:\n  a:\n    base-url: 'http://x?y=1'\n    keys: [k]\n    models: [m]\n",
		"model with slash": "instances:\n  a:\n    base-url: https://x\n    keys: [k]\n    models: ['a/b']\n",
		"model with space": "instances:\n  a:\n    base-url: https://x\n    keys: [k]\n    models: ['a b']\n",
		"key with newline": "instances:\n  a:\n    base-url: https://x\n    keys: [\"k\\nx\"]\n    models: [m]\n",
		"id with slash":    "instances:\n  'a/b':\n    base-url: https://x\n    keys: [k]\n",
		"id with space":    "instances:\n  'a b':\n    base-url: https://x\n    keys: [k]\n",
		"id with @":        "instances:\n  'a@b':\n    base-url: https://x\n    keys: [k]\n",
		"id dotdot":        "instances:\n  '..':\n    base-url: https://x\n    keys: [k]\n",
		"id all punct":     "instances:\n  '._-':\n    base-url: https://x\n    keys: [k]\n",
	}
	for name, doc := range cases {
		if _, _, err := Parse([]byte(doc)); err == nil {
			t.Fatalf("%s: expected error, got none", name)
		}
	}
}

func TestParseIssues(t *testing.T) {
	doc := `bogus: 1
instances:
  a:
    base-url: https://x
`
	_, issues, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	fields := map[string]bool{}
	for _, i := range issues {
		fields[i.Field] = true
	}
	for _, want := range []string{"bogus", "instances.a.keys", "instances.a.models"} {
		if !fields[want] {
			t.Fatalf("missing issue %q in %+v", want, issues)
		}
	}
}

func TestParseDedupKeys(t *testing.T) {
	doc := `instances:
  a:
    base-url: https://x
    keys: ["k", "k", " k "]
    models: [m]
`
	cfg, _, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if n := len(cfg.Instances["a"].Keys); n != 1 {
		t.Fatalf("dedup keys = %d, want 1", n)
	}
}

// TestIssueLevel: expected behaviors are classified "info" (and carry the
// field in JSON); real config gaps stay default warn, which omits the
// field entirely so the wire shape is unchanged for existing issues.
func TestIssueLevel(t *testing.T) {
	// private base-url → no DNS/SSRF noise in these assertions.
	spec := Spec{
		ID: "x", Adapter: AdapterOllamaCloud,
		BaseURL: "http://127.0.0.1:9901", AllowPrivateUpstream: true,
		Keys: []string{"k"},
	}
	_, issues, err := BuildInstance(spec, false)
	if err != nil {
		t.Fatalf("BuildInstance: %v", err)
	}
	var modelsIssue *Issue
	for i := range issues {
		if issues[i].Field == "instances.x.models" {
			modelsIssue = &issues[i]
		}
	}
	if modelsIssue == nil || modelsIssue.Level != IssueLevelInfo {
		t.Fatalf("no-models issue = %+v (want level info)", modelsIssue)
	}
	raw, err := json.Marshal(modelsIssue)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"level":"info"`) {
		t.Fatalf("info issue marshals without level: %s", raw)
	}

	// A warn issue keeps the zero level — the field must not appear.
	spec.Models = []string{"m"}
	spec.Keys = nil
	_, issues, err = BuildInstance(spec, false)
	if err != nil {
		t.Fatalf("BuildInstance: %v", err)
	}
	var keysIssue *Issue
	for i := range issues {
		if issues[i].Field == "instances.x.keys" {
			keysIssue = &issues[i]
		}
	}
	if keysIssue == nil || keysIssue.Level != "" {
		t.Fatalf("no-keys issue = %+v (want default warn, empty level)", keysIssue)
	}
	raw, _ = json.Marshal(keysIssue)
	if strings.Contains(string(raw), "level") {
		t.Fatalf("warn issue leaks level field: %s", raw)
	}

	// The refresh-interval clamp note is informational too.
	spec.Keys = []string{"k"}
	spec.RefreshInterval = "10s" // below RefreshIntervalMin → clamps
	_, issues, err = BuildInstance(spec, false)
	if err != nil {
		t.Fatalf("BuildInstance: %v", err)
	}
	var clampIssue *Issue
	for i := range issues {
		if issues[i].Field == "instances.x.refresh-interval" {
			clampIssue = &issues[i]
		}
	}
	if clampIssue == nil || clampIssue.Level != IssueLevelInfo {
		t.Fatalf("clamp issue = %+v (want level info)", clampIssue)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://x/":      "http://x",
		"x:8080/v1/":     "http://x:8080/v1",
		"https://x/api/": "https://x/api",
	} {
		got, err := NormalizeBaseURL(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeBaseURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeBaseURL("   "); err == nil {
		t.Fatal("empty base-url accepted")
	}
	if !strings.Contains("http://x", "://") {
		t.Fatal("sanity")
	}
}
