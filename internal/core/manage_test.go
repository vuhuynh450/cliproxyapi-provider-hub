package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// testStaticCatalog keeps instance models from config (no upstream calls).
type testStaticCatalog struct{}

func (testStaticCatalog) Models(inst *Instance) []string {
	out := make([]string, len(inst.Models))
	copy(out, inst.Models)
	return out
}
func (testStaticCatalog) Sync(Config) {}
func (testStaticCatalog) Stop()       {}

func newManagedService(t *testing.T, host *fakeHost) *Service {
	t.Helper()
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return s
}

func overlayPathOf(host *fakeHost) string {
	return filepath.Join(host.authDir, overlayFileName)
}

func readOverlay(t *testing.T, host *fakeHost) overlay {
	t.Helper()
	raw, err := os.ReadFile(overlayPathOf(host))
	if err != nil {
		return overlay{Instances: map[string]*overlayEntry{}}
	}
	var ov overlay
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatalf("overlay parse: %v", err)
	}
	if ov.Instances == nil {
		ov.Instances = map[string]*overlayEntry{}
	}
	return ov
}

func authFileHasFlag(t *testing.T, host *fakeHost, instance, flag string, want any) bool {
	t.Helper()
	entries, err := os.ReadDir(host.authDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, _ := os.ReadFile(filepath.Join(host.authDir, e.Name()))
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil || doc["instance"] != instance {
			continue
		}
		if got, ok := doc[flag]; !ok || got != want {
			return false
		}
	}
	return true
}

func authFilesFor(host *fakeHost, instance string) []string {
	var out []string
	entries, _ := os.ReadDir(host.authDir)
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(host.authDir, e.Name()))
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil && doc["instance"] == instance {
			out = append(out, e.Name())
		}
	}
	return out
}

// TestMgmtCreatePersistDelete covers the managed-instance lifecycle:
// create persists the overlay + mints auth files; delete removes both.
func TestMgmtCreatePersistDelete(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	view, err := s.CreateInstance(management.InstanceSpec{
		ID: "ui-1", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9909",
		Keys: []string{"ui-key-1"}, AllowPrivateUpstream: true,
	})
	if err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	if view["id"] != "ui-1" || view["managed"] != true {
		t.Fatalf("view = %v", view)
	}
	// Overlay persisted with the full spec (keys included — same exposure
	// level as the minted auth files).
	ov := readOverlay(t, host)
	e := ov.Instances["ui-1"]
	if e == nil || e.Spec == nil || e.Spec.BaseURL != "http://127.0.0.1:9909" || len(e.Spec.Keys) != 1 {
		t.Fatalf("overlay = %+v", e)
	}
	if len(authFilesFor(host, "ui-1")) != 1 {
		t.Fatalf("minted files = %v", authFilesFor(host, "ui-1"))
	}
	// Instance is effective.
	if s.current().Config.Instances["ui-1"] == nil {
		t.Fatal("ui-1 missing from effective config")
	}

	if err := s.DeleteInstance("ui-1"); err != nil {
		t.Fatalf("DeleteInstance: %v", err)
	}
	if s.current().Config.Instances["ui-1"] != nil {
		t.Fatal("ui-1 still in effective config")
	}
	if len(authFilesFor(host, "ui-1")) != 0 {
		t.Fatalf("auth files remain: %v", authFilesFor(host, "ui-1"))
	}
	if e := readOverlay(t, host).Instances["ui-1"]; e != nil {
		t.Fatalf("overlay entry remains: %+v", e)
	}
}

func mgmtErrCode(err error) string {
	var me *management.Error
	if errors.As(err, &me) {
		return me.Code
	}
	return ""
}

// TestMgmtDeleteConfigOwned: config-owned instances cannot be deleted via
// the API — they belong to the YAML author.
func TestMgmtDeleteConfigOwned(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if err := s.DeleteInstance("ollama-cloud"); mgmtErrCode(err) != "config_owned" {
		t.Fatalf("err = %v", err)
	}
	if err := s.DeleteInstance("ghost"); mgmtErrCode(err) != "not_found" {
		t.Fatalf("err = %v", err)
	}
}

// TestMgmtDisableEnable: disable writes disabled:true on the instance's
// auth files (host retracts models — verified mechanism), Classify gates
// execution, enable restores.
func TestMgmtDisableEnable(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	if _, err := s.SetInstanceDisabled("ollama-cloud", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if !s.current().Config.Instances["ollama-cloud"].Disabled {
		t.Fatal("instance not marked disabled")
	}
	if !authFileHasFlag(t, host, "ollama-cloud", "disabled", true) {
		t.Fatal("auth files missing disabled:true")
	}
	// Defense-in-depth: executor/binding gate rejects disabled instance.
	if tr := s.Classify("ollama-cloud", "oc-key-1", ""); tr.Accepted() {
		t.Fatalf("disabled instance classified %v", tr)
	}
	if s.Instance("ollama-cloud") != nil {
		t.Fatal("executor Deps.Instance visible for disabled instance")
	}
	// The overlay tombstone exists without a spec.
	e := readOverlay(t, host).Instances["ollama-cloud"]
	if e == nil || e.Spec != nil || !e.Disabled {
		t.Fatalf("overlay entry = %+v", e)
	}

	if _, err := s.SetInstanceDisabled("ollama-cloud", false); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if s.current().Config.Instances["ollama-cloud"].Disabled {
		t.Fatal("instance still disabled")
	}
	if !authFileHasFlag(t, host, "ollama-cloud", "disabled", nil) {
		// flag removed → lookup fails (doc[flag] absent). Simpler: assert
		// no file carries disabled:true.
		for _, f := range authFilesFor(host, "ollama-cloud") {
			raw, _ := os.ReadFile(filepath.Join(host.authDir, f))
			var doc map[string]any
			_ = json.Unmarshal(raw, &doc)
			if doc["disabled"] == true {
				t.Fatalf("file %s still disabled", f)
			}
		}
	}
	if tr := s.Classify("ollama-cloud", "oc-key-1", ""); !tr.Accepted() {
		t.Fatalf("re-enabled instance classified %v", tr)
	}
	if e := readOverlay(t, host).Instances["ollama-cloud"]; e != nil {
		t.Fatalf("enable tombstone remains: %+v", e)
	}
}

// TestMgmtDisabledMintSkip: a disabled instance mints no credentials.
func TestMgmtDisabledMintSkip(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.CreateInstance(management.InstanceSpec{
		ID: "ui-2", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9909",
		Keys: []string{"uk"}, AllowPrivateUpstream: true, Disabled: true,
	}); err != nil {
		t.Fatalf("create disabled: %v", err)
	}
	if len(authFilesFor(host, "ui-2")) != 0 {
		t.Fatalf("disabled instance minted files: %v", authFilesFor(host, "ui-2"))
	}
}

// TestMgmtOverlaySurvivesReconfigure: a host reconfigure re-applies the
// overlay on top of the fresh base document.
func TestMgmtOverlaySurvivesReconfigure(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.CreateInstance(management.InstanceSpec{
		ID: "ui-1", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9909",
		Keys: []string{"ui-key-1"}, AllowPrivateUpstream: true,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.SetInstanceDisabled("provider-b", true); err != nil {
		t.Fatalf("disable provider-b: %v", err)
	}
	// Host pushes a reconfigure (same YAML) — overlay must re-apply.
	if err := s.Configure([]byte(testConfigYAML), true); err != nil {
		t.Fatalf("reconfigure: %v", err)
	}
	if s.current().Config.Instances["ui-1"] == nil {
		t.Fatal("managed instance lost after reconfigure")
	}
	if !s.current().Config.Instances["provider-b"].Disabled {
		t.Fatal("disabled state lost after reconfigure")
	}
}

// TestMgmtOverlayRoutingMerge: an overlay-declared routing spec replaces
// the base document's routing section; a rejected spec keeps the base.
func TestMgmtOverlayRoutingMerge(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	// Seed the overlay with a managed routing spec directly (the write
	// path a future UI endpoint uses), then re-apply.
	s.mgmtMu.Lock()
	ov := s.loadOverlay()
	ov.Routing = &config.RoutingSpec{
		VirtualModels: map[string]config.VirtualModelSpec{
			"managed-alias": {Targets: []config.RouteTargetSpec{
				{Model: "ollama-cloud/m1", Provider: "xai"},
			}},
		},
	}
	if err := s.persistOverlay(ov); err != nil {
		s.mgmtMu.Unlock()
		t.Fatalf("persist: %v", err)
	}
	s.reapplyFromOverlay()
	s.mgmtMu.Unlock()
	rt := s.current().Config.Routing
	vm := rt.VirtualModels["managed-alias"]
	if !rt.Enabled || vm == nil || len(vm.Targets) != 1 ||
		vm.Targets[0].Model != "ollama-cloud/m1" || vm.Targets[0].Provider != "xai" {
		t.Fatalf("overlay routing not applied: %+v", rt.VirtualModels)
	}
	// Overlay routing survives a host reconfigure.
	if err := s.Configure([]byte(testConfigYAML), true); err != nil {
		t.Fatalf("reconfigure: %v", err)
	}
	if s.current().Config.Routing.VirtualModels["managed-alias"] == nil {
		t.Fatalf("overlay routing lost after reconfigure")
	}
	// A spec that fails validation is skipped (base routing wins) and
	// surfaces a merge issue instead of wedging the config — same rule
	// as a rejected managed instance.
	s.mgmtMu.Lock()
	ov = s.loadOverlay()
	ov.Routing = &config.RoutingSpec{
		VirtualModels: map[string]config.VirtualModelSpec{
			"bad": {Targets: []config.RouteTargetSpec{{Model: "smart/recursive"}}},
		},
	}
	_ = s.persistOverlay(ov)
	s.reapplyFromOverlay()
	s.mgmtMu.Unlock()
	if s.current().Config.Routing.VirtualModels["managed-alias"] != nil {
		t.Fatalf("invalid overlay routing must fall back to the base config routing")
	}
	var found bool
	for _, iss := range s.current().Issues {
		if iss.Field == "overlay.routing" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected overlay.routing issue: %+v", s.current().Issues)
	}
}

// TestMgmtUpdateInstance: PUT on a config-owned instance converts it to a
// managed overlay entry seeded from its current spec.
func TestMgmtUpdateInstance(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	keys := []string{"oc-key-1"}
	models := []string{"m2"}
	view, err := s.UpdateInstance("ollama-cloud", management.InstancePatch{
		Keys: &keys, Models: &models,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	inst := s.current().Config.Instances["ollama-cloud"]
	if len(inst.Keys) != 1 || inst.Keys[0] != "oc-key-1" || len(inst.Models) != 1 || inst.Models[0] != "m2" {
		t.Fatalf("inst = %+v", inst)
	}
	if view["managed"] != true {
		t.Fatalf("view managed flag missing: %v", view)
	}
	e := readOverlay(t, host).Instances["ollama-cloud"]
	if e == nil || e.Spec == nil || e.Spec.BaseURL != "http://127.0.0.1:9901" {
		t.Fatalf("managed entry = %+v", e)
	}
	// The dropped key's auth file must be pruned on next reconcile.
	for _, f := range authFilesFor(host, "ollama-cloud") {
		raw, _ := os.ReadFile(filepath.Join(host.authDir, f))
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		if doc["upstream_key"] == "oc-key-2" {
			t.Fatalf("oc-key-2 file should have been pruned: %v", f)
		}
	}
}

// TestMgmtSSRFReject: management path is strict — private literals, http
// schemes and metadata IPs are rejected even when DNS never runs.
func TestMgmtSSRFReject(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	for _, base := range []string{
		"https://169.254.169.254", "http://127.0.0.1:9902", "file:///etc/passwd",
		"https://10.0.0.1", "https://[::1]",
	} {
		if _, err := s.CreateInstance(management.InstanceSpec{
			ID: "bad", Adapter: "openai-compat", BaseURL: base, Keys: []string{"k"},
		}); err == nil {
			t.Fatalf("%s accepted", base)
		}
	}
}

// TestMgmtRefreshInstance covers the refresh route behavior.
func TestMgmtRefreshInstance(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if err := s.RefreshInstance(context.Background(), "ghost"); mgmtErrCode(err) != "not_found" {
		t.Fatalf("refresh unknown instance: %v", err)
	}
	// Static catalog lacks Refresh → 501.
	if err := s.RefreshInstance(context.Background(), "ollama-cloud"); mgmtErrCode(err) != "not_supported" {
		t.Fatalf("static catalog refresh: %v", err)
	}
}

// fakeQuotaCatalog extends the static catalog with the quota hooks:
// canned per-key quota entries plus a record of Invalidate calls.
type fakeQuotaCatalog struct {
	testStaticCatalog
	quotaCalls  int
	invalidated []string
	quota       map[string]catalog.QuotaEntry
}

func (f *fakeQuotaCatalog) InstanceQuota(_ context.Context, inst *Instance) map[string]catalog.QuotaEntry {
	f.quotaCalls++
	out := make(map[string]catalog.QuotaEntry, len(inst.Keys))
	for _, k := range inst.Keys {
		out[k] = f.quota[k]
	}
	return out
}

func (f *fakeQuotaCatalog) InvalidateInstanceQuota(inst *Instance) {
	f.invalidated = append(f.invalidated, inst.ID)
}

// TestMgmtRefreshInstanceQuota: POST /instances/quota invalidates the
// adapter cache first, then answers the full view (masked quota map).
// Unknown ids 404; a catalog without quota hooks still returns the view
// (invalidation is best-effort).
func TestMgmtRefreshInstanceQuota(t *testing.T) {
	host := newFakeHost(t)
	cat := &fakeQuotaCatalog{
		quota: map[string]catalog.QuotaEntry{
			"oc-key-1": {Balance: json.RawMessage(`{"key_balance_usd":5}`)},
		},
	}
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: cat})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	if _, err := s.RefreshInstanceQuota(context.Background(), "ghost"); mgmtErrCode(err) != "not_found" {
		t.Fatalf("quota refresh unknown instance: %v", err)
	}
	view, err := s.RefreshInstanceQuota(context.Background(), "ollama-cloud")
	if err != nil {
		t.Fatalf("RefreshInstanceQuota: %v", err)
	}
	if len(cat.invalidated) != 1 || cat.invalidated[0] != "ollama-cloud" {
		t.Fatalf("InvalidateInstanceQuota calls = %v", cat.invalidated)
	}
	if cat.quotaCalls != 1 {
		t.Fatalf("InstanceQuota calls = %d, want 1", cat.quotaCalls)
	}
	quota, _ := view["quota"].(map[string]catalog.QuotaEntry)
	if len(quota) == 0 {
		t.Fatalf("view missing quota: %v", view)
	}
	entry, ok := quota[auth.MaskKey("oc-key-1")]
	if !ok {
		t.Fatalf("quota not keyed by masked label: %v", quota)
	}
	if !strings.Contains(string(entry.Balance), "key_balance_usd") {
		t.Fatalf("quota entry = %s", entry.Balance)
	}
	// The view is still redacted — no raw key material anywhere.
	raw, _ := json.Marshal(view)
	assertNoKeyFragments(t, raw, []string{"oc-key-1", "oc-key-2", "pb-key-1"})

	// A catalog without the quota hooks: no 501, just a quota-less view.
	s2 := newManagedService(t, newFakeHost(t))
	view2, err := s2.RefreshInstanceQuota(context.Background(), "ollama-cloud")
	if err != nil {
		t.Fatalf("static catalog quota refresh: %v", err)
	}
	if _, has := view2["quota"]; has {
		t.Fatalf("static catalog view carries quota: %v", view2)
	}
}

// TestMgmtQuotaForceRefreshDynamic exercises the real chain:
// RefreshInstanceQuota → Dynamic.InvalidateInstanceQuota →
// ollamacloud.InvalidateBalance → live /api/balance re-fetch. Without
// invalidation the adapter's 1m TTL cache would replay the first read —
// the incrementing server response proves each refresh re-fetched.
func TestMgmtQuotaForceRefreshDynamic(t *testing.T) {
	var balanceCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/balance" {
			http.NotFound(w, r)
			return
		}
		n := atomic.AddInt32(&balanceCalls, 1)
		fmt.Fprintf(w, `{"key_balance_usd":%d}`, n)
	}))
	defer srv.Close()

	yaml := "enabled: true\ninstances:\n  oc:\n    adapter: ollamacloud\n" +
		"    base-url: \"" + srv.URL + "\"\n" +
		"    allow-private-upstream: true\n    keys: [\"qk\"]\n"
	host := newFakeHost(t)
	up := upstream.NewDirect(nil)
	// No Sync: quota reads do not need the discovery loop running.
	dyn := catalog.NewDynamic(up, nil, nil)
	s := New(host, "test", Options{Upstream: up, Catalog: dyn})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(yaml), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	quotaUSD := func(view map[string]any) string {
		t.Helper()
		quota, _ := view["quota"].(map[string]catalog.QuotaEntry)
		entry, ok := quota[auth.MaskKey("qk")]
		if !ok {
			t.Fatalf("view missing masked quota: %v", view)
		}
		var doc struct {
			USD int `json:"key_balance_usd"`
		}
		if err := json.Unmarshal(entry.Balance, &doc); err != nil {
			t.Fatalf("balance doc: %v", err)
		}
		return fmt.Sprint(doc.USD)
	}

	view, err := s.RefreshInstanceQuota(context.Background(), "oc")
	if err != nil {
		t.Fatalf("refresh #1: %v", err)
	}
	if got := quotaUSD(view); got != "1" {
		t.Fatalf("first refresh balance = %s (want 1)", got)
	}
	view, err = s.RefreshInstanceQuota(context.Background(), "oc")
	if err != nil {
		t.Fatalf("refresh #2: %v", err)
	}
	if got := quotaUSD(view); got != "2" {
		t.Fatalf("second refresh balance = %s (want 2 — invalidate must drop the TTL cache)", got)
	}

	// Disabled instances still report quota: the credential owns a
	// balance upstream even though it publishes no models.
	if _, err := s.SetInstanceDisabled("oc", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	view, err = s.RefreshInstanceQuota(context.Background(), "oc")
	if err != nil {
		t.Fatalf("disabled refresh: %v", err)
	}
	if view["disabled"] != true {
		t.Fatalf("view not marked disabled: %v", view)
	}
	if got := quotaUSD(view); got != "3" {
		t.Fatalf("disabled refresh balance = %s (want 3)", got)
	}
}

// TestMgmtServedAt: every instance view entry carries a served_at
// timestamp (RFC3339 UTC) so the UI can compute quota-reset countdowns
// against the server clock instead of the client's.
func TestMgmtServedAt(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	views, _ := s.ListInstances()["instances"].([]map[string]any)
	if len(views) == 0 {
		t.Fatal("no instance views")
	}
	for _, v := range views {
		raw, _ := v["served_at"].(string)
		ts, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			t.Fatalf("instance %v served_at %q: %v", v["id"], raw, err)
		}
		if d := time.Since(ts); d < 0 || d > time.Minute {
			t.Fatalf("instance %v served_at skew: %v", v["id"], d)
		}
	}
}

// TestMgmtKeyMasking: instance views must never carry raw keys.
func TestMgmtKeyMasking(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	out, _ := json.Marshal(s.ListInstances())
	if strings.Contains(string(out), "oc-key-1") || strings.Contains(string(out), "pb-key-1") {
		t.Fatalf("raw key leaked: %s", out)
	}
	out, _ = json.Marshal(s.StatusPayload())
	if strings.Contains(string(out), "oc-key-1") {
		t.Fatalf("status leaks raw key: %s", out)
	}
}

// assertNoKeyFragments fails when raw contains any >4-char run of any
// configured key — the redaction contract for every management response
// (labels, auth_file names, quota maps, error strings included).
func assertNoKeyFragments(t *testing.T, body []byte, keys []string) {
	t.Helper()
	raw := string(body)
	for _, key := range keys {
		if key == "" {
			continue
		}
		for l := 5; l <= len(key); l++ {
			for i := 0; i+l <= len(key); i++ {
				if frag := key[i : i+l]; strings.Contains(raw, frag) {
					t.Fatalf("response leaks %d-char key fragment %q", l, frag)
				}
			}
		}
	}
}

// TestMgmtRedactionSweep marshals EVERY management surface — /status,
// /instances, per-instance models, create/update views — and asserts no
// key fragment >4 chars appears anywhere, including a UI-created instance.
func TestMgmtRedactionSweep(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	keys := []string{"oc-key-1", "oc-key-2", "pb-key-1"}

	// A UI-created instance adds its own key to the sweep and exercises
	// the POST/PUT response views.
	uiKey := "ui-secret-key-987654321"
	if _, err := s.CreateInstance(management.InstanceSpec{
		ID: "ui-red", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9909",
		Keys: []string{uiKey}, Models: []string{"m1"}, AllowPrivateUpstream: true,
	}); err != nil {
		t.Fatalf("create ui-red: %v", err)
	}
	keys = append(keys, uiKey)

	render := func(name string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s marshal: %v", name, err)
		}
		assertNoKeyFragments(t, raw, keys)
	}
	render("status", s.StatusPayload())
	render("instances", s.ListInstances())
	for _, id := range []string{"ollama-cloud", "provider-b", "ui-red"} {
		v, err := s.InstanceModels(id)
		if err != nil {
			t.Fatalf("models %s: %v", id, err)
		}
		render("models/"+id, v)
	}
	// Update view (re-marshals the masked key rows).
	newKeys := []string{"ui-secret-key-abcdefgh"}
	view, err := s.UpdateInstance("ui-red", management.InstancePatch{Keys: &newKeys})
	if err != nil {
		t.Fatalf("update ui-red: %v", err)
	}
	render("update-view", view)
	keys = append(keys, newKeys[0])
	render("status-after-update", s.StatusPayload())
}

// TestMgmtInstanceKeys covers the per-key operations: POST appends with
// trimming + dedupe (existing order preserved), a duplicates-only request
// returns the view untouched, DELETE removes by index, and the guards —
// last_key (409), bad_index (400), not_found (404), empty_keys (400).
func TestMgmtInstanceKeys(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	// Append to a config-owned instance converts it to managed (same as
	// PUT). ollama-cloud starts with keys [oc-key-1, oc-key-2].
	view, err := s.AddInstanceKeys("ollama-cloud", []string{" k3 ", "oc-key-1", "", "k3", "k4"})
	if err != nil {
		t.Fatalf("AddInstanceKeys: %v", err)
	}
	inst := s.current().Config.Instances["ollama-cloud"]
	if got, want := inst.Keys, []string{"oc-key-1", "oc-key-2", "k3", "k4"}; !equalStrs(got, want) {
		t.Fatalf("keys = %v (want %v)", got, want)
	}
	if view["managed"] != true {
		t.Fatalf("view managed flag missing: %v", view)
	}
	// The view masks labels — raw key material must not appear.
	raw, _ := json.Marshal(view)
	for _, k := range []string{"oc-key-1", "oc-key-2", "k3", "k4"} {
		if strings.Contains(string(raw), k) {
			t.Fatalf("view leaks key %q: %s", k, raw)
		}
	}
	// New keys mint auth files; overlay carries them for restart rebuild.
	e := readOverlay(t, host).Instances["ollama-cloud"]
	if e == nil || e.Spec == nil || len(e.Spec.Keys) != 4 {
		t.Fatalf("overlay entry = %+v", e)
	}
	if len(authFilesFor(host, "ollama-cloud")) != 4 {
		t.Fatalf("auth files = %v", authFilesFor(host, "ollama-cloud"))
	}
	// keys[] view rows carry sequential indexes matching spec order.
	rows, _ := view["keys"].([]map[string]any)
	if len(rows) != 4 || rows[2]["index"] != 2 {
		t.Fatalf("key rows = %v", rows)
	}

	// Duplicates-only request: no rebuild, same view back (200 no-op).
	view2, err := s.AddInstanceKeys("ollama-cloud", []string{"k3", " oc-key-2 "})
	if err != nil {
		t.Fatalf("dupes AddInstanceKeys: %v", err)
	}
	if len(s.current().Config.Instances["ollama-cloud"].Keys) != 4 || view2 == nil {
		t.Fatalf("dupes changed state: %v", view2)
	}

	// All-empty input is rejected, not a no-op.
	if _, err := s.AddInstanceKeys("ollama-cloud", []string{" ", ""}); mgmtErrCode(err) != "empty_keys" {
		t.Fatalf("empty keys: %v", err)
	}
	if _, err := s.AddInstanceKeys("ghost", []string{"k"}); mgmtErrCode(err) != "not_found" {
		t.Fatalf("unknown add: %v", err)
	}

	// Remove by index — the minted file for that key is retracted.
	if view, err = s.RemoveInstanceKey("ollama-cloud", 0); err != nil {
		t.Fatalf("RemoveInstanceKey: %v", err)
	}
	inst = s.current().Config.Instances["ollama-cloud"]
	if got, want := inst.Keys, []string{"oc-key-2", "k3", "k4"}; !equalStrs(got, want) {
		t.Fatalf("keys after remove = %v (want %v)", got, want)
	}
	for _, f := range authFilesFor(host, "ollama-cloud") {
		fraw, _ := os.ReadFile(filepath.Join(host.authDir, f))
		var doc map[string]any
		_ = json.Unmarshal(fraw, &doc)
		if doc["upstream_key"] == "oc-key-1" {
			t.Fatalf("oc-key-1 file should have been pruned: %v", f)
		}
	}

	// Guards: bad index (neg, len), unknown instance, then drain to one
	// key and confirm last_key is refused.
	for _, idx := range []int{-1, 3, 99} {
		if _, err := s.RemoveInstanceKey("ollama-cloud", idx); mgmtErrCode(err) != "bad_index" {
			t.Fatalf("index %d: %v", idx, err)
		}
	}
	if _, err := s.RemoveInstanceKey("ghost", 0); mgmtErrCode(err) != "not_found" {
		t.Fatalf("unknown remove: %v", err)
	}
	// provider-b carries exactly one config-owned key.
	if _, err := s.RemoveInstanceKey("provider-b", 0); mgmtErrCode(err) != "last_key" {
		t.Fatalf("last_key: %v", err)
	}
	// Down to two keys, remove once, then the final removal is refused.
	if _, err := s.RemoveInstanceKey("ollama-cloud", 0); err != nil {
		t.Fatalf("remove #2: %v", err)
	}
	if _, err := s.RemoveInstanceKey("ollama-cloud", 0); err != nil {
		t.Fatalf("remove #3: %v", err)
	}
	if _, err := s.RemoveInstanceKey("ollama-cloud", 0); mgmtErrCode(err) != "last_key" {
		t.Fatalf("last_key after drain: %v", err)
	}
	if got := s.current().Config.Instances["ollama-cloud"].Keys; len(got) != 1 || got[0] != "k4" {
		t.Fatalf("final keys = %v", got)
	}
}

// ---------------------------------------------------------------------------
// smart routing management
// ---------------------------------------------------------------------------

// newRoutingManagedService builds a managed service on the routing test
// config (inst-a + the coding-auto alias).
func newRoutingManagedService(t *testing.T, host *fakeHost) *Service {
	t.Helper()
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(testRoutingYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return s
}

// forAuthHas reports whether ModelsForAuth publishes wantID for instID.
func forAuthHas(s *Service, instID, wantID string) bool {
	res := s.ModelsForAuth(nil, map[string]string{"instance": instID},
		[]byte(`{"type":"provider-hub","instance":"`+instID+`","upstream_key":"ka-1"}`))
	for _, m := range res.Models {
		if m.ID == wantID {
			return true
		}
	}
	return false
}

// TestMgmtRoutingLifecycle covers create→persist→publish→reconfigure→
// delete for a UI-managed alias, plus the config-owned delete semantics
// (the overlay spec supersedes the base routing section wholesale).
func TestMgmtRoutingLifecycle(t *testing.T) {
	host := newFakeHost(t)
	s := newRoutingManagedService(t, host)

	// Create: enabled by default; the view carries the published ids.
	view, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "api-auto", DisplayName: "Auto",
		Targets: []management.RoutingTargetRequest{{Model: "inst-a/m1", Reasoning: "low"}},
	})
	if err != nil {
		t.Fatalf("CreateVirtualModel: %v", err)
	}
	if view["alias"] != "api-auto" || view["enabled"] != true {
		t.Fatalf("view = %v", view)
	}
	ids, _ := view["public_ids"].([]string)
	if !contains(ids, "smart/api-auto") || len(ids) != 1 {
		t.Fatalf("public_ids = %v", ids)
	}
	if _, ok := view["legacy_ids"]; ok {
		t.Fatalf("legacy_ids must not be rendered: %v", view)
	}
	// Overlay persisted with the spec (disabled inverted from enabled).
	ov := readOverlay(t, host)
	vms := ov.Routing.VirtualModels["api-auto"]
	if ov.Routing == nil || len(vms.Targets) != 1 ||
		vms.Targets[0].Model != "inst-a/m1" || vms.Targets[0].Reasoning != "low" || vms.Disabled {
		t.Fatalf("overlay routing = %+v", ov.Routing)
	}
	// Published via model.for_auth + catalog push stamped the auth file.
	if !forAuthHas(s, "inst-a", "smart/api-auto") {
		t.Fatal("api-auto not published after create")
	}
	pushed := false
	for _, f := range authFilesFor(host, "inst-a") {
		raw, _ := os.ReadFile(filepath.Join(host.authDir, f))
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil && doc["catalog_rev"] != nil {
			pushed = true
		}
	}
	if !pushed {
		t.Fatal("create did not push catalog_rev onto inst-a auth files")
	}
	// Duplicate create → 409 alias_exists.
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias:   "api-auto",
		Targets: []management.RoutingTargetRequest{{Model: "inst-a/m1"}},
	}); mgmtErrCode(err) != "alias_exists" {
		t.Fatalf("duplicate create: %v", err)
	}
	// Host reconfigure re-applies the overlay: the alias survives and
	// still publishes.
	if err := s.Configure([]byte(testRoutingYAML), true); err != nil {
		t.Fatalf("reconfigure: %v", err)
	}
	if s.current().Config.Routing.VirtualModels["api-auto"] == nil {
		t.Fatal("api-auto lost after reconfigure")
	}
	if !forAuthHas(s, "inst-a", "smart/api-auto") {
		t.Fatal("api-auto not published after reconfigure")
	}
	// Delete → alias gone from the effective config and the publish set.
	if err := s.DeleteVirtualModel("api-auto"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if s.current().Config.Routing.VirtualModels["api-auto"] != nil {
		t.Fatal("api-auto still effective")
	}
	if forAuthHas(s, "inst-a", "smart/api-auto") {
		t.Fatal("api-auto still published after delete")
	}
	if err := s.DeleteVirtualModel("api-auto"); mgmtErrCode(err) != "alias_not_found" {
		t.Fatalf("second delete: %v", err)
	}
	// Config-owned aliases delete through the same route (the overlay
	// spec replaces the base routing section wholesale).
	if err := s.DeleteVirtualModel("coding-auto"); err != nil {
		t.Fatalf("delete config-owned: %v", err)
	}
	if s.current().Config.Routing.VirtualModels["coding-auto"] != nil {
		t.Fatal("coding-auto still effective")
	}
	if forAuthHas(s, "inst-a", "smart/coding-auto") {
		t.Fatal("coding-auto still published")
	}
	// The overlay still carries the (now alias-less) routing section so
	// the base document cannot resurrect it.
	if ov := readOverlay(t, host); ov.Routing == nil {
		t.Fatal("overlay routing dropped — base section would resurrect")
	}
}

// TestMgmtRoutingUpdateAndToggle covers the partial PUT semantics
// (absent fields keep their value, targets replace wholesale), the
// routing-wide enabled toggle, and validation/conflict error codes.
func TestMgmtRoutingUpdateAndToggle(t *testing.T) {
	host := newFakeHost(t)
	s := newRoutingManagedService(t, host)

	// Partial update: display_name only — enabled + targets are kept.
	name := "Renamed Auto"
	if _, err := s.UpdateVirtualModel("coding-auto", management.RoutingAliasPatch{DisplayName: &name}); err != nil {
		t.Fatalf("update display_name: %v", err)
	}
	vm := s.current().Config.Routing.VirtualModels["coding-auto"]
	if !vm.Enabled || vm.DisplayName != "Renamed Auto" || len(vm.Targets) != 1 {
		t.Fatalf("vm after display_name patch = %+v", vm)
	}
	// Disable the alias → it stops publishing; the config entry stays.
	off := false
	if _, err := s.UpdateVirtualModel("coding-auto", management.RoutingAliasPatch{Enabled: &off}); err != nil {
		t.Fatalf("disable alias: %v", err)
	}
	if s.current().Config.Routing.VirtualModels["coding-auto"].Enabled {
		t.Fatal("alias still enabled")
	}
	if forAuthHas(s, "inst-a", "smart/coding-auto") {
		t.Fatal("disabled alias still published")
	}
	// targets replaces the whole list.
	targets := []management.RoutingTargetRequest{{Model: "inst-a/m1", Reasoning: "high"}}
	if _, err := s.UpdateVirtualModel("coding-auto", management.RoutingAliasPatch{Enabled: boolRef(true), Targets: &targets}); err != nil {
		t.Fatalf("update targets: %v", err)
	}
	vm = s.current().Config.Routing.VirtualModels["coding-auto"]
	if !vm.Enabled || len(vm.Targets) != 1 || vm.Targets[0].Reasoning != "high" {
		t.Fatalf("vm after targets patch = %+v", vm)
	}
	if !forAuthHas(s, "inst-a", "smart/coding-auto") {
		t.Fatal("re-enabled alias not published")
	}
	// Unknown alias → 404; nested smart/ target → invalid_target; an
	// alias colliding with an instance id → invalid_routing.
	if _, err := s.UpdateVirtualModel("ghost", management.RoutingAliasPatch{Enabled: &off}); mgmtErrCode(err) != "alias_not_found" {
		t.Fatalf("update ghost: %v", err)
	}
	bad := []management.RoutingTargetRequest{{Model: "inst-a/smart/other"}}
	if _, err := s.UpdateVirtualModel("coding-auto", management.RoutingAliasPatch{Targets: &bad}); mgmtErrCode(err) != "invalid_target" {
		t.Fatalf("nested smart target: %v", err)
	}
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias:   "inst-a",
		Targets: []management.RoutingTargetRequest{{Model: "inst-a/m1"}},
	}); mgmtErrCode(err) != "invalid_routing" {
		t.Fatalf("instance-collision create: %v", err)
	}
	// Routing-wide toggle: off → no alias publishes anywhere; on → back.
	view, err := s.SetRoutingEnabled(false)
	if err != nil {
		t.Fatalf("disable routing: %v", err)
	}
	if view["enabled"] != false || s.current().Config.Routing.Enabled {
		t.Fatalf("routing not disabled: %v", view["enabled"])
	}
	if forAuthHas(s, "inst-a", "smart/coding-auto") {
		t.Fatal("alias published with routing disabled")
	}
	if _, err = s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("enable routing: %v", err)
	}
	if !forAuthHas(s, "inst-a", "smart/coding-auto") {
		t.Fatal("alias not published after routing re-enable")
	}
	// /routing payload renders config + live state surface.
	payload := s.RoutingPayload()
	models, _ := payload["virtual_models"].([]map[string]any)
	if len(models) != 1 || models[0]["alias"] != "coding-auto" {
		t.Fatalf("routing payload = %v", payload)
	}
	if _, ok := models[0]["recent_events"]; !ok {
		t.Fatalf("alias view missing recent_events: %v", models[0])
	}
}

func boolRef(v bool) *bool { return &v }

func equalStrs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
