package core

import (
	"strings"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

func TestNormalizeOpenCodeBaseURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"  ", ""},
		{"https://x", "https://x/v1"},
		{"https://x/", "https://x/v1"},
		{"https://x/v1", "https://x/v1"},
		{"https://x/v1/", "https://x/v1"},
		{"http://127.0.0.1:8317/api", "http://127.0.0.1:8317/api/v1"},
		{" https://x/v1/// ", "https://x/v1"},
	}
	for _, tc := range cases {
		got, err := normalizeOpenCodeBaseURL(tc.in)
		if err != nil {
			t.Fatalf("normalize(%q) error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("normalize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeOpenCodeBaseURLRejects(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"not a url", "invalid base URL:"},
		{"ftp://x", "scheme must be http or https"},
		{"https://", "host required"},
		{"https://u:p@x", "userinfo is not allowed"},
		{"https://x/?k=v", "query string is not allowed"},
		{"https://x/#frag", "fragment is not allowed"},
		{"https://x/v0/management", "management URL"},
		{"https://x/v8/", "management URL"},
		{"https://x/management/", "management URL"},
	}
	for _, tc := range cases {
		_, err := normalizeOpenCodeBaseURL(tc.in)
		if err == nil {
			t.Fatalf("normalize(%q) accepted, want error", tc.in)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("normalize(%q) error = %q, want it to contain %q", tc.in, err, tc.want)
		}
	}
	long := "https://x/"
	for len(long) <= 2048 {
		long += "a"
	}
	if _, err := normalizeOpenCodeBaseURL(long); err == nil || !strings.Contains(err.Error(), "at most 2048 characters") {
		t.Fatalf("long URL error = %v", err)
	}
}

func TestOpenCodeEnvVar(t *testing.T) {
	cases := map[string]string{
		"cliproxy":       "CLIPROXY_API_KEY",
		"my-provider":    "MY_PROVIDER_API_KEY",
		"a__b":           "A_B_API_KEY",
		"9lives":         "P_9LIVES_API_KEY",
		"":               "PROVIDER_API_KEY",
		"---":            "PROVIDER_API_KEY",
		"Foo.Bar_baz-42": "FOO_BAR_BAZ_42_API_KEY",
	}
	for in, want := range cases {
		if got := openCodeEnvVar(in); got != want {
			t.Fatalf("openCodeEnvVar(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenCodeExportAdaptive(t *testing.T) {
	s := interceptService(t, interceptRouting())
	view, err := s.OpenCodeExport("vhcoding", "", "")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if view.Alias != "vhcoding" || view.PublicModelID != "smart/vhcoding" {
		t.Fatalf("identity = %q/%q", view.Alias, view.PublicModelID)
	}
	if view.QualifiedModelID != "cliproxy/smart/vhcoding" || view.ProviderID != "cliproxy" {
		t.Fatalf("qualified/provider = %q/%q", view.QualifiedModelID, view.ProviderID)
	}
	if view.EnvVar != "CLIPROXY_API_KEY" || view.ModelsPath != "providers.cliproxy.models" {
		t.Fatalf("env/models path = %q/%q", view.EnvVar, view.ModelsPath)
	}
	// Adaptive: max context (1M) and min output (64K) across the chain,
	// sourced from the embedded spec (spec > override in Merge order).
	if view.Metadata.Context != 1000000 || view.Metadata.ContextSource != "spec" {
		t.Fatalf("context = %d/%q", view.Metadata.Context, view.Metadata.ContextSource)
	}
	if view.Metadata.Output != 64000 || view.Metadata.OutputSource != "spec" {
		t.Fatalf("output = %d/%q", view.Metadata.Output, view.Metadata.OutputSource)
	}
	if !view.Metadata.Tools || view.Metadata.Confidence != "spec" || !view.Metadata.Advertised {
		t.Fatalf("meta = %+v", view.Metadata)
	}
	if len(view.Metadata.InputModalities) != 2 || view.Metadata.InputModalities[1] != "image" {
		t.Fatalf("input modalities = %v", view.Metadata.InputModalities)
	}
	if len(view.Metadata.OutputModalities) != 1 || view.Metadata.OutputModalities[0] != "text" {
		t.Fatalf("output modalities = %v", view.Metadata.OutputModalities)
	}
	caps, _ := view.ModelConfig["capabilities"].(map[string]any)
	if caps == nil || caps["tools"] != true {
		t.Fatalf("capabilities = %v", view.ModelConfig["capabilities"])
	}
	limit, _ := view.ModelConfig["limit"].(map[string]any)
	if limit["context"] != int64(1000000) || limit["output"] != int64(64000) {
		t.Fatalf("limit = %v", limit)
	}
	if view.FullConfig != nil || view.BaseURL != "" {
		t.Fatalf("full config without base URL = %v", view.FullConfig)
	}
	wantCodes(t, view.Warnings, "base_url_missing")
}

func TestOpenCodeExportCustom(t *testing.T) {
	s := interceptService(t, interceptRouting())
	view, err := s.OpenCodeExport("bigctx", "my-provider", "https://hub.example/")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if view.PublicModelID != "smart/bigctx" || view.QualifiedModelID != "my-provider/smart/bigctx" {
		t.Fatalf("ids = %q/%q", view.PublicModelID, view.QualifiedModelID)
	}
	if view.BaseURL != "https://hub.example/v1" || view.FullConfig == nil {
		t.Fatalf("base/full = %q/%v", view.BaseURL, view.FullConfig)
	}
	if view.Metadata.Context != 500000 || view.Metadata.Output != 32000 {
		t.Fatalf("meta = %+v", view.Metadata)
	}
	// Custom aliases never inherit chain capabilities — unknown, not false.
	if view.Metadata.Tools {
		t.Fatalf("custom tools = true, want unknown")
	}
	if caps, ok := view.ModelConfig["capabilities"].(map[string]any); !ok || caps["tools"] != nil {
		t.Fatalf("capabilities = %v", view.ModelConfig["capabilities"])
	}
	if len(view.Metadata.InputModalities) != 1 || view.Metadata.InputModalities[0] != "text" {
		t.Fatalf("input modalities = %v", view.Metadata.InputModalities)
	}
	wantCodes(t, view.Warnings, "capabilities_unknown")
	if view.ModelConfig["name"] != "smart/bigctx" {
		t.Fatalf("model name = %v", view.ModelConfig["name"])
	}
	// full_config mirrors the model fragment and wires the env var.
	full := view.FullConfig
	providers, _ := full["providers"].(map[string]any)
	providerBlock, _ := providers["my-provider"].(map[string]any)
	if providerBlock["name"] != "CLIProxyAPI" ||
		providerBlock["package"] != "@opencode/ai/providers/openai-compatible" {
		t.Fatalf("provider block = %v", providerBlock)
	}
	settings, _ := providerBlock["settings"].(map[string]any)
	if settings["baseURL"] != "https://hub.example/v1" {
		t.Fatalf("settings = %v", settings)
	}
	env, _ := providerBlock["env"].([]string)
	if len(env) != 1 || env[0] != "MY_PROVIDER_API_KEY" {
		t.Fatalf("env = %v", providerBlock["env"])
	}
	models, _ := providerBlock["models"].(map[string]any)
	if _, ok := models["smart/bigctx"]; !ok {
		t.Fatalf("models = %v", models)
	}
}

func TestOpenCodeExportLegacy(t *testing.T) {
	s := interceptService(t, interceptRouting())
	view, err := s.OpenCodeExport("legacy", "", "")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if view.Metadata.Advertised || view.Metadata.Context != 0 || view.Metadata.ContextSource != "" {
		t.Fatalf("legacy metadata = %+v", view.Metadata)
	}
	if _, ok := view.ModelConfig["capabilities"]; ok {
		t.Fatalf("legacy capabilities = %v", view.ModelConfig["capabilities"])
	}
	if _, ok := view.ModelConfig["limit"]; ok {
		t.Fatalf("legacy limit = %v", view.ModelConfig["limit"])
	}
	wantCodes(t, view.Warnings, "legacy_policy", "base_url_missing")
}

func TestOpenCodeExportDisabled(t *testing.T) {
	s := interceptService(t, interceptRouting())
	view, err := s.OpenCodeExport("off", "", "")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if view.Published {
		t.Fatal("disabled alias reported published")
	}
	wantCodes(t, view.Warnings,
		"context_unknown", "output_unknown", "capabilities_unknown",
		"not_published", "base_url_missing")
}

func TestOpenCodeExportErrors(t *testing.T) {
	s := interceptService(t, interceptRouting())
	cases := []struct {
		name           string
		alias, prov, u string
		status         int
		code           string
	}{
		{"missing alias", "  ", "", "", 404, "alias_not_found"},
		{"bad provider", "vhcoding", "bad id", "", 400, "invalid_provider"},
		{"provider leading dash", "vhcoding", "-x", "", 400, "invalid_provider"},
		{"bad url", "vhcoding", "", "ftp://x", 400, "invalid_base_url"},
	}
	for _, tc := range cases {
		_, err := s.OpenCodeExport(tc.alias, tc.prov, tc.u)
		me, ok := err.(*management.Error)
		if !ok {
			t.Fatalf("%s: err = %v (%T), want *management.Error", tc.name, err, err)
		}
		if me.HTTPStatus != tc.status || me.Code != tc.code {
			t.Fatalf("%s: got %d/%q, want %d/%q", tc.name, me.HTTPStatus, me.Code, tc.status, tc.code)
		}
	}
	// The longest accepted provider id is 64 chars; 65 must fail.
	long := "a"
	for len(long) < 65 {
		long += "a"
	}
	if _, err := s.OpenCodeExport("vhcoding", long, ""); err == nil {
		t.Fatal("65-char provider accepted")
	}
	if _, err := s.OpenCodeExport("vhcoding", "a_b-9", ""); err != nil {
		t.Fatalf("valid provider rejected: %v", err)
	}
}

func wantCodes(t *testing.T, warnings []management.OpenCodeWarning, want ...string) {
	t.Helper()
	got := make([]string, len(warnings))
	for i, w := range warnings {
		got[i] = w.Code
		if w.Message == "" {
			t.Fatalf("warning %q has no message", w.Code)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("warnings = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("warnings = %v, want %v", got, want)
		}
	}
}
