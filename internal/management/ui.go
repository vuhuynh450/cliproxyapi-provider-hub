package management

import (
	_ "embed"
	"strings"
)

// indexAsset is the UI markup; it carries two literal marker lines that
// init replaces with the inlined stylesheet and script (see uiHTML).
//
//go:embed assets/index.html
var indexAsset string

//go:embed assets/app.css
var cssAsset string

//go:embed assets/app.js
var jsAsset string

const (
	cssMarker = `    <link rel="stylesheet" href="app.css">`
	jsMarker  = `    <script src="app.js"></script>`
)

// uiHTML is the single-file Provider Manager UI (no framework, no external
// resources — CSP allows inline script/style only, so the assets are
// composed into one self-contained document rather than served as
// separate requests).
//
// Auth UX (Option C — same-origin session integration):
// When this page runs inside CPAMC's plugin-resource iframe it shares the
// host origin, so it can read the *same* localStorage entries CPAMC itself
// writes on login. On boot it tries, in order:
//  1. a key already entered earlier in this tab (sessionStorage), then
//  2. the CPAMC persisted session ("cli-proxy-auth" blob + "isLoggedIn").
//
// The CPAMC blob is decoded with CPAMC's own client-side obfuscation:
// "enc::v1::" (base64 + XOR keyed by salt + host + user agent) and the
// current "enc::v2::" (same scheme, salt + host, no user agent).
// This is a credential REUSE mechanism — the host Management API still
// authenticates every request. Only the two named keys are read; storage
// is never enumerated or scanned, the key never enters URLs/logs, and it
// is kept in this tab's sessionStorage only. Sessions not persisted by
// CPAMC (login without "remember me") cannot be recovered client-side —
// the manual key form remains as a documented fallback.
var uiHTML string

func init() {
	uiHTML = strings.Replace(indexAsset, cssMarker, "    <style>\n"+cssAsset+"</style>", 1)
	uiHTML = strings.Replace(uiHTML, jsMarker, "    <script>\n"+jsAsset+"</script>", 1)
}
