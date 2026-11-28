//go:build wip

package cliproxy

// WIP test suite for the unfinished response-interceptor plumbing — gated
// behind the "wip" build tag because it references cliproxy glue
// (responseInterceptRequest, MethodResponseInterceptAfter,
// WireCapabilities.ResponseInterceptor) that is not implemented yet. The
// core half (internal/core/intercept.go) is covered by
// internal/core/intercept_test.go. Kept intact for the feature lane.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// interceptHost is the minimal core.Host needed to build a service for
// the dispatcher test (no minting, no catalog pushes).
type interceptHost struct{}

func (interceptHost) EmitStream(string, []byte) error     { return nil }
func (interceptHost) CloseOutput(string, string)          {}
func (interceptHost) Log(string, string)                  {}
func (interceptHost) AuthList() ([]auth.FileEntry, error) { return nil, nil }
func (interceptHost) AuthSave(string, json.RawMessage) (string, error) {
	return "", nil
}
func (interceptHost) ModelCaller() upstream.Caller { return nil }

const interceptConfigYAML = `enabled: true
instances:
  cliproxy:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["k1"]
    models: ["m1"]
routing:
  enabled: true
  virtual-models:
    vhcoding:
      context-policy: adaptive
      targets:
        - model: devin/swe-2-1
          context-window: 262144
          max-output: 64000
        - model: commandcode/deepseek/deepseek-v4.1-flash
          context-window: 1000000
          max-output: 393216
`

// TestResponseInterceptAfterDispatch: response.intercept_after decodes the
// PascalCase request, runs the core catalog enrichment and returns the
// rewritten body in a success envelope.
func TestResponseInterceptAfterDispatch(t *testing.T) {
	s := core.New(interceptHost{}, "test", core.Options{
		Catalog:         catalog.Static{},
		SkipMint:        true,
		SkipCatalogPush: true,
	})
	if err := s.Configure([]byte(interceptConfigYAML), true); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	SetService(s)
	t.Cleanup(func() { SetService(nil) })

	body := []byte(`{"object":"list","data":[` +
		`{"id":"smart/vhcoding","object":"model","created":1},` +
		`{"id":"foreign/model","object":"model","created":2}` +
		`]}`)
	request, err := json.Marshal(responseInterceptRequest{
		Kind:         "model_list",
		SourceFormat: "openai",
		Body:         body,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	raw, failed := HandleMethod(MethodResponseInterceptAfter, request)
	if failed {
		t.Fatalf("HandleMethod failed: %s", raw)
	}
	var envelope struct {
		OK     bool `json:"ok"`
		Result struct {
			Headers      http.Header `json:"Headers"`
			Body         []byte      `json:"Body"`
			ClearHeaders []string    `json:"ClearHeaders"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("envelope unmarshal: %v", err)
	}
	if !envelope.OK {
		t.Fatalf("envelope not ok: %s", raw)
	}
	if len(envelope.Result.Body) == 0 {
		t.Fatal("interceptor returned no body")
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Result.Body, &out); err != nil {
		t.Fatalf("result body unmarshal: %v", err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(out["data"], &entries); err != nil {
		t.Fatalf("data unmarshal: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if got := entries[0]["context_length"]; got != float64(1000000) {
		t.Fatalf("context_length = %v, want 1e6", got)
	}
	if got := entries[0]["max_completion_tokens"]; got != float64(64000) {
		t.Fatalf("max_completion_tokens = %v, want 64000", got)
	}
	if _, ok := entries[1]["context_length"]; ok {
		t.Fatalf("foreign entry enriched: %v", entries[1])
	}

	// Non-catalog kinds keep the host body: empty response body.
	request, err = json.Marshal(responseInterceptRequest{
		Kind: "execution",
		Body: []byte(`{"ok":true}`),
	})
	if err != nil {
		t.Fatalf("marshal execution request: %v", err)
	}
	raw, failed = HandleMethod(MethodResponseInterceptAfter, request)
	if failed {
		t.Fatalf("execution HandleMethod failed: %s", raw)
	}
	var execEnvelope struct {
		OK     bool `json:"ok"`
		Result struct {
			Body []byte `json:"Body"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &execEnvelope); err != nil {
		t.Fatalf("execution envelope unmarshal: %v", err)
	}
	if !execEnvelope.OK || len(execEnvelope.Result.Body) != 0 {
		t.Fatalf("execution envelope = %s, want ok+empty body", raw)
	}
}

// TestResponseInterceptorCapability: registration advertises the new
// capability so the host calls response.intercept_after at all.
func TestResponseInterceptorCapability(t *testing.T) {
	if !pluginRegistration().Capabilities.ResponseInterceptor {
		t.Fatal("ResponseInterceptor capability not advertised")
	}
}
