package core

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// interceptService builds a service with one enabled instance ("cliproxy")
// and the given routing section, without going through YAML parsing.
func interceptService(t *testing.T, routing config.Routing) *Service {
	t.Helper()
	s := New(newFakeHost(t), "test", Options{Catalog: catalog.Static{}, SkipMint: true})
	s.snap.Store(&snapshot{Config: config.Config{
		Enabled: true,
		Instances: map[string]*config.Instance{
			"cliproxy": {
				ID:      "cliproxy",
				Adapter: "openai-chat",
				BaseURL: "http://127.0.0.1:9901",
				Keys:    []string{"k1"},
				Models:  []string{"m1"},
			},
		},
		Routing: routing,
	}})
	return s
}

// interceptRouting: an adaptive alias with SWE (262144/64000) + DeepSeek
// (1000000/393216) override targets, a custom alias, a legacy alias and a
// disabled alias. Adaptive advertises max context = 1M, min output = 64K.
func interceptRouting() config.Routing {
	return config.Routing{
		Enabled: true,
		VirtualModels: map[string]*config.VirtualModel{
			"vhcoding": {
				Alias: "vhcoding", Enabled: true, ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{
					{Model: "devin/swe-2-1", ContextWindow: 262144, MaxOutput: 64000, Enabled: true},
					{Model: "commandcode/deepseek/deepseek-v4.1-flash", ContextWindow: 1000000, MaxOutput: 393216, Enabled: true},
				},
			},
			"bigctx": {
				Alias: "bigctx", Enabled: true, ContextPolicy: config.ContextPolicyCustom,
				ContextWindow: 500000, OutputBudget: 32000,
				Targets: []config.RouteTarget{{Model: "acme/m1", Enabled: true}},
			},
			"legacy": {
				Alias: "legacy", Enabled: true, // empty policy = legacy
				Targets: []config.RouteTarget{{Model: "acme/m1", Enabled: true}},
			},
			"off": {
				Alias: "off", Enabled: false, ContextPolicy: config.ContextPolicyAdaptive,
				Targets: []config.RouteTarget{{Model: "acme/m1", Enabled: true}},
			},
		},
	}
}

// catalogEntries splits a list body back into the top-level envelope and
// the raw data[] entries for byte-level comparison.
func catalogEntries(t *testing.T, body []byte) (map[string]json.RawMessage, []json.RawMessage) {
	t.Helper()
	var env map[string]json.RawMessage
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("envelope unmarshal: %v", err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(env["data"], &entries); err != nil {
		t.Fatalf("data unmarshal: %v", err)
	}
	return env, entries
}

func mustNumber(t *testing.T, entry map[string]any, key string) float64 {
	t.Helper()
	v, ok := entry[key]
	if !ok {
		t.Fatalf("entry missing %q: %v", key, entry)
	}
	n, ok := v.(float64)
	if !ok {
		t.Fatalf("entry %q = %v, want number", key, v)
	}
	return n
}

// TestInterceptModelList covers the canonical-only contract: the
// canonical "smart/<alias>" entry of a policy alias is enriched in place;
// instance-qualified "<inst>/smart/<alias>" entries are ordinary foreign
// ids now (kept byte-identical, never hidden); a canonical entry of a
// policy-less alias and a disabled alias stay untouched; a foreign model
// stays byte-identical.
func TestInterceptModelList(t *testing.T) {
	s := interceptService(t, interceptRouting())
	foreign := `{"id":"foreign/model","object":"model","created":9,"owned_by":"other"}`
	qualified := `{"id":"cliproxy/smart/vhcoding","object":"model","created":2,"owned_by":"provider-hub"}`
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/vhcoding","object":"model","created":1,"owned_by":"provider-hub"},` +
		foreign + `,` +
		qualified + `,` +
		`{"id":"cliproxy/smart/legacy","object":"model","created":3,"owned_by":"provider-hub"},` +
		`{"id":"smart/legacy","object":"model","created":4,"owned_by":"provider-hub"},` +
		`{"id":"cliproxy/smart/off","object":"model","created":5,"owned_by":"provider-hub"}` +
		`]}`)

	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewritten body")
	}
	_, entries := catalogEntries(t, out)
	// Nothing is hidden anymore: only the canonical entry is rewritten.
	if len(entries) != 6 {
		t.Fatalf("entries = %d, want 6", len(entries))
	}

	// Canonical virtual id: adaptive => context = max chain (1M), output
	// = min known (64K); both targets support tools (spec), so parameters
	// and capabilities are advertised too.
	var virtual map[string]any
	if err := json.Unmarshal(entries[0], &virtual); err != nil {
		t.Fatalf("virtual entry unmarshal: %v", err)
	}
	if got := mustNumber(t, virtual, "context_window"); got != 1000000 {
		t.Fatalf("context_window = %v, want 1e6", got)
	}
	if got := mustNumber(t, virtual, "context_length"); got != 1000000 {
		t.Fatalf("context_length = %v, want 1e6", got)
	}
	if got := mustNumber(t, virtual, "max_completion_tokens"); got != 64000 {
		t.Fatalf("max_completion_tokens = %v, want 64000", got)
	}
	if got := mustNumber(t, virtual, "max_output_tokens"); got != 64000 {
		t.Fatalf("max_output_tokens = %v, want 64000", got)
	}
	params, _ := virtual["supported_parameters"].([]any)
	if len(params) != 2 || params[0] != "tools" || params[1] != "tool_choice" {
		t.Fatalf("supported_parameters = %v, want [tools tool_choice]", virtual["supported_parameters"])
	}
	caps, _ := virtual["capabilities"].(map[string]any)
	if caps["function_calling"] != true || caps["tool_choice"] != true {
		t.Fatalf("capabilities = %v, want function_calling+tool_choice", virtual["capabilities"])
	}
	if _, ok := caps["reasoning"]; ok {
		t.Fatal("reasoning advertised without levels")
	}
	// Untouched fields of the virtual entry survive the rewrite.
	if virtual["owned_by"] != "provider-hub" || virtual["created"] != float64(1) {
		t.Fatalf("virtual entry fields lost: %v", virtual)
	}

	// Foreign model: byte-identical.
	if !bytes.Equal(entries[1], json.RawMessage(foreign)) {
		t.Fatalf("foreign entry changed: %s", entries[1])
	}

	// Instance-qualified "smart" ids are no longer special: byte-identical.
	if !bytes.Equal(entries[2], json.RawMessage(qualified)) {
		t.Fatalf("qualified smart entry changed: %s", entries[2])
	}

	// Qualified policy-less/disabled + canonical policy-less alias: no
	// enrichment.
	for i, name := range map[int]string{3: "qualified legacy", 4: "smart/legacy", 5: "qualified off"} {
		var entry map[string]any
		if err := json.Unmarshal(entries[i], &entry); err != nil {
			t.Fatalf("%s entry unmarshal: %v", name, err)
		}
		if _, ok := entry["context_window"]; ok {
			t.Fatalf("%s alias got context_window: %v", name, entry)
		}
	}
}

// TestInterceptModelListNoMatch: a catalog without allowlisted entries
// returns nil so the host keeps its original body.
func TestInterceptModelListNoMatch(t *testing.T) {
	s := interceptService(t, interceptRouting())
	body := []byte(`{"object":"list","data":[{"id":"foreign/model","object":"model"}]}`)
	if out := s.InterceptResponse("model_list", "openai", body); out != nil {
		t.Fatalf("expected nil, got %s", out)
	}
}

// TestInterceptModelDetail: detail objects for a virtual alias are
// enriched on the canonical "smart/<alias>" id only. Instance-qualified
// ids, a policy-less canonical id and a foreign detail are left alone
// (nil -> host keeps the original bytes).
func TestInterceptModelDetail(t *testing.T) {
	s := interceptService(t, interceptRouting())

	out := s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"smart/vhcoding","object":"model","created":1,"owned_by":"provider-hub"}`))
	if out == nil {
		t.Fatalf("expected rewritten detail body")
	}
	var detail map[string]any
	if err := json.Unmarshal(out, &detail); err != nil {
		t.Fatalf("detail unmarshal: %v", err)
	}
	if got := mustNumber(t, detail, "context_length"); got != 1000000 {
		t.Fatalf("detail context_length = %v, want 1e6", got)
	}
	if detail["id"] != "smart/vhcoding" {
		t.Fatalf("detail id changed: %v", detail)
	}

	// Instance-qualified ids are not allowlisted.
	out = s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"cliproxy/smart/vhcoding","object":"model"}`))
	if out != nil {
		t.Fatalf("qualified detail = %s, want nil", out)
	}

	// A canonical id on a policy-less alias has nothing to inject — the
	// original body is kept byte-identical.
	out = s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"smart/legacy","object":"model"}`))
	if out != nil {
		t.Fatalf("policy-less canonical detail = %s, want nil", out)
	}

	out = s.InterceptResponse("model_list", "openai",
		[]byte(`{"id":"foreign/model","object":"model"}`))
	if out != nil {
		t.Fatalf("foreign detail = %s, want nil", out)
	}
}

// TestInterceptCustomPolicy: a custom alias advertises the user-declared
// window/budget (not chain-derived values) on its canonical id.
func TestInterceptCustomPolicy(t *testing.T) {
	s := interceptService(t, interceptRouting())
	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/bigctx","object":"model"},` +
		`{"id":"cliproxy/smart/bigctx","object":"model"}` +
		`]}`)
	out := s.InterceptResponse("model_list", "openai", body)
	if out == nil {
		t.Fatal("expected rewritten body")
	}
	_, entries := catalogEntries(t, out)
	// The qualified entry is an ordinary id now: kept, untouched.
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	var entry map[string]any
	if err := json.Unmarshal(entries[0], &entry); err != nil {
		t.Fatalf("entry unmarshal: %v", err)
	}
	if got := mustNumber(t, entry, "context_window"); got != 500000 {
		t.Fatalf("custom context_window = %v, want 500000", got)
	}
	if got := mustNumber(t, entry, "max_completion_tokens"); got != 32000 {
		t.Fatalf("custom max_completion_tokens = %v, want 32000", got)
	}
	// Unknown-chain target: no capability keys are guessed.
	if _, ok := entry["supported_parameters"]; ok {
		t.Fatalf("unsupported capability advertised: %v", entry["supported_parameters"])
	}
	if _, ok := entry["capabilities"]; ok {
		t.Fatalf("unsupported capability advertised: %v", entry["capabilities"])
	}
}

// TestInterceptKindFallback: an empty Kind (older host) is handled via
// body shape detection; a non-catalog kind is ignored.
func TestInterceptKindFallback(t *testing.T) {
	s := interceptService(t, interceptRouting())
	listBody := []byte(`{"object":"list","data":[{"id":"smart/vhcoding","object":"model"}]}`)

	if out := s.InterceptResponse("", "openai", listBody); out == nil {
		t.Fatal("empty kind: expected detected + rewritten body")
	}
	if out := s.InterceptResponse("execution", "openai", listBody); out != nil {
		t.Fatalf("execution kind = %s, want nil", out)
	}
	// Unknown Kind + non-catalog shape is left alone.
	if out := s.InterceptResponse("", "openai", []byte(`{"object":"list","data":[{"name":"x"}]}`)); out != nil {
		t.Fatalf("non-catalog body = %s, want nil", out)
	}
	// Detail shape also detected without a Kind.
	if out := s.InterceptResponse("", "openai",
		[]byte(`{"id":"smart/vhcoding","object":"model"}`)); out == nil {
		t.Fatal("empty kind: expected detail detected + rewritten")
	}
}

// TestInterceptRoutingDisabled: routing disabled -> never rewrite.
func TestInterceptRoutingDisabled(t *testing.T) {
	rt := interceptRouting()
	rt.Enabled = false
	s := interceptService(t, rt)
	body := []byte(`{"object":"list","data":[{"id":"smart/vhcoding","object":"model"}]}`)
	if out := s.InterceptResponse("model_list", "openai", body); out != nil {
		t.Fatalf("disabled routing = %s, want nil", out)
	}
}

// TestInterceptMalformedBodies: garbage in must never panic and must
// return nil so the host serves the original response.
func TestInterceptMalformedBodies(t *testing.T) {
	s := interceptService(t, interceptRouting())
	for name, body := range map[string][]byte{
		"nil":       nil,
		"empty":     {},
		"not json":  []byte(`not json`),
		"truncated": []byte(`{"data": [`),
		"array":     []byte(`[1,2,3]`),
		"string":    []byte(`"x"`),
		"number":    []byte(`42`),
		"data str":  []byte(`{"data":"x"}`),
		"data obj":  []byte(`{"data":{}}`),
		"data num":  []byte(`{"data":7}`),
		"entry num": []byte(`{"data":[7,"s",null]}`),
		"id num":    []byte(`{"data":[{"id":1,"object":"model"}]}`),
		"obj array": []byte(`{"data":[{"id":"smart/vhcoding","object":["model"]}]}`),
	} {
		if out := s.InterceptResponse("model_list", "openai", body); out != nil {
			t.Fatalf("%s: = %s, want nil", name, out)
		}
		if out := s.InterceptResponse("", "openai", body); out != nil {
			t.Fatalf("%s (kindless): = %s, want nil", name, out)
		}
	}
}
