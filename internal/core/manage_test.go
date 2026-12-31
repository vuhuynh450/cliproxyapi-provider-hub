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
	"sync"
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
	ov := s.overlayContent()
	ov.Routing = &config.RoutingSpec{
		VirtualModels: map[string]config.VirtualModelSpec{
			"managed-alias": {Targets: []config.RouteTargetSpec{
				{Model: "ollama-cloud/m1", Provider: "xai"},
			}},
		},
	}
	if _, err := s.overlayCommit(ov); err != nil {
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
	ov = s.overlayContent()
	ov.Routing = &config.RoutingSpec{
		VirtualModels: map[string]config.VirtualModelSpec{
			"bad": {Targets: []config.RouteTargetSpec{{Model: "smart/recursive"}}},
		},
	}
	_, _ = s.overlayCommit(ov)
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

// TestMgmtUpdateInvalidDoesNotWedge_fixed is the P01.1-R F1 regression:
// UpdateInstance's BuildInstance error path must release mgmtMu — the
// missing unlock let ONE invalid PATCH (e.g. a key containing '\n')
// return 400 while still holding the management lock, wedging EVERY
// subsequent management call forever. The test fires several invalid
// variations (each must 400 invalid_instance) then proves the surface
// still works — bounded wait, no wedge — and that the follow-up
// mutation really applied.
func TestMgmtUpdateInvalidDoesNotWedge_fixed(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	// The wedge candidate FIRST: if its error path leaks mgmtMu, the
	// bounded probe below fails in 10s instead of hanging the suite on
	// the next Lock.
	badKeys := []string{"bad\nkey"}
	if _, err := s.UpdateInstance("ollama-cloud", management.InstancePatch{Keys: &badKeys}); mgmtErrCode(err) != "invalid_instance" {
		t.Fatalf("invalid keys patch err = %v, want invalid_instance", err)
	}
	// Bounded wedge check: a follow-up mutation must complete.
	done := make(chan error, 1)
	go func() {
		_, err := s.UpdateInstance("ollama-cloud", management.InstancePatch{
			Models: &[]string{"m-ok"},
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("post-invalid update: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("management wedged after invalid PATCH — mgmtMu leaked")
	}
	// The follow-up really applied (not merely lock-free).
	if inst := s.current().Config.Instances["ollama-cloud"]; len(inst.Models) != 1 || inst.Models[0] != "m-ok" {
		t.Fatalf("models = %v, want [m-ok]", inst.Models)
	}
	// Remaining invalid variations — same BuildInstance error return
	// path, extra validation coverage. Each must 400 and leave the
	// surface usable (the probe above already proved the lock is
	// released on this path).
	badURL := "ftp://127.0.0.1" // scheme rejected by NormalizeBaseURL
	badModels := []string{"has space"}
	badInterval := "not-a-duration"
	for _, patch := range []management.InstancePatch{
		{Models: &badModels},
		{BaseURL: &badURL},
		{RefreshInterval: &badInterval},
	} {
		if _, err := s.UpdateInstance("ollama-cloud", patch); mgmtErrCode(err) != "invalid_instance" {
			t.Fatalf("invalid patch err = %v, want invalid_instance", err)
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
	res := s.ModelsForAuth(nil, map[string]string{"instance": instID}, "",
		[]byte(`{"type":"provider-hub","instance":"`+instID+`","upstream_key":"ka-1"}`))
	for _, m := range res.Models {
		if m.ID == wantID {
			return true
		}
	}
	return false
}

// instACatalogRev reads the catalog_rev stamped on inst-a's credential
// file (the minted provider-hub doc for upstream_key ka-1). Returns 0
// when no stamped file exists yet. catalog_rev (~1.8e18) exceeds float64
// integer precision — decode with UseNumber so adjacent revisions stay
// distinct (same constraint as rrtRecordRev).
func instACatalogRev(t *testing.T, host *fakeHost) uint64 {
	t.Helper()
	for _, f := range authFilesFor(host, "inst-a") {
		raw, err := os.ReadFile(filepath.Join(host.authDir, f))
		if err != nil {
			continue
		}
		var doc map[string]any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if dec.Decode(&doc) != nil || doc["instance"] != "inst-a" ||
			doc["upstream_key"] != "ka-1" {
			continue
		}
		if rev, ok := doc["catalog_rev"].(json.Number); ok {
			if n, err := rev.Int64(); err == nil {
				return uint64(n)
			}
		}
	}
	return 0
}

// TestMgmtRoutingLifecycle covers create→persist→publish→reconfigure→
// delete for a UI-managed alias, plus the config-owned delete semantics
// (the overlay spec supersedes the base routing section wholesale).
func TestMgmtRoutingLifecycle(t *testing.T) {
	host := newFakeHost(t)
	s := newRoutingManagedService(t, host)

	// Create: enabled by default; the view carries the published ids.
	// Baseline catalog_rev MUST be read before the mutation: the
	// invalidation push the create's pass enqueues can land before
	// CreateVirtualModel even returns, so a post-call read would race it
	// (P05-A1). Drain first so the configure pass's own push has landed.
	swregDrainSync(t, s)
	revBefore := instACatalogRev(t, host)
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
	// CreateVirtualModel's waitSync covers only ITS full pass. That pass's
	// refreshNativeCatalog saw the alias-set signature change and enqueued
	// a P03 invalidation push job (syncKindPush) which runs AFTER the
	// waited pass — its pushCatalogModelsFor re-save is what lands the
	// freshest catalog_rev. Drain the worker so the file-state assertion
	// below cannot race the still-pending push (P05-A1 flake).
	swregDrainSync(t, s)
	// The create's catalog push must have stamped a NEW catalog_rev on
	// inst-a's credential file (not merely any rev — the configure pass
	// already stamped one).
	revAfter := instACatalogRev(t, host)
	if revAfter <= revBefore {
		t.Fatalf("create did not push a new catalog_rev onto inst-a auth files: before=%d after=%d", revBefore, revAfter)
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

// TestMgmtOverlayRoutingIndependentBaseOnly pins the P05-FIX2 contract:
// routing.independent is a deployment-level flag whose ONLY authority is
// the base YAML — the overlay spec never carries it (stripped at the
// persist boundary) and mergeOverlay always restores the base value, so
// neither a missing key nor a stale "independent": true in a hand-edited
// or pre-fix overlay can pin the flag.
func TestMgmtOverlayRoutingIndependentBaseOnly(t *testing.T) {
	host := newFakeHost(t)
	// Same document as testRoutingYAML plus the deployment flag.
	onYAML := strings.Replace(testRoutingYAML, "routing:\n", "routing:\n  independent: true\n", 1)
	if onYAML == testRoutingYAML {
		t.Fatal("fixture: independent injection failed")
	}

	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(testRoutingYAML), false); err != nil {
		t.Fatalf("Configure off: %v", err)
	}
	if s.current().Config.Routing.Independent {
		t.Fatal("independent on before YAML opt-in")
	}

	// Runbook enable path: a UI alias created BEFORE the flag flips must
	// not pin it OFF — its overlay spec has no `independent` key.
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias:   "ui-auto",
		Targets: []management.RoutingTargetRequest{{Model: "inst-a/m1"}},
	}); err != nil {
		t.Fatalf("CreateVirtualModel: %v", err)
	}
	if s.current().Config.Routing.VirtualModels["ui-auto"] == nil {
		t.Fatal("ui-auto missing after create")
	}
	ov := readOverlay(t, host)
	if ov.Routing == nil {
		t.Fatal("overlay routing missing after create")
	}
	raw, _ := json.Marshal(ov.Routing)
	if strings.Contains(string(raw), "independent") {
		t.Fatalf("overlay spec must not carry independent: %s", raw)
	}

	// YAML opt-in + reconfigure with the overlay already present.
	if err := s.Configure([]byte(onYAML), true); err != nil {
		t.Fatalf("Configure on: %v", err)
	}
	if !s.current().Config.Routing.Independent {
		t.Fatal("independent stayed OFF — overlay spec shadowed the base flag")
	}
	// A further UI mutation round-trips the effective spec; the flag must
	// survive it (base YAML stays the authority).
	if _, err := s.SetRoutingEnabled(true); err != nil {
		t.Fatalf("SetRoutingEnabled: %v", err)
	}
	if !s.current().Config.Routing.Independent {
		t.Fatal("independent lost after UI mutation")
	}

	// Disable path with a STALE overlay key: a hand-edited or pre-fix
	// persisted "independent": true must not pin the flag ON when the
	// base YAML omits it.
	ovregSeedOverlay(t, host, `{"routing": {"enabled": true, "independent": true, "virtual_models": {"stale": {"targets": [{"model": "inst-a/m1"}]}}}}`)
	if err := s.Configure([]byte(testRoutingYAML), true); err != nil {
		t.Fatalf("Configure off again: %v", err)
	}
	if s.current().Config.Routing.Independent {
		t.Fatal("stale overlay independent:true overrode base YAML OFF")
	}
	// The stale key is stripped on the next spec rewrite.
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias:   "ui-auto-2",
		Targets: []management.RoutingTargetRequest{{Model: "inst-a/m1"}},
	}); err != nil {
		t.Fatalf("CreateVirtualModel 2: %v", err)
	}
	raw, _ = json.Marshal(readOverlay(t, host).Routing)
	if strings.Contains(string(raw), "independent") {
		t.Fatalf("stale independent key survived spec rewrite: %s", raw)
	}
	if s.current().Config.Routing.Independent {
		t.Fatal("independent resurrected by overlay rewrite")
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

// ---------------------------------------------------------------------------
// reasoning intersection: status surface, preview, save-time validation
// (SMART_ROUTING_REASONING_PROMPT.md §3/§4/§5)
// ---------------------------------------------------------------------------

// testMetaCatalog extends the static catalog with verified thinking-level
// metadata so TargetMeta resolves real levels for routing targets. The
// meta map is mutex-guarded: sync-worker passes (publish invalidation's
// NativeMetaSignature) read it via ModelMeta concurrently with tests
// mutating entries mid-flight (P03-R).
type testMetaCatalog struct {
	testStaticCatalog
	mu   sync.Mutex
	meta map[string]catalog.ModelInfo // "inst\x00upstream" -> ModelInfo
}

func (f *testMetaCatalog) ModelMeta(instID, upstream string) catalog.ModelInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.meta[instID+"\x00"+upstream]
}

// setMeta replaces one entry under the lock — the only sanctioned write
// path once the service's sync worker may read the map concurrently.
func (f *testMetaCatalog) setMeta(key string, info catalog.ModelInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.meta[key] = info
}

// reasoningLevelsYAML: cc instance serves a/b/c upstreams; the routing
// section carries an auto alias (A∩B∩C), a fixed alias and a legacy
// (unset-mode + override) alias.
const reasoningLevelsYAML = `enabled: true
instances:
  cc:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["cc-key-1"]
    models: ["a", "b", "c"]
routing:
  virtual-models:
    auto3:
      targets:
        - {model: "cc/a"}
        - {model: "cc/b"}
        - {model: "cc/c"}
    fx:
      reasoning-mode: fixed
      fixed-effort: high
      targets:
        - {model: "cc/a"}
        - {model: "cc/b"}
    lg:
      targets:
        - {model: "cc/c", reasoning: "low"}
`

// reasoningCatalog returns the metadata fixture: a=[low high max],
// b=[low medium high xhigh max], c=[low medium high] — the spec's A/B/C.
func reasoningCatalog() *testMetaCatalog {
	info := func(id string, levels ...string) catalog.ModelInfo {
		return catalog.ModelInfo{
			ID: id, CapabilitiesKnown: true, LevelsKnown: true,
			Thinking: &catalog.ThinkingSupport{Levels: levels},
		}
	}
	return &testMetaCatalog{meta: map[string]catalog.ModelInfo{
		"cc\x00a": info("cc/a", "low", "high", "max"),
		"cc\x00b": info("cc/b", "low", "medium", "high", "xhigh", "max"),
		"cc\x00c": info("cc/c", "low", "medium", "high"),
	}}
}

func newReasoningService(t *testing.T, host *fakeHost) *Service {
	t.Helper()
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: reasoningCatalog()})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(reasoningLevelsYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return s
}

// strList normalizes a levels value that may be []string (direct view)
// or []any (after a JSON round-trip).
func strList(v any) []string {
	switch l := v.(type) {
	case []string:
		return l
	case []any:
		out := make([]string, 0, len(l))
		for _, e := range l {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// routingAliasOf extracts one alias view from the /routing payload.
func routingAliasOf(t *testing.T, payload map[string]any, alias string) map[string]any {
	t.Helper()
	models, _ := payload["virtual_models"].([]map[string]any)
	for _, m := range models {
		if m["alias"] == alias {
			return m
		}
	}
	t.Fatalf("alias %q missing from routing payload: %v", alias, payload)
	return nil
}

// TestRoutingPayloadReasoningFields: GET /routing reports the effective +
// configured mode, fixed effort and the full intersection report
// (state/levels/reason/per-target detail) for every alias.
func TestRoutingPayloadReasoningFields(t *testing.T) {
	s := newReasoningService(t, newFakeHost(t))
	payload := s.RoutingPayload()

	auto := routingAliasOf(t, payload, "auto3")
	if auto["reasoning_mode"] != "auto" || auto["reasoning_mode_configured"] != "" {
		t.Fatalf("auto3 mode fields = %v/%v", auto["reasoning_mode"], auto["reasoning_mode_configured"])
	}
	rep, _ := auto["reasoning"].(map[string]any)
	if rep == nil || rep["state"] != "ok" {
		t.Fatalf("auto3 reasoning = %v", rep)
	}
	// auto3 = cc/a ∩ cc/b ∩ cc/c = [low high] (c has no max).
	if lv := strList(rep["levels"]); len(lv) != 2 || lv[0] != "low" || lv[1] != "high" {
		t.Fatalf("auto3 levels = %v, want [low high]", rep["levels"])
	}
	switch targets := rep["targets"].(type) {
	case []map[string]any:
		if len(targets) != 3 {
			t.Fatalf("auto3 reasoning.targets = %v", targets)
		}
	case []any:
		if len(targets) != 3 {
			t.Fatalf("auto3 reasoning.targets = %v", targets)
		}
	default:
		t.Fatalf("auto3 reasoning.targets type %T", rep["targets"])
	}
	// No internal identifiers: labels are the public model ids.
	raw, _ := json.Marshal(rep)
	if strings.Contains(string(raw), "cc-key") || strings.Contains(string(raw), "9901") {
		t.Fatalf("reasoning report leaks internals: %s", raw)
	}

	fx := routingAliasOf(t, payload, "fx")
	if fx["reasoning_mode"] != "fixed" || fx["reasoning_mode_configured"] != "fixed" ||
		fx["fixed_effort"] != "high" {
		t.Fatalf("fx mode fields = %v", fx)
	}
	frep, _ := fx["reasoning"].(map[string]any)
	if frep["state"] != "ok" {
		t.Fatalf("fx reasoning = %v", frep)
	}

	lg := routingAliasOf(t, payload, "lg")
	if lg["reasoning_mode"] != "legacy" {
		t.Fatalf("lg effective mode = %v, want legacy", lg["reasoning_mode"])
	}
	lrep, _ := lg["reasoning"].(map[string]any)
	if lrep["state"] != "ok" {
		t.Fatalf("lg reasoning = %v", lrep)
	}
	lwarns, _ := lg["reasoning_warnings"].([]string)
	if len(lwarns) == 0 || !strings.Contains(lwarns[0], "not controllable") {
		t.Fatalf("lg override warning = %v", lg["reasoning_warnings"])
	}

	// Target rows carry the per-target level fields.
	rows, _ := auto["targets"].([]map[string]any)
	if len(rows) != 3 {
		t.Fatalf("auto3 targets = %v", rows)
	}
	for _, row := range rows {
		if _, ok := row["reasoning_state"]; !ok {
			t.Fatalf("target row missing reasoning_state: %v", row)
		}
		if _, ok := row["reasoning_levels_source"]; !ok {
			t.Fatalf("target row missing reasoning_levels_source: %v", row)
		}
	}
}

// TestRoutingPayloadReasoningMissingState: an alias whose targets lack
// verified metadata reports missing_data — and a fixed alias in that
// state carries the cannot-verify warning instead of being blocked.
func TestRoutingPayloadReasoningMissingState(t *testing.T) {
	host := newFakeHost(t)
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	yaml := `enabled: true
instances:
  cc:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["k1"]
    models: ["a"]
routing:
  virtual-models:
    probe:
      reasoning-mode: fixed
      fixed-effort: high
      targets:
        - {model: "cc/a"}
        - {model: "acme/ghost"}
`
	if err := s.Configure([]byte(yaml), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	view := routingAliasOf(t, s.RoutingPayload(), "probe")
	rep, _ := view["reasoning"].(map[string]any)
	if rep == nil || rep["state"] != "missing_data" {
		t.Fatalf("probe reasoning = %v, want missing_data", rep)
	}
	warns, _ := view["reasoning_warnings"].([]string)
	if len(warns) == 0 || !strings.Contains(warns[0], "cannot be verified") {
		t.Fatalf("probe warnings = %v", view["reasoning_warnings"])
	}
}

// TestPreviewVirtualModel covers POST /routing/aliases/preview: valid
// declarations report the intersection, invalid fixed efforts and bad
// syntax surface errors, and nothing is persisted.
func TestPreviewVirtualModel(t *testing.T) {
	s := newReasoningService(t, newFakeHost(t))

	// Valid auto preview → ok + intersection (cc/a ∩ cc/b =
	// [low high max] — both carry max; c is what drops it).
	view, err := s.PreviewVirtualModel("pv-auto", false, management.RoutingAliasRequest{
		Alias: "pv-auto",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "cc/b"},
		},
	})
	if err != nil {
		t.Fatalf("preview auto: %v", err)
	}
	if view["valid"] != true {
		t.Fatalf("preview auto valid = %v (%v)", view["valid"], view["errors"])
	}
	rep, _ := view["reasoning"].(map[string]any)
	if rep["state"] != "ok" || rep["mode"] != "auto" {
		t.Fatalf("preview auto reasoning = %v", rep)
	}
	if lv := strList(rep["levels"]); len(lv) != 3 || lv[0] != "low" || lv[1] != "high" || lv[2] != "max" {
		t.Fatalf("preview auto levels = %v, want [low high max]", rep["levels"])
	}
	// Per-target detail uses public model ids (the direct view carries
	// []map[string]any; a JSON round-trip would give []any).
	switch tg := rep["targets"].(type) {
	case []map[string]any:
		if len(tg) != 2 {
			t.Fatalf("preview targets = %v", tg)
		}
	case []any:
		if len(tg) != 2 {
			t.Fatalf("preview targets = %v", tg)
		}
	default:
		t.Fatalf("preview targets type %T", rep["targets"])
	}

	// Fixed preview with a member effort → valid.
	view, err = s.PreviewVirtualModel("pv-fx", false, management.RoutingAliasRequest{
		Alias: "pv-fx", ReasoningMode: "fixed", FixedEffort: "max",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil || view["valid"] != true || view["fixed_effort_valid"] != true {
		t.Fatalf("preview fixed: %v %v", err, view)
	}

	// Fixed preview with a non-member effort → valid=false +
	// fixed_effort_valid=false (but NOT a hard reject — preview only).
	view, err = s.PreviewVirtualModel("pv-badfx", false, management.RoutingAliasRequest{
		Alias: "pv-badfx", ReasoningMode: "fixed", FixedEffort: "medium",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil {
		t.Fatalf("preview badfx err: %v", err)
	}
	if view["fixed_effort_valid"] != false || view["fixed_effort_error"] == nil {
		t.Fatalf("preview badfx = %v", view)
	}

	// Fixed preview where metadata is missing → cannot assert validity.
	view, err = s.PreviewVirtualModel("pv-miss", false, management.RoutingAliasRequest{
		Alias: "pv-miss", ReasoningMode: "fixed", FixedEffort: "high",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost"},
		},
	})
	if err != nil {
		t.Fatalf("preview miss err: %v", err)
	}
	rep, _ = view["reasoning"].(map[string]any)
	if rep["state"] != "missing_data" {
		t.Fatalf("preview miss state = %v", rep)
	}
	if view["fixed_effort_valid"] != false || view["fixed_effort_error"] == nil {
		t.Fatalf("preview miss fixed verdict = %v", view)
	}

	// Empty intersection → reported, not an error.
	view, err = s.PreviewVirtualModel("pv-empty", false, management.RoutingAliasRequest{
		Alias: "pv-empty",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost2"},
		},
	})
	if err != nil {
		t.Fatalf("preview empty err: %v", err)
	}
	rep, _ = view["reasoning"].(map[string]any)
	if rep["state"] != "missing_data" {
		t.Fatalf("pv-empty state = %v (ghost2 has no metadata)", rep)
	}

	// Disabled targets are excluded from the intersection.
	view, err = s.PreviewVirtualModel("pv-dis", false, management.RoutingAliasRequest{
		Alias: "pv-dis",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "cc/b"},
			{Model: "cc/c", Enabled: boolRef(false)},
		},
	})
	if err != nil {
		t.Fatalf("preview dis err: %v", err)
	}
	rep, _ = view["reasoning"].(map[string]any)
	if rep["state"] != "ok" {
		t.Fatalf("pv-dis state = %v", rep)
	}
	if lv := strList(rep["levels"]); len(lv) != 3 {
		t.Fatalf("pv-dis levels = %v, want [low high max] (c disabled)", rep["levels"])
	}

	// Invalid syntax → valid=false with errors; nothing persisted.
	view, err = s.PreviewVirtualModel("pv-bad", false, management.RoutingAliasRequest{
		Alias: "pv-bad", ReasoningMode: "bogus",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil {
		t.Fatalf("preview bogus err: %v", err)
	}
	if view["valid"] != false {
		t.Fatalf("preview bogus valid = %v", view["valid"])
	}
	switch e := view["errors"].(type) {
	case []map[string]string:
		if len(e) == 0 {
			t.Fatal("preview bogus missing errors")
		}
	case []any:
		if len(e) == 0 {
			t.Fatal("preview bogus missing errors")
		}
	default:
		t.Fatalf("errors type %T", view["errors"])
	}
	if s.current().Config.Routing.VirtualModels["pv-bad"] != nil {
		t.Fatal("preview persisted an alias")
	}

	// Existence rules: update-shaped (?alias=) on a missing alias
	// errors; update-shaped on an existing alias previews the merged
	// result. A create-shaped body never checks name collisions — the
	// alias may still be a placeholder while the user types, and a real
	// collision is a save-time alias_exists, not a preview verdict.
	view, err = s.PreviewVirtualModel("auto3", false, management.RoutingAliasRequest{
		Alias:   "auto3",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil {
		t.Fatalf("preview create-collision err: %v", err)
	}
	if view["valid"] != true {
		t.Fatalf("create-shaped preview must not check name collisions: %v", view)
	}
	view, err = s.PreviewVirtualModel("ghost", true, management.RoutingAliasRequest{
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil || view["valid"] != false {
		t.Fatalf("preview update-missing: %v %v", err, view)
	}
	// Update-shaped preview of auto3 keeping stored targets → still ok.
	view, err = s.PreviewVirtualModel("auto3", true, management.RoutingAliasRequest{
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil {
		t.Fatalf("preview update err: %v", err)
	}
	rep, _ = view["reasoning"].(map[string]any)
	if rep["state"] != "ok" {
		t.Fatalf("preview update state = %v", rep)
	}
}

// TestVirtualModelFixedEffortSaveValidation: saving a fixed alias whose
// effort is outside the provable intersection — or whose reasoning state
// is anything but ok — is rejected 400 invalid_fixed_effort; a member
// effort on an ok intersection saves; a DISABLED draft may be saved in
// any state (it cannot serve requests) but re-enabling it re-validates.
func TestVirtualModelFixedEffortSaveValidation(t *testing.T) {
	s := newReasoningService(t, newFakeHost(t))

	// cc/a alone publishes [low high max] — "medium" is not shared.
	_, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-bad", ReasoningMode: "fixed", FixedEffort: "medium",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("create fx-bad: %v", err)
	}
	var me *management.Error
	if errors.As(err, &me) && !strings.Contains(me.Message, "low") {
		t.Fatalf("error message lacks valid levels: %v", me.Message)
	}

	// Member effort saves fine.
	view, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-ok", ReasoningMode: "fixed", FixedEffort: "max",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil {
		t.Fatalf("create fx-ok: %v", err)
	}
	if view["reasoning_mode"] != "fixed" || view["fixed_effort"] != "max" {
		t.Fatalf("fx-ok view = %v", view)
	}

	// Missing metadata: save REJECTED for an enabled fixed alias — the
	// effort can no longer be proven (closeout §1: every non-ok state
	// blocks save). The stored config must not change.
	_, err = s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-miss", ReasoningMode: "fixed", FixedEffort: "high",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost"},
		},
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("create fx-miss must 400 invalid_fixed_effort, got %v", err)
	}
	if s.current().Config.Routing.VirtualModels["fx-miss"] != nil {
		t.Fatal("rejected fx-miss create leaked into stored config")
	}

	// Update path: switching fx-ok to a bad effort is rejected; switching
	// the mode away from fixed clears the stored effort (BuildRouting
	// requires fixed_effort only under mode=fixed).
	bad := "bogus-effort"
	_, err = s.UpdateVirtualModel("fx-ok", management.RoutingAliasPatch{
		FixedEffort: &bad,
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("update fx-ok bad effort: %v", err)
	}
	auto := "auto"
	if _, err = s.UpdateVirtualModel("fx-ok", management.RoutingAliasPatch{
		ReasoningMode: &auto,
	}); err != nil {
		t.Fatalf("update fx-ok mode auto: %v", err)
	}
	vm := s.current().Config.Routing.VirtualModels["fx-ok"]
	if vm.ReasoningMode != "auto" || vm.FixedEffort != "" {
		t.Fatalf("fx-ok after mode switch = %+v", vm)
	}

	// Legacy requests (no reasoning_mode) keep working untouched.
	view, err = s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "lg-new",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/c", Reasoning: "low"},
		},
	})
	if err != nil {
		t.Fatalf("create legacy alias: %v", err)
	}
	if view["reasoning_mode"] != "legacy" {
		t.Fatalf("lg-new mode = %v, want legacy", view["reasoning_mode"])
	}
}

// TestVirtualModelFixedSaveNonOKStates: an ENABLED fixed alias may only
// be saved when the intersection state is ok AND fixed_effort is a
// member — missing_data, unsupported and empty_intersection all reject
// 400 invalid_fixed_effort without touching stored config. A disabled
// draft is exempt (it cannot serve), but enabling it re-validates.
func TestVirtualModelFixedSaveNonOKStates(t *testing.T) {
	host := newFakeHost(t)
	cat := reasoningCatalog()
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: cat})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(reasoningLevelsYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	// missing_data: cc/a verified + acme/ghost unknown.
	_, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-miss", ReasoningMode: "fixed", FixedEffort: "high",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost"},
		},
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("fx-miss create = %v, want invalid_fixed_effort", err)
	}

	// unsupported: ghost carries an authoritative EMPTY level set
	// (LevelsKnown, no Thinking) -> confirmed no effort support.
	cat.setMeta("acme\x00ghost", catalog.ModelInfo{
		ID: "acme/ghost", CapabilitiesKnown: true, LevelsKnown: true,
	})
	_, err = s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-unsup", ReasoningMode: "fixed", FixedEffort: "high",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost"},
		},
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("fx-unsup create = %v, want invalid_fixed_effort", err)
	}

	// empty_intersection: cc/c=[low medium high] vs cc/d=[xhigh] share
	// no level (both verified).
	cat.setMeta("cc\x00d", catalog.ModelInfo{
		ID: "cc/d", CapabilitiesKnown: true, LevelsKnown: true,
		Thinking: &catalog.ThinkingSupport{Levels: []string{"xhigh"}},
	})
	_, err = s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-empty", ReasoningMode: "fixed", FixedEffort: "high",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/c"}, {Model: "cc/d"},
		},
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("fx-empty create = %v, want invalid_fixed_effort", err)
	}

	// Disabled draft: the same unverifiable declaration SAVES — it
	// cannot serve requests while disabled.
	view, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-draft", ReasoningMode: "fixed", FixedEffort: "high",
		Enabled: boolRef(false),
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost"},
		},
	})
	if err != nil {
		t.Fatalf("disabled draft must save: %v", err)
	}
	if view["enabled"] != false {
		t.Fatalf("fx-draft view enabled = %v", view["enabled"])
	}

	// Re-enabling the stale draft is an ordinary update of an enabled
	// fixed alias -> the non-ok state rejects it again.
	en := true
	_, err = s.UpdateVirtualModel("fx-draft", management.RoutingAliasPatch{
		Enabled: &en,
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("enable fx-draft = %v, want invalid_fixed_effort", err)
	}
	if s.current().Config.Routing.VirtualModels["fx-draft"].Enabled {
		t.Fatal("rejected enable leaked into stored config")
	}
}

// TestVirtualModelFixedPreviewConsistentWithSave: the preview verdict
// mirrors the save gate — enabled fixed aliases in a non-ok state (or
// with a non-member effort) report valid=false + fixed_effort_valid=
// false + fixed_effort_error; a disabled draft reports valid=true with
// fixed_effort_valid=false (cannot prove, but save would allow it).
func TestVirtualModelFixedPreviewConsistentWithSave(t *testing.T) {
	s := newReasoningService(t, newFakeHost(t))

	// missing_data preview: save would 400 -> preview must say so.
	view, err := s.PreviewVirtualModel("pv-missfx", false, management.RoutingAliasRequest{
		Alias: "pv-missfx", ReasoningMode: "fixed", FixedEffort: "high",
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost"},
		},
	})
	if err != nil {
		t.Fatalf("preview err: %v", err)
	}
	if view["valid"] != false || view["fixed_effort_valid"] != false ||
		view["fixed_effort_error"] == nil {
		t.Fatalf("missing_data fixed preview = %v", view)
	}

	// ok state + non-member effort: same invalid verdict (save 400s).
	view, err = s.PreviewVirtualModel("pv-badfx2", false, management.RoutingAliasRequest{
		Alias: "pv-badfx2", ReasoningMode: "fixed", FixedEffort: "medium",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil {
		t.Fatalf("preview err: %v", err)
	}
	if view["valid"] != false || view["fixed_effort_valid"] != false {
		t.Fatalf("non-member fixed preview = %v", view)
	}

	// ok state + member effort: fully valid.
	view, err = s.PreviewVirtualModel("pv-okfx", false, management.RoutingAliasRequest{
		Alias: "pv-okfx", ReasoningMode: "fixed", FixedEffort: "max",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if err != nil {
		t.Fatalf("preview err: %v", err)
	}
	if view["valid"] != true || view["fixed_effort_valid"] != true {
		t.Fatalf("member fixed preview = %v", view)
	}

	// Disabled draft in missing_data: save allows it -> preview stays
	// valid but reports the effort as unproven.
	dis := false
	view, err = s.PreviewVirtualModel("pv-draftfx", false, management.RoutingAliasRequest{
		Alias: "pv-draftfx", ReasoningMode: "fixed", FixedEffort: "high",
		Enabled: &dis,
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "acme/ghost"},
		},
	})
	if err != nil {
		t.Fatalf("preview err: %v", err)
	}
	if view["valid"] != true || view["fixed_effort_valid"] != false {
		t.Fatalf("disabled draft preview = %v", view)
	}
}

// TestVirtualModelFixedValidationScopedToMutatedAlias: save-time
// fixed-effort membership is enforced only for the alias being mutated.
// A pre-existing drifted fixed alias (its intersection no longer proves
// the stored effort after a metadata refresh) must not block an
// unrelated alias's update — the drift surfaces via the runtime 409 +
// view warning instead. Mutating the drifted alias itself still 400s.
func TestVirtualModelFixedValidationScopedToMutatedAlias(t *testing.T) {
	host := newFakeHost(t)
	cat := reasoningCatalog()
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: cat})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(reasoningLevelsYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	// fxdrift: fixed "high" over cc/a ∩ cc/b = [low high max] — provable
	// at save time.
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fxdrift", ReasoningMode: "fixed", FixedEffort: "high",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}, {Model: "cc/b"}},
	}); err != nil {
		t.Fatalf("create fxdrift: %v", err)
	}

	// Metadata drift: upstream refresh drops every level above "low" —
	// the intersection collapses to [low], so fxdrift's stored "high" is
	// no longer provable (state stays ok: all records still verified).
	cat.setMeta("cc\x00a", catalog.ModelInfo{
		ID: "cc/a", CapabilitiesKnown: true, LevelsKnown: true,
		Thinking: &catalog.ThinkingSupport{Levels: []string{"low"}},
	})
	cat.setMeta("cc\x00b", catalog.ModelInfo{
		ID: "cc/b", CapabilitiesKnown: true, LevelsKnown: true,
		Thinking: &catalog.ThinkingSupport{Levels: []string{"low", "medium"}},
	})
	cat.setMeta("cc\x00c", catalog.ModelInfo{
		ID: "cc/c", CapabilitiesKnown: true, LevelsKnown: true,
		Thinking: &catalog.ThinkingSupport{Levels: []string{"low", "medium"}},
	})

	// Updating an UNRELATED alias must succeed — the drifted fxdrift is
	// not part of this mutation.
	name := "Renamed Auto"
	if _, err := s.UpdateVirtualModel("auto3", management.RoutingAliasPatch{
		DisplayName: &name,
	}); err != nil {
		t.Fatalf("unrelated alias update blocked by drifted fxdrift: %v", err)
	}

	// Mutating the drifted alias itself is still rejected — and the
	// stored spec must be untouched by the failed save.
	_, err := s.UpdateVirtualModel("fxdrift", management.RoutingAliasPatch{
		DisplayName: &name,
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("mutating drifted fxdrift must 400 invalid_fixed_effort, got %v", err)
	}
	if got := s.current().Config.Routing.VirtualModels["fxdrift"].DisplayName; got != "" {
		t.Fatalf("rejected update leaked into stored config: display_name=%q", got)
	}

	// And a fresh invalid fixed create is still rejected.
	_, err = s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias: "fx-new", ReasoningMode: "fixed", FixedEffort: "medium",
		Targets: []management.RoutingTargetRequest{{Model: "cc/a"}},
	})
	if mgmtErrCode(err) != "invalid_fixed_effort" {
		t.Fatalf("create fx-new must 400 invalid_fixed_effort, got %v", err)
	}
	if s.current().Config.Routing.VirtualModels["fx-new"] != nil {
		t.Fatal("rejected fx-new create leaked into stored config")
	}
}

// TestPreviewExplicitToUnsetMirrorsSave covers the oracle-M8 divergence:
// an update-shaped preview whose body CARRIES reasoning_mode:"" (key
// present, value empty) must mirror the save PATCH — clearing the stored
// explicit mode — instead of folding empty into "keep stored". Before
// the fix, switching a stored-fixed/auto alias back to unset showed the
// STORED mode in the preview (false-negative advisory, wrong mode badge)
// while the save derived auto/legacy correctly.
func TestPreviewExplicitToUnsetMirrorsSave(t *testing.T) {
	s := newReasoningService(t, newFakeHost(t))

	// fx is stored-fixed (valid: high ∈ [low high max] ∩ [low medium high
	// xhigh max]). Switching back to unset must preview the DERIVED mode,
	// not the stored fixed verdict.
	view, err := s.PreviewVirtualModel("fx", true, management.RoutingAliasRequest{
		Alias:            "fx",
		ReasoningMode:    "",
		ReasoningModeSet: true, // key present with empty value — save clears
		Targets: []management.RoutingTargetRequest{
			{Model: "cc/a"}, {Model: "cc/b"},
		},
	})
	if err != nil {
		t.Fatalf("preview err: %v", err)
	}
	reasoning, _ := view["reasoning"].(map[string]any)
	if reasoning == nil {
		t.Fatalf("missing reasoning report: %v", view)
	}
	if reasoning["mode"] != "auto" {
		t.Fatalf("unset-over-fixed must derive auto, got mode=%v (the stored fixed verdict leaking here is the M8 divergence)", reasoning["mode"])
	}
	if reasoning["mode_configured"] != "" {
		t.Fatalf("configured mode must clear to unset, got %v", reasoning["mode_configured"])
	}
	if view["valid"] != true {
		t.Fatalf("derived auto over an ok intersection must preview valid, got %v errors=%v", view["valid"], view["errors"])
	}

	// Legacy derivation: lg stores no explicit mode but carries an
	// override. An update touching an unrelated field previews legacy —
	// and (the M8 negative space) a hypothetical stored-auto alias with
	// overrides switched to unset must preview legacy too.
	if _, err := s.UpdateVirtualModel("fx", management.RoutingAliasPatch{
		ReasoningMode: strRef("auto"),
		Targets: &[]management.RoutingTargetRequest{
			{Model: "cc/c", Reasoning: "low"},
		},
	}); err != nil {
		t.Fatalf("reconfigure fx to explicit-auto with override: %v", err)
	}
	view, err = s.PreviewVirtualModel("fx", true, management.RoutingAliasRequest{
		Alias:            "fx",
		ReasoningMode:    "",
		ReasoningModeSet: true,
		Targets:          []management.RoutingTargetRequest{{Model: "cc/c", Reasoning: "low"}},
	})
	if err != nil {
		t.Fatalf("preview err: %v", err)
	}
	reasoning, _ = view["reasoning"].(map[string]any)
	if reasoning["mode"] != "legacy" {
		t.Fatalf("unset with override rows must derive legacy, got mode=%v (stored auto leaking = M8)", reasoning["mode"])
	}

	// Absent key keeps the stored explicit mode — the fold must survive
	// for bodies that never carried reasoning_mode at all.
	view, err = s.PreviewVirtualModel("fx", true, management.RoutingAliasRequest{
		Alias:   "fx",
		Targets: []management.RoutingTargetRequest{{Model: "cc/c", Reasoning: "low"}},
	})
	if err != nil {
		t.Fatalf("preview err: %v", err)
	}
	reasoning, _ = view["reasoning"].(map[string]any)
	if reasoning["mode"] != "auto" {
		t.Fatalf("absent reasoning_mode key must keep stored explicit auto, got mode=%v", reasoning["mode"])
	}
}

func strRef(s string) *string { return &s }

// ---------------------------------------------------------------------------
// P01.1-R F3 — the post-mutation view render must not hold mgmtMu.
// ---------------------------------------------------------------------------

// atregSlowHost wraps fakeHost so AuthList blocks on a test-controlled
// gate — the host-call leg of the view render (ccAccountView →
// ccCredentialFiles → host.AuthList for the commandcode adapter).
// entered is closed once per arm() (fired flag); the field itself is
// never mutated after arm so tests can select on it race-free.
type atregSlowHost struct {
	*fakeHost
	mu      sync.Mutex
	block   chan struct{}
	entered chan struct{}
	fired   bool
}

func (h *atregSlowHost) arm() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.block = make(chan struct{})
	h.entered = make(chan struct{})
	h.fired = false
}

func (h *atregSlowHost) release() {
	h.mu.Lock()
	b := h.block
	h.block = nil
	h.mu.Unlock()
	if b != nil {
		close(b)
	}
}

func (h *atregSlowHost) AuthList() ([]auth.FileEntry, error) {
	h.mu.Lock()
	b := h.block
	if b != nil && !h.fired {
		h.fired = true
		close(h.entered)
	}
	h.mu.Unlock()
	if b != nil {
		<-b
	}
	return h.fakeHost.AuthList()
}

// atregQuotaCatalog adds a gateable InstanceQuota to the static catalog —
// the upstream-RPC leg of the view render (instanceQuota → adapter
// balance call, 10s budget). The sync worker never calls it, so a block
// here isolates the RENDER path completely. entered is closed once per
// arm() (fired flag); the field itself is never mutated after arm.
type atregQuotaCatalog struct {
	testStaticCatalog
	mu      sync.Mutex
	block   chan struct{}
	entered chan struct{}
	fired   bool
}

func (c *atregQuotaCatalog) arm() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.block = make(chan struct{})
	c.entered = make(chan struct{})
	c.fired = false
}

func (c *atregQuotaCatalog) release() {
	c.mu.Lock()
	b := c.block
	c.block = nil
	c.mu.Unlock()
	if b != nil {
		close(b)
	}
}

func (c *atregQuotaCatalog) InstanceQuota(ctx context.Context, inst *config.Instance) map[string]catalog.QuotaEntry {
	c.mu.Lock()
	b := c.block
	if b != nil && !c.fired {
		c.fired = true
		close(c.entered)
	}
	c.mu.Unlock()
	if b != nil {
		select {
		case <-b:
		case <-ctx.Done():
			return nil
		}
	}
	return map[string]catalog.QuotaEntry{
		"atreg-qkey": {Balance: json.RawMessage(`{"quota":"ok"}`)},
	}
}

// atregMgmtProbe runs fn in a goroutine and fails the test if it does
// not return within bound — the wedge detector: a management call that
// needs mgmtMu must complete while another mutation's view render is
// blocked on slow host/upstream work.
func atregMgmtProbe(t *testing.T, what string, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return within 10s — management surface wedged", what)
	}
}

// TestMgmtViewRenderOutsideMgmtLock_fixed is the P01.1-R F3 regression:
// instanceViewWith performs host.AuthList (commandcode ccAccountView),
// upstream quota RPCs (instanceQuota) and plan lookups (ccPlanFor).
// Rendering it while holding mgmtMu let one flaky upstream block the
// ENTIRE management surface. The fix captures the view inputs under
// the lock and renders after release — this test proves a mutation
// whose render is blocked on BOTH slow paths still lets concurrent
// management calls complete, and that the returned view carries the
// correct data.
//
// Stage 1 blocks InstanceQuota — render-only (the worker never calls
// it), so the block isolates the view path completely. Stage 2 blocks
// AuthList — the sync worker's own reconcile also calls it, so the
// entered signal cannot distinguish render from worker; either way
// neither holds mgmtMu, and the probe below (PreviewVirtualModel —
// mgmtMu-bound but I/O-free) still proves the lock is free while the
// mutation is in flight.
func TestMgmtViewRenderOutsideMgmtLock_fixed(t *testing.T) {
	fh := newFakeHost(t)
	host := &atregSlowHost{fakeHost: fh}
	cat := &atregQuotaCatalog{}
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: cat})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	// commandcode instance: its view render calls host.AuthList via
	// ccAccountView — the host-call leg of F3.
	spec := ovregManagedInstanceSpec("atreg-cc")
	spec.Adapter = "commandcode"
	if _, err := s.CreateInstance(spec); err != nil {
		t.Fatalf("create atreg-cc: %v", err)
	}
	// An ad-hoc connect credential so ccAccountView takes the full
	// path (files found → meta read → plan lookup), not the early
	// empty-scan return.
	atregAdhocCred(t, fh, "atreg-cc")
	atregDrain(t, s)

	type updResult struct {
		view map[string]any
		err  error
	}

	// --- Stage 1: upstream quota RPC blocked → mgmtMu stays free ---
	cat.arm()
	resCh := make(chan updResult, 1)
	go func() {
		models := []string{"m-q"}
		v, err := s.UpdateInstance("atreg-cc", management.InstancePatch{Models: &models})
		resCh <- updResult{v, err}
	}()
	// The render must reach InstanceQuota — proof it got past commit
	// and re-apply into the view phase.
	select {
	case <-cat.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("InstanceQuota never reached — render did not block on the RPC")
	}
	// While the render is blocked on the upstream RPC, a concurrent
	// management MUTATION must complete — mgmtMu is NOT held. Its own
	// waitSync is safe here: the worker never calls InstanceQuota and
	// AuthList is unarmed, so its pass runs free.
	atregMgmtProbe(t, "concurrent SetRoutingEnabled under blocked quota render",
		func() error {
			_, err := s.SetRoutingEnabled(true)
			return err
		})
	if !s.current().Config.Routing.Enabled {
		t.Fatal("concurrent routing toggle not applied")
	}
	// The mutation under test is STILL in flight — blocked in render,
	// not returned early.
	select {
	case r := <-resCh:
		t.Fatalf("UpdateInstance returned while quota render blocked: %+v", r)
	default:
	}
	cat.release()
	var res updResult
	select {
	case res = <-resCh:
	case <-time.After(15 * time.Second):
		t.Fatal("UpdateInstance did not return after quota release")
	}
	if res.err != nil {
		t.Fatalf("UpdateInstance: %v", res.err)
	}
	if res.view["id"] != "atreg-cc" {
		t.Fatalf("view id = %v", res.view["id"])
	}
	// The blocked RPC's data made it into the view.
	if q, ok := res.view["quota"].(map[string]catalog.QuotaEntry); !ok || len(q) == 0 {
		t.Fatalf("view quota = %v, want masked entries", res.view["quota"])
	}

	// --- Stage 2: host.AuthList blocked → mgmtMu stays free ---
	// SetInstanceDisabled on the commandcode instance still renders
	// ccAccountView (adapter-gated, NOT disabled-gated) → AuthList.
	// The probe is PreviewVirtualModel: mgmtMu-bound but I/O-free, so
	// it completes even while the worker's own AuthList is gated.
	host.arm()
	resCh2 := make(chan updResult, 1)
	go func() {
		v, err := s.SetInstanceDisabled("atreg-cc", true)
		resCh2 <- updResult{v, err}
	}()
	select {
	case <-host.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("AuthList never reached — ccAccountView did not run under render")
	}
	atregMgmtProbe(t, "concurrent PreviewVirtualModel under blocked AuthList render",
		func() error {
			_, err := s.PreviewVirtualModel("probe-alias", false, management.RoutingAliasRequest{
				Alias: "probe-alias",
			})
			return err
		})
	select {
	case r := <-resCh2:
		t.Fatalf("SetInstanceDisabled returned while AuthList blocked: %+v", r)
	default:
	}
	host.release()
	select {
	case res = <-resCh2:
	case <-time.After(15 * time.Second):
		t.Fatal("SetInstanceDisabled did not return after AuthList release")
	}
	if res.err != nil {
		t.Fatalf("SetInstanceDisabled: %v", res.err)
	}
	if res.view["disabled"] != true {
		t.Fatalf("view disabled = %v", res.view["disabled"])
	}
}

// TestMgmtRoutingSlimStatus covers GET /routing/status's backend payload
// (P04-R M1): the slim surface carries exactly the routing-sync branches —
// routing (with record), sync, overlay, catalog_native and BARE instance
// ids — and never renders instance views, so the routing tab's 5s poll
// cannot trigger host.auth.list scans or per-key upstream quota RPCs.
// /status keeps its full shape for the other tabs.
func TestMgmtRoutingSlimStatus(t *testing.T) {
	host := newFakeHost(t)
	cat := &fakeQuotaCatalog{
		quota: map[string]catalog.QuotaEntry{
			"ka-1": {Balance: json.RawMessage(`{"balance_usd":3}`)},
		},
	}
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: cat})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(testRoutingYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	// Baseline: the slim payload itself performs ZERO quota calls —
	// instanceQuota lives only inside instanceViewWith.
	slim := s.RoutingStatusPayload()
	if cat.quotaCalls != 0 {
		t.Fatalf("RoutingStatusPayload triggered %d InstanceQuota calls", cat.quotaCalls)
	}

	// Shape: the four routing-sync branches plus bare instance ids.
	for _, key := range []string{"routing", "sync", "overlay", "instances"} {
		if _, ok := slim[key]; !ok {
			t.Fatalf("slim status missing %q: %v", key, slim)
		}
	}
	routing, _ := slim["routing"].(map[string]any)
	if routing == nil || routing["enabled"] == nil {
		t.Fatalf("slim routing branch malformed: %v", slim["routing"])
	}
	models, _ := routing["models"].([]map[string]any)
	if len(models) != 1 || models[0]["alias"] != "coding-auto" {
		t.Fatalf("slim routing.models = %v", routing["models"])
	}
	// instances is a []string of ids — NOT the full view objects /status
	// renders (those carry keys/quota/account and cost upstream RPCs).
	insts, ok := slim["instances"].([]string)
	if !ok || len(insts) != 1 || insts[0] != "inst-a" {
		t.Fatalf("slim instances = %v (%T), want [inst-a]", slim["instances"], slim["instances"])
	}
	// No instance-view leakage: keys/quota/account must not appear.
	raw, _ := json.Marshal(slim)
	for _, banned := range []string{`"keys"`, `"quota"`, `"account"`, `"catalog"`} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("slim status leaks instance-view field %s: %s", banned, raw)
		}
	}
	assertNoKeyFragments(t, raw, []string{"ka-1"})

	// The full /status still renders instance views — and DOES pay the
	// quota cost, proving the slim endpoint is what avoids it.
	full := s.StatusPayload()
	if cat.quotaCalls == 0 {
		t.Fatal("StatusPayload did not exercise InstanceQuota — fixture broken")
	}
	fullInsts, _ := full["instances"].([]map[string]any)
	if len(fullInsts) != 1 || fullInsts[0]["id"] != "inst-a" {
		t.Fatalf("full status instances = %v", full["instances"])
	}
	// Parity: the routing branch is identical between the two payloads.
	fullRouting, _ := full["routing"].(map[string]any)
	fr, _ := json.Marshal(fullRouting)
	sr, _ := json.Marshal(routing)
	if string(fr) != string(sr) {
		t.Fatalf("routing branch diverged:\nfull=%s\nslim=%s", fr, sr)
	}
}
