package management

import (
	"regexp"
	"strings"
	"testing"
)

// TestUsageTabComposed guards the third hub tab on the composed uiHTML
// (embedded index.html + app.css + app.js). It checks the structural
// contract docs/USAGE_ANALYTICS_PLAN §9 requires: tab button + panel,
// i18n in both locales, sessionStorage-only persistence and the absence
// of forbidden primitives (no <table>, no CDN, no host storage writes).
func TestUsageTabComposed(t *testing.T) {
	for _, want := range []string{
		`id="hubtab-usage"`,
		`aria-controls="viewUsage"`,
		`id="viewUsage"`,
		`role="tabpanel"`,
		`data-i18n="hubtab.usage"`,
		`id="usageFilters"`,
		`id="usageStats"`,
		`id="usageMini"`,
		`id="usageNotes"`,
		`id="usageBody"`,
		`id="usageRefresh"`,
		`id="usageExport"`,
		`aria-labelledby="hubtab-usage"`,
	} {
		if !strings.Contains(uiHTML, want) {
			t.Fatalf("uiHTML missing usage tab markup %q", want)
		}
	}
}

func TestUsageTabI18nBothLocales(t *testing.T) {
	// Both locale dicts must carry the tab label and the section titles —
	// a missing key renders the raw key string in the UI.
	for _, key := range []string{
		"hubtab.usage",
		"usageTab.refresh",
		"usageTab.export",
		"usageTab.range.today",
		"usageTab.range.all",
		"usageTab.range.custom",
		"usageTab.chart.title",
		"usageTab.dist.title",
		"usageTab.vm.title",
		"usageTab.models.title",
		"usageTab.req.title",
		"usageTab.stale",
		"usageTab.storageError",
	} {
		en := `"` + key + `": "`
		if !strings.Contains(jsAsset, en) {
			t.Fatalf("app.js missing i18n key %q", key)
		}
	}
	// en and vi dicts are separated by "vi: {": make sure the vi block
	// carries the same tab label (a vi-only regression renders English).
	vi := jsAsset[strings.Index(jsAsset, "vi: {"):]
	for _, key := range []string{`"hubtab.usage": "`, `"usageTab.range.all": "`} {
		if !strings.Contains(vi, key) {
			t.Fatalf("vi locale missing %q", key)
		}
	}
}

func TestUsageTabContractMarkers(t *testing.T) {
	for _, want := range []string{
		// Filter persistence is sessionStorage-scoped like the rest of the
		// hub — never the host's localStorage.
		`"provider-hub-usage-filter"`,
		// Shared query builder pins the exclusive `to` + IANA timezone.
		`"timezone"`,
		`"virtual_model"`,
		`"target_model"`,
		`"provider"`,
		`"status"`,
		// Requests pagination + export kind.
		`cursor: hub.usageReqCursor`,
		`"format", "csv"`,
		`usageQuery({ limit: "50"`,
		// Poll guards: active tab + visible document + no export overlap.
		`document.visibilityState !== "visible"`,
		`hub.usageExporting`,
		// Pure helpers the node test extracts must exist verbatim.
		`function fmtTokens(n) {`,
		`function usageRangeParams(range, now, oldest, customFrom, customTo) {`,
		`function usageColorFor(modelId, idx) {`,
		`function csvFilename(disposition, kind, dateStr) {`,
		// CSV download keeps the key in the Authorization header via
		// apiFetchRaw and takes the server-provided filename.
		`function apiFetchRaw(url, opts) {`,
		`Content-Disposition`,
		`URL.createObjectURL`,
		// Tab wiring: view switch whitelist + roving order + restore.
		`"usage"`,
		`selectHubView`,
		`$("hubtab-" + v)`,
	} {
		if !strings.Contains(jsAsset, want) {
			t.Fatalf("app.js missing usage marker %q", want)
		}
	}
	// The hub tab order must include the new tab for roving keyboard nav.
	if !strings.Contains(jsAsset, `["providers", "routing", "usage"]`) {
		t.Fatal("hubOrder does not include the usage tab")
	}
}

func TestUsageTabForbiddenPrimitives(t *testing.T) {
	// Extract the usage module slice (from its banner comment to the
	// events section) and assert the heavier invariants apply to it.
	start := strings.Index(jsAsset, "usage analytics — frozen")
	end := strings.Index(jsAsset, "events + boot")
	if start < 0 || end < 0 || end < start {
		t.Fatal("usage module markers not found in app.js")
	}
	usage := jsAsset[start:end]
	for _, banned := range []string{
		"localStorage.",
		"sessionStorage.setItem(KEY_STORE",
		"postMessage(",
		"eval(",
		"<table",
		"location.search",
	} {
		if strings.Contains(usage, banned) {
			t.Fatalf("usage module contains forbidden primitive %q", banned)
		}
	}
	// No external network references: the only URL literal allowed inside
	// the module is the SVG namespace identifier used by createElementNS.
	for _, bad := range []string{"http://", "https://"} {
		for _, hit := range strings.Split(usage, bad)[1:] {
			if !strings.HasPrefix(hit, "www.w3.org/2000/svg") {
				if len(hit) > 40 {
					hit = hit[:40]
				}
				t.Fatalf("usage module references external resource %q", bad+hit)
			}
		}
	}
	if !strings.Contains(usage, `"Authorization": "Bearer " + mgmtKey()`) {
		t.Fatal("usage export does not attach the Bearer key via header")
	}
	// The composed document must stay free of markup/table elements.
	if strings.Contains(uiHTML, "<table") {
		t.Fatal("uiHTML contains a <table> element — spec requires CSS grid")
	}
}

// TestReasoningModeUIComposed guards the smart-routing reasoning-mode UI
// (docs/SMART_ROUTING_REASONING_PROMPT.md §5): the drawer's mode select +
// fixed-effort field + live preview panel exist in the composed document,
// app.js carries the preview call and the contract fields, both locales
// carry the new strings, and app.css styles the level chips.
func TestReasoningModeUIComposed(t *testing.T) {
	for _, want := range []string{
		`id="rReasonMode"`,
		`id="rFixedWrap"`,
		`id="rFixedEffort"`,
		`id="rFixedEffortErr"`,
		`id="rtReasonWarn"`,
		`id="rtReasonPreview"`,
		`data-i18n="rt.reason.section"`,
		`data-i18n="rt.reason.previewTitle"`,
	} {
		if !strings.Contains(uiHTML, want) {
			t.Fatalf("uiHTML missing reasoning UI markup %q", want)
		}
	}
	for _, want := range []string{
		`"/routing/aliases/preview"`,
		`reasoning_mode_configured`,
		`reasoning_levels`,
		`reasoning_state`,
		`fixed_effort_valid`,
		`rtReasonPreviewPayload`,
		`rtSyncFixedEffort`,
		`rtRenderReasonWarn`,
		`rtReasonSeq`,
		// Preview payload must carry output_budget under custom policy —
		// omitting it makes update-shaped previews fall back to the stored
		// budget and diverge from what a save would validate.
		`body.output_budget = ctx.budget`,
		// Opening the drawer resets the preview session: the sequence bump
		// drops stale in-flight replies and the state goes neutral so alias
		// B never shows alias A's levels while its first preview runs.
		`rtReasonSeq++`,
		`rtReasonState = { status: "loading", data: null }`,
	} {
		if !strings.Contains(jsAsset, want) {
			t.Fatalf("app.js missing reasoning marker %q", want)
		}
	}
	for _, key := range []string{
		`"rt.reason.mode": "`,
		`"rt.reason.previewTitle": "`,
		`"rt.reason.state.missing_data": "`,
		`"rt.reason.legacyWarn": "`,
	} {
		if !strings.Contains(jsAsset, key) {
			t.Fatalf("app.js missing i18n key %q", key)
		}
	}
	vi := jsAsset[strings.Index(jsAsset, "vi: {"):]
	for _, key := range []string{
		`"rt.reason.mode": "`,
		`"rt.reason.previewTitle": "`,
		`"rt.reason.state.missing_data": "`,
	} {
		if !strings.Contains(vi, key) {
			t.Fatalf("vi locale missing %q", key)
		}
	}
	for _, want := range []string{".rt-lvl", ".rt-lvl-out", ".rt-lvl-fixed", ".rt-rprev"} {
		if !strings.Contains(cssAsset, want) {
			t.Fatalf("app.css missing reasoning style %q", want)
		}
	}
}

// TestRoutingSyncSurfaceUI guards the P04 routing sync-status surface:
// the 4-stage strip (saved/syncing/published/ready) + attention banners
// with concrete remediation, the cold-start metadata explanation, and the
// /status consumption contract — all read-only, no extra host calls beyond
// the existing 5s poll cadence.
func TestRoutingSyncSurfaceUI(t *testing.T) {
	for _, want := range []string{
		// /status consumption + extraction of the routing-relevant branches.
		`function fetchRouteStatus() {`,
		`function rtStatusExtract(st) {`,
		`st.routing`,
		`st.catalog_native`,
		`st.overlay`,
		`st.sync`,
		`st.sync.last_error`,
		`st.overlay.last_persist_error`,
		// The status fetch rides the routing poll — never its own faster loop.
		`fetchRouting(true);
  fetchRouteStatus();`,
		// Derivation + rendering entry point, included in the view signature
		// so a status change rebuilds and an unchanged poll does not.
		`function rtSyncSurface(rt, aliases) {`,
		`sts: hub.rtStatus`,
		`rtIndependentOn`,
		// Native-catalog cold-start classification.
		`function rtNativeWait(tgt) {`,
		`function rtNativeKeyOf(tgt) {`,
		`"empty-no-credential"`,
		`"unsupported-callback"`,
		`"error-timeout"`,
		`"error-rpc"`,
		`"fetching"`,
		// The record conflict/pending reasons the banners key on.
		`reason === "save_failed"`,
		`reason === "auth_dir_unknown"`,
		`reason === "secret_unbound"`,
		`rec.state === "conflict"`,
		// Cold-start card note + wait-differentiated missing chip.
		`rt-metawait`,
		`rt.sync.metaWait`,
		`rt-lvl-wait`,
		`rt.sync.chipWait`,
	} {
		if !strings.Contains(jsAsset, want) {
			t.Fatalf("app.js missing sync-surface marker %q", want)
		}
	}
	// The independent-off guidance must be a manual-config hint — the flag
	// string may only appear inside i18n copy, never in executable code
	// (no UI affordance flips routing.independent: contract forbids it).
	for _, bad := range []string{
		`independent: true })`,
		`independent: true})`,
		`body.independent`,
		`"independent"`,
	} {
		if strings.Contains(jsAsset, bad) {
			t.Fatalf("app.js appears to mutate routing.independent from the UI: %q", bad)
		}
	}
	for _, key := range []string{
		`"rt.sync.step.saved": "`,
		`"rt.sync.step.syncing": "`,
		`"rt.sync.step.published": "`,
		`"rt.sync.step.ready": "`,
		`"rt.sync.banner.conflict": "`,
		`"rt.sync.banner.authDirBody": "`,
		`"rt.sync.banner.secretUnboundBody": "`,
		`"rt.sync.banner.saveFailedBody": "`,
		`"rt.sync.banner.persistUnconfirmedBody": "`,
		`"rt.sync.banner.independentOffBody": "`,
		`"rt.sync.metaWait": "`,
		`"rt.sync.metaWaitErr": "`,
		`"rt.sync.chipWait": "`,
		`"rt.sync.catalog.empty-no-credential": "`,
	} {
		if !strings.Contains(jsAsset, key) {
			t.Fatalf("app.js missing i18n key %q", key)
		}
	}
	// EN/VI parity for the new keys: the vi block must carry every one.
	vi := jsAsset[strings.Index(jsAsset, "vi: {"):]
	for _, key := range []string{
		`"rt.sync.step.saved": "`,
		`"rt.sync.step.ready": "`,
		`"rt.sync.banner.conflict": "`,
		`"rt.sync.banner.authDirBody": "`,
		`"rt.sync.banner.independentOffBody": "`,
		`"rt.sync.metaWait": "`,
		`"rt.sync.catalog.empty-no-credential": "`,
	} {
		if !strings.Contains(vi, key) {
			t.Fatalf("vi locale missing %q", key)
		}
	}
	for _, want := range []string{
		".rt-sync", ".rt-sync-cell", ".rt-sync-dot", ".rt-sync-warn",
		".rt-note", ".rt-note-info", ".rt-note-warn", ".rt-metawait",
		".rt-lvl-wait",
	} {
		if !strings.Contains(cssAsset, want) {
			t.Fatalf("app.css missing sync-surface style %q", want)
		}
	}
}

// TestMenuClampAndFocus guards the overflow-menu reliability fixes (P04
// browser lane): the open path must never scroll (focus-induced scroll hit
// the capture scroll-close listener and flaked the menu shut), the vertical
// position must clamp inside the viewport even when neither below nor above
// the anchor fits, and pointer/scroll/resize closes must not steal focus
// back to the anchor.
func TestMenuClampAndFocus(t *testing.T) {
	for _, want := range []string{
		// preventScroll focus helper used on both the first item and the
		// anchor refocus path.
		`function focusNoScroll(node) {`,
		`node.focus({ preventScroll: true })`,
		`focusNoScroll(m.querySelector(".menu-item"))`,
		`if (refocus) focusNoScroll(menuAnchor)`,
		// closeMenu takes an opts object; pointer-outside, scroll and resize
		// closes pass refocus:false so the user's scroll/click target wins.
		`function closeMenu(opts) {`,
		`closeMenu({ refocus: false })`,
		// Final bottom clamp after the flip — covers short viewports where
		// neither side of the anchor has room.
		`var maxY = window.innerHeight - mh - 8;`,
		`if (y > maxY) y = Math.max(chromeTop + 6, maxY);`,
		// In-flight completion race fix: poll completions defer their render
		// while a menu is open, and the close applies the deferred render.
		`if (hub.view === "routing" && !menuEl) renderRouting();`,
		`if (!fromRender && routingMenu && hub.view === "routing") renderRouting();`,
		`closeMenu({ fromRender: true })`,
	} {
		if !strings.Contains(jsAsset, want) {
			t.Fatalf("app.js missing menu fix marker %q", want)
		}
	}
	// The unguarded focus() calls on the menu paths must be gone: a plain
	// first.focus() re-introduces the scroll-close race.
	if strings.Contains(jsAsset, `var first = m.querySelector(".menu-item"); if (first) first.focus();`) {
		t.Fatal("menu open still uses plain focus() — scroll-close race")
	}
	if strings.Contains(jsAsset, `try { menuAnchor.focus(); } catch (e) {}`) {
		t.Fatal("closeMenu still refocuses without preventScroll")
	}
	// i18n copy for the native-catalog ambiguity must stay honest about the
	// empty state being a startup race OR a missing credential — it may not
	// flatly claim the credential is missing.
	vi := jsAsset[strings.Index(jsAsset, "vi: {"):]
	for _, key := range []string{
		`"rt.sync.metaWaitErr": "`,
		`"rt.sync.catalog.empty-no-credential": "`,
	} {
		if !strings.Contains(jsAsset, key) {
			t.Fatalf("app.js missing i18n key %q", key)
		}
		if !strings.Contains(vi, key) {
			t.Fatalf("vi locale missing %q", key)
		}
	}
}

// TestJSNoDuplicateTopLevelDecls guards against the sloppy-mode duplicate
// declaration trap that bit fmtNum: app.js once carried two top-level
// `function fmtNum` bodies — the later one silently won for every caller,
// so the models-tab compact format ("262k") rendered locale-formatted
// ("262,000") with no error anywhere. A second declaration of the same
// top-level name is also a hard SyntaxError under module/strict parsing.
// Scans column-0 declarations only; nested redeclarations inside function
// bodies are legal and out of scope.
func TestJSNoDuplicateTopLevelDecls(t *testing.T) {
	decl := regexp.MustCompile(`(?m)^(?:function\s+|var\s+)([A-Za-z_$][A-Za-z0-9_$]*)`)
	seen := map[string]int{}
	for _, m := range decl.FindAllStringSubmatch(jsAsset, -1) {
		seen[m[1]]++
	}
	for name, n := range seen {
		if n > 1 {
			t.Fatalf("app.js declares top-level %q %d times — later decl silently wins in sloppy mode", name, n)
		}
	}
	// The two fmtNum formats must stay distinct: compact for the models
	// tab, locale-aware for stat tiles/quota/usage.
	if !strings.Contains(jsAsset, "function fmtNumCompact(") {
		t.Fatal("app.js missing compact formatter fmtNumCompact")
	}
	if strings.Count(jsAsset, "function fmtNum(") != 1 {
		t.Fatal("app.js must declare function fmtNum exactly once")
	}
}
