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
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// fakeHost implements Host over an in-memory auth dir.
type fakeHost struct {
	mu      sync.Mutex
	authDir string
	logs    []string
	saves   int
	// saveNames counts AuthSave calls per file name — tests asserting
	// "exactly one record mint" isolate record traffic from credential
	// mints and catalog pushes.
	saveNames map[string]int
	// plainSaves counts AuthSave calls whose doc carries NO catalog_rev —
	// credential mints and ad-hoc writes. Catalog pushes and disabled-
	// flag rewrites always stamp catalog_rev, so plainSaves isolates
	// mint traffic from push traffic (P01a: every full sync pass pushes).
	plainSaves int
	saveErr    error // when set, AuthSave fails (connect retry-path tests)
	listErr    error // when set, AuthList fails (transient scan-failure tests)
	// modelCall answers host.model.* callbacks for smart-routing tests;
	// nil means "no host transport" (router reports upstream_unavailable).
	modelCall upstream.Caller
	// canonical mirrors the production host's auth.save behavior: fields
	// outside the credential schema are dropped on write (verified on
	// host v8.0.35 — cc_* extras never survive). Default true; tests
	// needing raw-document storage disable it explicitly.
	canonical bool
}

// canonicalAuthFields is the field set the production host preserves on
// auth.save — the credential schema plus catalog_rev (verified on disk:
// {disabled,instance,key_label,kind,name,sig,type,upstream_key,
// catalog_rev?}; models stays because it is part of auth.Credential).
var canonicalAuthFields = map[string]bool{
	"type": true, "kind": true, "instance": true, "upstream_key": true,
	"name": true, "disabled": true, "models": true, "sig": true,
	"catalog_rev": true, "key_label": true,
}

// authDocHasCatalogRev reports whether the auth.save payload carries the
// push stamp — minted credentials never do, catalog pushes always do.
func authDocHasCatalogRev(doc json.RawMessage) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(doc, &m) != nil {
		return false
	}
	_, ok := m["catalog_rev"]
	return ok
}

// canonicalizeAuthDoc drops every field outside canonicalAuthFields —
// the same filter the real host applies inside host.auth.save.
// Numbers decode via UseNumber: catalog_rev is a ~1.8e18 uint64 that
// float64 cannot represent exactly (spacing 256 at that magnitude), so a
// plain map[string]any round-trip would round adjacent revisions onto the
// same value — the file watcher would then see identical content and drop
// the re-save (P05-A1). json.Number marshals back the original literal.
func canonicalizeAuthDoc(doc json.RawMessage) json.RawMessage {
	var fields map[string]any
	dec := json.NewDecoder(strings.NewReader(string(doc)))
	dec.UseNumber()
	if dec.Decode(&fields) != nil {
		return doc
	}
	for k := range fields {
		if !canonicalAuthFields[k] {
			delete(fields, k)
		}
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return doc
	}
	return out
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	return &fakeHost{authDir: t.TempDir(), canonical: true}
}

func (h *fakeHost) EmitStream(_ string, _ []byte) error { return nil }
func (h *fakeHost) CloseOutput(_, _ string)             {}
func (h *fakeHost) Log(level, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, level+": "+msg)
}
func (h *fakeHost) AuthList() ([]auth.FileEntry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.listErr != nil {
		return nil, h.listErr
	}
	entries, _ := os.ReadDir(h.authDir)
	out := make([]auth.FileEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, auth.FileEntry{Name: e.Name(), Path: filepath.Join(h.authDir, e.Name())})
	}
	return out, nil
}
func (h *fakeHost) AuthSave(name string, doc json.RawMessage) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.saveErr != nil {
		return "", h.saveErr
	}
	h.saves++
	if h.saveNames == nil {
		h.saveNames = map[string]int{}
	}
	h.saveNames[name]++
	if !authDocHasCatalogRev(doc) {
		h.plainSaves++
	}
	if h.canonical {
		doc = canonicalizeAuthDoc(doc)
	}
	path := filepath.Join(h.authDir, name)
	if err := os.WriteFile(path, doc, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// ModelCaller defaults to nil (router reports upstream_unavailable);
// tests exercising smart routing set modelCall to a scripted caller.
func (h *fakeHost) ModelCaller() upstream.Caller {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.modelCall
}

func (h *fakeHost) fileNames() []string {
	entries, _ := os.ReadDir(h.authDir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// saveCount reports the total AuthSave calls — mutex-guarded read for
// tests asserting publish behavior (P03-R).
func (h *fakeHost) saveCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.saves
}

// saveCountFor reports AuthSave calls for one file name.
func (h *fakeHost) saveCountFor(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.saveNames[name]
}

// logLines returns a copy of captured host.Log lines ("level: msg"),
// mutex-guarded for assertions from the test goroutine while the sync
// worker may still be logging.
func (h *fakeHost) logLines() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.logs...)
}

// hasLog reports whether any captured log line contains substr.
func (h *fakeHost) hasLog(substr string) bool {
	for _, l := range h.logLines() {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

// fakeUpstream records requests and returns a canned response.
type fakeUpstream struct {
	mu   sync.Mutex
	hits int
	resp upstream.Response
	err  error
	// do, when set, answers each request — tests that need per-URL bodies
	// (e.g. the commandcode billing chain) hook here.
	do func(upstream.Request) (upstream.Response, error)
}

func (f *fakeUpstream) Do(_ context.Context, req upstream.Request) (upstream.Response, error) {
	f.mu.Lock()
	f.hits++
	h := f.do
	resp, err := f.resp, f.err
	f.mu.Unlock()
	if h != nil {
		return h(req)
	}
	return resp, err
}

func (f *fakeUpstream) DoStream(_ context.Context, _ upstream.Request) (upstream.Stream, error) {
	f.mu.Lock()
	f.hits++
	f.mu.Unlock()
	return nil, fmt.Errorf("no stream in fake")
}

const testConfigYAML = `enabled: true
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

func newService(t *testing.T, host Host, up upstream.Upstream, skipMint bool) *Service {
	t.Helper()
	// Static catalog: these tests exercise config/auth/executor wiring, not
	// discovery; dynamic-catalog tests build their own service.
	s := New(host, "test", Options{Upstream: up, SkipMint: skipMint, Catalog: catalog.Static{}})
	return s
}

// --- Configure / snapshot -------------------------------------------------

func TestConfigureAndReconfigure(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, false)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if s.Instance("ollama-cloud") == nil {
		t.Fatal("instance missing after configure")
	}
	// reconfigure with invalid config must be rejected and keep the old one.
	if err := s.Configure([]byte("instances: [broken"), true); err == nil {
		t.Fatal("invalid reconfigure accepted")
	}
	if s.Instance("ollama-cloud") == nil {
		t.Fatal("snapshot lost after rejected reconfigure")
	}
	if s.ConfigError() != "" {
		t.Fatalf("config error leaked into retained snapshot: %q", s.ConfigError())
	}
	// register (non-strict) tolerates invalid config but records it.
	s2 := newService(t, newFakeHost(t), &fakeUpstream{}, false)
	if err := s2.Configure([]byte("instances: [broken"), false); err != nil {
		t.Fatalf("register should tolerate bad config: %v", err)
	}
	if s2.ConfigError() == "" {
		t.Fatal("config error not recorded")
	}
}

func TestConcurrentSnapshotReads(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, true)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = s.Instance("ollama-cloud")
				_ = s.StaticModels()
				_ = s.statusPayload()
				if j%7 == 0 {
					doc := testConfigYAML
					if j%14 == 0 {
						doc = strings.Replace(doc, "m1", "m9", 1)
					}
					_ = s.Configure([]byte(doc), false)
				}
			}
		}(i)
	}
	wg.Wait()
}

// --- auth.parse / classify / mint ------------------------------------------

func TestParseAuthClassify(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, true)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}

	// Configured key, unsigned (file drop) -> configured trust, accepted.
	parsed, handled, err := s.ParseAuth("provider-hub", "f.json",
		[]byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-1"}`))
	if err != nil || !handled || parsed == nil {
		t.Fatalf("ParseAuth configured: %v handled=%v", err, handled)
	}
	if parsed.Provider != "provider-hub" || parsed.Attributes["instance"] != "ollama-cloud" {
		t.Fatalf("parsed = %+v", parsed)
	}
	if !strings.Contains(parsed.Label, "***") {
		t.Fatalf("label not masked: %q", parsed.Label)
	}

	// Ad-hoc key not in any instance config -> accepted.
	_, handled, err = s.ParseAuth("provider-hub", "f.json",
		[]byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-3"}`))
	if err != nil || !handled {
		t.Fatalf("ad-hoc rejected: %v", err)
	}

	// Foreign key: pb-key-1 claims ollama-cloud -> rejected (handled=false).
	parsed, handled, err = s.ParseAuth("provider-hub", "f.json",
		[]byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"pb-key-1"}`))
	if err != nil || handled || parsed != nil {
		t.Fatalf("foreign key not rejected: %v parsed=%v", err, parsed)
	}

	// Bad sig -> rejected.
	_, handled, _ = s.ParseAuth("provider-hub", "f.json",
		[]byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-1","sig":"deadbeef"}`))
	if handled {
		t.Fatal("bad-sig accepted")
	}

	// Alien provider -> unhandled, no error.
	_, handled, err = s.ParseAuth("other-plugin", "f.json", []byte(`{}`))
	if err != nil || handled {
		t.Fatalf("alien provider: handled=%v err=%v", handled, err)
	}
	// Missing fields -> handled + error.
	if _, handled, err = s.ParseAuth("provider-hub", "f.json", []byte(`{"type":"provider-hub","upstream_key":"k"}`)); err == nil || !handled {
		t.Fatalf("missing instance: handled=%v err=%v", handled, err)
	}
	// Classify matrix.
	if got := s.Classify("ollama-cloud", "oc-key-1", ""); got != auth.TrustConfigured {
		t.Fatalf("configured trust = %s", got)
	}
	if got := s.Classify("ollama-cloud", "pb-key-1", ""); got != auth.TrustForeignKey {
		t.Fatalf("foreign trust = %s", got)
	}
	if got := s.Classify("ollama-cloud", "oc-key-9", ""); got != auth.TrustAdHoc {
		t.Fatalf("adhoc trust = %s", got)
	}
	if got := s.Classify("ghost", "k", ""); got != auth.TrustUnknownInstance {
		t.Fatalf("unknown trust = %s", got)
	}
	if got := s.Classify("ollama-cloud", "oc-key-1", "bad"); got != auth.TrustBadSig {
		t.Fatalf("badsig trust = %s", got)
	}
}

func TestSignedCredentialFlow(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, true)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	inst := s.Instance("ollama-cloud")
	doc := s.mintedAuthDoc(inst, "oc-key-1")
	parsed, handled, err := s.ParseAuth("provider-hub", "minted.json", doc)
	if err != nil || !handled || parsed == nil {
		t.Fatalf("signed file rejected: %v", err)
	}
	if got := s.Classify("ollama-cloud", "oc-key-1", auth.SigOf(doc)); got != auth.TrustSigned {
		t.Fatalf("signed trust = %s", got)
	}
}

func TestReconcileMintsAndPrunes(t *testing.T) {
	host := newFakeHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	// plainSaves counts mint writes only — every full sync pass also
	// pushes catalogs (catalog_rev-stamped saves) by design (P01a).
	if host.plainSaves != 3 {
		t.Fatalf("expected 3 mints, got %d", host.plainSaves)
	}
	names := host.fileNames()
	var minted int
	for _, n := range names {
		if auth.IsMintedFileName(n) {
			minted++
			raw, err := os.ReadFile(filepath.Join(host.authDir, n))
			if err != nil {
				t.Fatal(err)
			}
			var doc auth.Credential
			if json.Unmarshal(raw, &doc) != nil || doc.Sig == "" {
				t.Fatalf("minted file %s lacks sig: %s", n, raw)
			}
			if strings.Contains(n, "oc-key") || strings.Contains(n, "pb-key") {
				t.Fatalf("file name leaks key: %s", n)
			}
		}
	}
	if minted != 3 {
		t.Fatalf("minted files = %d, want 3; dir=%v", minted, names)
	}
	// Secret file exists with 0600.
	st, err := os.Stat(filepath.Join(host.authDir, auth.SecretFileName))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("secret file: %v mode=%v", err, st)
	}
	// Second configure over the same dir mints nothing (keepers found) —
	// count mint saves only; catalog pushes re-save every pass by design.
	before := host.plainSaves
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	if host.plainSaves != before {
		t.Fatalf("re-minted %d files over persisted secret", host.plainSaves-before)
	}
}

func TestReconcilePrunesDroppedInstance(t *testing.T) {
	// Reconfigure dropping provider-b: its plugin-signed auth file must be
	// pruned (a removed instance loses access), while a hand-written
	// unsigned file for the same instance is left alone (foreign file).
	host := newFakeHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	// A foreign unsigned file claiming provider-b — must survive.
	foreign := filepath.Join(host.authDir, "provider-hub-manual.json")
	if err := os.WriteFile(foreign, []byte(
		`{"kind":"provider-hub","type":"provider-hub","instance":"provider-b","upstream_key":"foreign-key","name":"manual"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	trimmed := `enabled: true
instances:
  ollama-cloud:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["oc-key-1", "oc-key-2"]
    models: ["m1", "m2"]
`
	if err := s.Configure([]byte(trimmed), false); err != nil {
		t.Fatal(err)
	}
	for _, n := range host.fileNames() {
		if n == "provider-hub-manual.json" {
			continue
		}
		raw, _ := os.ReadFile(filepath.Join(host.authDir, n))
		var doc auth.Credential
		if json.Unmarshal(raw, &doc) == nil && doc.Instance == "provider-b" {
			t.Fatalf("signed file of dropped instance survived: %s", n)
		}
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("foreign unsigned file pruned: %v", err)
	}
}

func TestSecretPersistAcrossBoot(t *testing.T) {
	host := newFakeHost(t)
	dir := host.authDir
	s1 := newService(t, host, &fakeUpstream{}, false)
	if err := s1.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	// Grab a minted doc.
	var mintedDoc []byte
	for _, n := range host.fileNames() {
		if auth.IsMintedFileName(n) {
			mintedDoc, _ = os.ReadFile(filepath.Join(dir, n))
			break
		}
	}
	if mintedDoc == nil {
		t.Fatal("no minted file")
	}
	// New service, same auth dir: the persisted secret must validate the
	// old signature (reconcile also leaves the file untouched).
	s2 := newService(t, host, &fakeUpstream{}, false)
	savesBefore := host.plainSaves
	if err := s2.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	if s2.Classify(auth.InstanceOf(mintedDoc), auth.KeyOf(mintedDoc), auth.SigOf(mintedDoc)) != auth.TrustSigned {
		t.Fatal("minted file from previous boot not signed-trusted")
	}
	if host.plainSaves != savesBefore {
		t.Fatalf("second boot re-minted %d files", host.plainSaves-savesBefore)
	}
}

// --- count_tokens / quota (Task 8) -------------------------------------------

func TestCountTokensEstimate(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, true)
	out := s.CountTokens(make([]byte, 100))
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["total_tokens"] != float64(25) || doc["input_tokens"] != float64(25) {
		t.Fatalf("tokens = %v", doc)
	}
	if got := s.CountTokens(nil); !strings.Contains(string(got), `"total_tokens":1`) {
		t.Fatalf("empty payload estimate = %s", got)
	}
}

const quotaConfigYAML = `enabled: true
instances:
  ollama-native:
    adapter: ollamacloud
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["on-key-1"]
  plain:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9902"
    allow-private-upstream: true
    keys: ["pb-key-1"]
`

func quotaReq(instance, key string) QuotaRequest {
	return QuotaRequest{
		AuthID:      "a1",
		StorageJSON: []byte(fmt.Sprintf(`{"type":"provider-hub","instance":%q,"upstream_key":%q}`, instance, key)),
	}
}

func TestFetchQuotaOllamaCloud(t *testing.T) {
	up := &fakeUpstream{resp: upstream.Response{StatusCode: 200,
		Body: []byte(`{"included":{"balance_usd":9.75,"allowance_usd":10},"purchased":{"balance_usd":0}}`)}}
	s := newService(t, newFakeHost(t), up, false)
	if err := s.Configure([]byte(quotaConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	metrics, err := s.FetchQuota(context.Background(), quotaReq("ollama-native", "on-key-1"))
	if err != nil {
		t.Fatalf("FetchQuota: %v", err)
	}
	var found bool
	for _, m := range metrics {
		if m.Key == "included_balance_usd" && m.Value == 9.75 {
			found = true
			if m.Format != "currency" || m.Currency != "USD" {
				t.Fatalf("currency flags missing: %+v", m)
			}
		}
	}
	if !found {
		t.Fatalf("included_balance_usd metric missing: %+v", metrics)
	}
}

func TestFetchQuotaUnsupportedAdapter(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, false)
	if err := s.Configure([]byte(quotaConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	_, err := s.FetchQuota(context.Background(), quotaReq("plain", "pb-key-1"))
	var se *executor.StatusError
	if !errors.As(err, &se) || se.HTTPStatus != http.StatusNotImplemented {
		t.Fatalf("err = %v, want 501 quota_not_supported", err)
	}
}

func TestFetchQuotaUnknownInstance(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, false)
	if err := s.Configure([]byte(quotaConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	_, err := s.FetchQuota(context.Background(), quotaReq("ghost", "k"))
	var se *executor.StatusError
	if !errors.As(err, &se) || se.HTTPStatus != http.StatusNotFound {
		t.Fatalf("err = %v, want 404", err)
	}
}

// TestFetchQuotaFailureModes: every degraded /api/balance answer maps to
// a 502 upstream_error — FetchQuota never returns fabricated metrics.
// Uses a dedicated base-url so the adapter's per-(url,key) balance cache
// cannot collide with TestFetchQuotaOllamaCloud's successful entry.
func TestFetchQuotaFailureModes(t *testing.T) {
	yaml := strings.Replace(quotaConfigYAML, "http://127.0.0.1:9901", "http://127.0.0.1:9991", 1)
	cases := map[string]upstream.Response{
		"status 401":     {StatusCode: 401, Body: []byte(`{"error":"bad key"}`)},
		"status 500":     {StatusCode: 500, Body: []byte(`{"error":"x"}`)},
		"malformed json": {StatusCode: 200, Body: []byte(`{"balance": broken`)},
		"empty body":     {StatusCode: 200, Body: []byte("")},
		"scalar doc":     {StatusCode: 200, Body: []byte(`"oops"`)},
	}
	// Every case shares one key on purpose: all error, so cache reuse
	// cannot mask a wrong result either way.
	for name, resp := range cases {
		up := &fakeUpstream{resp: resp}
		s := newService(t, newFakeHost(t), up, false)
		if err := s.Configure([]byte(yaml), false); err != nil {
			t.Fatal(err)
		}
		_, err := s.FetchQuota(context.Background(), quotaReq("ollama-native", "on-key-1"))
		var se *executor.StatusError
		if !errors.As(err, &se) || se.HTTPStatus != http.StatusBadGateway {
			t.Fatalf("%s: err = %v, want 502 upstream_error", name, err)
		}
	}
	// Transport failure also maps to 502.
	up := &fakeUpstream{err: errors.New("dial refused")}
	s := newService(t, newFakeHost(t), up, false)
	if err := s.Configure([]byte(yaml), false); err != nil {
		t.Fatal(err)
	}
	_, err := s.FetchQuota(context.Background(), quotaReq("ollama-native", "on-key-1"))
	var se *executor.StatusError
	if !errors.As(err, &se) || se.HTTPStatus != http.StatusBadGateway {
		t.Fatalf("transport: err = %v, want 502", err)
	}
}

func TestQuotaMetricsFlatten(t *testing.T) {
	metrics := quotaMetrics(json.RawMessage(`{"a":{"b":1,"c_usd":2.5},"s":"x"}`))
	if len(metrics) != 2 {
		t.Fatalf("metrics = %+v", metrics)
	}
	byKey := map[string]QuotaMetric{}
	for _, m := range metrics {
		byKey[m.Key] = m
	}
	if byKey["a_b"].Value != 1 || byKey["a_c_usd"].Currency != "USD" {
		t.Fatalf("metrics = %+v", metrics)
	}
	if m := quotaMetrics(json.RawMessage(`not json`)); m != nil {
		t.Fatalf("invalid JSON -> %+v", m)
	}
}

// --- status masking ---------------------------------------------------------

func TestStatusDoesNotLeakKeys(t *testing.T) {
	host := newFakeHost(t)
	s := newService(t, host, &fakeUpstream{}, true)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s.statusPayload())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"oc-key-1", "oc-key-2", "pb-key-1"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("/status leaks %s: %s", key, raw)
		}
		// No >4-char substring of the key appears.
		for l := 5; l <= len(key); l++ {
			for i := 0; i+l <= len(key); i++ {
				if strings.Contains(string(raw), key[i:i+l]) {
					t.Fatalf("/status leaks %d-char substring %q", l, key[i:i+l])
				}
			}
		}
	}
}

// --- concurrency -------------------------------------------------------------

func TestConcurrentExecuteAndReconfigure(t *testing.T) {
	up := &fakeUpstream{resp: upstream.Response{StatusCode: 200, Body: []byte(`{"ok":true}`)}}
	s := newService(t, newFakeHost(t), up, true)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	storage := []byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-1"}`)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				req := ExecRequest{
					AuthID: fmt.Sprintf("a%d", i), Model: "ollama-cloud/m1",
					Payload:        []byte(`{"model":"ollama-cloud/m1"}`),
					StorageJSON:    storage,
					AuthAttributes: map[string]string{"instance": "ollama-cloud"},
				}
				if _, err := s.Execute(context.Background(), req); err != nil {
					t.Errorf("execute: %v", err)
					return
				}
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			_ = s.Configure([]byte(testConfigYAML), false)
		}
	}()
	wg.Wait()
	up.mu.Lock()
	if up.hits != 12*20 {
		t.Fatalf("hits = %d", up.hits)
	}
	up.mu.Unlock()
}

// --- Direct end-to-end via httptest ------------------------------------------

func TestServiceExecuteEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"model":"m1","choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	yaml := strings.Replace(testConfigYAML, "http://127.0.0.1:9901", srv.URL, 1)
	s := newService(t, newFakeHost(t), upstream.NewDirect(nil), true)
	if err := s.Configure([]byte(yaml), false); err != nil {
		t.Fatal(err)
	}
	resp, err := s.Execute(context.Background(), ExecRequest{
		AuthID: "a", Model: "ollama-cloud/m1",
		Payload:        []byte(`{"model":"ollama-cloud/m1"}`),
		StorageJSON:    []byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-1"}`),
		AuthAttributes: map[string]string{"instance": "ollama-cloud"},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(string(resp.Payload), "ollama-cloud/m1") {
		t.Fatalf("payload = %s", resp.Payload)
	}
}
