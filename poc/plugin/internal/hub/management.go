package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

const (
	managementRoutePrefix = "/plugins/" + ProviderID
	statusPath            = managementRoutePrefix + "/status"
	uiResourcePath        = "/ui"
	uiHTML                = `<!doctype html>
<html><head><meta charset="utf-8"><title>Provider Hub</title>
<style>body{font-family:sans-serif;max-width:720px;margin:2em auto;padding:0 1em}code{background:#eee;padding:2px 4px}</style>
</head><body>
<h1>Provider Hub (POC)</h1>
<p>One .so, many internal upstream providers; credentials minted as per-key auth files managed by the native conductor.</p>
<p>Authenticated status API: <code>GET /v0/management` + statusPath + `</code> (management key).</p>
<div id="app"><noscript>Enable JavaScript to load status.</noscript></div>
<script>
(async () => {
  const el = document.getElementById('app');
  // In the CPAMC iframe the management key may be available in localStorage;
  // standalone users paste it here. Never ship keys inside this page.
  const saved = sessionStorage.getItem('provider-hub-mgmt-key') || '';
  const key = saved || prompt('Management key (poc):') || '';
  if (!key) return;
  sessionStorage.setItem('provider-hub-mgmt-key', key);
  try {
    const r = await fetch('/v0/management` + statusPath + `', {headers: {'Authorization': 'Bearer ' + key}});
    const text = await r.text();
    el.innerHTML = '<h2>/status (' + r.status + ')</h2><pre>' +
      text.replace(/[&<>]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;'}[c])) + '</pre>';
  } catch (e) { el.textContent = 'fetch failed: ' + e; }
})();
</script>
</body></html>`
)

// ManagementRegistration implements `management.register`: one authenticated
// JSON route under /v0/management plus one public resource route mounted at
// /v0/resource/plugins/provider-hub/ui (the Menu label feeds the CPAMC
// sidebar; there is no separate "menus" field on the wire).
func (s *Service) ManagementRegistration() ManagementRegistration {
	return ManagementRegistration{
		Routes: []ManagementRoute{
			{Method: http.MethodGet, Path: statusPath, Description: "provider-hub instance/status overview (keys redacted)"},
		},
		Resources: []ResourceRoute{
			{Path: uiResourcePath, Menu: "Provider Hub", Description: "Provider Hub status UI (POC stub)"},
		},
	}
}

// HandleManagement implements `management.handle` for both route kinds.
// Resource requests arrive with Path under /v0/resource/plugins/<id>/.
func (s *Service) HandleManagement(_ context.Context, method, path string, _ url.Values, _ []byte) ManagementResponse {
	if strings.HasSuffix(path, uiResourcePath) || strings.HasSuffix(path, "/ui") {
		return ManagementResponse{
			StatusCode: http.StatusOK,
			Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       []byte(uiHTML),
		}
	}
	if strings.HasSuffix(path, statusPath) {
		if method != "" && !strings.EqualFold(method, http.MethodGet) {
			return jsonResponse(http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
		}
		return jsonResponse(http.StatusOK, s.statusPayload())
	}
	return jsonResponse(http.StatusNotFound, map[string]any{"error": "unknown provider-hub route: " + path})
}

// statusPayload renders the /status body. Keys are always masked.
func (s *Service) statusPayload() map[string]any {
	snap := s.current()
	instances := make([]map[string]any, 0, len(snap.Config.Instances))
	ids := make([]string, 0, len(snap.Config.Instances))
	for id := range snap.Config.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		inst := snap.Config.Instances[id]
		keys := make([]map[string]any, 0, len(inst.Keys))
		for i, k := range inst.Keys {
			keys = append(keys, map[string]any{
				"index":     i,
				"label":     maskKey(k),
				"auth_file": authFileName(inst.ID, k),
			})
		}
		models := make([]string, 0, len(inst.Models))
		for _, m := range inst.Models {
			models = append(models, inst.ID+"/"+m)
		}
		instances = append(instances, map[string]any{
			"id":       inst.ID,
			"adapter":  inst.Adapter,
			"base_url": inst.BaseURL,
			"keys":     keys,
			"models":   models,
		})
	}
	out := map[string]any{
		"plugin":        ProviderID,
		"version":       s.version,
		"enabled":       snap.Config.Enabled,
		"priority":      snap.Config.Priority,
		"configured_at": snap.ConfiguredAt,
		"instances":     instances,
		"issues":        snap.Issues,
	}
	if snap.ConfigError != "" {
		out["config_error"] = snap.ConfigError
	}
	if len(snap.MintIssues) > 0 {
		out["mint_issues"] = snap.MintIssues
	}
	if !snap.MintedAt.IsZero() {
		out["minted_at"] = snap.MintedAt
	}
	return out
}

func jsonResponse(status int, v any) ManagementResponse {
	body, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"error":"encode failed"}`)
	}
	return ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       body,
	}
}
