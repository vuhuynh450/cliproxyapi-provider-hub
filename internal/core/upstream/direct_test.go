package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// redirectServer returns a handler redirecting to target once, then 200.
func redirectServer(t *testing.T, target func() string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, target(), http.StatusFound)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestDirectRedirectBlocksPrivate verifies the CheckRedirect guard: an
// upstream that 302s to a link-local/private target is refused — without
// it, a public base-url could be redirected into the metadata endpoint
// even though the SSRF policy forbids that address.
func TestDirectRedirectBlocksPrivate(t *testing.T) {
	srv := redirectServer(t, func() string { return "http://169.254.169.254/latest/meta-data" })
	d := NewDirect(nil)
	_, err := d.Do(context.Background(), Request{Method: http.MethodGet, URL: srv.URL + "/redirect"})
	if err == nil || !strings.Contains(err.Error(), "SSRF") {
		t.Fatalf("private redirect not blocked: %v", err)
	}
	if _, err := d.DoStream(context.Background(), Request{Method: http.MethodGet, URL: srv.URL + "/redirect"}); err == nil {
		t.Fatal("private redirect not blocked on stream path")
	}
}

// TestDirectRedirectAllowedWithPrivateContext: instances carrying
// allow-private-upstream may legitimately chain to private targets in
// dev/direct mode; the ctx flag carries the policy per request.
func TestDirectRedirectAllowedWithPrivateContext(t *testing.T) {
	var self string
	srv := redirectServer(t, func() string { return self + "/final" })
	self = srv.URL
	d := NewDirect(nil)
	resp, err := d.Do(WithAllowPrivate(context.Background(), true),
		Request{Method: http.MethodGet, URL: srv.URL + "/redirect"})
	if err != nil {
		t.Fatalf("private redirect refused despite ctx flag: %v", err)
	}
	if resp.StatusCode != 200 || string(resp.Body) != "ok" {
		t.Fatalf("resp = %d %s", resp.StatusCode, resp.Body)
	}
}

// TestDirectRedirectCap: redirect loops stop at the hop cap.
func TestDirectRedirectCap(t *testing.T) {
	srv := redirectServer(t, func() string {
		// Self-redirect — under allow-private the loop is the only stop.
		return "/redirect"
	})
	d := NewDirect(nil)
	_, err := d.Do(WithAllowPrivate(context.Background(), true),
		Request{Method: http.MethodGet, URL: srv.URL + "/redirect"})
	if err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Fatalf("redirect cap not hit: %v", err)
	}
}

// TestDirectRedirectCallerPolicyWins: a caller-provided CheckRedirect is
// never overridden — the guard only fills an empty slot.
func TestDirectRedirectCallerPolicyWins(t *testing.T) {
	srv := redirectServer(t, func() string { return "http://169.254.169.254/" })
	marker := errors.New("caller policy")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return marker }}
	d := NewDirect(client)
	_, err := d.Do(context.Background(), Request{Method: http.MethodGet, URL: srv.URL + "/redirect"})
	if !errors.Is(err, marker) && (err == nil || !strings.Contains(err.Error(), "caller policy")) {
		t.Fatalf("caller CheckRedirect overridden: %v", err)
	}
}

// TestDirectNoRedirectNormalPath: a plain request is unaffected by the
// guard (private base-urls still connect — the instance config already
// authorized them).
func TestDirectNoRedirectNormalPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "direct-ok")
	}))
	defer srv.Close()
	d := NewDirect(nil)
	resp, err := d.Do(context.Background(), Request{Method: http.MethodGet, URL: srv.URL})
	if err != nil || string(resp.Body) != "direct-ok" {
		t.Fatalf("plain request failed: %v body=%s", err, resp.Body)
	}
}
