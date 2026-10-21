package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// ccConfigYAML wires one commandcode instance (config key cfg-key-1) plus
// the stock openai-chat instance for negative-adapter checks.
const ccConfigYAML = `enabled: true
instances:
  cc-1:
    adapter: commandcode
    base-url: "http://127.0.0.1:9903"
    allow-private-upstream: true
    keys: ["cfg-key-1"]
    models: ["cmd-x"]
  plain:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9902"
    allow-private-upstream: true
    keys: ["pb-key-1"]
    models: ["m1"]
`

func newCCService(t *testing.T, host *fakeHost) *Service {
	t.Helper()
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(ccConfigYAML), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return s
}

func waitForCond(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// ccCallbackAddr extracts host and state out of an authorize_url of the
// form https://commandcode.ai/studio/auth/cli?callback=http://127.0.0.1:P/callback&state=S.
func ccCallbackParts(t *testing.T, authorizeURL string) (callback, state string) {
	t.Helper()
	u, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatalf("authorize_url parse: %v", err)
	}
	q := u.Query()
	cb, st := q.Get("callback"), q.Get("state")
	if cb == "" || st == "" {
		t.Fatalf("authorize_url missing callback/state: %s", authorizeURL)
	}
	if !strings.HasPrefix(cb, "http://127.0.0.1:") || !strings.HasSuffix(cb, "/callback") {
		t.Fatalf("callback not loopback: %s", cb)
	}
	return cb, st
}

func postCallback(t *testing.T, callback string, body map[string]any) *http.Response {
	t.Helper()
	raw, _ := json.Marshal(body)
	resp, err := http.Post(callback, "application/json", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("callback POST: %v", err)
	}
	return resp
}

func validCB(state, key string) map[string]any {
	return map[string]any{
		"apiKey": key, "state": state,
		"userId": "u-123", "userName": "Ada Lovelace", "keyName": "laptop",
	}
}

// TestConnectSessionLifecycle: connect → authorize_url → browser callback
// → unsigned credential file saved (0600, no sig, cc_* extras) → listener
// closed → connect-status reports connected. Logs must never carry the key.
func TestConnectSessionLifecycle(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)

	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatalf("ConnectInstance: %v", err)
	}
	authorizeURL, _ := doc["authorize_url"].(string)
	expiresAt, _ := doc["expires_at"].(string)
	if authorizeURL == "" || expiresAt == "" {
		t.Fatalf("connect doc = %v", doc)
	}
	callback, state := ccCallbackParts(t, authorizeURL)

	st, err := s.ConnectInstanceStatus("cc-1")
	if err != nil || st["state"] != "waiting" {
		t.Fatalf("pre-callback status = %v err=%v", st, err)
	}

	resp := postCallback(t, callback, validCB(state, "user_testkey_abcdef"))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d", resp.StatusCode)
	}
	var ack map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&ack); err != nil || ack["success"] != true {
		t.Fatalf("callback ack = %v err=%v", ack, err)
	}

	// Credential file: minted name, unsigned, extras preserved, 0600.
	name := auth.FileName("cc-1", "user_testkey_abcdef")
	path := filepath.Join(host.authDir, name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("credential file missing: %v (files=%v)", err, host.fileNames())
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("credential mode = %o", fi.Mode().Perm())
	}
	var cred map[string]any
	if err := json.Unmarshal(raw, &cred); err != nil {
		t.Fatal(err)
	}
	if cred["sig"] != nil && cred["sig"] != "" {
		t.Fatalf("connect credential must be unsigned: %s", raw)
	}
	if cred["upstream_key"] != "user_testkey_abcdef" || cred["instance"] != "cc-1" {
		t.Fatalf("credential doc = %s", raw)
	}
	if cred["cc_user_name"] != "Ada Lovelace" || cred["cc_key_name"] != "laptop" ||
		cred["cc_connected_at"] == "" {
		t.Fatalf("cc extras missing: %s", raw)
	}
	if cred["cc_plan_error"] == nil {
		t.Fatalf("plan fetch against the stub upstream should report an error: %s", raw)
	}

	// Status flips to connected; the listener is closed (second callback
	// cannot connect).
	st, err = s.ConnectInstanceStatus("cc-1")
	if err != nil || st["state"] != "connected" {
		t.Fatalf("post-callback status = %v err=%v", st, err)
	}
	waitForCond(t, "listener close", func() bool {
		_, err := http.Post(callback, "application/json", strings.NewReader(`{}`))
		return err != nil
	})

	// No plaintext key in logs.
	for _, l := range host.logs {
		if strings.Contains(l, "user_testkey_abcdef") {
			t.Fatalf("key leaked into log: %s", l)
		}
	}
}

// TestConnectRejectsInvalidCallbacks: state mismatch, malformed key, and
// missing identity fields get 400 while the listener stays alive for the
// real callback (the browser flow may retry).
func TestConnectRejectsInvalidCallbacks(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, state := ccCallbackParts(t, doc["authorize_url"].(string))

	for name, body := range map[string]map[string]any{
		"bad state":   validCB("wrong-state", "user_ok_1"),
		"empty state": validCB("", "user_ok_1"),
		"bad key":     validCB(state, "sk-notuser"),
		"no fields":   {"apiKey": "user_ok_2", "state": state},
		"whitespace":  validCB(state, "user_ has space"),
	} {
		resp := postCallback(t, callback, body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", name, resp.StatusCode)
		}
	}
	// Still waiting — the session survives bad posts.
	st, _ := s.ConnectInstanceStatus("cc-1")
	if st["state"] != "waiting" {
		t.Fatalf("status after bad callbacks = %v", st)
	}
	// Then the good one lands.
	resp := postCallback(t, callback, validCB(state, "user_real_2"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid callback after rejects: %d", resp.StatusCode)
	}
}

// TestConnectCallbackErrorBody: a provider-side failure body reports
// {success:true} (the callback itself was delivered) and moves the
// session to state error.
func TestConnectCallbackErrorBody(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, _ := ccCallbackParts(t, doc["authorize_url"].(string))
	resp := postCallback(t, callback, map[string]any{"error": "user_declined", "state": "x"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("error-callback status = %d", resp.StatusCode)
	}
	st, _ := s.ConnectInstanceStatus("cc-1")
	if st["state"] != "error" {
		t.Fatalf("status = %v", st)
	}
}

// TestConnectConcurrentReusesSession: a second connect while a session is
// waiting returns the SAME authorize_url/expires_at (documented choice
// over 409) — the browser simply opens the same flow again.
func TestConnectConcurrentReusesSession(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	d1, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	d2, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	if d1["authorize_url"] != d2["authorize_url"] || d1["expires_at"] != d2["expires_at"] {
		t.Fatalf("concurrent connect did not reuse session: %v vs %v", d1, d2)
	}
}

// TestConnectExpiry: the TTL closes the listener and connect-status
// reports expired afterwards. ccConnectTTL is shortened for the test.
func TestConnectExpiry(t *testing.T) {
	old := ccConnectTTL
	ccConnectTTL = 120 * time.Millisecond
	t.Cleanup(func() { ccConnectTTL = old })

	host := newFakeHost(t)
	s := newCCService(t, host)
	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, _ := ccCallbackParts(t, doc["authorize_url"].(string))
	waitForCond(t, "session expiry", func() bool {
		st, _ := s.ConnectInstanceStatus("cc-1")
		return st["state"] == "expired"
	})
	if _, err := http.Post(callback, "application/json", strings.NewReader(`{}`)); err == nil {
		t.Fatal("listener still serving after expiry")
	}
}

// TestConnectSaveFailureRetry: an AuthSave failure answers 500 and the
// session stays waiting — the browser can repost the same callback.
func TestConnectSaveFailureRetry(t *testing.T) {
	host := newFakeHost(t)
	host.saveErr = errors.New("disk full")
	s := newCCService(t, host)
	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, state := ccCallbackParts(t, doc["authorize_url"].(string))
	resp := postCallback(t, callback, validCB(state, "user_retry_9"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("save-fail callback: status = %d", resp.StatusCode)
	}
	st, _ := s.ConnectInstanceStatus("cc-1")
	if st["state"] != "waiting" {
		t.Fatalf("status after save failure = %v", st)
	}
}

// TestDisconnectLifecycle: disconnect removes only the ad-hoc credential —
// the config-keyed file stays — and reports 404 when none exists; a
// second disconnect is also 404 (idempotent surface, no state to undo).
func TestDisconnectLifecycle(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)

	// Connect one credential first.
	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, state := ccCallbackParts(t, doc["authorize_url"].(string))
	resp := postCallback(t, callback, validCB(state, "user_disc_1"))
	resp.Body.Close()
	adHoc := auth.FileName("cc-1", "user_disc_1")
	if _, err := os.Stat(filepath.Join(host.authDir, adHoc)); err != nil {
		t.Fatalf("ad-hoc file missing: %v", err)
	}
	cfgFile := auth.FileName("cc-1", "cfg-key-1")
	if _, err := os.Stat(filepath.Join(host.authDir, cfgFile)); err != nil {
		t.Fatalf("config file missing: %v", err)
	}

	if _, err := s.DisconnectInstance("cc-1"); err != nil {
		t.Fatalf("DisconnectInstance: %v", err)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, adHoc)); !os.IsNotExist(err) {
		t.Fatalf("ad-hoc file survives disconnect: %v", err)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, cfgFile)); err != nil {
		t.Fatalf("config-key file removed by disconnect: %v", err)
	}
	st, _ := s.ConnectInstanceStatus("cc-1")
	if st["state"] != "idle" {
		t.Fatalf("post-disconnect status = %v", st)
	}

	// Second disconnect → 404 no_credential; unknown instance → 404.
	_, derr := s.DisconnectInstance("cc-1")
	err = mustMgmtErr(t, nil, derr)
	if err.(*management.Error).HTTPStatus != http.StatusNotFound || err.(*management.Error).Code != "no_credential" {
		t.Fatalf("second disconnect = %v", err)
	}
	_, derr = s.DisconnectInstance("ghost")
	err = mustMgmtErr(t, nil, derr)
	if err.(*management.Error).HTTPStatus != http.StatusNotFound {
		t.Fatalf("ghost disconnect = %v", err)
	}
}

// TestDisconnectSkipsForeignAndCrossBoundFiles: ccAdHocFiles re-applies
// the save/load guards — a file that merely claims `instance:"cc-1"` is
// not ours to delete unless it is a provider-hub document AND its key is
// bound to no configured instance. Disconnect answers the safe 404 while
// only foreign files exist, and leaves them alone once a real ad-hoc
// credential is removed.
func TestDisconnectSkipsForeignAndCrossBoundFiles(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)

	write := func(name string, doc map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(doc)
		p, err := host.AuthSave(name, raw)
		if err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		return p
	}
	mustExist := func(p string) {
		t.Helper()
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s removed but must survive: %v", filepath.Base(p), err)
		}
	}

	// Foreign marker: no type/kind=provider-hub (IsOurs fails) even though
	// the doc claims instance cc-1.
	foreign := write(auth.FileName("cc-1", "user_alien"),
		map[string]any{"instance": "cc-1", "upstream_key": "user_alien"})
	// Cross-bound: our document shape, but the key belongs to instance
	// "plain"'s config keyset — Classify says TrustForeignKey.
	cross := write(auth.FileName("cc-1", "pb-key-1"),
		map[string]any{"type": auth.ProviderID, "instance": "cc-1", "upstream_key": "pb-key-1"})
	// Config-keyed: cc-1's own configured key — TrustConfigured, never ad-hoc.
	cfg := write(auth.FileName("cc-1", "cfg-key-1"),
		map[string]any{"type": auth.ProviderID, "instance": "cc-1", "upstream_key": "cfg-key-1"})

	// Only foreign/cross-bound files claim cc-1 → safe 404, nothing removed.
	_, derr := s.DisconnectInstance("cc-1")
	err := mustMgmtErr(t, nil, derr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusNotFound || e.Code != "no_credential" {
		t.Fatalf("disconnect over foreign files = %v", err)
	}
	mustExist(foreign)
	mustExist(cross)
	mustExist(cfg)

	// The same files must not count as "connected" either.
	if v := s.ccAccountView(s.current().Config.Instances["cc-1"]); v["connected"] != false {
		t.Fatalf("account connected over foreign files: %v", v)
	}

	// A genuine ad-hoc credential is removed; the guarded files survive.
	adhoc := write(auth.FileName("cc-1", "user_mine"),
		map[string]any{"type": auth.ProviderID, "instance": "cc-1", "upstream_key": "user_mine"})
	doc, err := s.DisconnectInstance("cc-1")
	if err != nil || doc["connected"] != false {
		t.Fatalf("disconnect ad-hoc = %v err=%v", doc, err)
	}
	if _, err := os.Stat(adhoc); !os.IsNotExist(err) {
		t.Fatalf("ad-hoc file survives disconnect: %v", err)
	}
	mustExist(foreign)
	mustExist(cross)
	mustExist(cfg)
}

// TestDisconnectAdapterGating: disconnect on a non-commandcode instance is
// rejected before the auth-dir scan runs (400 unsupported_adapter).
func TestDisconnectAdapterGating(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	_, derr := s.DisconnectInstance("plain")
	err := mustMgmtErr(t, nil, derr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusBadRequest || e.Code != "unsupported_adapter" {
		t.Fatalf("non-cc disconnect = %v", err)
	}
}

// TestDisconnectCancelsWaitingSession: disconnect with only a waiting
// session (no credential yet) cancels it but still answers 404 — there
// is no stored credential to remove.
func TestDisconnectCancelsWaitingSession(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, _ := ccCallbackParts(t, doc["authorize_url"].(string))
	if _, err := s.DisconnectInstance("cc-1"); err == nil {
		t.Fatal("disconnect with no credential should 404")
	}
	st, _ := s.ConnectInstanceStatus("cc-1")
	if st["state"] != "idle" {
		t.Fatalf("cancelled status = %v", st)
	}
	if _, err := http.Post(callback, "application/json", strings.NewReader(`{}`)); err == nil {
		t.Fatal("listener still serving after disconnect-cancel")
	}
}

// TestConnectAdapterGating: non-commandcode adapters cannot connect (400)
// and report a bare idle status; unknown instances 404 on all three ops.
func TestConnectAdapterGating(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	_, cerr := s.ConnectInstance(context.Background(), "plain")
	err := mustMgmtErr(t, nil, cerr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusBadRequest || e.Code != "unsupported_adapter" {
		t.Fatalf("non-cc connect = %v", err)
	}
	_, cerr = s.ConnectInstance(context.Background(), "ghost")
	err = mustMgmtErr(t, nil, cerr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusNotFound {
		t.Fatalf("ghost connect = %v", err)
	}
	st, err := s.ConnectInstanceStatus("plain")
	if err != nil || st["state"] != "idle" {
		t.Fatalf("non-cc status = %v err=%v", st, err)
	}
	if _, err := s.ConnectInstanceStatus("ghost"); err == nil {
		t.Fatal("ghost status should 404")
	}
}

// TestAccountView: inst.account reflects the on-disk connect credential —
// connected/identity/key_masked/plan fields, omitted when absent — and
// connect_state:"waiting" surfaces while a session is in flight.
func TestAccountView(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	snap := s.current()

	// Before connect: connected=false only.
	view := s.instanceViewWith(snap, nil, "cc-1")
	acc, ok := view["account"].(map[string]any)
	if !ok || acc["connected"] != false {
		t.Fatalf("account view = %v", view["account"])
	}
	if _, has := acc["key_masked"]; has {
		t.Fatalf("key_masked on unconnected account: %v", acc)
	}

	// Waiting session → connect_state.
	if _, err := s.ConnectInstance(context.Background(), "cc-1"); err != nil {
		t.Fatal(err)
	}
	view = s.instanceViewWith(s.current(), nil, "cc-1")
	acc = view["account"].(map[string]any)
	if acc["connect_state"] != "waiting" {
		t.Fatalf("waiting account = %v", acc)
	}

	// Write a credential doc by hand (as a completed connect would) and
	// re-render: connected + masked identity/key + plan fields.
	doc := map[string]any{
		"type": auth.ProviderID, "kind": auth.ProviderID,
		"instance": "cc-1", "upstream_key": "user_view_1",
		"name": "laptop", "cc_user_name": "Ada Lovelace",
		"cc_key_name": "laptop", "cc_connected_at": "2026-01-01T00:00:00Z",
		"cc_plan": "pro",
	}
	raw, _ := json.Marshal(doc)
	if _, err := host.AuthSave(auth.FileName("cc-1", "user_view_1"), raw); err != nil {
		t.Fatal(err)
	}
	view = s.instanceViewWith(s.current(), nil, "cc-1")
	acc = view["account"].(map[string]any)
	if acc["connected"] != true || acc["plan"] != "pro" || acc["connected_at"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("connected account = %v", acc)
	}
	if acc["key_masked"] != auth.MaskKey("user_view_1") || acc["identity"] != auth.MaskKey("Ada Lovelace") {
		t.Fatalf("masking wrong: %v", acc)
	}
	// No raw key/user material anywhere in the rendered view.
	rawView, _ := json.Marshal(view)
	for _, frag := range []string{"user_view_1", "Ada Lovelace"} {
		if strings.Contains(string(rawView), frag) {
			t.Fatalf("view leaks %q: %s", frag, rawView)
		}
	}

	// Non-cc instances carry no account block.
	view = s.instanceViewWith(s.current(), nil, "plain")
	if _, has := view["account"]; has {
		t.Fatalf("non-cc account block present: %v", view)
	}
}

// TestAdHocKeyFeedsQuotaGate: an ad-hoc connect credential counts as key
// presence for the quota path — the cloned instance carries it through
// to the catalog's InstanceQuota.
func TestAdHocKeyFeedsQuotaGate(t *testing.T) {
	host := newFakeHost(t)
	cat := &fakeQuotaCatalog{quota: map[string]catalog.QuotaEntry{
		"user_quota_1": {Balance: json.RawMessage(`{"ok":true}`)},
	}}
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: cat})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(ccConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	inst := s.current().Config.Instances["cc-1"]

	// No ad-hoc creds: quota covers the config key only.
	q := s.instanceQuota(context.Background(), inst)
	if _, has := q[auth.MaskKey("user_quota_1")]; has {
		t.Fatalf("phantom ad-hoc quota: %v", q)
	}

	// Drop the connect credential on disk → its key joins the quota map.
	doc := map[string]any{
		"type": auth.ProviderID, "kind": auth.ProviderID,
		"instance": "cc-1", "upstream_key": "user_quota_1",
	}
	raw, _ := json.Marshal(doc)
	if _, err := host.AuthSave(auth.FileName("cc-1", "user_quota_1"), raw); err != nil {
		t.Fatal(err)
	}
	q = s.instanceQuota(context.Background(), inst)
	entry, has := q[auth.MaskKey("user_quota_1")]
	if !has || !strings.Contains(string(entry.Balance), "ok") {
		t.Fatalf("ad-hoc key quota missing: %v", q)
	}
	if _, has := q[auth.MaskKey("cfg-key-1")]; !has {
		t.Fatalf("config key quota missing: %v", q)
	}
}

// TestPlanIDFromBalance: the tolerant planId extractor walks the
// subscriptions shapes adapters may emit and only accepts plan-bearing
// subscription statuses.
func TestPlanIDFromBalance(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"top subs", `{"subscriptions":[{"planId":"individual-pro-v1","status":"active"}]}`, "individual-pro-v1"},
		{"nested whoami", `{"whoami":{"subscriptions":[{"plan_id":"max","status":"trialing"}]}}`, "max"},
		{"billing nest", `{"billing":{"subscriptions":[{"plan":"go","status":"past_due"}]}}`, "go"},
		{"data object", `{"subscriptions":{"data":{"planId":"individual-go","status":"active"}}}`, "individual-go"},
		{"data object canceled", `{"subscriptions":{"data":{"planId":"pro","status":"canceled"}}}`, ""},
		{"data list", `{"subscriptions":{"data":[{"planId":"max","status":"trialing"}]}}`, "max"},
		{"credits fallback", `{"credits":{"credits":{"planId":"teampro"}}}`, "teampro"},
		{"subs win over credits", `{"subscriptions":{"data":{"planId":"go","status":"active"}},"credits":{"credits":{"planId":"max"}}}`, "go"},
		{"canceled skipped", `{"subscriptions":[{"planId":"pro","status":"canceled"},{"planId":"max20","status":"active"}]}`, "max20"},
		{"all canceled", `{"subscriptions":[{"planId":"pro","status":"canceled"}]}`, ""},
		{"flat planId", `{"planId":"goat"}`, "goat"},
		{"empty", `{}`, ""},
		{"garbage", `not json`, ""},
	}
	for _, tc := range cases {
		if got := ccPlanIDFromBalance(json.RawMessage(tc.raw)); got != tc.want {
			t.Fatalf("%s: planID = %q, want %q", tc.name, got, tc.want)
		}
	}
	// Alias normalization: known ids normalize, unknown ones stay unset.
	for id, want := range map[string]string{
		"individual-go": "go", "individual-pro": "prolegacy",
		"individual-pro-v1": "pro", "individual-max": "max",
		"individual-ultra": "max20", "teams-pro": "teampro",
		"individual-provider": "provider", "individual-goat": "goat",
	} {
		if got := ccPlanAliases[id]; got != want {
			t.Fatalf("alias %q = %q, want %q", id, got, want)
		}
	}
}

// TestConnectCancelledOnDelete: reconfiguring the instance away finishes
// the waiting session (cancelled → idle) — no orphan listeners.
func TestConnectCancelledOnDelete(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	if _, err := s.ConnectInstance(context.Background(), "cc-1"); err != nil {
		t.Fatal(err)
	}
	trimmed := `enabled: true
instances:
  plain:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9902"
    allow-private-upstream: true
    keys: ["pb-key-1"]
`
	if err := s.Configure([]byte(trimmed), false); err != nil {
		t.Fatal(err)
	}
	st, _ := s.ConnectInstanceStatus("cc-1") // 404: instance gone
	if st != nil {
		t.Fatalf("status for removed instance = %v", st)
	}
	s.connMu.Lock()
	sess := s.connections["cc-1"]
	s.connMu.Unlock()
	if sess == nil {
		t.Fatal("session record dropped")
	}
	if got, _, _ := sess.snapshot(); got != "cancelled" {
		t.Fatalf("session status = %s", got)
	}
}

// mustMgmtErr asserts err is a *management.Error; the leading _ slot lets
// callers pass a (map[string]any, error) backend result directly.
func mustMgmtErr(t *testing.T, _ map[string]any, err error) error {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var me *management.Error
	if !errors.As(err, &me) {
		t.Fatalf("error not a management.Error: %T %v", err, err)
	}
	return err
}
