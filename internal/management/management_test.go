package management

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func errRaw(msg string) error { return errors.New(msg) }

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
	csp := resp.Headers.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "frame-ancestors 'self'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("csp missing %q: %q", want, csp)
		}
	}
	if xfo := resp.Headers.Get("X-Frame-Options"); xfo != "SAMEORIGIN" {
		t.Fatalf("x-frame-options = %q", xfo)
	}
	if h := resp.Headers.Get("X-Content-Type-Options"); h != "nosniff" {
		t.Fatalf("x-content-type-options = %q", h)
	}
	if h := resp.Headers.Get("Referrer-Policy"); h != "no-referrer" {
		t.Fatalf("referrer-policy = %q", h)
	}
	if h := resp.Headers.Get("Cache-Control"); h != "no-store" {
		t.Fatalf("cache-control = %q", h)
	}
	if !strings.Contains(string(resp.Body), "<html") {
		t.Fatalf("body not HTML: %.80s", resp.Body)
	}
}

// TestUIComposedAssets: uiHTML is composed at init from the embedded
// assets — the <link>/<script src> marker lines in index.html must be
// fully replaced by the inlined app.css/app.js, with nothing external
// left behind.
func TestUIComposedAssets(t *testing.T) {
	for _, gone := range []string{cssMarker, jsMarker, `rel="stylesheet"`, `src="app.js"`} {
		if strings.Contains(uiHTML, gone) {
			t.Fatalf("uiHTML still contains unresolved marker %q", gone)
		}
	}
	if !strings.Contains(uiHTML, "</style>") || !strings.Contains(uiHTML, "</script>") {
		t.Fatal("uiHTML missing inlined <style>/<script> blocks")
	}
	if !strings.Contains(uiHTML, cssAsset) {
		t.Fatal("uiHTML missing embedded app.css content")
	}
	if !strings.Contains(uiHTML, jsAsset) {
		t.Fatal("uiHTML missing embedded app.js content")
	}
}

// TestUIAutoConnectDiscipline: the composed UI auto-connects by reusing the
// persisted CPAMC session (Option C, same-origin). Assertions run on the
// COMPOSED uiHTML (embedded index.html + app.css + app.js), so they guard
// the real served document. The security invariants that still MUST hold:
//   - only the two named keys ("cli-proxy-auth", "isLoggedIn") are read —
//     no storage enumeration (.length/.key(/for-in over localStorage);
//   - the key stays scoped to this tab's sessionStorage;
//   - the key never enters URLs, postMessage, or fetch payloads;
//   - manual key entry + explicit import remain as fallback.
func TestUIAutoConnectDiscipline(t *testing.T) {
	if !strings.Contains(uiHTML, `sessionStorage.getItem(KEY_STORE)`) {
		t.Fatal("UI does not scope the key to sessionStorage")
	}
	boot := uiHTML[strings.Index(uiHTML, "(function boot()"):]
	if !strings.Contains(boot, "cpamcSessionKey()") {
		t.Fatal("boot() does not attempt CPAMC session auto-connect")
	}
	for _, banned := range []string{
		"postMessage(",
		"localStorage.length",
		"localStorage.key(",
		"localStorage.setItem(", // UI must never write host storage
		"location.search",       // no key via URL params
		"eval(",
	} {
		if strings.Contains(uiHTML, banned) {
			t.Fatalf("UI contains banned pattern %q", banned)
		}
	}
	for _, required := range []string{
		`localStorage.getItem("cli-proxy-auth")`,
		`localStorage.getItem("isLoggedIn")`,
		"enc::v1::",
		"cpamcImport", // manual fallback still present
		"showConnecting",
	} {
		if !strings.Contains(uiHTML, required) {
			t.Fatalf("UI missing required pattern %q", required)
		}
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

func TestHandleCreateTrailingData(t *testing.T) {
	b := newBackend()
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil,
		[]byte(`{"id":"x"} {"evil":1}`), b)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if len(b.calls) != 0 {
		t.Fatalf("backend called with trailing data: %v", b.calls)
	}
}

// TestHandleCreateIDPolicy: API-created ids follow the strict charset —
// alphanumeric start, [-_ ] allowed, no dots, 64 chars max. Ids that do
// not parse never reach the backend.
func TestHandleCreateIDPolicy(t *testing.T) {
	for _, id := range []string{"-bad", ".dot", "has space", "has/slash", "un?der", "é",
		strings.Repeat("a", 65), ""} {
		b := newBackend()
		body := []byte(`{"id":` + `"` + id + `"` + `,"adapter":"openai-compat","base-url":"https://x"}`)
		resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil, body, b)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("id %q: status = %d (want 400)", id, resp.StatusCode)
		}
		if len(b.calls) != 0 {
			t.Fatalf("id %q reached backend: %v", id, b.calls)
		}
	}
	for _, id := range []string{"a", "A0", "ok-1", "with_under", strings.Repeat("z", 64)} {
		b := newBackend()
		body := []byte(`{"id":"` + id + `","adapter":"openai-compat","base-url":"https://x"}`)
		resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil, body, b)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("id %q: status = %d (want 201)", id, resp.StatusCode)
		}
	}
}

// TestHandleCreateKeyPolicy: empty and oversized key entries are rejected
// at the API surface (config.BuildInstance would silently drop empties).
func TestHandleCreateKeyPolicy(t *testing.T) {
	for _, keys := range []string{`[""]`, `["  "]`, `["k",""]`, `["` + strings.Repeat("x", 513) + `"]`} {
		b := newBackend()
		body := []byte(`{"id":"k1","adapter":"openai-compat","base-url":"https://x","keys":` + keys + `}`)
		resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil, body, b)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("keys %s: status = %d (want 400)", keys, resp.StatusCode)
		}
	}
	// A 512-char key is the boundary: accepted.
	b := newBackend()
	body := []byte(`{"id":"k1","adapter":"openai-compat","base-url":"https://x","keys":["` + strings.Repeat("x", 512) + `"]}`)
	if resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstancesPath, nil, body, b); resp.StatusCode != http.StatusCreated {
		t.Fatalf("512-char key: status = %d", resp.StatusCode)
	}
}

func TestHandlePutEmptyPatch(t *testing.T) {
	b := newBackend()
	for _, body := range [][]byte{[]byte(`{}`), []byte(`{"id":"ui-1"}`)} {
		resp := Handle(context.Background(), http.MethodPut, "/v0/management"+InstancesPath, nil, body, b)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d (want 400)", body, resp.StatusCode)
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("empty patch reached backend: %v", b.calls)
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

// TestHandleRefIDPolicy: ?id= and body "id" on existing-instance routes
// are validated — dots allowed (config ids), control/unsafe chars rejected
// before any backend lookup.
func TestHandleRefIDPolicy(t *testing.T) {
	for _, id := range []string{"bad id", "a/b", "x\ty", strings.Repeat("q", 129)} {
		q := url.Values{"id": {id}}
		b := newBackend()
		resp := Handle(context.Background(), http.MethodDelete, "/v0/management"+InstancesPath, q, nil, b)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("id %q: status = %d (want 400)", id, resp.StatusCode)
		}
		if len(b.calls) != 0 {
			t.Fatalf("id %q reached backend: %v", id, b.calls)
		}
	}
	// Dotted config-style ids still pass the reference check.
	b := newBackend()
	q := url.Values{"id": {"cfg.owned-1"}}
	resp := Handle(context.Background(), http.MethodDelete, "/v0/management"+InstancesPath, q, nil, b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "delete:cfg.owned-1" {
		t.Fatalf("dotted id: status=%d calls=%v", resp.StatusCode, b.calls)
	}
}

func TestHandleMalformedBody(t *testing.T) {
	// A non-empty body that is not JSON must not be silently ignored on
	// id-bearing routes — it is an invalid request, not "missing id".
	b := newBackend()
	resp := Handle(context.Background(), http.MethodPost, "/v0/management"+InstanceDisablePath, nil,
		[]byte(`{broken`), b)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var got map[string]any
	_ = json.Unmarshal(resp.Body, &got)
	if e, _ := got["error"].(map[string]any); e["code"] != "invalid_body" {
		t.Fatalf("error = %v", got)
	}
	if len(b.calls) != 0 {
		t.Fatalf("malformed body reached backend: %v", b.calls)
	}
}

// TestHandleGenericErrorSanitized: non-structured backend errors never
// echo their message — internals (paths, wrapped errors) stay in-process.
func TestHandleGenericErrorSanitized(t *testing.T) {
	b := newBackend()
	b.err = errRaw("/etc/secret/path exploded")
	q := url.Values{"id": {"x"}}
	resp := Handle(context.Background(), http.MethodDelete, "/v0/management"+InstancesPath, q, nil, b)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if strings.Contains(string(resp.Body), "/etc/secret/path") {
		t.Fatalf("internal detail leaked: %s", resp.Body)
	}
}

func TestJSONSecurityHeaders(t *testing.T) {
	resp := Handle(context.Background(), http.MethodGet, "/v0/management"+StatusPath, nil, nil, newBackend())
	if h := resp.Headers.Get("X-Content-Type-Options"); h != "nosniff" {
		t.Fatalf("x-content-type-options = %q", h)
	}
	if h := resp.Headers.Get("Cache-Control"); h != "no-store" {
		t.Fatalf("cache-control = %q", h)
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
