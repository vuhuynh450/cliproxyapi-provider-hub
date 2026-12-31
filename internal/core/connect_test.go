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

	"sync"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/providers"
)

// ccConfigYAML wires one commandcode instance (config key cfg-key-1), a
// plan-pinned sibling for the "Gói cấu hình" surface, and the stock
// openai-chat instance for negative-adapter checks.
const ccConfigYAML = `enabled: true
instances:
  cc-1:
    adapter: commandcode
    base-url: "http://127.0.0.1:9903"
    allow-private-upstream: true
    keys: ["cfg-key-1"]
    models: ["cmd-x"]
  cc-pin:
    adapter: commandcode
    base-url: "http://127.0.0.1:9903"
    allow-private-upstream: true
    keys: ["pin-key-1"]
    models: ["cmd-x"]
    plan: "go"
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
// → unsigned credential file saved (0600, no sig, canonical fields only —
// the fake host strips extras like production) + account metadata in the
// ccmeta sidecar → listener closed → connect-status reports connected.
// Logs must never carry the key.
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

	// Credential file: minted name, unsigned, 0600, canonical fields only.
	// Account extras must NOT be here — the host drops them on save.
	name := auth.FileName("cc-1", "user_testkey_abcdef")
	path := filepath.Join(host.authDir, name)
	// The catalog push is async on the sync worker (P01a): its sweep may
	// be mid-rewrite of this file when the callback returns — poll until
	// a complete JSON document is readable instead of asserting on a
	// potentially torn write.
	var raw []byte
	var cred map[string]any
	waitForCond(t, "credential file to settle after async catalog push", func() bool {
		b, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var c map[string]any
		if json.Unmarshal(b, &c) != nil {
			return false
		}
		raw, cred = b, c
		return true
	})
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("credential mode = %o", fi.Mode().Perm())
	}
	if cred["sig"] != nil && cred["sig"] != "" {
		t.Fatalf("connect credential must be unsigned: %s", raw)
	}
	if cred["upstream_key"] != "user_testkey_abcdef" || cred["instance"] != "cc-1" {
		t.Fatalf("credential doc = %s", raw)
	}
	for k := range cred {
		if strings.HasPrefix(k, "cc_") {
			t.Fatalf("cc_* field survived canonicalization: %s", raw)
		}
	}

	// Account metadata lives in the ccmeta sidecar (no .json suffix —
	// the watcher and the credential scans must ignore it).
	fp := auth.KeyShortID("user_testkey_abcdef")
	metaName := "provider-hub.ccmeta-" + fp
	metaPath := filepath.Join(host.authDir, metaName)
	mraw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("meta sidecar missing: %v", err)
	}
	if fi, _ := os.Stat(metaPath); fi.Mode().Perm() != 0o600 {
		t.Fatalf("meta mode = %o", fi.Mode().Perm())
	}
	var meta ccMeta
	if err := json.Unmarshal(mraw, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Instance != "cc-1" || meta.KeyFP != fp ||
		meta.CCUserName != "Ada Lovelace" || meta.CCKeyName != "laptop" ||
		meta.CCConnectedAt == "" {
		t.Fatalf("meta = %s", mraw)
	}
	if meta.CCPlanError == "" {
		t.Fatalf("plan fetch against the stub upstream should record an error: %s", mraw)
	}
	// Name/content guards: the sidecar must never look like a credential.
	if strings.HasSuffix(metaName, ".json") || auth.IsMintedFileName(metaName) ||
		strings.HasPrefix(metaName, auth.ProviderID+"-") || auth.IsOurs(mraw) {
		t.Fatalf("meta file misidentified as a credential: %s", metaName)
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

// TestDisconnectLifecycle: disconnect removes only the ad-hoc credential
// plus its ccmeta sidecar — the config-keyed file stays — and reports
// 404 no_adhoc_credential once only signed/configured credentials remain
// (a still-connected account cannot "disconnect" its config key); unknown
// instances stay 404 not_found.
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
	// ccSaveCredential enqueues a catalog push job (fire-and-forget) that
	// re-saves every cc-1 credential with a bumped catalog_rev — including
	// the ad-hoc file just written. DisconnectInstance's pre-check scan
	// (ccAdHocFiles) must not run while that push is mid-write: a torn
	// read would classify the file as unparseable and answer a spurious
	// no_adhoc_credential (P05-A1 flake). Drain the worker first.
	swregDrainSync(t, s)
	adHoc := auth.FileName("cc-1", "user_disc_1")
	if _, err := os.Stat(filepath.Join(host.authDir, adHoc)); err != nil {
		t.Fatalf("ad-hoc file missing: %v", err)
	}
	metaPath := ccMetaPath(host.authDir, auth.KeyShortID("user_disc_1"))
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("meta sidecar missing: %v", err)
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
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("meta sidecar survives disconnect: %v", err)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, cfgFile)); err != nil {
		t.Fatalf("config-key file removed by disconnect: %v", err)
	}
	st, _ := s.ConnectInstanceStatus("cc-1")
	if st["state"] != "idle" {
		t.Fatalf("post-disconnect status = %v", st)
	}

	// Second disconnect → 404 no_adhoc_credential: the minted config-key
	// credential still connects the account and belongs to instance keys.
	_, derr := s.DisconnectInstance("cc-1")
	err = mustMgmtErr(t, nil, derr)
	me := err.(*management.Error)
	if me.HTTPStatus != http.StatusNotFound || me.Code != "no_adhoc_credential" {
		t.Fatalf("second disconnect = %v", err)
	}
	if !strings.Contains(me.Message, "instance settings") {
		t.Fatalf("no_adhoc_credential message unhelpful: %q", me.Message)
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

	// Only foreign/cross-bound files claim cc-1 → safe 404, nothing
	// removed. The instance's own minted credential keeps the account
	// connected, so the code is no_adhoc_credential (not no_credential).
	_, derr := s.DisconnectInstance("cc-1")
	err := mustMgmtErr(t, nil, derr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusNotFound || e.Code != "no_adhoc_credential" {
		t.Fatalf("disconnect over foreign files = %v", err)
	}
	mustExist(foreign)
	mustExist(cross)
	mustExist(cfg)

	// The same files must not count as connect credentials: the view
	// picks the minted config key, not the foreign claimants.
	v := s.ccAccountView(context.Background(), s.current().Config.Instances["cc-1"])
	if v["connected"] != true || v["credential_source"] != "config" ||
		v["key_masked"] != auth.MaskKey("cfg-key-1") {
		t.Fatalf("account view over foreign files: %v", v)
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

// TestConnectCancelSession: connect-cancel is the server-side abort for
// the browser flow — a waiting session finishes "cancelled" (status maps
// to idle, account.connect_state clears, the loopback listener shuts down
// so its port frees for the next connect), the call is idempotent on a
// terminal session, never removes stored credentials, and reports
// 404 no_session / 400 unsupported_adapter / 404 not_found appropriately.
func TestConnectCancelSession(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)

	// Never connected → 404 no_session.
	_, cerr := s.ConnectCancelInstance("cc-1")
	err := mustMgmtErr(t, nil, cerr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusNotFound || e.Code != "no_session" {
		t.Fatalf("cancel with no session = %v", err)
	}
	// Adapter gating: non-commandcode → 400, unknown instance → 404 —
	// both before any session lookup.
	_, cerr = s.ConnectCancelInstance("plain")
	err = mustMgmtErr(t, nil, cerr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusBadRequest || e.Code != "unsupported_adapter" {
		t.Fatalf("non-cc cancel = %v", err)
	}
	_, cerr = s.ConnectCancelInstance("ghost")
	err = mustMgmtErr(t, nil, cerr)
	if e := err.(*management.Error); e.HTTPStatus != http.StatusNotFound || e.Code != "not_found" {
		t.Fatalf("ghost cancel = %v", err)
	}

	// Cancel a waiting session.
	doc, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, _ := ccCallbackParts(t, doc["authorize_url"].(string))
	cdoc, err := s.ConnectCancelInstance("cc-1")
	if err != nil || cdoc["state"] != "cancelled" {
		t.Fatalf("cancel = %v err=%v", cdoc, err)
	}
	st, _ := s.ConnectInstanceStatus("cc-1")
	if st["state"] != "idle" {
		t.Fatalf("post-cancel status = %v (contract: cancelled → idle)", st)
	}
	if acc := s.ccAccountView(context.Background(), s.current().Config.Instances["cc-1"]); acc["connect_state"] != nil {
		t.Fatalf("account still waiting after cancel: %v", acc)
	}
	// The loopback listener shut down — its port is free for the next
	// connect attempt (session finish() also stops the TTL timer).
	waitForCond(t, "listener close after cancel", func() bool {
		_, err := http.Post(callback, "application/json", strings.NewReader(`{}`))
		return err != nil
	})

	// Idempotent: a second cancel on the terminal session answers
	// {state:"cancelled"} again, not an error.
	cdoc, err = s.ConnectCancelInstance("cc-1")
	if err != nil || cdoc["state"] != "cancelled" {
		t.Fatalf("repeat cancel = %v err=%v", cdoc, err)
	}

	// A fresh connect afterwards gets a brand-new session (the cancelled
	// record is never reused).
	doc2, err := s.ConnectInstance(context.Background(), "cc-1")
	if err != nil {
		t.Fatal(err)
	}
	if doc2["authorize_url"] == doc["authorize_url"] {
		t.Fatalf("connect after cancel reused the cancelled session: %v", doc2)
	}
	st, _ = s.ConnectInstanceStatus("cc-1")
	if st["state"] != "waiting" {
		t.Fatalf("post-reconnect status = %v", st)
	}

	// Cancel aborts the FLOW only — a stored credential survives. Complete
	// the new session's callback, then cancel: the ad-hoc file stays and
	// the account remains connected.
	callback, state := ccCallbackParts(t, doc2["authorize_url"].(string))
	resp := postCallback(t, callback, validCB(state, "user_cancel_keep"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d", resp.StatusCode)
	}
	if _, err := s.ConnectCancelInstance("cc-1"); err != nil {
		t.Fatalf("cancel on terminal session = %v", err)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, auth.FileName("cc-1", "user_cancel_keep"))); err != nil {
		t.Fatalf("cancel removed the ad-hoc credential: %v", err)
	}
	st, _ = s.ConnectInstanceStatus("cc-1")
	if st["state"] != "connected" {
		t.Fatalf("post-cancel status on connected session = %v", st)
	}
	if acc := s.ccAccountView(context.Background(), s.current().Config.Instances["cc-1"]); acc["connected"] != true {
		t.Fatalf("account lost its credential after cancel: %v", acc)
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

// seedCCMeta writes a connect-meta sidecar directly (the shape
// ccSaveCredential persists after a successful browser callback).
func seedCCMeta(t *testing.T, host *fakeHost, meta ccMeta) {
	t.Helper()
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host.authDir, ccMetaPrefix+meta.KeyFP), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestAccountView: inst.account reflects ANY accepted credential file —
// the minted configured key alone already connects the account —
// plus ccmeta sidecar identity/connected_at and a live/fallback plan.
// connect_state:"waiting" surfaces while a session is in flight.
func TestAccountView(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	snap := s.current()

	// The minted config-key credential alone is a connected account
	// (credential_source "config"); no meta → optional fields absent.
	view := s.instanceViewWith(snap, nil, "cc-1")
	acc, ok := view["account"].(map[string]any)
	if !ok || acc["connected"] != true || acc["credential_source"] != "config" {
		t.Fatalf("config-key account view = %v", view["account"])
	}
	if acc["key_masked"] != auth.MaskKey("cfg-key-1") {
		t.Fatalf("config-key mask = %v", acc)
	}
	for _, f := range []string{"identity", "connected_at", "plan"} {
		if _, has := acc[f]; has {
			t.Fatalf("%s on meta-less config account: %v", f, acc)
		}
	}
	// The stub upstream answers a bare 200 — live plan fails through.
	if acc["plan_error"] == "" {
		t.Fatalf("plan_error missing on stub upstream: %v", acc)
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

	// An ad-hoc credential takes view precedence (it is the signed-in
	// account); identity/connected_at/plan come from its sidecar — the
	// auth doc itself carries none of it after canonicalization.
	raw, _ := json.Marshal(map[string]any{
		"type": auth.ProviderID, "kind": auth.ProviderID,
		"instance": "cc-1", "upstream_key": "user_view_1", "name": "laptop",
		// These extras mirror what an OLD plugin wrote; canonicalization
		// strips them on save, so the view must not depend on them.
		"cc_user_name": "Ada Lovelace", "cc_connected_at": "2026-01-01T00:00:00Z",
	})
	if _, err := host.AuthSave(auth.FileName("cc-1", "user_view_1"), raw); err != nil {
		t.Fatal(err)
	}
	seedCCMeta(t, host, ccMeta{
		Instance: "cc-1", KeyFP: auth.KeyShortID("user_view_1"),
		CCUserID: "u-1", CCUserName: "Ada Lovelace", CCKeyName: "laptop",
		CCConnectedAt: "2026-01-01T00:00:00Z",
		CCPlan:        "pro",
	})
	view = s.instanceViewWith(s.current(), nil, "cc-1")
	acc = view["account"].(map[string]any)
	if acc["connected"] != true || acc["credential_source"] != "connect" ||
		acc["connected_at"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("connect account = %v", acc)
	}
	if acc["key_masked"] != auth.MaskKey("user_view_1") || acc["identity"] != auth.MaskKey("Ada Lovelace") {
		t.Fatalf("masking wrong: %v", acc)
	}
	// Live plan fails on the stub → meta plan is the fallback, flagged
	// stale (its check timestamp is absent/aged) and error surfaced.
	if acc["plan"] != "pro" || acc["plan_error"] == "" || acc["plan_stale"] != true {
		t.Fatalf("fallback plan = %v", acc)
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

// ccBillFixture serves the commandcode billing chain used by the
// adapter's plan reporter: whoami (org:null → unscoped legs) +
// subscriptions in the live-verified envelope shapes; credits is the
// real plan-less body and usage exists only to prove the plan chain
// never touches it. setPlan flips the reported planId so tests can
// exercise plan upgrades.
type ccBillFixture struct {
	mu        sync.Mutex
	planID    string
	usageHits int
	serve     *fakeUpstream
}

func newCCBillFixture(t *testing.T) *ccBillFixture {
	t.Helper()
	fx := &ccBillFixture{planID: "individual-pro-v1"}
	fx.serve = &fakeUpstream{do: func(req upstream.Request) (upstream.Response, error) {
		u, err := url.Parse(req.URL)
		if err != nil {
			return upstream.Response{StatusCode: 500}, nil
		}
		fx.mu.Lock()
		plan := fx.planID
		if u.Path == "/alpha/usage/summary" {
			fx.usageHits++
		}
		fx.mu.Unlock()
		switch u.Path {
		case "/alpha/whoami":
			return upstream.Response{StatusCode: 200,
				Body: []byte(`{"success":true,"user":{"id":"u-1","userName":"Ada"},"org":null}`)}, nil
		case "/alpha/billing/subscriptions":
			return upstream.Response{StatusCode: 200,
				Body: []byte(`{"success":true,"data":{"id":"s-1","planId":"` + plan + `","status":"active","orgId":null}}`)}, nil
		case "/alpha/billing/credits":
			return upstream.Response{StatusCode: 200,
				Body: []byte(`{"success":true,"credits":{"monthlyCredits":400,"remainingMonthly":317.5,"purchasedCredits":0,"freeCredits":0,"belowThreshold":false,"creditThreshold":0},"windowLimits":{"limited":false},"sandboxAccess":false}`)}, nil
		case "/alpha/usage/summary":
			return upstream.Response{StatusCode: 200,
				Body: []byte(`{"success":true,"totalCount":7,"totalCost":1.2}`)}, nil
		}
		return upstream.Response{StatusCode: 404, Body: []byte(`{"error":"no such endpoint"}`)}, nil
	}}
	return fx
}

func (f *ccBillFixture) setPlan(planID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planID = planID
}

// TestAccountViewSignedAndConfiguredConnected: signed (minted) and
// unsigned configured-key credentials both count as a connected account
// with credential_source "config" — the production case where
// host.canonicalized files carry no extras at all.
func TestAccountViewSignedAndConfiguredConnected(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	inst := s.current().Config.Instances["cc-1"]

	// Minted file from Configure: signed, key in config → connected.
	files, _ := s.ccCredentialFiles(inst)
	if len(files) != 1 || files[0].trust != auth.TrustSigned {
		t.Fatalf("credential files = %+v", files)
	}
	acc := s.ccAccountView(context.Background(), inst)
	if acc["connected"] != true || acc["credential_source"] != "config" ||
		acc["key_masked"] != auth.MaskKey("cfg-key-1") {
		t.Fatalf("signed credential account = %v", acc)
	}

	// A hand-dropped unsigned file for the SAME configured key classifies
	// TrustConfigured — still "config" source, still connected.
	raw, _ := json.Marshal(map[string]any{
		"type": auth.ProviderID, "instance": "cc-1", "upstream_key": "cfg-key-1",
	})
	if _, err := host.AuthSave("provider-hub-cc-1-drop.json", raw); err != nil {
		t.Fatal(err)
	}
	files, _ = s.ccCredentialFiles(inst)
	var hasConfigured bool
	for _, f := range files {
		if f.trust == auth.TrustConfigured {
			hasConfigured = true
		}
	}
	if !hasConfigured || len(files) != 2 {
		t.Fatalf("configured-key drop not classified: %+v", files)
	}
	acc = s.ccAccountView(context.Background(), inst)
	if acc["connected"] != true || acc["credential_source"] != "config" {
		t.Fatalf("configured credential account = %v", acc)
	}
}

// TestAccountViewLivePlan: the account plan is fetched live through the
// adapter's Balancer (covering configured keys that never passed through
// ccSaveCredential), cached for the TTL, and refreshed afterwards — a
// plan upgrade flips the view once both caches expire. The adapter's own
// auxBalance singleton is invalidated first: its (BaseURL,key) cache key
// collides with earlier tests that cached failures.
func TestAccountViewLivePlan(t *testing.T) {
	host := newFakeHost(t)
	fx := newCCBillFixture(t)
	up := fx.serve
	s := New(host, "test", Options{Upstream: up, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(ccConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	inst := s.current().Config.Instances["cc-1"]
	invalidate := func() {
		if inv, ok := providers.Lookup(inst.Adapter).(providers.BalanceInvalidator); ok {
			inv.InvalidateBalance(inst)
		}
	}
	invalidate()

	// No meta at all — the configured key still resolves its plan live.
	acc := s.ccAccountView(context.Background(), inst)
	if acc["connected"] != true || acc["plan"] != "pro" {
		t.Fatalf("live plan account = %v", acc)
	}
	if _, has := acc["plan_error"]; has {
		t.Fatalf("plan_error on live success: %v", acc)
	}
	if acc["billing_status"] != "ok" || acc["plan_status"] != "verified" {
		t.Fatalf("status fields = %v", acc)
	}
	// Plan-only chain: whoami + subscriptions, never usage/summary or
	// the (plan-less) credits fallback.
	hits1 := up.hits
	if hits1 != 2 {
		t.Fatalf("plan chain hits = %d, want 2 (whoami+subscriptions)", hits1)
	}
	if fx.usageHits != 0 {
		t.Fatalf("usage leg ran on the plan path: %d hits", fx.usageHits)
	}

	// Second render inside the TTL → cache hit, no further upstream call.
	_ = s.ccAccountView(context.Background(), inst)
	if up.hits != hits1 {
		t.Fatalf("plan cache miss inside TTL: %d -> %d", hits1, up.hits)
	}

	// Upgrade the account plan, expire our cache + the adapter's balance
	// cache, re-render → the live value lands (staleness fix).
	fx.setPlan("individual-ultra")
	s.planMu.Lock()
	e := s.planCache["cc-1\x00cfg-key-1"]
	if e == nil || e.done != nil {
		s.planMu.Unlock()
		t.Fatalf("cache entry missing/in-flight")
	}
	e.res.fetched = time.Now().Add(-2 * ccPlanCacheTTL)
	s.planMu.Unlock()
	invalidate()
	acc = s.ccAccountView(context.Background(), inst)
	if acc["plan"] != "max20" {
		t.Fatalf("post-upgrade plan = %v", acc)
	}
	// InvalidateBalance dropped the whoami scope too → the refetch is a
	// full whoami+subscriptions pair again.
	if up.hits != hits1+2 {
		t.Fatalf("expired cache refetch hits = %d, want %d", up.hits, hits1+2)
	}

	// Single-flight proof: concurrent renders collapse into one fetch.
	s.planMu.Lock()
	delete(s.planCache, "cc-1\x00cfg-key-1")
	s.planMu.Unlock()
	invalidate()
	before := up.hits
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := s.ccAccountView(context.Background(), inst)
			if v["plan"] != "max20" {
				t.Errorf("concurrent view plan = %v", v["plan"])
			}
		}()
	}
	wg.Wait()
	if got := up.hits - before; got != 2 {
		t.Fatalf("single-flight broken: %d upstream hits for 8 renders (want whoami+subscriptions)", got)
	}
	if fx.usageHits != 0 {
		t.Fatalf("usage leg ran on the plan path: %d hits", fx.usageHits)
	}
}

// TestPlanErrorTaxonomy: fetch failures classify onto the contract's
// billing_* vocabulary, billing-leg 401s stay billing-side while a
// whoami 401 names a rejected credential, and reached-but-no-plan
// results carry the missing/inactive/unknown-id codes.
func TestPlanErrorTaxonomy(t *testing.T) {
	expired := func() context.Context {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		t.Cleanup(cancel)
		return ctx
	}
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"whoami 401 → credential_invalid", context.Background(),
			&providers.PlanError{Leg: "whoami", Status: 401}, "credential_invalid"},
		{"subscriptions 401 → billing_unauthorized", context.Background(),
			&providers.PlanError{Leg: "subscriptions", Status: 401}, "billing_unauthorized"},
		{"forbidden", context.Background(),
			&providers.PlanError{Leg: "subscriptions", Status: 403}, "billing_forbidden"},
		{"rate limited", context.Background(),
			&providers.PlanError{Leg: "subscriptions", Status: 429}, "billing_rate_limited"},
		{"5xx unavailable", context.Background(),
			&providers.PlanError{Leg: "credits", Status: 503}, "billing_unavailable"},
		{"network unavailable", context.Background(),
			&providers.PlanError{Leg: "whoami", Status: 0, Cause: errors.New("dial")}, "billing_unavailable"},
		{"invalid JSON unavailable", context.Background(),
			&providers.PlanError{Leg: "subscriptions", Status: 200, Cause: errors.New("invalid JSON")}, "billing_unavailable"},
		{"leg timeout", context.Background(),
			&providers.PlanError{Leg: "subscriptions", Status: 0, Timeout: true, Cause: context.DeadlineExceeded}, "billing_timeout"},
		{"caller deadline", expired(),
			errors.New("slow"), "billing_timeout"},
		{"weird status → billing_error", context.Background(),
			&providers.PlanError{Leg: "subscriptions", Status: 418}, "billing_error"},
		{"plain error → billing_error", context.Background(),
			errors.New("boom"), "billing_error"},
	}
	for _, c := range cases {
		if got := ccPlanErrFromFetch(c.ctx, c.err); got != c.want {
			t.Errorf("%s: ccPlanErrFromFetch = %q, want %q", c.name, got, c.want)
		}
	}
	// Details carry leg:status only for typed errors.
	if d := ccPlanErrDetail(&providers.PlanError{Leg: "credits", Status: 429}); d != "credits:429" {
		t.Fatalf("detail = %q", d)
	}
	if d := ccPlanErrDetail(errors.New("x")); d != "" {
		t.Fatalf("untyped detail = %q", d)
	}
	// billing_status maps the codes onto the contract enum; reached-ok
	// subscription results report "ok" (the billing reads answered).
	for code, want := range map[string]string{
		"":                      "ok",
		"credential_invalid":    "unauthorized",
		"billing_timeout":       "timeout",
		"billing_unauthorized":  "unauthorized",
		"billing_forbidden":     "forbidden",
		"billing_rate_limited":  "rate_limited",
		"billing_unavailable":   "unavailable",
		"billing_error":         "error",
		"adapter_unavailable":   "error",
		"subscription_missing":  "ok",
		"subscription_inactive": "ok",
		"unknown_plan_id":       "ok",
	} {
		if got := ccBillingStatus(code); got != want {
			t.Errorf("ccBillingStatus(%q) = %q, want %q", code, got, want)
		}
	}
	// plan_status: verified / stale / missing / unknown.
	for pv, want := range map[ccPlanView]string{
		{plan: "go"}:                       "verified",
		{plan: "go", stale: true}:          "stale",
		{planErr: "subscription_missing"}:  "missing",
		{planErr: "subscription_inactive"}: "missing",
		{planErr: "billing_timeout"}:       "unknown",
		{planErr: "unknown_plan_id"}:       "unknown",
	} {
		if got := ccPlanStatus(pv); got != want {
			t.Errorf("ccPlanStatus(%+v) = %q, want %q", pv, got, want)
		}
	}
}

// TestPlanCacheTTLs: a successful plan entry parks for the 60s TTL; a
// failure entry expires after 15s so a flapping upstream is re-probed
// instead of parked on for a minute.
func TestPlanCacheTTLs(t *testing.T) {
	if got := ccPlanEntryTTL(ccPlanResult{plan: "go", fetched: time.Now()}); got != ccPlanCacheTTL {
		t.Fatalf("success TTL = %v, want %v", got, ccPlanCacheTTL)
	}
	for _, res := range []ccPlanResult{
		{planErr: "billing_timeout"},
		{planErr: "subscription_missing"},
		{planErr: "unknown_plan_id"},
	} {
		if got := ccPlanEntryTTL(res); got != ccPlanFailCacheTTL {
			t.Fatalf("failure TTL for %+v = %v, want %v", res, got, ccPlanFailCacheTTL)
		}
	}
	if ccPlanCacheTTL != 60*time.Second || ccPlanFailCacheTTL != 15*time.Second {
		t.Fatalf("TTL constants drifted: ok=%v fail=%v", ccPlanCacheTTL, ccPlanFailCacheTTL)
	}

	// Behavioural: a cached failure re-reads once its short TTL lapses
	// while the same-age success would still be served.
	host := newFakeHost(t)
	fx := newCCBillFixture(t)
	up := fx.serve
	s := New(host, "test", Options{Upstream: up, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(ccConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	inst := s.current().Config.Instances["cc-1"]
	// Seed a completed failure entry aged past the 15s fail TTL but
	// inside the 60s success TTL.
	s.planMu.Lock()
	s.planCache["cc-1\x00cfg-key-1"] = &ccPlanEntry{res: ccPlanResult{
		planErr: "billing_unavailable",
		fetched: time.Now().Add(-ccPlanFailCacheTTL - time.Second),
	}}
	s.planMu.Unlock()
	before := up.hits
	if acc := s.ccAccountView(context.Background(), inst); acc["plan"] != "pro" {
		t.Fatalf("expired failure entry did not refetch: %v", acc)
	}
	if up.hits == before {
		t.Fatal("expired failure entry was served from cache")
	}
}

// TestRefreshInstancePlan: the force-refresh endpoint drops the plan
// cache and the adapter's caches, then returns a fresh {account: ...}
// view — adapter-gated to commandcode, 404 on unknown instances,
// idempotent across repeats.
func TestRefreshInstancePlan(t *testing.T) {
	host := newFakeHost(t)
	fx := newCCBillFixture(t)
	up := fx.serve
	s := New(host, "test", Options{Upstream: up, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(ccConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	inst := s.current().Config.Instances["cc-1"]

	// Gating: unknown instance 404s, non-commandcode rejects 400.
	if _, err := s.RefreshInstancePlan(context.Background(), "ghost"); err == nil {
		t.Fatal("ghost plan-refresh should 404")
	} else if e, ok := err.(*management.Error); !ok || e.HTTPStatus != http.StatusNotFound {
		t.Fatalf("ghost plan-refresh err = %v", err)
	}
	if _, err := s.RefreshInstancePlan(context.Background(), "plain"); err == nil {
		t.Fatal("non-cc plan-refresh should 400")
	} else if e, ok := err.(*management.Error); !ok ||
		e.HTTPStatus != http.StatusBadRequest || e.Code != "unsupported_adapter" {
		t.Fatalf("non-cc plan-refresh err = %v", err)
	}

	// Populate the cache, flip the plan upstream, force-refresh → the
	// fresh view lands without waiting out the TTL.
	if acc := s.ccAccountView(context.Background(), inst); acc["plan"] != "pro" {
		t.Fatalf("initial plan = %v", acc)
	}
	fx.setPlan("individual-ultra")
	view, err := s.RefreshInstancePlan(context.Background(), "cc-1")
	if err != nil {
		t.Fatalf("RefreshInstancePlan: %v", err)
	}
	acc, ok := view["account"].(map[string]any)
	if !ok || acc["plan"] != "max20" || acc["billing_status"] != "ok" || acc["plan_status"] != "verified" {
		t.Fatalf("plan-refresh view = %v", view)
	}

	// Idempotent: a second refresh re-resolves cleanly (fresh cache drop
	// + single-flight — the answer is still the live plan).
	view2, err := s.RefreshInstancePlan(context.Background(), "cc-1")
	if err != nil {
		t.Fatalf("repeat RefreshInstancePlan: %v", err)
	}
	if acc2 := view2["account"].(map[string]any); acc2["plan"] != "max20" {
		t.Fatalf("repeat plan-refresh view = %v", view2)
	}
}

// TestDisconnectDropsCredentialCaches (review M1): removing a credential
// retracts its service-side plan-cache entry — a rotated/removed key's
// cached plan must not linger for the lazy-eviction horizon. Sibling
// credentials' entries survive.
func TestDisconnectDropsCredentialCaches(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)

	raw, _ := json.Marshal(map[string]any{
		"type": auth.ProviderID, "instance": "cc-1", "upstream_key": "user_gone_1",
	})
	if _, err := host.AuthSave(auth.FileName("cc-1", "user_gone_1"), raw); err != nil {
		t.Fatal(err)
	}

	s.planMu.Lock()
	s.planCache["cc-1\x00user_gone_1"] = &ccPlanEntry{res: ccPlanResult{plan: "pro", fetched: time.Now()}}
	s.planCache["cc-1\x00cfg-key-1"] = &ccPlanEntry{res: ccPlanResult{plan: "pro", fetched: time.Now()}}
	s.planMu.Unlock()

	if _, err := s.DisconnectInstance("cc-1"); err != nil {
		t.Fatalf("DisconnectInstance: %v", err)
	}
	s.planMu.Lock()
	_, gone := s.planCache["cc-1\x00user_gone_1"]
	_, stay := s.planCache["cc-1\x00cfg-key-1"]
	s.planMu.Unlock()
	if gone {
		t.Fatal("removed credential's plan-cache entry survived disconnect")
	}
	if !stay {
		t.Fatal("sibling credential's plan-cache entry dropped by disconnect")
	}
}

// TestPlanFetchDetachedOnCancel (review M2): the shared plan fetch runs
// detached — a canceled requester gets the last-known-good fallback view
// early while the fetch still completes and caches its result for the
// next caller; a canceled waiter bails the same way without disturbing
// the in-flight fetch.
func TestPlanFetchDetachedOnCancel(t *testing.T) {
	host := newFakeHost(t)
	started := make(chan struct{})
	var once sync.Once
	release := make(chan struct{})
	up := &fakeUpstream{do: func(_ upstream.Request) (upstream.Response, error) {
		once.Do(func() { close(started) })
		<-release // park the whole billing chain until the test lets go
		return upstream.Response{StatusCode: 200,
			Body: []byte(`{"success":true,"data":{"status":"active","planId":"individual-pro-v1"}}`)}, nil
	}}
	s := New(host, "test", Options{Upstream: up, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })
	if err := s.Configure([]byte(ccConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	inst := s.current().Config.Instances["cc-1"]
	meta := &ccMeta{Instance: "cc-1", KeyFP: auth.KeyShortID("cfg-key-1"),
		CCPlan: "go", CCPlanChecked: time.Now().UTC().Format(time.RFC3339)}

	// Requester with a cancellable ctx starts the single-flight fetch.
	ctx, cancel := context.WithCancel(context.Background())
	viewCh := make(chan ccPlanView, 1)
	go func() { viewCh <- s.ccPlanFor(ctx, inst, "cfg-key-1", meta) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("detached fetch never started")
	}
	cancel()
	var pv ccPlanView
	select {
	case pv = <-viewCh:
	case <-time.After(5 * time.Second):
		t.Fatal("canceled requester still riding the detached fetch")
	}
	// Early answer = last-known-good fallback, not a fabricated plan.
	if pv.plan != "go" || pv.stale || pv.planErr != "billing_unavailable" {
		t.Fatalf("canceled requester view = %+v", pv)
	}
	// The fetch is still in flight — parked upstream.
	s.planMu.Lock()
	e := s.planCache["cc-1\x00cfg-key-1"]
	s.planMu.Unlock()
	if e == nil || e.done == nil {
		t.Fatal("single-flight entry vanished while its fetch still ran")
	}

	// A canceled WAITER bails the same way — the in-flight fetch is
	// nobody's to cancel.
	wctx, wcancel := context.WithCancel(context.Background())
	wcancel()
	if wv := s.ccPlanFor(wctx, inst, "cfg-key-1", meta); wv.plan != "go" || wv.planErr != "billing_unavailable" {
		t.Fatalf("canceled waiter view = %+v", wv)
	}

	// Let the detached fetch finish: its result still lands in the
	// cache — a canceled caller poisons nothing — and the next caller
	// (any ctx) resolves the live plan off the same single-flight.
	close(release)
	pv2 := s.ccPlanFor(context.Background(), inst, "cfg-key-1", nil)
	if pv2.plan != "pro" || pv2.planErr != "" {
		t.Fatalf("post-fetch view = %+v", pv2)
	}
}

// TestInstanceViewPlanPin: a commandcode instance with a plan pin
// surfaces it as entry.plan (the UI's "Gói cấu hình" field); unpinned
// instances and other adapters emit nothing.
func TestInstanceViewPlanPin(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	snap := s.current()

	view := s.instanceViewWith(snap, nil, "cc-pin")
	if view["plan"] != "go" {
		t.Fatalf("pinned instance plan = %v", view["plan"])
	}
	for _, id := range []string{"cc-1", "plain"} {
		if v := s.instanceViewWith(snap, nil, id); v["plan"] != nil {
			t.Fatalf("%s emitted a plan pin: %v", id, v["plan"])
		}
	}
}

// TestCCMetaLifecycleStaleSweep: metas are created on connect, read back
// through the view, and garbage-collected when their credential vanishes
// — including corrupt sidecar garbage under our prefix — while metas of
// other instances stay untouched.
func TestCCMetaLifecycleStaleSweep(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	inst := s.current().Config.Instances["cc-1"]

	// Orphan sidecars: one claiming cc-1, one claiming a different
	// instance (its credential must not be swept here), one corrupt blob.
	seedCCMeta(t, host, ccMeta{Instance: "cc-1", KeyFP: "deadbeef01", CCUserName: "Ghost"})
	seedCCMeta(t, host, ccMeta{Instance: "other-inst", KeyFP: "cafe0202", CCUserName: "Other"})
	corruptPath := filepath.Join(host.authDir, ccMetaPrefix+"b1a2c3d4e5")
	if err := os.WriteFile(corruptPath, []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The view render runs the sweep: orphan meta files disappear except
	// the foreign-instance one.
	_ = s.ccAccountView(context.Background(), inst)
	if _, err := os.Stat(filepath.Join(host.authDir, ccMetaPrefix+"deadbeef01")); !os.IsNotExist(err) {
		t.Fatalf("orphan meta survived sweep: %v", err)
	}
	if _, err := os.Stat(corruptPath); !os.IsNotExist(err) {
		t.Fatalf("corrupt sidecar survived sweep: %v", err)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, ccMetaPrefix+"cafe0202")); err != nil {
		t.Fatalf("foreign-instance meta swept: %v", err)
	}

	// A live credential's meta stays and is read by the view.
	raw, _ := json.Marshal(map[string]any{
		"type": auth.ProviderID, "instance": "cc-1", "upstream_key": "user_meta_1",
	})
	if _, err := host.AuthSave(auth.FileName("cc-1", "user_meta_1"), raw); err != nil {
		t.Fatal(err)
	}
	seedCCMeta(t, host, ccMeta{
		Instance: "cc-1", KeyFP: auth.KeyShortID("user_meta_1"),
		CCUserID: "u-9", CCConnectedAt: "2026-02-02T00:00:00Z",
	})
	acc := s.ccAccountView(context.Background(), inst)
	if acc["connected_at"] != "2026-02-02T00:00:00Z" || acc["identity"] != auth.MaskKey("u-9") {
		t.Fatalf("live meta not read: %v", acc)
	}
	if _, err := os.Stat(filepath.Join(host.authDir, ccMetaPrefix+auth.KeyShortID("user_meta_1"))); err != nil {
		t.Fatalf("live credential's meta swept: %v", err)
	}

	// Deleting the credential by hand (external prune) orphans its meta;
	// the next view render reclaims it.
	if err := os.Remove(filepath.Join(host.authDir, auth.FileName("cc-1", "user_meta_1"))); err != nil {
		t.Fatal(err)
	}
	_ = s.ccAccountView(context.Background(), inst)
	if _, err := os.Stat(filepath.Join(host.authDir, ccMetaPrefix+auth.KeyShortID("user_meta_1"))); !os.IsNotExist(err) {
		t.Fatalf("stale meta not swept after credential loss: %v", err)
	}
}

// TestPlanFallbackStableAcrossCacheAndWaiters (CC-2d M1): a failed live
// plan read must resolve through the meta fallback identically on every
// path — fresh fetch, single-flight waiters and subsequent cache hits —
// so plan/plan_stale never flicker between renders during an outage.
func TestPlanFallbackStableAcrossCacheAndWaiters(t *testing.T) {
	host := newFakeHost(t)
	// Stub upstream: every billing leg 404s → ccPlanLookup fails.
	s := newCCService(t, host)
	inst := s.current().Config.Instances["cc-1"]

	// An ad-hoc credential + sidecar with a connect-time plan; the last
	// successful check is fresh, so the fallback is NOT stale.
	raw, _ := json.Marshal(map[string]any{
		"type": auth.ProviderID, "instance": "cc-1", "upstream_key": "user_plan_1",
	})
	if _, err := host.AuthSave(auth.FileName("cc-1", "user_plan_1"), raw); err != nil {
		t.Fatal(err)
	}
	fp := auth.KeyShortID("user_plan_1")
	seedCCMeta(t, host, ccMeta{
		Instance: "cc-1", KeyFP: fp, CCPlan: "pro",
		CCPlanChecked: time.Now().UTC().Format(time.RFC3339),
	})

	want := func(acc map[string]any) string {
		t.Helper()
		if acc["plan"] != "pro" {
			t.Fatalf("meta fallback plan lost: %v", acc)
		}
		if _, has := acc["plan_stale"]; has {
			t.Fatalf("fresh fallback flagged stale: %v", acc)
		}
		perr, _ := acc["plan_error"].(string)
		if perr == "" {
			t.Fatalf("plan_error missing on failed fetch: %v", acc)
		}
		return perr
	}

	// Render 1: cache miss → fresh fetch fails → meta fallback applies.
	first := want(s.ccAccountView(context.Background(), inst))
	// Renders 2..4: cached FAILURE — same plan + plan_error, still no
	// plan_stale (pre-fix these returned no plan at all).
	for i := 0; i < 3; i++ {
		if got := want(s.ccAccountView(context.Background(), inst)); got != first {
			t.Fatalf("cached-fail render diverged: %q vs %q", got, first)
		}
	}

	// Waiter path: seed an in-flight entry, park N waiters on it, then
	// publish a failure — every waiter must see the SAME resolved view.
	e := &ccPlanEntry{done: make(chan struct{})}
	s.planMu.Lock()
	s.planCache["cc-1\x00user_plan_1"] = e
	s.planMu.Unlock()
	const waiters = 8
	type out struct {
		plan, perr string
		stale      bool
	}
	results := make([]out, waiters)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := s.ccAccountView(context.Background(), inst)
			st, _ := v["plan_stale"].(bool)
			pe, _ := v["plan_error"].(string)
			p, _ := v["plan"].(string)
			results[i] = out{plan: p, perr: pe, stale: st}
		}(i)
	}
	// Give the waiters a moment to actually park on <-e.done.
	time.Sleep(50 * time.Millisecond)
	e.res = ccPlanResult{plan: "", planErr: first, fetched: time.Now()}
	s.planMu.Lock()
	s.planCache["cc-1\x00user_plan_1"] = &ccPlanEntry{res: e.res}
	s.planMu.Unlock()
	close(e.done)
	wg.Wait()
	for i, r := range results {
		if r.plan != "pro" || r.perr != first || r.stale {
			t.Fatalf("waiter %d resolved differently: %+v", i, r)
		}
	}

	// Aged CCPlanChecked → stale fallback, again identical on fetch and
	// cache-hit renders.
	seedCCMeta(t, host, ccMeta{
		Instance: "cc-1", KeyFP: fp, CCPlan: "pro",
		CCPlanChecked: time.Now().Add(-2 * ccPlanCacheTTL).UTC().Format(time.RFC3339),
	})
	s.planMu.Lock()
	delete(s.planCache, "cc-1\x00user_plan_1")
	s.planMu.Unlock()
	for i := 0; i < 3; i++ {
		acc := s.ccAccountView(context.Background(), inst)
		if acc["plan"] != "pro" || acc["plan_stale"] != true || acc["plan_error"] == "" {
			t.Fatalf("stale fallback render %d = %v", i, acc)
		}
	}
}

// TestCCMetaSweepSkipsTransientScanFailures (CC-2d M2): the sidecar GC is
// fail-closed — a transient AuthList error or an unreadable credential
// file leaves metas untouched; only a COMPLETE scan that proves the
// credential absent may reclaim them.
func TestCCMetaSweepSkipsTransientScanFailures(t *testing.T) {
	host := newFakeHost(t)
	s := newCCService(t, host)
	inst := s.current().Config.Instances["cc-1"]

	orphan := filepath.Join(host.authDir, ccMetaPrefix+"0ddfa11")
	seedCCMeta(t, host, ccMeta{Instance: "cc-1", KeyFP: "0ddfa11", CCUserName: "Ghost"})
	mustLive := func(why string) {
		t.Helper()
		if _, err := os.Stat(orphan); err != nil {
			t.Fatalf("meta swept on %s: %v", why, err)
		}
	}

	// AuthList transient failure → no sweep at all.
	host.mu.Lock()
	host.listErr = errors.New("backend down")
	host.mu.Unlock()
	_ = s.ccAccountView(context.Background(), inst)
	mustLive("transient AuthList error")

	// A single credential file that cannot be read (a directory under a
	// credential name — deterministic even as root) poisons the whole
	// scan: nothing may be swept.
	host.mu.Lock()
	host.listErr = nil
	host.mu.Unlock()
	unreadable := filepath.Join(host.authDir, "provider-hub-cc-1-unread.json")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = s.ccAccountView(context.Background(), inst)
	mustLive("unreadable credential file")

	// Complete scan, credential provably absent → orphan reclaimed.
	if err := os.Remove(unreadable); err != nil {
		t.Fatal(err)
	}
	_ = s.ccAccountView(context.Background(), inst)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan meta survived a complete scan: %v", err)
	}
}

// TestAuthSaveCanonicalizationMirror documents the fake host mirroring
// the production canonical schema: plugin-side extras are dropped on
// save while credential fields (incl. catalog_rev) survive.
func TestAuthSaveCanonicalizationMirror(t *testing.T) {
	host := newFakeHost(t)
	raw := json.RawMessage(`{"type":"provider-hub","instance":"i","upstream_key":"k",
		"sig":"s","catalog_rev":7,"cc_user_name":"x","cc_plan":"pro","bogus":1}`)
	path, err := host.AuthSave("provider-hub-i-x.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"type", "instance", "upstream_key", "sig", "catalog_rev"} {
		if _, ok := doc[k]; !ok {
			t.Fatalf("canonical field %s stripped: %s", k, got)
		}
	}
	for _, k := range []string{"cc_user_name", "cc_plan", "bogus"} {
		if _, ok := doc[k]; ok {
			t.Fatalf("extra %s survived canonicalization: %s", k, got)
		}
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
