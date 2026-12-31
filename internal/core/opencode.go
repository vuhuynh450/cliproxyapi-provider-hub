// OpenCode V2 export: per-alias provider config fragment.
//
// OpenCodeExport renders the four views the management UI shows for one
// smart alias:
//   - models_fragment — the {"<canonical-id>": {…}} entry merged into
//     opencode.json's provider.models;
//   - model_config    — the single model config object (modelID/name +
//     capabilities + limit when metadata is known);
//   - full_config     — a drop-in {"providers":{…}} block wiring a
//     @opencode/ai openai-compatible provider at the CLIProxyAPI base
//     URL (null when no base URL is supplied);
//   - metadata        — the resolved context/output/capability record
//     with per-field sources, as advertised on /v1/models.
//
// Only verified metadata is published: the alias's context policy
// decides what ResolveAlias computes, custom policy overrides the
// window/budget with the user-declared values, and unknowns stay absent
// with a warning instead of being guessed.
package core

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// openCodeProviderRe is the provider-id charset opencode.json accepts.
var openCodeProviderRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// OpenCodeExport renders the OpenCode V2 config fragment for one smart
// alias. Query parameters: alias (required, the routing alias name),
// provider (opencode provider id; default "cliproxy"), baseURL (the
// CLIProxyAPI base the client should call; normalized and suffixed with
// /v1 when missing). Structured errors: 404 alias_not_found, 400
// invalid_provider, 400 invalid_base_url.
func (s *Service) OpenCodeExport(alias, provider, baseURL string) (*management.OpenCodeExport, error) {
	snap := s.snap.Load()
	alias = strings.TrimSpace(alias)
	vm := snap.Config.Routing.VirtualModels[alias]
	if vm == nil {
		return nil, management.Err(http.StatusNotFound, "alias_not_found", "alias "+alias+" not found")
	}
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "cliproxy"
	}
	if !openCodeProviderRe.MatchString(provider) {
		return nil, management.Err(http.StatusBadRequest, "invalid_provider", "provider must match ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")
	}
	normalized, err := normalizeOpenCodeBaseURL(baseURL)
	if err != nil {
		return nil, management.Err(http.StatusBadRequest, "invalid_base_url", err.Error())
	}

	canonical := config.VirtualModelCanonicalID(alias)
	displayName := strings.TrimSpace(vm.DisplayName)
	meta := catalog.VirtualMeta(vm, s.metaView(snap.Config))
	advertised := vm.ContextPolicy != ""
	ctxKnown := meta.ContextSource != modelmeta.SourceUnknown && meta.ContextWindow > 0
	outKnown := meta.MaxOutputSource != modelmeta.SourceUnknown && meta.MaxOutput > 0
	published := snap.Config.Routing.Enabled && vm.Enabled

	var inMods, outMods []string
	if advertised {
		inMods = meta.InputModalities()
		outMods = meta.OutputModalities()
	}

	modelConfig := map[string]any{
		"modelID": canonical,
		"name":    canonical,
	}
	if displayName != "" {
		modelConfig["name"] = displayName
	}
	if len(inMods) > 0 {
		caps := map[string]any{
			"input":  inMods,
			"output": outMods,
		}
		if meta.Tools {
			caps["tools"] = true
		}
		modelConfig["capabilities"] = caps
	}
	limit := map[string]any{}
	if ctxKnown {
		limit["context"] = meta.ContextWindow
	}
	if outKnown {
		limit["output"] = meta.MaxOutput
	}
	if len(limit) > 0 {
		modelConfig["limit"] = limit
	}

	modelsFragment := map[string]any{
		canonical: modelConfig,
	}

	var fullConfig map[string]any
	if normalized != "" {
		fullConfig = map[string]any{
			"$schema": "https://opencode.ai/config.json",
			"providers": map[string]any{
				provider: map[string]any{
					"name":    "CLIProxyAPI",
					"env":     []string{openCodeEnvVar(provider)},
					"package": "@opencode/ai/providers/openai-compatible",
					"settings": map[string]any{
						"baseURL": normalized,
					},
					"models": modelsFragment,
				},
			},
		}
	}

	var warnings []management.OpenCodeWarning
	if !advertised {
		warnings = append(warnings, management.OpenCodeWarning{
			Code:    "legacy_policy",
			Message: "alias has no context policy; metadata is not advertised on /v1/models",
		})
	} else {
		if !ctxKnown {
			warnings = append(warnings, management.OpenCodeWarning{
				Code:    "context_unknown",
				Message: "metadata unknown; the export omits limit.context",
			})
		}
		if !outKnown {
			warnings = append(warnings, management.OpenCodeWarning{
				Code:    "output_unknown",
				Message: "metadata unknown; the export omits limit.output",
			})
		}
		if meta.ToolsSource == modelmeta.SourceUnknown {
			warnings = append(warnings, management.OpenCodeWarning{
				Code:    "capabilities_unknown",
				Message: "tools capability is not confirmed by every target; the export omits capabilities.tools",
			})
		}
	}
	if !published {
		warnings = append(warnings, management.OpenCodeWarning{
			Code:    "not_published",
			Message: "routing or alias disabled; the public id is not currently served",
		})
	}
	if normalized == "" {
		warnings = append(warnings, management.OpenCodeWarning{
			Code:    "base_url_missing",
			Message: "set a base URL to produce the full provider config",
		})
	}

	exportMeta := management.OpenCodeExportMeta{
		Tools:      meta.Tools,
		Confidence: meta.Confidence,
		Advertised: advertised,
	}
	if ctxKnown {
		exportMeta.Context = meta.ContextWindow
		exportMeta.ContextSource = meta.ContextSource.String()
	}
	if outKnown {
		exportMeta.Output = meta.MaxOutput
		exportMeta.OutputSource = meta.MaxOutputSource.String()
	}
	if advertised {
		exportMeta.InputModalities = inMods
		exportMeta.OutputModalities = outMods
	}

	return &management.OpenCodeExport{
		Alias:            alias,
		DisplayName:      displayName,
		PublicModelID:    canonical,
		QualifiedModelID: provider + "/" + canonical,
		ProviderID:       provider,
		BaseURL:          normalized,
		EnvVar:           openCodeEnvVar(provider),
		ModelsPath:       "providers." + provider + ".models",
		Metadata:         exportMeta,
		ModelConfig:      modelConfig,
		ModelsFragment:   modelsFragment,
		FullConfig:       fullConfig,
		Published:        published,
		Warnings:         warnings,
	}, nil
}

// openCodeEnvVar derives the provider's API-key env var from its id:
// uppercase, runs of non [A-Z0-9] collapse to one '_' (trimmed at both
// ends), an empty result reads "PROVIDER", and a leading digit is
// prefixed with "P_" so the name stays a valid shell identifier.
func openCodeEnvVar(provider string) string {
	provider = strings.ToUpper(provider)
	var b strings.Builder
	b.Grow(len(provider))
	for i := 0; i < len(provider); i++ {
		c := provider[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	name := strings.Trim(b.String(), "_")
	for strings.Contains(name, "__") {
		name = strings.ReplaceAll(name, "__", "_")
	}
	if name == "" {
		name = "PROVIDER"
	}
	if name[0] >= '0' && name[0] <= '9' {
		name = "P_" + name
	}
	return name + "_API_KEY"
}

// normalizeOpenCodeBaseURL validates and canonicalizes the base URL a
// client passes for the exported provider: scheme http/https, no
// userinfo/query/fragment, no management path, and a single "/v1" API
// suffix. Empty input is valid and means "no full config".
func normalizeOpenCodeBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 2048 {
		return "", fmt.Errorf("invalid base URL: at most %d characters", 2048)
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid base URL: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("invalid base URL: scheme must be http or https")
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid base URL: host required")
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid base URL: userinfo is not allowed")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("invalid base URL: query string is not allowed")
	}
	if u.Fragment != "" {
		return "", fmt.Errorf("invalid base URL: fragment is not allowed")
	}
	if strings.Contains(u.Path, "/v0/") ||
		strings.Contains(u.Path, "/v8/") ||
		strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/management") {
		return "", fmt.Errorf("invalid base URL: this is a management URL; use the inference API URL, not management")
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/v1") {
		path += "/v1"
	}
	u.Path = path
	return u.String(), nil
}
