package management

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
)

func errRaw(msg string) error { return errors.New(msg) }

type fakeBackend struct {
	status        map[string]any
	instances     map[string]any
	routingStatus map[string]any
	calls         []string
	err           error
	view          map[string]any
	routingModels []RoutingModel

	// Usage analytics fakes: zero values unless a test seeds them.
	usageStatus      usage.Status
	usageSummary     usage.Summary
	usageTimeseries  usage.Timeseries
	usageVirtualRows []usage.VirtualRow
	usageModelRows   []usage.ModelRow
	usagePage        usage.Page
	usageCSV         []byte
	usageCSVRows     int64
	usageCSVErr      error
	usageFilter      usage.Filter
	usageFilterSet   bool
	usageGranularity usage.Granularity
	usageIncludeVirt bool
	usageLimit       int
	usageCursor      string
	usageCursorSet   bool
	usageExportKind  string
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
func (f *fakeBackend) AddInstanceKeys(id string, keys []string) (map[string]any, error) {
	f.calls = append(f.calls, "addkeys:"+id+":"+strings.Join(keys, ","))
	return f.view, f.err
}
func (f *fakeBackend) RemoveInstanceKey(id string, index int) (map[string]any, error) {
	f.calls = append(f.calls, "delkey:"+id+":"+strconv.Itoa(index))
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
func (f *fakeBackend) RefreshInstanceQuota(ctx context.Context, id string) (map[string]any, error) {
	f.calls = append(f.calls, "quota:"+id)
	return f.view, f.err
}
func (f *fakeBackend) InstanceModels(id string) (map[string]any, error) {
	f.calls = append(f.calls, "models:"+id)
	return f.view, f.err
}
func (f *fakeBackend) ConnectInstance(ctx context.Context, id string) (map[string]any, error) {
	f.calls = append(f.calls, "connect:"+id)
	return f.view, f.err
}
func (f *fakeBackend) DisconnectInstance(id string) (map[string]any, error) {
	f.calls = append(f.calls, "disconnect:"+id)
	return f.view, f.err
}
func (f *fakeBackend) ConnectInstanceStatus(id string) (map[string]any, error) {
	f.calls = append(f.calls, "connect-status:"+id)
	return f.view, f.err
}
func (f *fakeBackend) ConnectCancelInstance(id string) (map[string]any, error) {
	f.calls = append(f.calls, "connect-cancel:"+id)
	return f.view, f.err
}
func (f *fakeBackend) RefreshInstancePlan(ctx context.Context, id string) (map[string]any, error) {
	f.calls = append(f.calls, "plan-refresh:"+id)
	return f.view, f.err
}
func (f *fakeBackend) RoutingPayload() map[string]any {
	f.calls = append(f.calls, "routing:get")
	return f.view
}
func (f *fakeBackend) RoutingStatusPayload() map[string]any {
	f.calls = append(f.calls, "routing:status")
	if f.routingStatus != nil {
		return f.routingStatus
	}
	return f.view
}
func (f *fakeBackend) SetRoutingEnabled(enabled bool) (map[string]any, error) {
	f.calls = append(f.calls, "routing:set:"+strconv.FormatBool(enabled))
	return f.view, f.err
}
func (f *fakeBackend) CreateVirtualModel(spec RoutingAliasRequest) (map[string]any, error) {
	f.calls = append(f.calls, "routing:create:"+spec.Alias)
	return f.view, f.err
}
func (f *fakeBackend) UpdateVirtualModel(alias string, p RoutingAliasPatch) (map[string]any, error) {
	f.calls = append(f.calls, "routing:update:"+alias)
	return f.view, f.err
}
func (f *fakeBackend) DeleteVirtualModel(alias string) error {
	f.calls = append(f.calls, "routing:delete:"+alias)
	return f.err
}
func (f *fakeBackend) PreviewVirtualModel(alias string, aliasSet bool, req RoutingAliasRequest) (map[string]any, error) {
	f.calls = append(f.calls, "routing:preview:"+alias)
	return f.view, f.err
}
func (f *fakeBackend) RoutingCandidateModels() ([]RoutingModel, error) {
	f.calls = append(f.calls, "routing:models")
	return f.routingModels, f.err
}
func (f *fakeBackend) OpenCodeExport(alias, provider, baseURL string) (*OpenCodeExport, error) {
	f.calls = append(f.calls, "routing:opencode:"+alias+"/"+provider+"/"+baseURL)
	if f.err != nil {
		return nil, f.err
	}
	return &OpenCodeExport{Alias: alias, ProviderID: provider, BaseURL: baseURL}, nil
}

// Usage analytics delegates (UsageBackend). Filter-bearing calls record the
// last filter so tests can assert query parsing; zero-value results keep
// older tests unaffected.
func (f *fakeBackend) UsageStatus() usage.Status {
	f.calls = append(f.calls, "usage:status")
	return f.usageStatus
}
func (f *fakeBackend) UsageSummary(fl usage.Filter) (usage.Summary, error) {
	f.calls = append(f.calls, "usage:summary")
	f.usageFilter, f.usageFilterSet = fl, true
	if f.err != nil {
		return usage.Summary{}, f.err
	}
	return f.usageSummary, nil
}
func (f *fakeBackend) UsageTimeseries(fl usage.Filter, g usage.Granularity) (usage.Timeseries, error) {
	f.calls = append(f.calls, "usage:timeseries:"+string(g))
	f.usageFilter, f.usageFilterSet = fl, true
	f.usageGranularity = g
	if f.err != nil {
		return usage.Timeseries{}, f.err
	}
	return f.usageTimeseries, nil
}
func (f *fakeBackend) UsageVirtualModels(fl usage.Filter) ([]usage.VirtualRow, error) {
	f.calls = append(f.calls, "usage:virtual-models")
	f.usageFilter, f.usageFilterSet = fl, true
	if f.err != nil {
		return nil, f.err
	}
	return f.usageVirtualRows, nil
}
func (f *fakeBackend) UsageModels(fl usage.Filter, includeVirtuals bool) ([]usage.ModelRow, error) {
	f.calls = append(f.calls, "usage:models")
	f.usageFilter, f.usageFilterSet = fl, true
	f.usageIncludeVirt = includeVirtuals
	if f.err != nil {
		return nil, f.err
	}
	return f.usageModelRows, nil
}
func (f *fakeBackend) UsageRequests(fl usage.Filter, limit int, cursor string) (usage.Page, error) {
	f.calls = append(f.calls, "usage:requests")
	f.usageFilter, f.usageFilterSet = fl, true
	f.usageLimit = limit
	f.usageCursor, f.usageCursorSet = cursor, true
	if f.err != nil {
		return usage.Page{}, f.err
	}
	return f.usagePage, nil
}
func (f *fakeBackend) UsageExport(kind string, fl usage.Filter, w io.Writer) (int64, error) {
	f.calls = append(f.calls, "usage:export:"+kind)
	f.usageFilter, f.usageFilterSet = fl, true
	f.usageExportKind = kind
	if f.usageCSVErr != nil {
		return 0, f.usageCSVErr
	}
	if len(f.usageCSV) > 0 {
		if _, err := w.Write(f.usageCSV); err != nil {
			return 0, err
		}
	}
	return f.usageCSVRows, nil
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
		"GET " + StatusPath:                 "",
		"GET " + InstancesPath:              "",
		"POST " + InstancesPath:             "",
		"PUT " + InstancesPath:              "",
		"DELETE " + InstancesPath:           "",
		"POST " + InstanceDisablePath:       "",
		"POST " + InstanceEnablePath:        "",
		"POST " + InstanceRefreshPath:       "",
		"POST " + InstanceQuotaPath:         "",
		"GET " + InstanceModelsPath:         "",
		"POST " + InstanceKeysPath:          "",
		"DELETE " + InstanceKeysPath:        "",
		"POST " + InstanceConnectPath:       "",
		"GET " + InstanceConnectStatusPath:  "",
		"POST " + InstanceDisconnectPath:    "",
		"POST " + InstanceConnectCancelPath: "",
		"POST " + InstancePlanRefreshPath:   "",
		"GET " + RoutingPath:                "",
		"GET " + RoutingStatusPath:          "",
		"PUT " + RoutingPath:                "",
		"POST " + RoutingAliasesPath:        "",
		"PUT " + RoutingAliasesPath:         "",
		"DELETE " + RoutingAliasesPath:      "",
		"POST " + RoutingAliasesPreviewPath: "",
		"GET " + RoutingModelsPath:          "",
		"GET " + RoutingOpenCodePath:        "",
		"GET " + UsageStatusPath:            "",
		"GET " + UsageSummaryPath:           "",
		"GET " + UsageTimeseriesPath:        "",
		"GET " + UsageVirtualModelsPath:     "",
		"GET " + UsageModelsPath:            "",
		"GET " + UsageRequestsPath:          "",
		"GET " + UsageExportPath:            "",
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
	// Composition-injection guard: an asset carrying the close tag of the
	// block it is inlined into would break out of the composed document —
	// e.g. "</style>" inside app.css or "</script>" inside app.js. Asset
	// sources must never contain these (minified output does not).
	if strings.Contains(cssAsset, "</style") {
		t.Fatal("app.css contains \"</style\" — would break out of the composed <style> block")
	}
	if strings.Contains(jsAsset, "</script") {
		t.Fatal("app.js contains \"</script\" — would break out of the composed <script> block")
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
		"enc::v2::",   // current CPAMC obfuscation (salt without UA)
		"cpamcImport", // manual fallback still present
		"cpamcApiBase",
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

// TestHandleInstanceQuota covers POST /instances/quota: the id comes
// from ?id= or the body's "id" (same conventions as /instances/refresh),
// the response is the backend's instance view, and other methods 405.
func TestHandleInstanceQuota(t *testing.T) {
	path := "/v0/management" + InstanceQuotaPath

	// POST with ?id= → 200 + view JSON.
	b := newBackend()
	b.view = map[string]any{"id": "x", "quota": map[string]any{"k***y": map[string]any{"key_balance_usd": 7}}}
	resp := Handle(context.Background(), http.MethodPost, path, url.Values{"id": {"x"}}, nil, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST quota: status = %d body=%s", resp.StatusCode, resp.Body)
	}
	if len(b.calls) != 1 || b.calls[0] != "quota:x" {
		t.Fatalf("calls = %v", b.calls)
	}
	var view map[string]any
	if err := json.Unmarshal(resp.Body, &view); err != nil {
		t.Fatalf("view not JSON: %v", err)
	}
	if _, ok := view["quota"]; !ok {
		t.Fatalf("view missing quota: %v", view)
	}

	// id may also travel inside the body.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, path, nil, []byte(`{"id":"y"}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "quota:y" {
		t.Fatalf("body-id POST: status=%d calls=%v", resp.StatusCode, b.calls)
	}

	// Missing id → missing_id, backend untouched.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, path, nil, nil, b)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing id: status = %d", resp.StatusCode)
	}
	var got map[string]any
	_ = json.Unmarshal(resp.Body, &got)
	if e, _ := got["error"].(map[string]any); e["code"] != "missing_id" {
		t.Fatalf("error = %v", got)
	}
	if len(b.calls) != 0 {
		t.Fatalf("missing id reached backend: %v", b.calls)
	}

	// Backend errors surface unchanged (404 unknown instance).
	b = newBackend()
	b.err = Err(http.StatusNotFound, "not_found", "instance ghost not found")
	resp = Handle(context.Background(), http.MethodPost, path, url.Values{"id": {"ghost"}}, nil, b)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("not_found: status = %d", resp.StatusCode)
	}
	_ = json.Unmarshal(resp.Body, &got)
	if e, _ := got["error"].(map[string]any); e["code"] != "not_found" {
		t.Fatalf("error = %v", got)
	}

	// Non-POST methods → 405; the route must not be swallowed by /instances.
	b = newBackend()
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		resp = Handle(context.Background(), m, path, url.Values{"id": {"x"}}, nil, b)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s quota: status = %d", m, resp.StatusCode)
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("405 path reached backend: %v", b.calls)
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

// TestConnectEndpoints covers the browser-connect routes added for the
// commandcode adapter (CC-2): POST /instances/connect returns the
// backend's {authorize_url, expires_at} doc, GET /instances/connect-status
// polls the session state, POST /instances/disconnect removes the ad-hoc
// credential, POST /instances/connect-cancel aborts the session. Id resolution (?id= or body "id") matches the other
// instance-scoped routes; connect-status must be dispatched before the
// /instances/connect suffix ("connect-status" ends with neither — but the
// suffix list orders it before "/instances/connect" so the longer suffix
// wins).
func TestConnectEndpoints(t *testing.T) {
	base := "/v0/management"

	// POST connect with ?id= → backend called, doc returned verbatim.
	b := newBackend()
	b.view = map[string]any{"authorize_url": "https://commandcode.ai/studio/auth/cli?callback=http://127.0.0.1:5959/callback&state=abc", "expires_at": "2026-01-01T00:05:00Z"}
	resp := Handle(context.Background(), http.MethodPost, base+InstanceConnectPath, url.Values{"id": {"cc-1"}}, nil, b)
	if resp.StatusCode != http.StatusOK || len(b.calls) != 1 || b.calls[0] != "connect:cc-1" {
		t.Fatalf("connect: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc["authorize_url"] == "" {
		t.Fatalf("connect body: %s", resp.Body)
	}

	// connect via body id also resolves.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, base+InstanceConnectPath, nil, []byte(`{"id":"cc-2"}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "connect:cc-2" {
		t.Fatalf("connect body-id: status=%d calls=%v", resp.StatusCode, b.calls)
	}

	// GET connect → 405; POST connect-status → 405; GET disconnect → 405.
	b = newBackend()
	for _, tc := range []struct {
		m, p string
	}{{http.MethodGet, InstanceConnectPath}, {http.MethodPost, InstanceConnectStatusPath}, {http.MethodGet, InstanceDisconnectPath}} {
		if resp := Handle(context.Background(), tc.m, base+tc.p, url.Values{"id": {"x"}}, nil, b); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: status = %d", tc.m, tc.p, resp.StatusCode)
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("405 reached backend: %v", b.calls)
	}

	// GET connect-status?id= → {state:...} doc.
	b = newBackend()
	b.view = map[string]any{"state": "waiting"}
	resp = Handle(context.Background(), http.MethodGet, base+InstanceConnectStatusPath, url.Values{"id": {"cc-1"}}, nil, b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "connect-status:cc-1" {
		t.Fatalf("status: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	_ = json.Unmarshal(resp.Body, &doc)
	if doc["state"] != "waiting" {
		t.Fatalf("status body: %s", resp.Body)
	}

	// The longer suffix wins: /instances/connect-status must NOT be
	// routed as a connect on instance "status".
	b = newBackend()
	resp = Handle(context.Background(), http.MethodGet, base+"/instances/connect-status", url.Values{"id": {"z"}}, nil, b)
	if len(b.calls) != 1 || b.calls[0] != "connect-status:z" {
		t.Fatalf("suffix order: calls=%v", b.calls)
	}

	// POST disconnect → backend, missing id → missing_id.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, base+InstanceDisconnectPath, url.Values{"id": {"cc-1"}}, nil, b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "disconnect:cc-1" {
		t.Fatalf("disconnect: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, base+InstanceDisconnectPath, nil, nil, b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("disconnect missing id: status=%d calls=%v", resp.StatusCode, b.calls)
	}

	// Backend errors surface unchanged (404 no_credential on disconnect).
	b = newBackend()
	b.err = Err(http.StatusNotFound, "no_credential", "no connect credential")
	resp = Handle(context.Background(), http.MethodPost, base+InstanceDisconnectPath, url.Values{"id": {"cc-9"}}, nil, b)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disconnect 404: status = %d", resp.StatusCode)
	}

	// POST connect-cancel?id= → backend doc verbatim ({state:"cancelled"});
	// other methods 405; missing id → missing_id; backend 404 passes
	// through (no_session). Suffix check: connect-cancel must not route to
	// connect, and connect must not match the cancel suffix.
	b = newBackend()
	b.view = map[string]any{"state": "cancelled"}
	resp = Handle(context.Background(), http.MethodPost, base+InstanceConnectCancelPath, url.Values{"id": {"cc-1"}}, nil, b)
	if resp.StatusCode != http.StatusOK || len(b.calls) != 1 || b.calls[0] != "connect-cancel:cc-1" {
		t.Fatalf("connect-cancel: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc["state"] != "cancelled" {
		t.Fatalf("connect-cancel body: %s", resp.Body)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodGet, base+InstanceConnectCancelPath, url.Values{"id": {"x"}}, nil, b)
	if resp.StatusCode != http.StatusMethodNotAllowed || len(b.calls) != 0 {
		t.Fatalf("GET connect-cancel: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, base+InstanceConnectCancelPath, nil, nil, b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("connect-cancel missing id: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	b.err = Err(http.StatusNotFound, "no_session", "no connect session")
	resp = Handle(context.Background(), http.MethodPost, base+InstanceConnectCancelPath, url.Values{"id": {"cc-1"}}, nil, b)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("connect-cancel no_session: status = %d", resp.StatusCode)
	}
	_ = json.Unmarshal(resp.Body, &doc)
	if e, _ := doc["error"].(map[string]any); e["code"] != "no_session" {
		t.Fatalf("connect-cancel error = %s", resp.Body)
	}

	// POST plan-refresh?id= → backend doc verbatim ({account:{...}});
	// other methods 405; missing id → missing_id; backend 404/400 pass
	// through. Suffix check: plan-refresh must not be eaten by the
	// refresh or instances suffixes.
	b = newBackend()
	b.view = map[string]any{"account": map[string]any{"connected": true, "plan": "go"}}
	resp = Handle(context.Background(), http.MethodPost, base+InstancePlanRefreshPath, url.Values{"id": {"cc-1"}}, nil, b)
	if resp.StatusCode != http.StatusOK || len(b.calls) != 1 || b.calls[0] != "plan-refresh:cc-1" {
		t.Fatalf("plan-refresh: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("plan-refresh body: %v", err)
	}
	if acc, _ := doc["account"].(map[string]any); acc["plan"] != "go" {
		t.Fatalf("plan-refresh account = %s", resp.Body)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodGet, base+InstancePlanRefreshPath, url.Values{"id": {"x"}}, nil, b)
	if resp.StatusCode != http.StatusMethodNotAllowed || len(b.calls) != 0 {
		t.Fatalf("GET plan-refresh: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, base+InstancePlanRefreshPath, nil, nil, b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("plan-refresh missing id: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	b.err = Err(http.StatusNotFound, "not_found", "instance cc-1 not found")
	resp = Handle(context.Background(), http.MethodPost, base+InstancePlanRefreshPath, url.Values{"id": {"cc-1"}}, nil, b)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("plan-refresh 404: status = %d", resp.StatusCode)
	}
}

func TestHandleUnknownRoute(t *testing.T) {
	resp := Handle(context.Background(), http.MethodGet, "/v0/management/plugins/provider-hub/nope", nil, nil, newBackend())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// TestInstanceKeysEndpoints covers the per-key management routes:
// POST /instances/keys appends (the backend dedupes and returns the
// masked view), DELETE removes keys[index]. Auth itself happens on the
// host before dispatch — Handle never sees a request's credentials, so
// 401 cannot arise in this layer (the UI treats host 401/403 as
// session-expired).
func TestInstanceKeysEndpoints(t *testing.T) {
	path := "/v0/management" + InstanceKeysPath

	// POST appends: id from ?id=, keys from the body; response is the
	// instance view (masked key labels produced backend-side).
	b := newBackend()
	q := url.Values{"id": {"ui-1"}}
	resp := Handle(context.Background(), http.MethodPost, path, q,
		[]byte(`{"keys":["oc-key-1"," k3 ",""]}`), b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST keys: status = %d body=%s", resp.StatusCode, resp.Body)
	}
	if len(b.calls) != 1 || b.calls[0] != "addkeys:ui-1:oc-key-1, k3 ," {
		t.Fatalf("calls = %v", b.calls)
	}
	var view map[string]any
	if err := json.Unmarshal(resp.Body, &view); err != nil {
		t.Fatalf("view not JSON: %v", err)
	}

	// id may also travel inside the body (PUT-style fallback).
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, path, nil,
		[]byte(`{"id":"ui-2","keys":["k1"]}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "addkeys:ui-2:k1" {
		t.Fatalf("body-id POST: status=%d calls=%v", resp.StatusCode, b.calls)
	}

	// POST without any id → missing_id, backend untouched.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, path, nil,
		[]byte(`{"keys":["k1"]}`), b)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing id: status = %d", resp.StatusCode)
	}
	var got map[string]any
	_ = json.Unmarshal(resp.Body, &got)
	if e, _ := got["error"].(map[string]any); e["code"] != "missing_id" {
		t.Fatalf("error = %v", got)
	}
	if len(b.calls) != 0 {
		t.Fatalf("missing id reached backend: %v", b.calls)
	}

	// API-surface bounds: >64 keys or an over-length key are rejected
	// before the backend; empty/missing lists reach it (400 empty_keys
	// comes back as the backend's structured error).
	b = newBackend()
	big := make([]string, maxKeys+1)
	for i := range big {
		big[i] = "k"
	}
	raw, _ := json.Marshal(map[string]any{"keys": big})
	resp = Handle(context.Background(), http.MethodPost, path, q, raw, b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("over-count keys: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	resp = Handle(context.Background(), http.MethodPost, path, q,
		[]byte(`{"keys":["`+strings.Repeat("x", maxKeyLen+1)+`"]}`), b)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("over-length key: status = %d", resp.StatusCode)
	}
	b.err = Err(http.StatusBadRequest, "empty_keys", "keys: no non-empty entries")
	resp = Handle(context.Background(), http.MethodPost, path, q,
		[]byte(`{"keys":["",""]}`), b)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty keys: status = %d", resp.StatusCode)
	}
	_ = json.Unmarshal(resp.Body, &got)
	if e, _ := got["error"].(map[string]any); e["code"] != "empty_keys" {
		t.Fatalf("error = %v", got)
	}

	// DELETE by index.
	b = newBackend()
	q2 := url.Values{"id": {"ui-1"}, "index": {"1"}}
	resp = Handle(context.Background(), http.MethodDelete, path, q2, nil, b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "delkey:ui-1:1" {
		t.Fatalf("DELETE: status=%d calls=%v", resp.StatusCode, b.calls)
	}

	// index missing / non-integer / negative → bad_index, backend untouched.
	for _, idx := range []string{"", "x", "1.5", "-1"} {
		b = newBackend()
		q3 := url.Values{"id": {"ui-1"}}
		if idx != "" {
			q3.Set("index", idx)
		}
		resp = Handle(context.Background(), http.MethodDelete, path, q3, nil, b)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("index %q: status = %d (want 400)", idx, resp.StatusCode)
		}
		_ = json.Unmarshal(resp.Body, &got)
		if e, _ := got["error"].(map[string]any); e["code"] != "bad_index" {
			t.Fatalf("index %q: error = %v", idx, got)
		}
		if len(b.calls) != 0 {
			t.Fatalf("index %q reached backend: %v", idx, b.calls)
		}
	}

	// Backend semantics surface unchanged: last_key → 409, bad_index
	// (concurrent removal) → 400, not_found → 404.
	for _, tc := range []struct {
		err    *Error
		status int
	}{
		{Err(409, "last_key", "x"), 409},
		{Err(400, "bad_index", "x"), 400},
		{Err(404, "not_found", "x"), 404},
	} {
		b = newBackend()
		b.err = tc.err
		resp = Handle(context.Background(), http.MethodDelete, path, q2, nil, b)
		if resp.StatusCode != tc.status {
			t.Fatalf("%s: status = %d (want %d)", tc.err.Code, resp.StatusCode, tc.status)
		}
	}

	// Other methods → 405; the route must not be swallowed by /instances.
	b = newBackend()
	for _, m := range []string{http.MethodGet, http.MethodPut} {
		resp = Handle(context.Background(), m, path, q, nil, b)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s keys: status = %d", m, resp.StatusCode)
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("405 path reached backend: %v", b.calls)
	}
}

// TestRoutingEndpoints covers the smart-routing management surface:
// GET/PUT /routing and POST/PUT/DELETE /routing/aliases. Aliases travel
// in the body's "alias" (or ?alias=) — the host matches routes exactly,
// so no path parameters exist.
func TestRoutingEndpoints(t *testing.T) {
	base := "/v0/management"

	// GET /routing → backend view verbatim.
	b := newBackend()
	b.view = map[string]any{"enabled": true, "virtual_models": []any{}}
	resp := Handle(context.Background(), http.MethodGet, base+RoutingPath, nil, nil, b)
	if resp.StatusCode != http.StatusOK || len(b.calls) != 1 || b.calls[0] != "routing:get" {
		t.Fatalf("GET routing: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc["enabled"] != true {
		t.Fatalf("GET routing body: %s", resp.Body)
	}

	// PUT /routing {"enabled":false} → backend toggle.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPut, base+RoutingPath, nil, []byte(`{"enabled":false}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "routing:set:false" {
		t.Fatalf("PUT routing: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	// Missing/ambiguous enabled → 400, backend untouched; other methods 405.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPut, base+RoutingPath, nil, []byte(`{}`), b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("PUT routing empty: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	_ = json.Unmarshal(resp.Body, &doc)
	if e, _ := doc["error"].(map[string]any); e["code"] != "invalid_routing" {
		t.Fatalf("PUT routing empty error = %s", resp.Body)
	}
	for _, m := range []string{http.MethodPost, http.MethodDelete} {
		if resp = Handle(context.Background(), m, base+RoutingPath, nil, nil, newBackend()); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s routing: status = %d", m, resp.StatusCode)
		}
	}

	// GET /routing/status → the slim sync surface, dispatched BEFORE the
	// generic /routing suffix; non-GET methods are refused.
	b = newBackend()
	b.routingStatus = map[string]any{"routing": map[string]any{"record": map[string]any{"state": "synced"}}, "sync": map[string]any{}}
	resp = Handle(context.Background(), http.MethodGet, base+RoutingStatusPath, nil, nil, b)
	if resp.StatusCode != http.StatusOK || len(b.calls) != 1 || b.calls[0] != "routing:status" {
		t.Fatalf("GET routing/status: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("GET routing/status body: %s", resp.Body)
	}
	if _, ok := doc["routing"].(map[string]any)["record"]; !ok {
		t.Fatalf("routing/status lost the record branch: %s", resp.Body)
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if resp = Handle(context.Background(), m, base+RoutingStatusPath, nil, nil, newBackend()); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s routing/status: status = %d", m, resp.StatusCode)
		}
	}

	// POST /routing/aliases creates; response is the backend's view.
	b = newBackend()
	b.view = map[string]any{"alias": "api-auto"}
	resp = Handle(context.Background(), http.MethodPost, base+RoutingAliasesPath, nil,
		[]byte(`{"alias":"api-auto","display_name":"Auto","targets":[{"model":"inst-a/m1","reasoning":"low"}]}`), b)
	if resp.StatusCode != http.StatusCreated || b.calls[0] != "routing:create:api-auto" {
		t.Fatalf("POST aliases: status=%d calls=%v", resp.StatusCode, b.calls)
	}

	// POST without alias → missing_alias; empty targets → invalid_target;
	// empty target model → invalid_target. Backend untouched in all cases.
	for _, tc := range []struct {
		body string
		code string
	}{
		{`{"targets":[{"model":"m1"}]}`, "missing_alias"},
		{`{"alias":"a","targets":[]}`, "invalid_target"},
		{`{"alias":"a","targets":[{"model":" "}]}`, "invalid_target"},
		{`{"alias":"a","targets":[{"model":"` + strings.Repeat("x", maxNameLen+1) + `"}]}`, "invalid_target"},
	} {
		b = newBackend()
		resp = Handle(context.Background(), http.MethodPost, base+RoutingAliasesPath, nil, []byte(tc.body), b)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST %s: status = %d (want 400)", tc.body, resp.StatusCode)
		}
		_ = json.Unmarshal(resp.Body, &doc)
		if e, _ := doc["error"].(map[string]any); e["code"] != tc.code {
			t.Fatalf("POST %s: error = %s (want %s)", tc.body, resp.Body, tc.code)
		}
		if len(b.calls) != 0 {
			t.Fatalf("POST %s reached backend: %v", tc.body, b.calls)
		}
	}
	// Backend-side validation failures surface unchanged (409 conflict).
	b = newBackend()
	b.err = Err(http.StatusConflict, "alias_exists", "alias api-auto already exists")
	resp = Handle(context.Background(), http.MethodPost, base+RoutingAliasesPath, nil,
		[]byte(`{"alias":"api-auto","targets":[{"model":"m1"}]}`), b)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("POST conflict: status = %d", resp.StatusCode)
	}
	_ = json.Unmarshal(resp.Body, &doc)
	if e, _ := doc["error"].(map[string]any); e["code"] != "alias_exists" {
		t.Fatalf("POST conflict error = %s", resp.Body)
	}

	// PUT /routing/aliases partial update; alias via body or ?alias=.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPut, base+RoutingAliasesPath, nil,
		[]byte(`{"alias":"api-auto","enabled":false}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "routing:update:api-auto" {
		t.Fatalf("PUT aliases: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPut, base+RoutingAliasesPath,
		url.Values{"alias": {"api-auto"}}, []byte(`{"display_name":"Renamed"}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "routing:update:api-auto" {
		t.Fatalf("PUT aliases ?alias=: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	// Empty patch / missing alias → 400, backend untouched.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPut, base+RoutingAliasesPath, nil, []byte(`{"alias":"a"}`), b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("PUT empty patch: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPut, base+RoutingAliasesPath, nil, []byte(`{"enabled":true}`), b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("PUT missing alias: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	_ = json.Unmarshal(resp.Body, &doc)
	if e, _ := doc["error"].(map[string]any); e["code"] != "missing_alias" {
		t.Fatalf("PUT missing alias error = %s", resp.Body)
	}
	// PUT targets present-but-empty → invalid_target.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPut, base+RoutingAliasesPath, nil,
		[]byte(`{"alias":"a","targets":[]}`), b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("PUT empty targets: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	// Backend 404 surfaces unchanged.
	b = newBackend()
	b.err = Err(http.StatusNotFound, "alias_not_found", "alias ghost not found")
	resp = Handle(context.Background(), http.MethodPut, base+RoutingAliasesPath, nil,
		[]byte(`{"alias":"ghost","enabled":false}`), b)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("PUT 404: status = %d", resp.StatusCode)
	}

	// DELETE /routing/aliases via ?alias= or body "alias".
	b = newBackend()
	resp = Handle(context.Background(), http.MethodDelete, base+RoutingAliasesPath,
		url.Values{"alias": {"api-auto"}}, nil, b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "routing:delete:api-auto" {
		t.Fatalf("DELETE ?alias=: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodDelete, base+RoutingAliasesPath, nil,
		[]byte(`{"alias":"api-auto"}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "routing:delete:api-auto" {
		t.Fatalf("DELETE body: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	// DELETE without alias → missing_alias; backend 404 surfaces.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodDelete, base+RoutingAliasesPath, nil, nil, b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("DELETE missing alias: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	b.err = Err(http.StatusNotFound, "alias_not_found", "x")
	resp = Handle(context.Background(), http.MethodDelete, base+RoutingAliasesPath,
		url.Values{"alias": {"ghost"}}, nil, b)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("DELETE 404: status = %d", resp.StatusCode)
	}

	// POST /routing/aliases/preview dry-runs a declaration: the alias
	// comes from the body (create-shaped) or ?alias= (update-shaped);
	// the backend's report is returned verbatim with 200.
	b = newBackend()
	b.view = map[string]any{"valid": true, "reasoning": map[string]any{"state": "ok"}}
	resp = Handle(context.Background(), http.MethodPost, base+RoutingAliasesPreviewPath, nil,
		[]byte(`{"alias":"api-auto","reasoning_mode":"auto","targets":[{"model":"inst-a/m1"}]}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "routing:preview:api-auto" {
		t.Fatalf("preview: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	// ?alias= selects the update-shaped preview; missing alias → 400;
	// non-POST → 405; the longer suffix must not be swallowed by
	// /routing/aliases.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, base+RoutingAliasesPreviewPath,
		url.Values{"alias": {"coding-auto"}}, []byte(`{"targets":[{"model":"inst-a/m1"}]}`), b)
	if resp.StatusCode != http.StatusOK || b.calls[0] != "routing:preview:coding-auto" {
		t.Fatalf("preview ?alias=: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodPost, base+RoutingAliasesPreviewPath, nil,
		[]byte(`{"targets":[{"model":"m1"}]}`), b)
	if resp.StatusCode != http.StatusBadRequest || len(b.calls) != 0 {
		t.Fatalf("preview missing alias: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	b = newBackend()
	resp = Handle(context.Background(), http.MethodGet, base+RoutingAliasesPreviewPath, nil, nil, b)
	if resp.StatusCode != http.StatusMethodNotAllowed || len(b.calls) != 0 {
		t.Fatalf("GET preview: status=%d calls=%v", resp.StatusCode, b.calls)
	}

	// GET /routing/aliases and the unknown /routing subpath behavior:
	// aliases rejects GET (405) while "/routing/x" falls to unknown_route.
	b = newBackend()
	resp = Handle(context.Background(), http.MethodGet, base+RoutingAliasesPath, nil, nil, b)
	if resp.StatusCode != http.StatusMethodNotAllowed || len(b.calls) != 0 {
		t.Fatalf("GET aliases: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	resp = Handle(context.Background(), http.MethodGet, base+"/routing/nope", nil, nil, newBackend())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("/routing/nope: status = %d", resp.StatusCode)
	}
}

// TestHandleRoutingModels covers GET /routing/models: the backend's
// candidate list renders as {"models":[{id,providers}]}, a nil list keeps
// the [] shape, non-GET methods 405 without reaching the backend, and a
// backend 502 host_models_unavailable surfaces unchanged.
func TestHandleRoutingModels(t *testing.T) {
	base := "/v0/management"

	b := newBackend()
	b.routingModels = []RoutingModel{{ID: "inst-a/m1", Providers: []string{"provider-hub"}}, {ID: "gpt-4o", Providers: []string{"copilot", "oauth"}}}
	resp := Handle(context.Background(), http.MethodGet, base+RoutingModelsPath, nil, nil, b)
	if resp.StatusCode != http.StatusOK || len(b.calls) != 1 || b.calls[0] != "routing:models" {
		t.Fatalf("GET models: status=%d calls=%v", resp.StatusCode, b.calls)
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	models, _ := doc["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models = %s", resp.Body)
	}
	first, _ := models[0].(map[string]any)
	if first["id"] != "inst-a/m1" {
		t.Fatalf("first model = %s", resp.Body)
	}
	second, _ := models[1].(map[string]any)
	provs, _ := second["providers"].([]any)
	if len(provs) != 2 {
		t.Fatalf("providers = %s", resp.Body)
	}

	// Nil list → [] (datalist never sees null).
	b = newBackend()
	resp = Handle(context.Background(), http.MethodGet, base+RoutingModelsPath, nil, nil, b)
	if !strings.Contains(string(resp.Body), `"models":[]`) {
		t.Fatalf("empty body = %s", resp.Body)
	}

	// Non-GET → 405, backend untouched.
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		b = newBackend()
		if resp = Handle(context.Background(), m, base+RoutingModelsPath, nil, nil, b); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s models: status = %d", m, resp.StatusCode)
		}
		if len(b.calls) != 0 {
			t.Fatalf("%s models reached backend: %v", m, b.calls)
		}
	}

	// Backend 502 host_models_unavailable passes through (no fallback).
	b = newBackend()
	b.err = Err(http.StatusBadGateway, "host_models_unavailable", "host.auth.models failed")
	resp = Handle(context.Background(), http.MethodGet, base+RoutingModelsPath, nil, nil, b)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("host error: status = %d", resp.StatusCode)
	}
	_ = json.Unmarshal(resp.Body, &doc)
	if e, _ := doc["error"].(map[string]any); e["code"] != "host_models_unavailable" {
		t.Fatalf("error = %s", resp.Body)
	}
}
