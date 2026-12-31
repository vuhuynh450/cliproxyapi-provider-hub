package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

const testRoutingYAML = `enabled: true
instances:
  inst-a:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["ka-1"]
    models: ["m1"]
routing:
  virtual-models:
    coding-auto:
      targets:
        - {model: "inst-a/m1", reasoning: "low"}
`

// TestSmartModelsPublished verifies model.for_auth exposes the virtual
// alias under its canonical "smart/<alias>" id (no instance prefix).
func TestSmartModelsPublished(t *testing.T) {
	host := newFakeHost(t)
	s := newService(t, host, &fakeUpstream{}, true)
	if err := s.Configure([]byte(testRoutingYAML), false); err != nil {
		t.Fatal(err)
	}
	res := s.ModelsForAuth(nil, map[string]string{"instance": "inst-a"}, "",
		[]byte(`{"type":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`))
	var ids []string
	for _, m := range res.Models {
		ids = append(ids, m.ID)
	}
	if !contains(ids, "smart/coding-auto") {
		t.Fatalf("virtual alias missing from for_auth models: %v", ids)
	}
	if !contains(ids, "inst-a/m1") {
		t.Fatalf("real model missing: %v", ids)
	}
}

// TestSmartExecuteWiresModelCaller proves the full dispatch: a smart
// request flows CheckBinding -> router -> host.ModelCaller() transport.
func TestSmartExecuteWiresModelCaller(t *testing.T) {
	host := newFakeHost(t)
	var gotMethod string
	var gotBody []byte
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		gotMethod = method
		raw, _ := json.Marshal(payload)
		gotBody = raw
		return json.Marshal(map[string]any{
			"status_code": 200,
			// []byte marshals to base64 — the on-wire form of
			// HostModelExecutionResponse.body.
			"body": []byte(`{"model":"inst-a/m1","choices":[]}`),
		})
	}
	s := newService(t, host, &fakeUpstream{}, true)
	if err := s.Configure([]byte(testRoutingYAML), false); err != nil {
		t.Fatal(err)
	}
	resp, err := s.Execute(context.Background(), ExecRequest{
		AuthID: "a", Model: "smart/coding-auto",
		Payload:        []byte(`{"model":"smart/coding-auto","messages":[]}`),
		StorageJSON:    []byte(`{"type":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`),
		AuthAttributes: map[string]string{"instance": "inst-a"},
		HostCallbackID: "cb-9",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if gotMethod != upstream.MethodHostModelExecute {
		t.Fatalf("method = %q", gotMethod)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(gotBody, &wire); err != nil {
		t.Fatalf("wire request: %v", err)
	}
	if !strings.Contains(string(gotBody), `"model":"inst-a/m1"`) ||
		!strings.Contains(string(gotBody), `"host_callback_id":"cb-9"`) {
		t.Fatalf("wire request: %s", gotBody)
	}
	// body is base64 on the wire; decode it to check the rewrite.
	var body []byte
	if err := json.Unmarshal(wire["body"], &body); err != nil {
		t.Fatalf("decode wire body: %v", err)
	}
	if !strings.Contains(string(body), `"reasoning_effort":"low"`) ||
		!strings.Contains(string(body), `"model":"inst-a/m1"`) {
		t.Fatalf("forwarded body: %s", body)
	}
	if !strings.Contains(string(resp.Payload), `"model":"smart/coding-auto"`) {
		t.Fatalf("response model must be rewritten to the alias: %s", resp.Payload)
	}
}

// TestSmartNilCallerUnavailable: without a host transport the alias is
// still handled (not passed to the upstream executor) and fails cleanly.
func TestSmartNilCallerUnavailable(t *testing.T) {
	host := newFakeHost(t) // modelCall nil
	s := newService(t, host, &fakeUpstream{}, true)
	if err := s.Configure([]byte(testRoutingYAML), false); err != nil {
		t.Fatal(err)
	}
	_, err := s.Execute(context.Background(), ExecRequest{
		AuthID: "a", Model: "smart/coding-auto",
		Payload:        []byte(`{"model":"x"}`),
		StorageJSON:    []byte(`{"type":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`),
		AuthAttributes: map[string]string{"instance": "inst-a"},
	})
	var se *executor.StatusError
	if !errors.As(err, &se) || se.Code != "upstream_unavailable" {
		t.Fatalf("want upstream_unavailable, got %v", err)
	}
}

// TestSmartConfigInvalidRejected keeps config validation honest at the
// service boundary.
func TestSmartConfigInvalidRejected(t *testing.T) {
	host := newFakeHost(t)
	s := newService(t, host, &fakeUpstream{}, true)
	bad := strings.Replace(testRoutingYAML,
		`- {model: "inst-a/m1", reasoning: "low"}`,
		`- {model: "inst-a/smart/other"}`, 1)
	if err := s.Configure([]byte(bad), true); err == nil {
		t.Fatalf("nested smart target must be rejected")
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

var _ = catalog.Static{} // keep import symmetry with other test files
