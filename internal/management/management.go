// Package management implements the plugin's Management API surface:
// authenticated JSON routes under /v0/management plus public resource
// routes under /v0/resource/plugins/provider-hub/ (the embedded UI stub).
package management

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
)

// Request mirrors the host's pluginapi.ManagementRequest (subset).
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
}

// Response mirrors pluginapi.ManagementResponse (Body is []byte -> base64
// on the wire).
type Response struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// Registration mirrors rpcManagementRegistrationResponse. There is no
// "menus" field on the wire: host builds the CPAMC menu from
// resources[].Menu. A GET route with a non-empty Menu is diverted by the
// host into a public resource route, so authenticated GET routes keep Menu
// empty.
type Registration struct {
	Routes    []Route
	Resources []ResourceRoute
}

// Route is one authenticated route under /v0/management/.
type Route struct {
	Method      string
	Path        string
	Menu        string
	Description string
}

// ResourceRoute is a public GET route under /v0/resource/plugins/<id>/.
type ResourceRoute struct {
	Path        string
	Menu        string
	Description string
}

const (
	routePrefix = "/plugins/" + auth.ProviderID
	// StatusPath is the authenticated JSON status endpoint.
	StatusPath = routePrefix + "/status"
	// UIResourcePath is the public embedded UI resource.
	UIResourcePath = "/ui"

	uiHTML = `<!doctype html>
<html><head><meta charset="utf-8"><title>Provider Hub</title>
<style>body{font-family:sans-serif;max-width:720px;margin:2em auto;padding:0 1em}code{background:#eee;padding:2px 4px}</style>
</head><body>
<h1>Provider Hub</h1>
<p>One .so, many internal upstream providers; credentials minted as per-key auth files managed by the native conductor.</p>
<p>Authenticated status API: <code>GET /v0/management` + StatusPath + `</code> (management key).</p>
<div id="app"><noscript>Enable JavaScript to load status.</noscript></div>
<script>
(async () => {
  const el = document.getElementById('app');
  // In the CPAMC iframe the management key may be available in localStorage;
  // standalone users paste it here. Never ship keys inside this page.
  const saved = sessionStorage.getItem('provider-hub-mgmt-key') || '';
  const key = saved || prompt('Management key:') || '';
  if (!key) return;
  sessionStorage.setItem('provider-hub-mgmt-key', key);
  try {
    const r = await fetch('/v0/management` + StatusPath + `', {headers: {'Authorization': 'Bearer ' + key}});
    const text = await r.text();
    el.innerHTML = '<h2>/status (' + r.status + ')</h2><pre>' +
      text.replace(/[&<>]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;'}[c])) + '</pre>';
  } catch (e) { el.textContent = 'fetch failed: ' + e; }
})();
</script>
</body></html>`
)

// Routes returns the management registration: one authenticated JSON route
// plus one public resource route mounted at
// /v0/resource/plugins/provider-hub/ui.
func Routes() Registration {
	return Registration{
		Routes: []Route{
			{Method: http.MethodGet, Path: StatusPath, Description: "provider-hub instance/status overview (keys redacted)"},
		},
		Resources: []ResourceRoute{
			{Path: UIResourcePath, Menu: "Provider Hub", Description: "Provider Hub status UI"},
		},
	}
}

// StatusFunc renders the /status body. Keys must already be masked.
type StatusFunc func() map[string]any

// Handle implements `management.handle` for both route kinds. Resource
// requests arrive with Path under /v0/resource/plugins/<id>/.
func Handle(_ context.Context, method, path string, status StatusFunc) Response {
	if strings.HasSuffix(path, UIResourcePath) || strings.HasSuffix(path, "/ui") {
		return Response{
			StatusCode: http.StatusOK,
			Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       []byte(uiHTML),
		}
	}
	if strings.HasSuffix(path, StatusPath) {
		if method != "" && !strings.EqualFold(method, http.MethodGet) {
			return JSON(http.StatusMethodNotAllowed, map[string]any{"error": "GET only"})
		}
		return JSON(http.StatusOK, status())
	}
	return JSON(http.StatusNotFound, map[string]any{"error": "unknown provider-hub route: " + path})
}

// JSON renders a JSON response.
func JSON(status int, v any) Response {
	body, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"error":"encode failed"}`)
	}
	return Response{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       body,
	}
}
