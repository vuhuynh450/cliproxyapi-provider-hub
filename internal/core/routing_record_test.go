package core

// P02 contract tests (docs/P02_ARCHITECTURE.md, docs/INDEPENDENT_SMART_ROUTING_P02.md):
// the plugin-owned routing record (provider-hub.routing.json,
// kind="routing") anchors smart/* publication and execution when ZERO
// custom instances exist — gated by the experimental
// `routing.independent` flag (default OFF).
//
// These tests are written RED against the P01.2 baseline: no routing
// record, no `independent` flag and no record branches exist yet, so
// every test fails today. They deliberately use only API surface that
// already exists (Service methods, fakeHost, config YAML) plus literal
// wire constants — no reference to symbols P02 has not added yet — so
// the package still compiles and `go test` reports FAIL, not a build
// error.
//
// File-name/field literals below mirror the P02 schema proposed in
// docs/P02_ARCHITECTURE.md §2 ("provider-hub.routing.json",
// kind="routing", version=1, owner="provider-hub",
// purpose="smart-routing-anchor", published[], sig). If implementation
// lands with different literals the tests must be updated to match —
// they are contract tests, not implementation tests.
//
// fakeHost note: newFakeHost canonicalizes auth.save docs to the
// credential field set. The REAL host v8.1.40 preserves unknown fields
// on routing docs (P00 lane5b evidence), so every host here sets
// canonical=false — credential mints in these tests are not asserted on
// file shape anyway.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// ---------------------------------------------------------------------------
// literals (P02 contract — see docs/P02_ARCHITECTURE.md §2)
// ---------------------------------------------------------------------------

const rrtRecordFileName = "provider-hub.routing.json"

// rrtZeroInstanceYAML: zero custom instances, routing enabled with one
// alias targeting a NATIVE provider model (the P00 experiment shape).
const rrtZeroInstanceYAML = `enabled: true
routing:
  enabled: true
  independent: true
  virtual-models:
    coding-auto:
      targets:
        - {model: "devin/swe-2-1", provider: "devin"}
`

// rrtMixedYAML: one custom instance + one alias; independent ON makes the
// routing record the single owner of smart/*.
const rrtMixedYAML = `enabled: true
instances:
  inst-a:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["ka-1"]
    models: ["m1"]
routing:
  enabled: true
  independent: true
  virtual-models:
    coding-auto:
      targets:
        - {model: "inst-a/m1"}
`

// rrtNewHost returns a fakeHost that stores auth.save docs verbatim
// (canonical=false): the real host preserves unknown fields on the
// routing record (P00 lane5b), and these tests assert on record
// content.
func rrtNewHost(t *testing.T) *fakeHost {
	t.Helper()
	h := newFakeHost(t)
	h.canonical = false
	return h
}

// rrtService wraps newService with deterministic teardown: Stop joins
// the sync worker and drains/closes the usage collector BEFORE the
// t.TempDir cleanup runs (cleanups are LIFO and TempDir was registered
// earlier). Without it the usage worker's async SQLite flush
// (provider-hub.usage.db-wal/-shm inside auth-dir) can land mid-
// RemoveAll and fail the test with "directory not empty".
func rrtService(t *testing.T, host Host, up upstream.Upstream, skipMint bool) *Service {
	t.Helper()
	s := newService(t, host, up, skipMint)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	return s
}

// rrtRecordFiles lists on-disk files carrying the routing-record name.
func rrtRecordFiles(host *fakeHost) []string {
	var out []string
	for _, n := range host.fileNames() {
		if n == rrtRecordFileName {
			out = append(out, n)
		}
	}
	return out
}

// rrtReadRecord reads + decodes the routing record file; fails the test
// when absent or unparseable.
func rrtReadRecord(t *testing.T, host *fakeHost) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(host.authDir, rrtRecordFileName))
	if err != nil {
		t.Fatalf("routing record %s missing: %v", rrtRecordFileName, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("routing record not JSON: %v", err)
	}
	return doc
}

// rrtModelIDs extracts the ID list from a ModelResult.
func rrtModelIDs(res ModelResult) []string {
	ids := make([]string, 0, len(res.Models))
	for _, m := range res.Models {
		ids = append(ids, m.ID)
	}
	return ids
}

// rrtIDsFromCatalog extracts IDs from a []catalog.ModelInfo list.
func rrtIDsFromCatalog(models []catalog.ModelInfo) []string {
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	return ids
}

// rrtRecordStorage returns the raw bytes of the minted record for use as
// ExecutorRequest.StorageJSON / ModelsForAuth storage.
func rrtRecordStorage(t *testing.T, host *fakeHost) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(host.authDir, rrtRecordFileName))
	if err != nil {
		t.Fatalf("routing record storage: %v", err)
	}
	return raw
}

// rrtRecordRequest builds an ExecRequest carrying the routing-record
// credential (attributes/metadata role marker + record storage). AuthID
// is the canonical record file name — the host identity auth.parse
// stamped as FileName and model.for_auth/executor.* echo back (P02.1 F3).
func rrtRecordRequest(t *testing.T, host *fakeHost, model string) ExecRequest {
	t.Helper()
	return ExecRequest{
		AuthID:         rrtRecordFileName,
		AuthProvider:   auth.ProviderID,
		Model:          model,
		Payload:        []byte(`{"model":"` + model + `","messages":[]}`),
		StorageJSON:    rrtRecordStorage(t, host),
		AuthAttributes: map[string]string{"role": "routing"},
		AuthMetadata:   map[string]any{"role": "routing"},
		HostCallbackID: "cb-rr",
	}
}

// rrtCredRequest builds an ExecRequest for a custom instance credential.
func rrtCredRequest(model string) ExecRequest {
	return ExecRequest{
		AuthID:         "cred-1",
		AuthProvider:   auth.ProviderID,
		Model:          model,
		Payload:        []byte(`{"model":"` + model + `","messages":[]}`),
		StorageJSON:    []byte(`{"type":"provider-hub","kind":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`),
		AuthAttributes: map[string]string{"instance": "inst-a"},
		AuthMetadata:   map[string]any{"instance": "inst-a"},
		HostCallbackID: "cb-cred",
	}
}

// rrtModelCaller installs a scripted host.model.* caller and returns a
// counter of EXECUTE-path invocations. P03: host.model.catalog rides the
// same caller for the native-metadata cache (refreshed by the sync
// worker on Configure) — it is catalog traffic, not request traffic, so
// the counter excludes it: the assertions below prove rejected requests
// never reach host.model.execute*/stream*.
func rrtModelCaller(host *fakeHost) *int {
	calls := new(int)
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case upstream.MethodHostModelCatalog:
			return json.RawMessage(`{"models":[]}`), nil
		}
		*calls++
		switch method {
		case upstream.MethodHostModelExecute:
			return json.Marshal(map[string]any{
				"status_code": 200,
				"body":        []byte(`{"model":"devin/swe-2-1","choices":[]}`),
			})
		case upstream.MethodHostModelExecuteStream:
			return json.Marshal(map[string]any{
				"status_code": 200,
				"stream_id":   "hs-rr",
			})
		case upstream.MethodHostModelStreamRead:
			return json.Marshal(map[string]any{
				"payload": []byte(`{"choices":[]}`),
				"done":    true,
			})
		}
		return json.RawMessage(`{}`), nil
	}
	return calls
}

// ---------------------------------------------------------------------------
// config flag
// ---------------------------------------------------------------------------

// TestRRTConfigFlagParses: `routing.independent` must parse without
// error whether set true, false or absent (default OFF semantics are
// asserted behaviorally by the baseline/lifecycle tests below — this
// test only pins the YAML surface so a typo'd key cannot silently
// degrade to "unknown field ignored").
func TestRRTConfigFlagParses(t *testing.T) {
	for name, yaml := range map[string]string{
		"flag on":  rrtZeroInstanceYAML,
		"flag off": strings.Replace(rrtZeroInstanceYAML, "independent: true", "independent: false", 1),
		"absent":   strings.Replace(rrtZeroInstanceYAML, "  independent: true\n", "", 1),
	} {
		cfg, _, err := config.Parse([]byte(yaml))
		if err != nil {
			t.Fatalf("%s: parse: %v", name, err)
		}
		if !cfg.Routing.Enabled {
			t.Fatalf("%s: routing should be enabled", name)
		}
		if cfg.Routing.VirtualModels["coding-auto"] == nil {
			t.Fatalf("%s: alias missing after parse", name)
		}
	}
}

// ---------------------------------------------------------------------------
// baseline: OFF / absent keeps v0.9.1 (no record, no smart/* at 0 instance)
// ---------------------------------------------------------------------------

// TestRRTBaselineZeroInstance: with `independent` OFF (or absent) and 0
// instances, nothing publishes smart/* and no routing record file is
// minted — the v0.9.1 behavior the flag must preserve.
func TestRRTBaselineZeroInstance(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	yaml := strings.Replace(rrtZeroInstanceYAML, "  independent: true\n", "", 1)
	if err := s.Configure([]byte(yaml), false); err != nil {
		t.Fatal(err)
	}
	if got := rrtIDsFromCatalog(s.StaticModels()); contains(got, "smart/coding-auto") {
		t.Fatalf("independent OFF published smart alias with 0 instances: %v", got)
	}
	if n := len(rrtRecordFiles(host)); n != 0 {
		t.Fatalf("independent OFF minted %d routing record(s)", n)
	}
}

// TestRRTBaselineMixedLegacy: independent OFF + 1 instance keeps the
// legacy per-instance publish of smart/* (v0.9.1 contract).
func TestRRTBaselineMixedLegacy(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, true)
	yaml := strings.Replace(rrtMixedYAML, "  independent: true\n", "", 1)
	if err := s.Configure([]byte(yaml), false); err != nil {
		t.Fatal(err)
	}
	res := s.ModelsForAuth(nil, map[string]string{"instance": "inst-a"}, "",
		[]byte(`{"type":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`))
	ids := rrtModelIDs(res)
	if !contains(ids, "smart/coding-auto") {
		t.Fatalf("legacy mode must keep per-instance smart publish: %v", ids)
	}
	if n := len(rrtRecordFiles(host)); n != 0 {
		t.Fatalf("independent OFF minted %d routing record(s)", n)
	}
}

// ---------------------------------------------------------------------------
// F2-A pending: 0 instance + ON but auth-dir/secret not yet trustworthy
// ---------------------------------------------------------------------------

// TestRRTPendingAuthDir: 0 instances + independent ON on a completely
// empty auth-dir cannot mint a signed record (no persisted secret, no
// discovered auth-dir) — the service must report a pending state with a
// reason instead of minting with an ephemeral secret or guessing a path.
func TestRRTPendingAuthDir(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Nothing may be published for the record credential: there is no
	// record yet.
	res := s.ModelsForAuth(nil, map[string]string{"role": "routing"}, "",
		[]byte(`{"type":"provider-hub","kind":"routing","version":1,"owner":"provider-hub","purpose":"smart-routing-anchor","published":["coding-auto"]}`))
	if ids := rrtModelIDs(res); len(ids) != 0 {
		t.Fatalf("unsigned/forged record published models: %v", ids)
	}
	if n := len(rrtRecordFiles(host)); n != 0 {
		t.Fatalf("record minted while auth-dir/secret untrusted: %d file(s)", n)
	}
	// /status must surface the pending state with a reason (contract
	// F2-A: "báo trạng thái chờ kèm lý do"). Assert on the structured
	// routing.record object — exact reason strings are implementation
	// detail, but state=="pending" and a non-empty reason are contract.
	var st map[string]any
	if err := json.Unmarshal(mustJSON(t, s.statusPayload()), &st); err != nil {
		t.Fatal(err)
	}
	routing, _ := st["routing"].(map[string]any)
	rec, _ := routing["record"].(map[string]any)
	if rec == nil {
		t.Fatalf("status.routing.record missing: %v", st["routing"])
	}
	if rec["state"] != "pending" {
		t.Fatalf("record state = %v, want pending", rec["state"])
	}
	if reason, _ := rec["reason"].(string); reason == "" {
		t.Fatal("pending record state carries no reason")
	}
}

// mustJSON marshals v for test-side decoding.
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestRRTPendingThenNativeAuth: a native (non-provider-hub) credential
// appearing late must unblock record minting through the existing
// auth-signal recovery — no manual re-save, no guessed path.
func TestRRTPendingThenNativeAuth(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	if n := len(rrtRecordFiles(host)); n != 0 {
		t.Fatalf("record minted before auth-dir known: %d", n)
	}
	// A foreign-provider credential lands in auth-dir (host watcher would
	// do the same): it reveals auth-dir via AuthList entries.
	native := `{"type":"devin","access_token":"fake-fixture"}`
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"), []byte(native), 0o600); err != nil {
		t.Fatal(err)
	}
	// Auth signal: the bounded probe discovers auth-dir; a re-Configure
	// then runs a full pass that can mint the record.
	s.probeAuthDir()
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the signature commit enqueued — its
	// touchRoutingRecord is what mints/converges the record file; the
	// count below must not race that write (P05-A1).
	swregDrainSync(t, s)
	if len(rrtRecordFiles(host)) != 1 {
		t.Fatalf("record not minted after native auth appeared: files=%v", host.fileNames())
	}
}

// ---------------------------------------------------------------------------
// mint + schema
// ---------------------------------------------------------------------------

// TestRRTRecordMint: ON + 0 instances + trustworthy auth-dir mints
// exactly one routing record with the contracted schema, no credential
// fields, and content-idempotent across identical reconfigures.
func TestRRTRecordMint(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	// Seed auth-dir with a foreign credential so auth-dir + secret ring
	// bind BEFORE the routing pass needs them (mirrors a host that already
	// has native auth — the P02 target scenario).
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push enqueued by the first signature commit
	// — rrtRecordRequest reads the record file for StorageJSON and a
	// pending touchRoutingRecord re-save could tear that read (P05-A1).
	swregDrainSync(t, s)
	files := rrtRecordFiles(host)
	if len(files) != 1 {
		t.Fatalf("expected exactly 1 routing record, got %v (dir=%v)", files, host.fileNames())
	}
	doc := rrtReadRecord(t, host)
	if doc["type"] != auth.ProviderID || doc["kind"] != "routing" ||
		doc["version"] != float64(1) || doc["owner"] != auth.ProviderID ||
		doc["purpose"] != "smart-routing-anchor" {
		t.Fatalf("record identity fields wrong: %v", doc)
	}
	if doc["disabled"] != false {
		t.Fatalf("record disabled with enabled alias: %v", doc)
	}
	pub, _ := doc["published"].([]any)
	if len(pub) != 1 || pub[0] != "coding-auto" {
		t.Fatalf("published = %v", doc["published"])
	}
	// No credential-shaped fields may appear.
	for _, k := range []string{"instance", "upstream_key", "keys", "base_url", "url", "token", "models"} {
		if _, ok := doc[k]; ok {
			t.Fatalf("record carries forbidden field %q: %v", k, doc)
		}
	}
	// Idempotent: an identical re-Configure must not re-save the record.
	savesBefore := host.saves
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	if host.saves != savesBefore {
		t.Fatalf("record re-saved on identical reload: saves %d -> %d", savesBefore, host.saves)
	}
}

// ---------------------------------------------------------------------------
// single-owner publication
// ---------------------------------------------------------------------------

// TestRRTRecordModelsForAuth: the verified record publishes ONLY the
// enabled smart/* ids — one per alias — and nothing else.
func TestRRTRecordModelsForAuth(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain any invalidation push the configure pass may have enqueued
	// (NativeMetaSignature change -> touchRoutingRecord re-saves the
	// record AFTER waitSync returned) before reading the record bytes —
	// a torn read would fail ParseRoutingRecord downstream (P05-A1).
	swregDrainSync(t, s)
	storage := rrtRecordStorage(t, host)
	res := s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		rrtRecordFileName, storage)
	ids := rrtModelIDs(res)
	if res.Provider != ProviderID {
		t.Fatalf("provider = %q", res.Provider)
	}
	if len(ids) != 1 || ids[0] != "smart/coding-auto" {
		t.Fatalf("record published %v, want exactly [smart/coding-auto]", ids)
	}
	// A record credential presented while routing is disabled must
	// publish nothing (config gate re-derives from the live snapshot).
	// Routing disabled -> no record should be minted anymore; reuse the
	// storage captured while it was enabled to simulate a stale host
	// auth entry.
	disabledYAML := strings.Replace(rrtZeroInstanceYAML, "enabled: true\n  independent", "enabled: false\n  independent", 1)
	if !strings.Contains(disabledYAML, "enabled: false") {
		t.Fatalf("test yaml construction broken: %s", disabledYAML)
	}
	if err := s.Configure([]byte(disabledYAML), false); err != nil {
		t.Fatal(err)
	}
	res = s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		rrtRecordFileName, storage)
	if ids := rrtModelIDs(res); len(ids) != 0 {
		t.Fatalf("record published %v while routing disabled", ids)
	}
}

// TestRRTMixedSingleOwner: with independent ON + 1 instance + 1 alias,
// the record owns smart/* — the custom credential publishes ONLY its own
// instance models (no smart/*), and the record publishes ONLY smart/*.
// Both directions asserted per-credential, not on the host-merged union.
func TestRRTMixedSingleOwner(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtMixedYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the first signature commit enqueued —
	// its touchRoutingRecord re-save must not race rrtRecordStorage below
	// (P05-A1 torn-read flake).
	swregDrainSync(t, s)
	// Custom credential: own model yes, smart/* no.
	res := s.ModelsForAuth(nil, map[string]string{"instance": "inst-a"}, "",
		[]byte(`{"type":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`))
	ids := rrtModelIDs(res)
	if !contains(ids, "inst-a/m1") {
		t.Fatalf("custom credential lost own model: %v", ids)
	}
	if contains(ids, "smart/coding-auto") {
		t.Fatalf("custom credential still publishes smart/* under independent ON: %v", ids)
	}
	// Record credential: smart/* yes, instance models no.
	if len(rrtRecordFiles(host)) != 1 {
		t.Fatalf("record missing in mixed mode: files=%v", host.fileNames())
	}
	res = s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		rrtRecordFileName, rrtRecordStorage(t, host))
	ids = rrtModelIDs(res)
	if len(ids) != 1 || ids[0] != "smart/coding-auto" {
		t.Fatalf("record published %v in mixed mode", ids)
	}
}

// ---------------------------------------------------------------------------
// execution guard
// ---------------------------------------------------------------------------

// TestRRTRecordExecute: a request carrying the record credential for an
// enabled alias flows through host.model.execute with the resolved
// target + provider pin — and the record identity never leaks into the
// nested call.
func TestRRTRecordExecute(t *testing.T) {
	host := rrtNewHost(t)
	var gotMethod string
	var gotWire map[string]json.RawMessage
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		gotMethod = method
		raw, _ := json.Marshal(payload)
		if err := json.Unmarshal(raw, &gotWire); err != nil {
			t.Fatalf("wire decode: %v", err)
		}
		return json.Marshal(map[string]any{
			"status_code": 200,
			"body":        []byte(`{"model":"devin/swe-2-1","choices":[]}`),
		})
	}
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push enqueued by the first signature commit
	// before rrtRecordStorage reads the record bytes (P05-A1 torn read).
	swregDrainSync(t, s)
	resp, err := s.Execute(context.Background(), rrtRecordRequest(t, host, "smart/coding-auto"))
	if err != nil {
		t.Fatalf("Execute via routing record: %v", err)
	}
	if gotMethod != upstream.MethodHostModelExecute {
		t.Fatalf("host method = %q", gotMethod)
	}
	var model, provider string
	_ = json.Unmarshal(gotWire["model"], &model)
	_ = json.Unmarshal(gotWire["forced_provider"], &provider)
	if model != "devin/swe-2-1" || provider != "devin" {
		t.Fatalf("wire target = %q provider=%q", model, provider)
	}
	for _, k := range []string{"auth_id", "storage_json", "auth_index", "upstream_key"} {
		if _, ok := gotWire[k]; ok {
			t.Fatalf("routing identity leaked into nested call: %s", k)
		}
	}
	if !strings.Contains(string(resp.Payload), `"model":"smart/coding-auto"`) {
		t.Fatalf("response model not rewritten to alias: %s", resp.Payload)
	}
}

// TestRRTRecordExecuteRejects: the record credential may ONLY serve
// enabled smart aliases — direct models, unknown/nested aliases and
// provider-hub self-reference are refused BEFORE any host call.
func TestRRTRecordExecuteRejects(t *testing.T) {
	host := rrtNewHost(t)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push enqueued by the first signature commit
	// — rrtRecordRequest reads the record file per iteration and a
	// pending touchRoutingRecord re-save could tear any of those reads
	// (P05-A1).
	swregDrainSync(t, s)
	for name, model := range map[string]string{
		"direct model":      "devin/swe-2-1",
		"instance model":    "inst-a/m1",
		"unknown alias":     "smart/nope",
		"nested alias":      "smart/smart/coding-auto",
		"provider-hub self": "smart/provider-hub",
	} {
		_, err := s.Execute(context.Background(), rrtRecordRequest(t, host, model))
		if err == nil {
			t.Fatalf("%s: record credential executed %q", name, model)
		}
	}
	if *calls != 0 {
		t.Fatalf("rejected requests reached host.model.* %d time(s)", *calls)
	}
}

// TestRRTRecordStreamExecute: the stream path shares the same resolve —
// a smart alias via the record opens host.model.execute_stream, never an
// upstream call.
func TestRRTRecordStreamExecute(t *testing.T) {
	host := rrtNewHost(t)
	var sawExecStream bool
	host.modelCall = func(method string, payload any) (json.RawMessage, error) {
		if method == upstream.MethodHostModelExecuteStream {
			sawExecStream = true
			return json.Marshal(map[string]any{
				"status_code": 200, "stream_id": "hs-1",
			})
		}
		if method == upstream.MethodHostModelStreamRead {
			return json.Marshal(map[string]any{"payload": []byte(`{"choices":[]}`), "done": true})
		}
		return json.RawMessage(`{}`), nil
	}
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push enqueued by the first signature commit
	// before rrtRecordRequest reads the record bytes (P05-A1 torn read).
	swregDrainSync(t, s)
	_, err := s.ExecuteStream(context.Background(), rrtRecordRequest(t, host, "smart/coding-auto"), "out-rr")
	if err != nil {
		t.Fatalf("ExecuteStream via record: %v", err)
	}
	if !sawExecStream {
		t.Fatal("host.model.execute_stream was not called")
	}
}

// TestRRTCustomCredentialCannotCallAlias: with independent ON, a custom
// instance credential must NOT be able to execute smart/* — the record
// is the single owner. Rejected before any host.model.* call.
func TestRRTCustomCredentialCannotCallAlias(t *testing.T) {
	host := rrtNewHost(t)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtMixedYAML), false); err != nil {
		t.Fatal(err)
	}
	_, err := s.Execute(context.Background(), rrtCredRequest("smart/coding-auto"))
	if err == nil {
		t.Fatal("custom credential executed smart/* under independent ON")
	}
	if *calls != 0 {
		t.Fatalf("rejected request reached host.model.* %d time(s)", *calls)
	}
}

// TestRRTRecordDisabledBlocksExecute: routing disabled must reject
// execution even when a SYNTACTICALLY VALID record credential is
// presented — the leftover-file-between-passes case. The storage below
// is a real minted record (valid sig), so rejection can only come from
// the config gate, never from signature verification.
func TestRRTRecordDisabledBlocksExecute(t *testing.T) {
	host := rrtNewHost(t)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Phase 1 — enabled: mint the real signed record and keep its bytes.
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push enqueued by the first signature commit
	// before rrtRecordStorage reads the record bytes (P05-A1 torn read).
	swregDrainSync(t, s)
	storage := rrtRecordStorage(t, host)
	// Phase 2 — routing disabled (independent stays on): the stale but
	// signature-valid record credential must be refused by the config
	// gate. disabled is outside the signature, so phase-1 bytes still
	// verify; only `routing.enabled:false` can reject this request.
	offYAML := strings.Replace(rrtZeroInstanceYAML, "enabled: true\n  independent", "enabled: false\n  independent", 1)
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the ON->OFF signature change enqueued
	// before Execute consumes the captured storage (P05-A1).
	swregDrainSync(t, s)
	_, err := s.Execute(context.Background(), ExecRequest{
		// Canonical AuthID isolates the config gate: ownership passes,
		// only `routing.enabled:false` can reject this request.
		AuthID:         rrtRecordFileName,
		AuthProvider:   auth.ProviderID,
		Model:          "smart/coding-auto",
		Payload:        []byte(`{"model":"x"}`),
		StorageJSON:    storage,
		AuthAttributes: map[string]string{"role": "routing"},
	})
	if err == nil {
		t.Fatal("disabled routing record executed")
	}
	if *calls != 0 {
		t.Fatalf("rejected request reached host.model.* %d time(s)", *calls)
	}
}

// ---------------------------------------------------------------------------
// negative: forged / copied / corrupt records never gain rights
// ---------------------------------------------------------------------------

// TestRRTRecordRejectsForged: a record-shaped document without a valid
// signature (hand-written, copied to another name, wrong sig, corrupt
// fields) must not publish models nor execute — fail closed on every
// verification path.
func TestRRTRecordRejectsForged(t *testing.T) {
	host := rrtNewHost(t)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push enqueued by the first signature commit
	// before rrtRecordStorage reads the record bytes (P05-A1 torn read).
	swregDrainSync(t, s)
	valid := rrtRecordStorage(t, host)

	forged := map[string][]byte{
		// Unsigned/corrupt variants of the canonical content: presented
		// under the canonical AuthID so ONLY signature/schema rejection
		// can stop them (P02.1 F3 name-binding is covered separately in
		// routing_record_ownership_test.go).
		"unsigned copy": mustStripSig(t, valid),
		"bad sig": func() []byte {
			var m map[string]any
			_ = json.Unmarshal(valid, &m)
			m["sig"] = "0000000000000000000000000000000000000000000000000000000000000000"
			out, _ := json.Marshal(m)
			return out
		}(),
		"wrong owner":   []byte(`{"type":"provider-hub","kind":"routing","version":1,"owner":"evil","purpose":"smart-routing-anchor","published":["coding-auto"],"sig":"x"}`),
		"wrong version": []byte(`{"type":"provider-hub","kind":"routing","version":99,"owner":"provider-hub","purpose":"smart-routing-anchor","published":["coding-auto"],"sig":"x"}`),
		"missing sig":   []byte(`{"type":"provider-hub","kind":"routing","version":1,"owner":"provider-hub","purpose":"smart-routing-anchor","published":["coding-auto"]}`),
		"not json":      []byte(`{corrupt`),
	}
	for name, storage := range forged {
		res := s.ModelsForAuth(nil, map[string]string{"role": "routing"},
			rrtRecordFileName, storage)
		if ids := rrtModelIDs(res); len(ids) != 0 {
			t.Fatalf("%s: forged record published %v", name, ids)
		}
		_, err := s.Execute(context.Background(), ExecRequest{
			AuthID:         rrtRecordFileName,
			AuthProvider:   auth.ProviderID,
			Model:          "smart/coding-auto",
			Payload:        []byte(`{"model":"x"}`),
			StorageJSON:    storage,
			AuthAttributes: map[string]string{"role": "routing"},
		})
		if err == nil {
			t.Fatalf("%s: forged record executed", name)
		}
	}
	// auth.parse must treat every routing-shaped doc as handled (never
	// fall through to a generic/credential parse that could register it).
	for name, storage := range forged {
		parsed, handled, err := s.ParseAuth("provider-hub", "forged.json", storage)
		if name == "not json" {
			// Unparseable JSON cannot be identified as ours at all —
			// the host's generic fallback is acceptable ONLY because the
			// doc cannot carry kind="routing" either. Still must not
			// produce an enabled provider-hub auth.
			if err == nil && handled && parsed != nil && !parsed.Disabled {
				t.Fatalf("%s: unparseable doc produced enabled auth", name)
			}
			continue
		}
		if !handled {
			t.Fatalf("%s: routing-shaped doc fell through (handled=false)", name)
		}
		if parsed == nil || !parsed.Disabled {
			t.Fatalf("%s: invalid routing doc not disabled: %+v", name, parsed)
		}
	}
	// The VALID record still parses enabled — sanity that the negative
	// cases above are not vacuous.
	parsed, handled, err := s.ParseAuth("provider-hub", rrtRecordFileName, valid)
	if err != nil || !handled || parsed == nil {
		t.Fatalf("valid record ParseAuth: handled=%v err=%v", handled, err)
	}
	if parsed.Disabled {
		t.Fatal("valid record parsed disabled")
	}
	if *calls != 0 {
		t.Fatalf("forged requests reached host.model.* %d time(s)", *calls)
	}
}

// mustStripSig removes the sig field from a record document.
func mustStripSig(t *testing.T, raw []byte) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("strip sig: %v", err)
	}
	delete(m, "sig")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRRTRecordQuotaRejected: quota.fetch on the record credential fails
// closed (no instance binding) — the record is not an upstream account.
func TestRRTRecordQuotaRejected(t *testing.T) {
	s := rrtService(t, rrtNewHost(t), &fakeUpstream{}, true)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	_, err := s.FetchQuota(context.Background(), QuotaRequest{
		AuthID:      "rr-q",
		StorageJSON: []byte(`{"type":"provider-hub","kind":"routing","version":1,"owner":"provider-hub","purpose":"smart-routing-anchor"}`),
		Attributes:  map[string]string{"role": "routing"},
	})
	var se *executor.StatusError
	if !errors.As(err, &se) || se.HTTPStatus != 400 {
		t.Fatalf("quota on routing record: err=%v, want 400", err)
	}
}

// ---------------------------------------------------------------------------
// lifecycle: alias add/remove, disable-last, OFF→ON→OFF
// ---------------------------------------------------------------------------

// TestRRTRecordLifecycle: management-driven alias changes keep the
// record's published set in sync; removing the last enabled alias marks
// the record disabled (file kept, never deleted); re-adding converges.
func TestRRTRecordLifecycle(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// The first signature computation ("" -> alias set) enqueued a P03
	// invalidation push whose touchRoutingRecord re-saves the record
	// AFTER waitSync returned — drain before the first readState so a
	// torn write cannot fail rrtReadRecord (P05-A1 flake class).
	swregDrainSync(t, s)
	readState := func() (disabled bool, pubs []string) {
		t.Helper()
		doc := rrtReadRecord(t, host)
		disabled, _ = doc["disabled"].(bool)
		if list, ok := doc["published"].([]any); ok {
			for _, p := range list {
				if str, ok := p.(string); ok {
					pubs = append(pubs, str)
				}
			}
		}
		return disabled, pubs
	}
	disabled, pubs := readState()
	if disabled || len(pubs) != 1 || pubs[0] != "coding-auto" {
		t.Fatalf("initial record: disabled=%v pubs=%v", disabled, pubs)
	}
	// Add a second alias via the management backend.
	en := true
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias:   "flash",
		Enabled: &en,
		Targets: []management.RoutingTargetRequest{
			{Model: "devin/swe-2", Provider: "devin"},
		},
	}); err != nil {
		t.Fatalf("CreateVirtualModel: %v", err)
	}
	// The create's full pass saw the alias-set signature change and
	// enqueued a P03 invalidation push job whose touchRoutingRecord
	// re-saves the record AFTER waitSync returned — readState must not
	// race that write (P05-A1: torn read -> "unexpected end").
	swregDrainSync(t, s)
	_, pubs = readState()
	if len(pubs) != 2 {
		t.Fatalf("after create pubs=%v, want 2 aliases", pubs)
	}
	// Disable the new alias -> published set shrinks back.
	dis := false
	if _, err := s.UpdateVirtualModel("flash", management.RoutingAliasPatch{Enabled: &dis}); err != nil {
		t.Fatalf("UpdateVirtualModel disable: %v", err)
	}
	swregDrainSync(t, s)
	_, pubs = readState()
	if len(pubs) != 1 || pubs[0] != "coding-auto" {
		t.Fatalf("after disable pubs=%v", pubs)
	}
	// Delete both aliases -> last one removed marks record disabled,
	// file kept on disk.
	if err := s.DeleteVirtualModel("flash"); err != nil {
		t.Fatalf("DeleteVirtualModel flash: %v", err)
	}
	swregDrainSync(t, s)
	if err := s.DeleteVirtualModel("coding-auto"); err != nil {
		t.Fatalf("DeleteVirtualModel last: %v", err)
	}
	swregDrainSync(t, s)
	disabled, _ = readState()
	if !disabled {
		t.Fatal("last alias removed but record still enabled")
	}
	if len(rrtRecordFiles(host)) != 1 {
		t.Fatal("record file deleted — must be disabled, not removed")
	}
	// Re-enable routing with a fresh alias -> record converges back.
	if _, err := s.CreateVirtualModel(management.RoutingAliasRequest{
		Alias:   "again",
		Enabled: &en,
		Targets: []management.RoutingTargetRequest{
			{Model: "devin/swe-2-1", Provider: "devin"},
		},
	}); err != nil {
		t.Fatalf("CreateVirtualModel again: %v", err)
	}
	swregDrainSync(t, s)
	disabled, pubs = readState()
	if disabled || len(pubs) != 1 || pubs[0] != "again" {
		t.Fatalf("after re-add: disabled=%v pubs=%v", disabled, pubs)
	}
}

// TestRRTOffOnOff: toggling `independent` OFF must deactivate the record
// (custom credentials resume smart/* publish in mixed mode) and ON must
// re-converge — without deleting the record file.
func TestRRTOffOnOff(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtMixedYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the ON configure enqueued (first
	// NativeMetaSignature commit) before the OFF converge — otherwise a
	// pending touchRoutingRecord write can race rrtReadRecord below
	// (P05-A1 torn-read flake).
	swregDrainSync(t, s)
	if len(rrtRecordFiles(host)) != 1 {
		t.Fatalf("record missing after ON configure: %v", host.fileNames())
	}
	// OFF: strip the flag -> legacy per-instance publish resumes, record
	// file remains on disk but must not serve.
	offYAML := strings.Replace(rrtMixedYAML, "  independent: true\n", "", 1)
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	// The ON->OFF signature change enqueued another invalidation push —
	// drain before reading the converged disabled record (P05-A1).
	swregDrainSync(t, s)
	// The on-disk record must converge to disabled:true — an enabled
	// leftover keeps the host's stale smart/* registration alive (F1).
	if doc := rrtReadRecord(t, host); doc["disabled"] != true {
		t.Fatalf("independent OFF left record enabled on disk: %v", doc["disabled"])
	}
	res := s.ModelsForAuth(nil, map[string]string{"instance": "inst-a"}, "",
		[]byte(`{"type":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`))
	if !contains(rrtModelIDs(res), "smart/coding-auto") {
		t.Fatal("independent OFF did not restore legacy smart publish")
	}
	// The stale record credential must not publish/execute while OFF.
	storage := rrtRecordStorage(t, host)
	res = s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		rrtRecordFileName, storage)
	if ids := rrtModelIDs(res); len(ids) != 0 {
		t.Fatalf("record still publishes under independent OFF: %v", ids)
	}
	calls := rrtModelCaller(host)
	if _, err := s.Execute(context.Background(), ExecRequest{
		AuthID:         rrtRecordFileName,
		AuthProvider:   auth.ProviderID,
		Model:          "smart/coding-auto",
		Payload:        []byte(`{"model":"x"}`),
		StorageJSON:    storage,
		AuthAttributes: map[string]string{"role": "routing"},
	}); err == nil {
		t.Fatal("record credential executed while independent OFF")
	}
	if *calls != 0 {
		t.Fatalf("OFF-state request reached host.model.* %d time(s)", *calls)
	}
	// ON again: record re-verified and custom publish drops again.
	if err := s.Configure([]byte(rrtMixedYAML), false); err != nil {
		t.Fatal(err)
	}
	// The OFF->ON signature change enqueued an invalidation push whose
	// touchRoutingRecord re-saves the record after waitSync returned —
	// drain before reading record bytes (P05-A1 torn-read flake).
	swregDrainSync(t, s)
	res = s.ModelsForAuth(nil, map[string]string{"instance": "inst-a"}, "",
		[]byte(`{"type":"provider-hub","instance":"inst-a","upstream_key":"ka-1"}`))
	if contains(rrtModelIDs(res), "smart/coding-auto") {
		t.Fatal("independent ON did not restore single-owner publish")
	}
	res = s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		rrtRecordFileName, rrtRecordStorage(t, host))
	if ids := rrtModelIDs(res); len(ids) != 1 || ids[0] != "smart/coding-auto" {
		t.Fatalf("record did not resume publishing after ON: %v", ids)
	}
	if doc := rrtReadRecord(t, host); doc["disabled"] != false {
		t.Fatalf("record not re-enabled on disk after ON: %v", doc["disabled"])
	}
}

// TestRRTOffDisablesRecord: independent ON→OFF must converge the record
// file to disabled:true — leaving it enabled keeps the host's smart/*
// registration alive forever (the bytes never change again, so the host
// never re-runs for_auth) while custom credentials resume publishing the
// same aliases: two claimants, ~50% of alias requests dispatched to the
// dead record auth (P02-D2R F1). OFF must never mint and must stay
// idempotent once the file is disabled.
func TestRRTOffDisablesRecord(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the first signature commit enqueued
	// before rrtReadRecord reads the record bytes (P05-A1 torn read).
	swregDrainSync(t, s)
	if doc := rrtReadRecord(t, host); doc["disabled"] != false {
		t.Fatalf("record should be enabled under independent ON: %v", doc["disabled"])
	}
	// OFF: strip the flag. The record file must be rewritten disabled —
	// not deleted, not left enabled.
	offYAML := strings.Replace(rrtZeroInstanceYAML, "  independent: true\n", "", 1)
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	doc := rrtReadRecord(t, host)
	if doc["disabled"] != true {
		t.Fatalf("independent OFF left record enabled on disk: %v", doc)
	}
	// ON again would re-converge — but first prove OFF is sticky: the
	// offYAML configure's invalidation push (signature ON->OFF changed)
	// may still be pending; drain so revOff is a clean baseline and no
	// stray record write races the reads below (P05-A1).
	swregDrainSync(t, s)
	// Idempotent: a second OFF pass writes nothing.
	savesBefore := host.saves
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saves != savesBefore {
		t.Fatalf("OFF pass rewrote the already-disabled record: saves %d -> %d", savesBefore, host.saves)
	}
}

// TestRRTPushJobRefreshesRecord: a catalog push job (discovery OnChange /
// connect re-save) must re-stamp the routing record while independent is
// ON — discovery metadata changes (context window, thinking levels)
// reach smart/* only when the host re-runs model.for_auth for the record
// auth, which requires a file write (catalog_rev bump); the spec
// fingerprint cannot see discovery metadata (P02-D2R F2). Independent
// OFF must not touch the record at all.
func TestRRTPushJobRefreshesRecord(t *testing.T) {
	host := newSwregHost(t)
	host.canonical = false // preserve record fields verbatim (see rrtNewHost)
	s := swregNewService(t, host, &fakeUpstream{}, catalog.Static{})
	if err := s.Configure([]byte(rrtMixedYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push enqueued by the first signature commit
	// before revOf reads the record bytes (P05-A1 torn read / stale rev).
	swregDrainSync(t, s)
	revOf := func() uint64 {
		t.Helper()
		// catalog_rev (~1.8e18) exceeds float64 integer precision —
		// decode with UseNumber so adjacent revisions stay distinct.
		raw, err := os.ReadFile(filepath.Join(host.authDir, rrtRecordFileName))
		if err != nil {
			t.Fatalf("read record: %v", err)
		}
		var doc map[string]any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("record decode: %v", err)
		}
		rev, _ := doc["catalog_rev"].(json.Number).Int64()
		return uint64(rev)
	}
	rev1 := revOf()
	if rev1 == 0 {
		t.Fatal("record carries no catalog_rev")
	}
	// Simulate the discovery OnChange push for inst-a: the pass re-saves
	// the instance credentials AND must re-stamp the record.
	s.enqueueCatalogPush("inst-a")
	swregDrainSync(t, s)
	if rev2 := revOf(); rev2 <= rev1 {
		t.Fatalf("push job did not re-stamp record: catalog_rev %d -> %d", rev1, rev2)
	}
	// Independent OFF: push jobs must leave the record untouched.
	offYAML := strings.Replace(rrtMixedYAML, "  independent: true\n", "", 1)
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	// The ON->OFF signature change enqueued an invalidation push — drain
	// before revOff so no pending record write races the read (P05-A1).
	swregDrainSync(t, s)
	revOff := revOf()
	s.enqueueCatalogPush("inst-a")
	swregDrainSync(t, s)
	if rev2 := revOf(); rev2 != revOff {
		t.Fatalf("push job rewrote record under independent OFF: %d -> %d", revOff, rev2)
	}
}

// ---------------------------------------------------------------------------
// P05.1 F1 (phương án B): canonical-path classification
// ---------------------------------------------------------------------------
//
// The mint branch no longer trusts "absent from AuthList" as proof the
// file is gone: it classifies the CANONICAL path
// (<auth-dir>/provider-hub.routing.json) itself — Lstat (never follows
// symlinks), regular-file check, signature re-verification — and decides
// per outcome:
//
//   - recordAbsent   -> mint (genuinely missing + all preconditions)
//   - recordOwn      -> re-sync idempotently via the existing
//                       needs-write compare (host-dropped entry resync)
//   - recordForeign  -> conflict/foreign_file, bytes preserved
//   - recordUnverif. -> pending/record_unverified, bytes preserved,
//                       retried by the normal sync cadence
//
// A listed entry whose Path is not the canonical file is unverifiable
// the same way: never trusted, never written.
//
// warnIfRoutingRecordOnDisk is gone — unverifiable bytes are NEVER
// replaced, so there is nothing left to warn about.

// rrtDropHost wraps fakeHost and hides selected file names from
// AuthList while leaving the bytes on disk — the shape of a host that
// drops an entry from its auth list without deleting the file (e.g. a
// corrupt/unparseable record the host refuses to serve). Everything
// else (AuthSave writes to the real authDir, Log capture) is unchanged.
type rrtDropHost struct {
	*fakeHost
	dropped       atomic.Value // map[string]bool
	failSaveTimes atomic.Int32 // next N AuthSave calls fail pre-write
}

func (h *rrtDropHost) AuthList() ([]auth.FileEntry, error) {
	entries, err := h.fakeHost.AuthList()
	if err != nil {
		return nil, err
	}
	d, _ := h.dropped.Load().(map[string]bool)
	if len(d) == 0 {
		return entries, nil
	}
	out := entries[:0]
	for _, e := range entries {
		if !d[e.Name] {
			out = append(out, e)
		}
	}
	return out, nil
}

// AuthSave fails the next failSaveTimes record-file saves BEFORE any
// write (the file never lands — RepublishOwed stays armed), then
// delegates to the embedded fakeHost. Other file names pass through.
func (h *rrtDropHost) AuthSave(name string, doc json.RawMessage) (string, error) {
	if name == rrtRecordFileName && h.failSaveTimes.Add(-1) >= 0 {
		return "", errors.New("rrtDropHost: injected record save failure")
	}
	return h.fakeHost.AuthSave(name, doc)
}

// failNextRecordSave arms a single pre-write AuthSave failure for the
// routing record — the "write fail" leg of a drop-episode interleave.
func (h *rrtDropHost) failNextRecordSave() {
	h.failSaveTimes.Store(1)
}

func (h *rrtDropHost) drop(name string) {
	d, _ := h.dropped.Load().(map[string]bool)
	nd := map[string]bool{}
	for k := range d {
		nd[k] = true
	}
	nd[name] = true
	h.dropped.Store(nd)
}

// undrop restores a name to AuthList — the host re-learning the file
// after a re-publish landed.
func (h *rrtDropHost) undrop(name string) {
	d, _ := h.dropped.Load().(map[string]bool)
	nd := map[string]bool{}
	for k := range d {
		if k != name {
			nd[k] = true
		}
	}
	h.dropped.Store(nd)
}

// bogusPath swaps every listed entry's Path for a fixed non-canonical
// value — the shape of a host reporting record bytes somewhere other
// than <auth-dir>/provider-hub.routing.json.
type rrtBogusPathHost struct {
	*fakeHost
	bogus string
}

func (h *rrtBogusPathHost) AuthList() ([]auth.FileEntry, error) {
	entries, err := h.fakeHost.AuthList()
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].Name == rrtRecordFileName {
			entries[i].Path = h.bogus
		}
	}
	return entries, nil
}

// mutateAfterSave runs fn inside AuthSave AFTER the real host write
// lands — the check-write test uses it to change the canonical file in
// the window between the host's write and the service's post-save
// landed-verification (the residual TOCTOU the SDK cannot close).
type rrtMutateHost struct {
	*fakeHost
	mutate func()
}

func (h *rrtMutateHost) AuthSave(name string, doc json.RawMessage) (string, error) {
	path, err := h.fakeHost.AuthSave(name, doc)
	if h.mutate != nil && name == rrtRecordFileName {
		fn := h.mutate
		h.mutate = nil // fire once
		fn()
	}
	return path, err
}

func rrtNewDropHost(t *testing.T) *rrtDropHost {
	t.Helper()
	h := &rrtDropHost{fakeHost: newFakeHost(t)}
	h.canonical = false
	return h
}

// rrtAssertRecordConflict verifies the shared foreign-file verdict:
// status conflict/foreign_file, zero record saves since `before`, the
// on-disk bytes preserved verbatim, and no raw content in the logs.
func rrtAssertRecordConflict(t *testing.T, s *Service, host *fakeHost,
	before int, wantRaw []byte, wantLog string) {
	t.Helper()
	if got := host.saveCountFor(rrtRecordFileName); got != before {
		t.Fatalf("unverifiable file was written: saves %d -> %d", before, got)
	}
	raw, err := os.ReadFile(filepath.Join(host.authDir, rrtRecordFileName))
	if err != nil {
		t.Fatalf("canonical file vanished: %v", err)
	}
	if string(raw) != string(wantRaw) {
		t.Fatalf("unverifiable file bytes changed (%d -> %d bytes)",
			len(wantRaw), len(raw))
	}
	if wantLog != "" {
		for _, l := range host.logLines() {
			if strings.Contains(l, wantLog) {
				t.Fatalf("log leaked raw file content %q: %v", wantLog, host.logLines())
			}
		}
	}
	var st map[string]any
	if err := json.Unmarshal(mustJSON(t, s.statusPayload()), &st); err != nil {
		t.Fatal(err)
	}
	rec, _ := st["routing"].(map[string]any)["record"].(map[string]any)
	if rec == nil || rec["state"] != "conflict" || rec["reason"] != "foreign_file" {
		t.Fatalf("record status = %v, want conflict/foreign_file", rec)
	}
}

// rrtAssertRecordUnverified is the I/O-error counterpart: the file's
// state cannot be proven, so the verdict is pending/record_unverified
// with zero writes — retried by the normal sync cadence, never hot.
func rrtAssertRecordUnverified(t *testing.T, s *Service, host *fakeHost,
	before int) {
	t.Helper()
	if got := host.saveCountFor(rrtRecordFileName); got != before {
		t.Fatalf("unverifiable file was written: saves %d -> %d", before, got)
	}
	var st map[string]any
	if err := json.Unmarshal(mustJSON(t, s.statusPayload()), &st); err != nil {
		t.Fatal(err)
	}
	rec, _ := st["routing"].(map[string]any)["record"].(map[string]any)
	if rec == nil || rec["state"] != "pending" || rec["reason"] != "record_unverified" {
		t.Fatalf("record status = %v, want pending/record_unverified", rec)
	}
}

// TestRRTDropCorruptConflicts: a CORRUPT file at the canonical path that
// the host drops from AuthList must NOT be re-minted — bytes the plugin
// cannot prove are its own are never overwritten (P05.1 F1 phương án
// B). Same bytes, same verdict whether the host lists the entry or not.
func TestRRTDropCorruptConflicts(t *testing.T) {
	host := rrtNewDropHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saveCountFor(rrtRecordFileName) != 1 {
		t.Fatalf("setup: expected 1 record mint, got %d", host.saveCountFor(rrtRecordFileName))
	}

	// Host drops the record from AuthList while corrupt bytes remain on
	// disk — previously indistinguishable from a delete and re-minted
	// over. Now the canonical path is classified directly: unparseable
	// content is foreign/unverifiable -> conflict, bytes preserved.
	corrupt := []byte(`{corrupt-not-json`)
	if err := os.WriteFile(filepath.Join(host.authDir, rrtRecordFileName), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	host.drop(rrtRecordFileName)

	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	rrtAssertRecordConflict(t, s, host.fakeHost, 1, corrupt, "corrupt-not-json")
	if host.hasLog("replacing unverifiable file") {
		t.Fatalf("dropped-entry conflict emitted the old replace warning: %v", host.logLines())
	}
}

// TestRRTDropAbsentMints: the file GENUINELY absent (Lstat IsNotExist)
// plus every mint precondition still mints — classification must not
// break the normal delete-and-remint path.
func TestRRTDropAbsentMints(t *testing.T) {
	host := rrtNewDropHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saveCountFor(rrtRecordFileName) != 1 {
		t.Fatalf("setup: expected 1 record mint, got %d", host.saveCountFor(rrtRecordFileName))
	}

	// File deleted from disk AND hidden from AuthList: a clean re-mint.
	if err := os.Remove(filepath.Join(host.authDir, rrtRecordFileName)); err != nil {
		t.Fatal(err)
	}
	host.drop(rrtRecordFileName)

	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	if got := host.saveCountFor(rrtRecordFileName); got != 2 {
		t.Fatalf("clean re-mint: saves=%d, want 2", got)
	}
	if host.hasLog("replacing unverifiable file") {
		t.Fatalf("clean re-mint warned about replaced bytes: %v", host.logLines())
	}
	// Sanity: the fresh record is valid signed content.
	doc := rrtReadRecord(t, host.fakeHost)
	if doc["kind"] != "routing" {
		t.Fatalf("re-minted record invalid: %v", doc)
	}
}

// TestRRTDropValidResyncsIdempotent: a signature-VALID plugin record the
// host dropped from AuthList is re-synced through the existing
// needs-write compare — exactly one re-save (the dropped entry means
// the host must re-learn the file), then zero writes on identical
// reloads (no write loop, P03 meta_salt invariant).
func TestRRTDropValidResyncsIdempotent(t *testing.T) {
	host := rrtNewDropHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saveCountFor(rrtRecordFileName) != 1 {
		t.Fatalf("setup: expected 1 record mint, got %d", host.saveCountFor(rrtRecordFileName))
	}

	// Host drops the entry; the VALID signed bytes stay on disk.
	host.drop(rrtRecordFileName)

	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	// The verified-ours file is re-published through AuthSave so the
	// host re-learns it. The same pass's invalidation push may add ONE
	// touchRoutingRecord re-stamp (catalog_rev bump) — both are bounded,
	// single writes; what matters is the NEXT identical pass writes
	// nothing (no loop).
	savesAfterResync := host.saveCountFor(rrtRecordFileName)
	if savesAfterResync < 2 {
		t.Fatalf("valid dropped record not re-synced: saves=%d, want >= 2", savesAfterResync)
	}
	doc := rrtReadRecord(t, host.fakeHost)
	if doc["kind"] != "routing" || doc["disabled"] != false {
		t.Fatalf("re-synced record invalid: %v", doc)
	}
	// Idempotent: identical reload writes nothing more — the fake host
	// re-lists the entry after AuthSave, so hostDropped clears and the
	// needs-write compare sees converged content.
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if got := host.saveCountFor(rrtRecordFileName); got != savesAfterResync {
		t.Fatalf("re-sync looped: saves %d -> %d after identical reload",
			savesAfterResync, got)
	}
}

// TestRRTDropValidOffConvergesDisabled: host-dropped but signature-valid
// record under independent OFF still converges to disabled:true — the
// OFF-disable path applies to verified plugin files regardless of the
// host listing.
func TestRRTDropValidOffConvergesDisabled(t *testing.T) {
	host := rrtNewDropHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saveCountFor(rrtRecordFileName) != 1 {
		t.Fatalf("setup: expected 1 record mint, got %d", host.saveCountFor(rrtRecordFileName))
	}

	// Host drops the entry; bytes stay on disk. Flip independent OFF.
	host.drop(rrtRecordFileName)
	offYAML := strings.Replace(rrtZeroInstanceYAML, "  independent: true\n", "", 1)
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	// Verified-ours + OFF -> converge disabled:true through the same
	// write path (one save), then sticky on repeat OFF passes.
	if got := host.saveCountFor(rrtRecordFileName); got != 2 {
		t.Fatalf("OFF did not converge dropped record: saves=%d, want 2", got)
	}
	if doc := rrtReadRecord(t, host.fakeHost); doc["disabled"] != true {
		t.Fatalf("dropped record not disabled under OFF: %v", doc["disabled"])
	}
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if got := host.saveCountFor(rrtRecordFileName); got != 2 {
		t.Fatalf("OFF pass rewrote converged record: saves=%d", got)
	}
}

// TestRRTCanonicalDirConflicts: a DIRECTORY squatting on the canonical
// name is not a regular file — never read, never written, conflict.
func TestRRTCanonicalDirConflicts(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	before := host.saveCountFor(rrtRecordFileName)

	// Replace the record file with a directory of the same name.
	if err := os.Remove(filepath.Join(host.authDir, rrtRecordFileName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(host.authDir, rrtRecordFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	if got := host.saveCountFor(rrtRecordFileName); got != before {
		t.Fatalf("directory at canonical path was written over: saves %d -> %d", before, got)
	}
	fi, err := os.Lstat(filepath.Join(host.authDir, rrtRecordFileName))
	if err != nil || !fi.IsDir() {
		t.Fatalf("canonical directory disturbed: %v", err)
	}
	var st map[string]any
	if err := json.Unmarshal(mustJSON(t, s.statusPayload()), &st); err != nil {
		t.Fatal(err)
	}
	rec, _ := st["routing"].(map[string]any)["record"].(map[string]any)
	if rec == nil || rec["state"] != "pending" || rec["reason"] != "record_unverified" {
		t.Fatalf("record status = %v, want pending/record_unverified", rec)
	}
}

// TestRRTCanonicalSymlinkConflicts: a symlink at the canonical name —
// even DANGLING — is unverifiable: Lstat (never Stat/ReadFile-follow)
// classifies it foreign, bytes/link preserved, zero writes.
func TestRRTCanonicalSymlinkConflicts(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	before := host.saveCountFor(rrtRecordFileName)

	// Dangling symlink: target does not exist — Stat would say
	// not-exist, Lstat must still see the link itself.
	canon := filepath.Join(host.authDir, rrtRecordFileName)
	if err := os.Remove(canon); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(host.authDir, "no-such-target.json"), canon); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	if got := host.saveCountFor(rrtRecordFileName); got != before {
		t.Fatalf("dangling symlink was written through: saves %d -> %d", before, got)
	}
	fi, err := os.Lstat(canon)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink replaced: %v", err)
	}
	tgt, _ := os.Readlink(canon)
	if !strings.HasSuffix(tgt, "no-such-target.json") {
		t.Fatalf("symlink target changed: %q", tgt)
	}
	var st map[string]any
	if err := json.Unmarshal(mustJSON(t, s.statusPayload()), &st); err != nil {
		t.Fatal(err)
	}
	rec, _ := st["routing"].(map[string]any)["record"].(map[string]any)
	if rec == nil || rec["state"] != "pending" || rec["reason"] != "record_unverified" {
		t.Fatalf("record status = %v, want pending/record_unverified", rec)
	}
}

// TestRRTCanonicalEmptyConflicts: zero-byte content at the canonical
// path is not a valid record — conflict, preserved.
func TestRRTCanonicalEmptyConflicts(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	before := host.saveCountFor(rrtRecordFileName)

	canon := filepath.Join(host.authDir, rrtRecordFileName)
	if err := os.WriteFile(canon, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	rrtAssertRecordConflict(t, s, host, before, nil, "")
}

// TestRRTCanonicalBadSigConflicts: routing-shaped JSON with a WRONG
// signature is claimed-but-invalid — conflict, bytes preserved, and
// the same verdict whether or not the host lists the entry.
func TestRRTCanonicalBadSigConflicts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dropped bool
	}{
		{"listed", false},
		{"dropped", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var host *fakeHost
			var dropHost *rrtDropHost
			if tc.dropped {
				dropHost = rrtNewDropHost(t)
				host = dropHost.fakeHost
			} else {
				host = rrtNewHost(t)
			}
			s := newService(t, host, &fakeUpstream{}, false)
			t.Cleanup(func() { s.Stop(2 * time.Second) })
			if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
				[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
				t.Fatal(err)
			}
			swregDrainSync(t, s)
			before := host.saveCountFor(rrtRecordFileName)

			// Forge: valid shape, zeroed sig.
			var doc map[string]any
			raw, err := os.ReadFile(filepath.Join(host.authDir, rrtRecordFileName))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			doc["sig"] = "0000000000000000000000000000000000000000000000000000000000000000"
			forged, _ := json.Marshal(doc)
			if err := os.WriteFile(filepath.Join(host.authDir, rrtRecordFileName), forged, 0o600); err != nil {
				t.Fatal(err)
			}
			if dropHost != nil {
				dropHost.drop(rrtRecordFileName)
			}
			if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
				t.Fatal(err)
			}
			swregDrainSync(t, s)

			rrtAssertRecordConflict(t, s, host, before, forged, "0000000000")
		})
	}
}

// TestRRTCanonicalForeignDocConflicts: a document that is NOT a routing
// record at all (foreign kind) squatting on the canonical name is
// unverifiable -> conflict, never adopted, never overwritten.
func TestRRTCanonicalForeignDocConflicts(t *testing.T) {
	host := rrtNewHost(t)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	before := host.saveCountFor(rrtRecordFileName)

	foreign := []byte(`{"type":"other-plugin","kind":"credential","upstream_key":"k"}`)
	if err := os.WriteFile(filepath.Join(host.authDir, rrtRecordFileName), foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	rrtAssertRecordConflict(t, s, host, before, foreign, "other-plugin")
}

// TestRRTCanonicalUnreadableUnverified: a file that EXISTS but cannot
// be read (chmod 000) is NOT proof of absence — the verdict is
// pending/record_unverified, zero writes, retried by the normal sync
// cadence (no hot loop: one pass per Configure).
func TestRRTCanonicalUnreadableUnverified(t *testing.T) {
	host := rrtNewDropHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saveCountFor(rrtRecordFileName) != 1 {
		t.Fatalf("setup: expected 1 record mint, got %d", host.saveCountFor(rrtRecordFileName))
	}

	canon := filepath.Join(host.authDir, rrtRecordFileName)
	if err := os.Chmod(canon, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(canon, 0o600) // TempDir cleanup needs read+delete
	host.drop(rrtRecordFileName)

	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	rrtAssertRecordUnverified(t, s, host.fakeHost, 1)

	// Operator restores readability -> the next pass converges normally.
	if err := os.Chmod(canon, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if got := host.saveCountFor(rrtRecordFileName); got != 2 {
		t.Fatalf("readable-again record not re-synced: saves=%d, want 2", got)
	}
}

// TestRRTListedNonCanonicalPathConflicts: the host lists the record
// name but reports a Path outside <auth-dir>/provider-hub.routing.json
// — the entry is not trusted, nothing is written, conflict.
func TestRRTListedNonCanonicalPathConflicts(t *testing.T) {
	host := &rrtBogusPathHost{fakeHost: newFakeHost(t), bogus: "/nonexistent/bogus.json"}
	host.canonical = false
	s := newService(t, host.fakeHost, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	before := host.saveCountFor(rrtRecordFileName)

	// Corrupt the canonical file AND lie about its listed path: both
	// signals say "something is here we cannot prove".
	corrupt := []byte(`{corrupt-not-json`)
	if err := os.WriteFile(filepath.Join(host.authDir, rrtRecordFileName), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	rrtAssertRecordConflict(t, s, host.fakeHost, before, corrupt, "corrupt-not-json")
}

// TestRRTCheckWritePostSaveDriftDetected: the residual TOCTOU window —
// the SDK has no conditional write, so a change landing BETWEEN the
// host's AuthSave and the service's landed-verification is caught by
// the post-save re-read: the pass reports a retryable error instead of
// a false "synced", and the NEXT pass classifies the drifted bytes
// (tampered -> conflict, never silently re-adopted).
func TestRRTCheckWritePostSaveDriftDetected(t *testing.T) {
	base := newFakeHost(t)
	base.canonical = false
	host := &rrtMutateHost{fakeHost: base}
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saveCountFor(rrtRecordFileName) != 1 {
		t.Fatalf("setup: expected 1 record mint, got %d", host.saveCountFor(rrtRecordFileName))
	}

	// Force the next pass to WANT a record write: disable the only
	// alias so the desired record flips to disabled:true (content
	// drift -> recordNeedsWrite fires). Then arm the mutation: it
	// fires inside the record AuthSave AFTER the host write lands —
	// write-then-mutate, the window the pre-save probe cannot see.
	aliasOffYAML := strings.Replace(rrtZeroInstanceYAML,
		"coding-auto:\n      targets:", "coding-auto:\n      enabled: false\n      targets:", 1)
	canon := filepath.Join(host.authDir, rrtRecordFileName)
	host.mutate = func() {
		if err := os.WriteFile(canon, []byte(`{"type":"provider-hub","kind":"routing","tampered":true}`), 0o600); err != nil {
			t.Errorf("mutate: %v", err)
		}
	}

	if err := s.Configure([]byte(aliasOffYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)

	// The landed-verification must NOT report synced: one record save
	// happened (the write itself), the drifted bytes are on disk, and
	// the pass surfaced a retryable error rather than false success.
	if got := host.saveCountFor(rrtRecordFileName); got != 2 {
		t.Fatalf("expected exactly the drifted write: saves=%d, want 2", got)
	}
	raw, err := os.ReadFile(canon)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"tampered":true`) {
		t.Fatalf("expected tampered bytes on disk, got: %s", raw)
	}

	// Next pass classifies the tampered file: routing-shaped but
	// unverifiable -> conflict, and it is NEVER silently re-adopted or
	// overwritten.
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if got := host.saveCountFor(rrtRecordFileName); got != 2 {
		t.Fatalf("drifted file overwritten on next pass: saves=%d", got)
	}
	var st map[string]any
	if err := json.Unmarshal(mustJSON(t, s.statusPayload()), &st); err != nil {
		t.Fatal(err)
	}
	rec, _ := st["routing"].(map[string]any)["record"].(map[string]any)
	if rec == nil || rec["state"] != "conflict" {
		t.Fatalf("drifted record status = %v, want conflict", rec)
	}
}

// TestRRTRestartConflictPersists: a conflict verdict survives a service
// restart — the new service re-classifies the same unverifiable bytes
// and still refuses to write.
func TestRRTRestartConflictPersists(t *testing.T) {
	host := rrtNewHost(t)
	s1 := rrtService(t, host, &fakeUpstream{}, false)
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s1.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s1)
	before := host.saveCountFor(rrtRecordFileName)

	corrupt := []byte(`{corrupt-not-json`)
	if err := os.WriteFile(filepath.Join(host.authDir, rrtRecordFileName), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s1.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s1)
	s1.Stop(2 * time.Second) // host restart: service torn down, dir kept

	// Second service, same auth-dir = cold restart.
	s2 := rrtService(t, host, &fakeUpstream{}, false)
	if err := s2.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s2)

	rrtAssertRecordConflict(t, s2, host, before, corrupt, "corrupt-not-json")
}

// TestRRTEpisodeTouchStampDoesNotWedge (M2): a touch-stamp write that
// lands while a drop episode's re-publish is still OWED (armed by an
// earlier failed write, host re-listed between the two passes) must
// NOT latch RepublishDone — otherwise the NEXT host drop finds Done
// set, never re-arms Owed, and smart/* stays dead until a config
// change. The interleave:
//
//	drop → re-publish write FAILS (Owed stays armed) → host re-lists
//	(Owed+Done clear) → push-job touchRoutingRecord stamps the record
//	(intent=false — must not latch) → host drops AGAIN → the pass must
//	re-publish (save count grows), not wedge.
func TestRRTEpisodeTouchStampDoesNotWedge(t *testing.T) {
	host := rrtNewDropHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if host.saveCountFor(rrtRecordFileName) != 1 {
		t.Fatalf("setup: expected 1 record mint, got %d", host.saveCountFor(rrtRecordFileName))
	}

	// Pass A — host drops the entry; the owed re-publish's AuthSave
	// fails pre-write: Owed stays armed, Done stays clear. (The pass
	// retries once inside runWithRetry — failNextRecordSave arms only
	// the FIRST attempt.)
	host.drop(rrtRecordFileName)
	host.failNextRecordSave()
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if got := host.saveCountFor(rrtRecordFileName); got != 2 {
		t.Fatalf("drop re-publish did not retry after failed write: saves=%d, want 2", got)
	}
	st := s.recordState.Load().(recordSyncState)
	if st.HostDropped != true || st.RepublishOwed != false || st.RepublishDone != true {
		t.Fatalf("post-retry episode state = %+v, want dropped+done", st)
	}

	// Host re-lists the entry (the retried write landed and the host
	// picked it up): the episode closes — Owed and Done both clear.
	host.undrop(rrtRecordFileName)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	savesBeforeTouch := host.saveCountFor(rrtRecordFileName)

	// Push-job touchRoutingRecord stamps the record (catalog_rev bump)
	// — a refresh stamp, NOT a re-publish. Under the pre-M2 code this
	// write latched RepublishDone whenever Owed happened to be armed;
	// the fix passes republish=false so it can never consume an
	// episode. Assert the stamp actually happened (otherwise the test
	// would be vacuous).
	s.enqueueCatalogPushAll(nil)
	swregDrainSync(t, s)
	if got := host.saveCountFor(rrtRecordFileName); got <= savesBeforeTouch {
		t.Fatalf("push touch did not stamp the record: saves %d -> %d",
			savesBeforeTouch, got)
	}
	st = s.recordState.Load().(recordSyncState)
	if st.RepublishDone {
		t.Fatal("touch stamp latched RepublishDone — episode bookkeeping consumed by a non-republish write")
	}

	// Host drops AGAIN: a fresh episode must arm Owed (Done is clear)
	// and the pass must deliver the bounded re-publish — pre-M2 the
	// wedged Done would have suppressed it forever.
	host.drop(rrtRecordFileName)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	swregDrainSync(t, s)
	if got := host.saveCountFor(rrtRecordFileName); got <= savesBeforeTouch+1 {
		t.Fatalf("re-drop did not re-publish (episode wedged): saves=%d, want > %d",
			got, savesBeforeTouch+1)
	}
	st = s.recordState.Load().(recordSyncState)
	if !st.HostDropped || !st.RepublishDone {
		t.Fatalf("post re-drop episode state = %+v, want dropped+done", st)
	}
}
