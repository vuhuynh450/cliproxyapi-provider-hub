package management

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type fakeBackend struct {
	status    map[string]any
	instances map[string]any
	calls     []string
	err       error
	view      map[string]any
}

func (f *fakeBackend) StatusPayload() map[string]any { return f.status }
func (f *fakeBackend) ListInstances() map[string]any { return f.instances }
func (f *fakeBackend) CreateInstance(spec InstanceSpec) (map[string]any, error) {
	f.calls = append(f.calls, "create:"+spec.ID+"/"+spec.BaseURL+"/"+spec.RefreshInterval)
	return f.view, f.err
}
func (f *fakeBackend) UpdateInstance(id string, p InstancePatch) (map[string]any, error) {
	f.calls = append(f.calls, "update:"+id)
	return f.view, f.err
}
func (f *fakeBackend) DeleteInstance(id string) error {
	f.calls = append(f.calls, "delete:"+id)
	return f.err
}
func (f *fakeBackend) SetInstanceDisabled(id string, disabled bool) (map[string]any, error) {
	f.calls = append(f.calls, "disable:"+id)
	return f.view, f.err
}
func (f *fakeBackend) RefreshInstance(ctx context.Context, id string) error {
	f.calls = append(f.calls, "refresh:"+id)
	return f.err
}
func (f *fakeBackend) InstanceModels(id string) (map[string]any, error) {
	f.calls = append(f.calls, "models:"+id)
	return f.view, f.err
}

func newBackend() *fakeBackend {
	return &fakeBackend{
		status:    map[string]any{"plugin": "provider-hub"},
		instances: map[string]any{"instances": []any{}},
		view:      map[string]any{"id": "x"},
	}
}

func TestRoutesRegistration(t *testing.T) {
	reg := Routes()
	if len(reg.Resources) != 1 || reg.Resources[0].Path != "/ui" || reg.Resources[0].Menu == "" {
		t.Fatalf("resources = %+v (Menu feeds the CPAMC sidebar)", reg.Resources)
	}
	want := map[string]string{
		"GET " + StatusPath:           "",
		"GET " + InstancesPath:        "",
		"POST " + InstancesPath:       "",
		"PUT " + InstancesPath:        "",
		"DELETE " + InstancesPath:     "",
		"POST " + InstanceDisablePath: "",
		"POST " + InstanceEnablePath:  "",
		"POST " + InstanceRefreshPath: "",
		"GET " + InstanceModelsPath:   "",
	}
	if len(reg.Routes) != len(want) {
		t.Fatalf("routes = %+v", reg.Routes)
	}
	for _, r := range reg.Routes {
		if _, ok := want[r.Method+" "+r.Path]; !ok {
			t.Fatalf("unexpected route %s %s", r.Method, r.Path)
		}
		if r.Menu != "" {
			t.Fatalf("route %s %s has Menu=%q — host diverts GET+Menu into a public resource", r.Method, r.Path, r.Menu)
		}
	}
}

func TestHandleUI(t *testing.T) {
	resp := Handle(context.Background(), http.MethodGet, "/v0/resource/plugins/provider-hub/ui", nil, nil, newBackend())
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Headers.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("content-type = %q", ct)
	}
	if csp := resp.Headers.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("csp = %q", csp)
	}
	if !strings.Contains(string(resp.Body), "<html") {
		t.Fatalf("body not HTML: %.80s", resp.Body)
	}
}

func TestHandleStatus(t *testing.T) {
	resp := Handle(context.Background(), http.MethodGet, "/v0/management"+StatusPath, nil, nil, newBackend())
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var got map[string]any
	if err := json.Unmarshal(resp.Body, &got); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	if got["plugin"] != "provider-hub" {
		t.Fatalf("body = %v", got)
	}
}

func TestHandleStatusMethodNotAllowed(t *testing.T) {
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+StatusPath, nil, nil, newBackend())
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var got map[string]any
	_ = json.Unmarshal(resp.Body, &got)
	e, _ := got["error"].(map[string]any)
	if e["code"] != "method_not_allowed" {
		t.Fatalf("error = %v", got)
	}
}

func TestHandleCreateInstance(t *testing.T) {
	b := newBackend()
	body := []byte(`{"id":"ui-1","adapter":"openai-compat","base-url":"https://api.example.com","keys":["k1"],"refresh-interval":"5m"}`)
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil, body, b)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d body=%s", resp.StatusCode, resp.Body)
	}
	if len(b.calls) != 1 || b.calls[0] != "create:ui-1/https://api.example.com/5m" {
		t.Fatalf("calls = %v", b.calls)
	}
}

func TestHandleCreateUnknownField(t *testing.T) {
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil,
		[]byte(`{"id":"x","bogus":1}`), newBackend())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHandlePayloadCap(t *testing.T) {
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil,
		make([]byte, maxBodyBytes+1), newBackend())
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHandlePutQueryID(t *testing.T) {
	b := newBackend()
	q := url.Values{"id": {"ui-1"}}
	resp := Handle(context.Background(), http.MethodPut, "/v0/management"+InstancesPath, q,
		[]byte(`{"keys":["k2"]}`), b)
	if resp.StatusCode != 200 || len(b.calls) != 1 || b.calls[0] != "update:ui-1" {
		t.Fatalf("status=%d calls=%v", resp.StatusCode, b.calls)
	}
}

func TestHandlePutBodyID(t *testing.T) {
	b := newBackend()
	resp := Handle(context.Background(), http.MethodPut, "/v0/management"+InstancesPath, nil,
		[]byte(`{"id":"ui-2","keys":["k2"]}`), b)
	if resp.StatusCode != 200 || b.calls[0] != "update:ui-2" {
		t.Fatalf("status=%d calls=%v", resp.StatusCode, b.calls)
	}
}

func TestHandleDeleteMissingID(t *testing.T) {
	resp := Handle(context.Background(), http.MethodDelete, "/v0/management"+InstancesPath, nil, nil, newBackend())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHandleDisableBodyID(t *testing.T) {
	b := newBackend()
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstanceDisablePath, nil,
		[]byte(`{"id":"x"}`), b)
	if resp.StatusCode != 200 || b.calls[0] != "disable:x" {
		t.Fatalf("status=%d calls=%v", resp.StatusCode, b.calls)
	}
}

func TestHandleRefreshQueryID(t *testing.T) {
	b := newBackend()
	q := url.Values{"id": {"x"}}
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstanceRefreshPath, q, nil, b)
	if resp.StatusCode != 200 || b.calls[0] != "refresh:x" {
		t.Fatalf("status=%d calls=%v", resp.StatusCode, b.calls)
	}
}

func TestHandleModels(t *testing.T) {
	b := newBackend()
	q := url.Values{"id": {"x"}}
	resp := Handle(context.Background(), http.MethodGet, "/v0/management"+InstanceModelsPath, q, nil, b)
	if resp.StatusCode != 200 || b.calls[0] != "models:x" {
		t.Fatalf("status=%d calls=%v", resp.StatusCode, b.calls)
	}
}

func TestHandleBackendError(t *testing.T) {
	b := newBackend()
	b.err = Err(409, "config_owned", "nope")
	q := url.Values{"id": {"x"}}
	resp := Handle(context.Background(), http.MethodDelete, "/v0/management"+InstancesPath, q, nil, b)
	if resp.StatusCode != 409 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var got map[string]any
	_ = json.Unmarshal(resp.Body, &got)
	e, _ := got["error"].(map[string]any)
	if e["code"] != "config_owned" {
		t.Fatalf("body = %s", resp.Body)
	}
}

func TestHandleUnknownRoute(t *testing.T) {
	resp := Handle(context.Background(), http.MethodGet, "/v0/management/plugins/provider-hub/nope", nil, nil, newBackend())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}
