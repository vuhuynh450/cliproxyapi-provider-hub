package management

import (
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
