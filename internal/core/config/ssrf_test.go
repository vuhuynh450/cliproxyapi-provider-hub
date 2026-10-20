package config

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
)

// stubResolver swaps the DNS resolver for the duration of a test.
func stubResolver(t *testing.T, fn func(host string) ([]net.IP, error)) {
	t.Helper()
	old := ssrfResolver
	ssrfResolver = func(_ context.Context, host string) ([]net.IP, error) { return fn(host) }
	t.Cleanup(func() { ssrfResolver = old })
}

func TestValidateUpstreamURLLiterals(t *testing.T) {
	reject := []string{
		"https://127.0.0.1:9901", "https://127.0.0.1", "https://[::1]",
		"https://10.1.2.3", "https://172.16.0.1", "https://172.31.255.1",
		"https://192.168.1.1", "https://169.254.169.254", // link-local metadata
		"https://100.64.1.1", "https://0.0.0.0", "https://198.18.0.1",
		"https://192.0.2.1", "https://198.51.100.1", "https://203.0.113.1", // doc ranges
		"https://[fd00::1]", "https://[fe80::1]", "https://[64:ff9b::1]",
		"https://[2001:db8::1]",
	}
	for _, u := range reject {
		if _, err := ValidateUpstreamURL(u, false, true); err == nil {
			t.Fatalf("%s accepted without allow-private-upstream", u)
		}
	}
	accept := []string{
		"https://1.1.1.1", "https://8.8.8.8", "https://[2606:4700:4700::1111]",
	}
	for _, u := range accept {
		if _, err := ValidateUpstreamURL(u, false, true); err != nil {
			t.Fatalf("%s rejected: %v", u, err)
		}
	}
}

func TestValidateUpstreamURLSchemes(t *testing.T) {
	for _, u := range []string{
		"http://api.example.com", "file:///etc/passwd", "gopher://x",
		"ftp://x", "//x", "x",
	} {
		if _, err := ValidateUpstreamURL(u, false, true); err == nil {
			t.Fatalf("%q accepted", u)
		}
	}
	// With the flag, http and any address are fine but bad schemes still die.
	for _, u := range []string{"http://127.0.0.1:9901", "https://10.0.0.1"} {
		if _, err := ValidateUpstreamURL(u, true, true); err != nil {
			t.Fatalf("%q rejected with flag: %v", u, err)
		}
	}
	if _, err := ValidateUpstreamURL("file:///etc/passwd", true, true); err == nil {
		t.Fatal("file:// accepted even with allow-private-upstream")
	}
}

func TestValidateUpstreamURLDNS(t *testing.T) {
	// A hostname resolving to a private IP: fatal when strict, issue when not.
	stubResolver(t, func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.0.0.1")}, nil
	})
	if _, err := ValidateUpstreamURL("https://internal.example", false, true); err == nil {
		t.Fatal("private-resolving host accepted in strict mode")
	}
	issues, err := ValidateUpstreamURL("https://internal.example", false, false)
	if err != nil || len(issues) != 1 {
		t.Fatalf("non-strict private-resolving host: err=%v issues=%v", err, issues)
	}

	// Unresolvable: fatal strict, issue non-strict.
	stubResolver(t, func(host string) ([]net.IP, error) {
		return nil, fmt.Errorf("NXDOMAIN")
	})
	if _, err := ValidateUpstreamURL("https://gone.example", false, true); err == nil {
		t.Fatal("unresolvable host accepted in strict mode")
	}
	issues, err = ValidateUpstreamURL("https://gone.example", false, false)
	if err != nil || len(issues) != 1 {
		t.Fatalf("non-strict unresolvable: err=%v issues=%v", err, issues)
	}

	// Mixed answers: any non-public answer kills it in strict mode.
	stubResolver(t, func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("1.1.1.1"), net.ParseIP("169.254.169.254")}, nil
	})
	if _, err := ValidateUpstreamURL("https://mixed.example", false, true); err == nil {
		t.Fatal("mixed-resolution host accepted in strict mode")
	}

	// Public answers pass.
	stubResolver(t, func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("1.1.1.1")}, nil
	})
	if _, err := ValidateUpstreamURL("https://ok.example", false, true); err != nil {
		t.Fatalf("public host rejected: %v", err)
	}
}

func TestBuildInstanceSSRF(t *testing.T) {
	spec := Spec{ID: "a", Adapter: "openai-compat", BaseURL: "https://169.254.169.254", Keys: []string{"k"}}
	if _, _, err := BuildInstance(spec, true); err == nil {
		t.Fatal("metadata IP accepted by BuildInstance")
	}
	spec.AllowPrivateUpstream = true
	if _, _, err := BuildInstance(spec, true); err != nil {
		t.Fatalf("flagged private upstream rejected: %v", err)
	}
	// http without the flag is rejected even in non-strict (config) mode.
	spec = Spec{ID: "a", Adapter: "openai-compat", BaseURL: "http://example.com", Keys: []string{"k"}}
	if _, _, err := BuildInstance(spec, false); err == nil {
		t.Fatal("http scheme accepted")
	}
}

func TestParseAllowPrivateUpstream(t *testing.T) {
	doc := `instances:
  a:
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: [k]
`
	cfg, _, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !cfg.Instances["a"].AllowPrivateUpstream {
		t.Fatal("AllowPrivateUpstream not carried")
	}
	// snake_case variant
	doc = strings.Replace(doc, "allow-private-upstream", "allow_private_upstream", 1)
	if _, _, err := Parse([]byte(doc)); err != nil {
		t.Fatalf("snake_case Parse: %v", err)
	}
}

func TestNormalizeBaseURLPort(t *testing.T) {
	for _, in := range []string{"https://x:0", "https://x:65536", "https://x:abc"} {
		if _, err := NormalizeBaseURL(in); err == nil {
			t.Fatalf("%q accepted", in)
		}
	}
	if got, err := NormalizeBaseURL("https://x:8443"); err != nil || got != "https://x:8443" {
		t.Fatalf("valid port: %q %v", got, err)
	}
}
