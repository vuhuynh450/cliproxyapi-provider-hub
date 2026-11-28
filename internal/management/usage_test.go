package management

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
)

func usageHandle(t *testing.T, method, path string, q url.Values, b Backend) Response {
	t.Helper()
	return Handle(context.Background(), method, "/v0/management"+path, q, nil, b)
}

func usageJSON(t *testing.T, resp Response) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(resp.Body, &got); err != nil {
		t.Fatalf("body is not JSON: %v (%.120s)", err, resp.Body)
	}
	return got
}

func usageErrorCode(t *testing.T, resp Response) string {
	t.Helper()
	got := usageJSON(t, resp)
	e, _ := got["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func usageHasCall(b *fakeBackend, want string) bool {
	for _, c := range b.calls {
		if c == want {
			return true
		}
	}
	return false
}

func TestUsageStatusRoute(t *testing.T) {
	b := newBackend()
	b.usageStatus = usage.Status{Enabled: true, Healthy: true, RetentionDays: 90, QueueDepth: 3}
	resp := usageHandle(t, http.MethodGet, UsageStatusPath, nil, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	got := usageJSON(t, resp)
	if got["enabled"] != true || got["healthy"] != true {
		t.Fatalf("status payload = %v", got)
	}
	if _, swallowed := got["plugin"]; swallowed {
		t.Fatal("GET /usage/status was swallowed by the generic /status route")
	}
	if !usageHasCall(b, "usage:status") {
		t.Fatalf("calls = %v", b.calls)
	}
}

func TestUsageStatusDisabled(t *testing.T) {
	resp := usageHandle(t, http.MethodGet, UsageStatusPath, nil, newBackend())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	got := usageJSON(t, resp)
	if got["enabled"] != false {
		t.Fatalf("disabled status = %v", got)
	}
}

func TestUsageSummaryDefaults(t *testing.T) {
	b := newBackend()
	b.usageSummary = usage.Summary{
		Totals:   usage.Totals{Requests: 7, Attempts: 9, TotalTokens: 1234},
		Coverage: usage.Coverage{AttemptsWithUsage: 8, AttemptsTotal: 9, Ratio: 0.888},
	}
	resp := usageHandle(t, http.MethodGet, UsageSummaryPath, nil, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	got := usageJSON(t, resp)
	if got["timezone"] != "UTC" {
		t.Fatalf("timezone = %v", got["timezone"])
	}
	fromStr, _ := got["from"].(string)
	toStr, _ := got["to"].(string)
	from, err := time.Parse(time.RFC3339, fromStr)
	if err != nil {
		t.Fatalf("from = %q: %v", fromStr, err)
	}
	to, err := time.Parse(time.RFC3339, toStr)
	if err != nil {
		t.Fatalf("to = %q: %v", toStr, err)
	}
	if d := to.Sub(from); d != 7*24*time.Hour {
		t.Fatalf("default window = %v, want 7d", d)
	}
	if time.Since(to) > time.Minute || to.Sub(time.Now().UTC()) > time.Minute {
		t.Fatalf("default to = %v is not now", to)
	}
	if !b.usageFilterSet || b.usageFilter.Timezone != "UTC" {
		t.Fatalf("filter = %+v set=%v", b.usageFilter, b.usageFilterSet)
	}
	if b.usageFilter.From.Equal(time.Time{}) || b.usageFilter.To.Equal(time.Time{}) {
		t.Fatalf("zero filter instants: %+v", b.usageFilter)
	}
}

func TestUsageSummaryFilterParsing(t *testing.T) {
	b := newBackend()
	q := url.Values{
		"from":          {"2026-01-01"},
		"to":            {"2026-01-08"},
		"timezone":      {"Asia/Ho_Chi_Minh"},
		"virtual_model": {" smart/coding-auto "},
		"target_model":  {" claude-sonnet "},
		"provider":      {"anthropic"},
		"status":        {"success"},
	}
	resp := usageHandle(t, http.MethodGet, UsageSummaryPath, q, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	// 2026-01-01 00:00 +07 == 2025-12-31 17:00 UTC.
	wantFrom := time.Date(2025, 12, 31, 17, 0, 0, 0, time.UTC)
	wantTo := time.Date(2026, 1, 7, 17, 0, 0, 0, time.UTC)
	f := b.usageFilter
	if !f.From.Equal(wantFrom) || !f.To.Equal(wantTo) {
		t.Fatalf("filter window = %v..%v, want %v..%v", f.From, f.To, wantFrom, wantTo)
	}
	if f.Timezone != "Asia/Ho_Chi_Minh" {
		t.Fatalf("timezone = %q", f.Timezone)
	}
	if f.VirtualModel != "smart/coding-auto" || f.TargetModel != "claude-sonnet" || f.Provider != "anthropic" {
		t.Fatalf("dimensions = %+v", f)
	}
	if f.Status != "success" {
		t.Fatalf("status = %q", f.Status)
	}
	got := usageJSON(t, resp)
	if got["from"] != wantFrom.Format(time.RFC3339) || got["to"] != wantTo.Format(time.RFC3339) {
		t.Fatalf("response window = %v..%v", got["from"], got["to"])
	}
}

func TestUsageTimeseries(t *testing.T) {
	b := newBackend()
	b.usageTimeseries = usage.Timeseries{
		Buckets: []usage.Bucket{
			{Bucket: "2026-01-01", TargetModelID: "m1", InputTokens: 3, OutputTokens: 4, TotalTokens: 7},
		},
	}
	resp := usageHandle(t, http.MethodGet, UsageTimeseriesPath, url.Values{"granularity": {"day"}}, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	got := usageJSON(t, resp)
	if got["granularity"] != "day" || got["timezone"] != "UTC" {
		t.Fatalf("timeseries = %v", got)
	}
	buckets, _ := got["buckets"].([]any)
	if len(buckets) != 1 {
		t.Fatalf("buckets = %v", got["buckets"])
	}
	if b.usageGranularity != usage.GranularityDay {
		t.Fatalf("granularity passed = %q", b.usageGranularity)
	}

	// Empty granularity defaults to auto and the response is an empty array.
	b2 := newBackend()
	resp = usageHandle(t, http.MethodGet, UsageTimeseriesPath, nil, b2)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	got = usageJSON(t, resp)
	if got["granularity"] != "auto" {
		t.Fatalf("default granularity = %v", got["granularity"])
	}
	if buckets, ok := got["buckets"].([]any); !ok || len(buckets) != 0 {
		t.Fatalf("empty buckets = %v", got["buckets"])
	}
}

func TestUsageVirtualModels(t *testing.T) {
	b := newBackend()
	b.usageVirtualRows = []usage.VirtualRow{
		{VirtualModelID: "smart/a", VirtualModelName: "A", TotalTokens: 10, Attempts: 2, Targets: []usage.TargetRow{{TargetModelID: "m1"}}},
	}
	resp := usageHandle(t, http.MethodGet, UsageVirtualModelsPath, url.Values{"provider": {"p"}}, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	got := usageJSON(t, resp)
	rows, _ := got["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("rows = %v", got["rows"])
	}
	if got["timezone"] != "UTC" || got["from"] == nil || got["to"] == nil {
		t.Fatalf("envelope = %v", got)
	}
	if !b.usageFilterSet || b.usageFilter.Provider != "p" {
		t.Fatalf("filter = %+v", b.usageFilter)
	}

	// Empty list must stay a JSON array, not null.
	resp = usageHandle(t, http.MethodGet, UsageVirtualModelsPath, nil, newBackend())
	got = usageJSON(t, resp)
	if rows, ok := got["rows"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("empty rows = %v", got["rows"])
	}
}

func TestUsageModels(t *testing.T) {
	b := newBackend()
	b.usageModelRows = []usage.ModelRow{
		{TargetModelID: "m1", TargetProvider: "p", TotalTokens: 10, Virtuals: []usage.ModelVirtual{{VirtualModelID: "smart/a"}}},
	}
	resp := usageHandle(t, http.MethodGet, UsageModelsPath, url.Values{"virtuals": {"true"}}, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	got := usageJSON(t, resp)
	if rows, _ := got["rows"].([]any); len(rows) != 1 {
		t.Fatalf("rows = %v", got["rows"])
	}
	if !b.usageIncludeVirt {
		t.Fatal("virtuals=true was not forwarded")
	}
}

func TestUsageRequests(t *testing.T) {
	b := newBackend()
	cursor := base64.RawURLEncoding.EncodeToString([]byte("1700000000000:abc"))
	b.usagePage = usage.Page{
		Rows: []usage.RequestRow{
			{RequestID: "r1", VirtualModelID: "smart/a", Attempts: []usage.AttemptRow{}},
		},
		NextCursor: cursor,
	}
	q := url.Values{"limit": {"25"}, "cursor": {cursor}}
	resp := usageHandle(t, http.MethodGet, UsageRequestsPath, q, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	got := usageJSON(t, resp)
	if rows, _ := got["rows"].([]any); len(rows) != 1 {
		t.Fatalf("rows = %v", got["rows"])
	}
	if got["next_cursor"] != cursor {
		t.Fatalf("next_cursor = %v", got["next_cursor"])
	}
	if b.usageLimit != 25 || b.usageCursor != cursor {
		t.Fatalf("limit/cursor = %d/%q", b.usageLimit, b.usageCursor)
	}

	// Defaults: limit 50, no cursor; empty page is [] not null.
	b2 := newBackend()
	resp = usageHandle(t, http.MethodGet, UsageRequestsPath, nil, b2)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if b2.usageLimit != 50 || b2.usageCursor != "" {
		t.Fatalf("defaults = %d/%q", b2.usageLimit, b2.usageCursor)
	}
	got = usageJSON(t, resp)
	if rows, ok := got["rows"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("empty page = %v", got["rows"])
	}
}

func TestUsageExportCSV(t *testing.T) {
	b := newBackend()
	b.usageCSV = []byte("\xef\xbb\xbftarget_model_id,total_tokens\r\n\"=cmd\",42\r\n")
	b.usageCSVRows = 1
	from := time.Now().UTC().Add(-10 * 24 * time.Hour).Format("2006-01-02")
	to := time.Now().UTC().Format("2006-01-02")
	q := url.Values{"kind": {"models"}, "format": {"csv"}, "from": {from}, "to": {to}}
	resp := usageHandle(t, http.MethodGet, UsageExportPath, q, b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	if ct := resp.Headers.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("content-type = %q", ct)
	}
	wantName := `attachment; filename="provider-hub-usage-models-` + time.Now().UTC().Format("2006-01-02") + `.csv"`
	if cd := resp.Headers.Get("Content-Disposition"); cd != wantName {
		t.Fatalf("content-disposition = %q, want %q", cd, wantName)
	}
	if v := resp.Headers.Get("X-Content-Type-Options"); v != "nosniff" {
		t.Fatalf("x-content-type-options = %q", v)
	}
	if v := resp.Headers.Get("Cache-Control"); v != "no-store" {
		t.Fatalf("cache-control = %q", v)
	}
	if string(resp.Body) != string(b.usageCSV) {
		t.Fatalf("body = %q, want %q", resp.Body, b.usageCSV)
	}
	if b.usageExportKind != "models" {
		t.Fatalf("export kind = %q", b.usageExportKind)
	}
}

func TestUsageExportTooLarge(t *testing.T) {
	b := newBackend()
	b.usageCSVErr = errors.New("export too large: 50001 rows")
	from := time.Now().UTC().Add(-10 * 24 * time.Hour).Format("2006-01-02")
	to := time.Now().UTC().Format("2006-01-02")
	resp := usageHandle(t, http.MethodGet, UsageExportPath,
		url.Values{"kind": {"requests"}, "from": {from}, "to": {to}}, b)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	if code := usageErrorCode(t, resp); code != "export_too_large" {
		t.Fatalf("code = %q", code)
	}
}

func TestUsageValidation(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(48 * time.Hour).Format(time.RFC3339)
	tooLongDim := strings.Repeat("a", 201)
	cases := []struct {
		name   string
		path   string
		q      url.Values
		status int
		code   string
	}{
		{"from after to", UsageSummaryPath, url.Values{"from": {"2026-01-02"}, "to": {"2026-01-01"}}, 400, "bad_range"},
		{"range over 366d", UsageSummaryPath, url.Values{"from": {"2020-01-01"}, "to": {"2026-01-01"}}, 400, "bad_range"},
		{"export over 90d", UsageExportPath, url.Values{"kind": {"models"}, "from": {now.Add(-100 * 24 * time.Hour).Format("2006-01-02")}, "to": {now.Format("2006-01-02")}}, 400, "bad_range"},
		{"bad timezone", UsageSummaryPath, url.Values{"timezone": {"Not/AZone"}}, 400, "bad_timezone"},
		{"bad from", UsageSummaryPath, url.Values{"from": {"yesterday"}}, 400, "bad_from"},
		{"bad to", UsageSummaryPath, url.Values{"to": {"tomorrow"}}, 400, "bad_to"},
		{"future to", UsageSummaryPath, url.Values{"to": {future}}, 400, "bad_range"},
		{"bad status", UsageSummaryPath, url.Values{"status": {"in_progress"}}, 400, "bad_status"},
		{"bad granularity", UsageTimeseriesPath, url.Values{"granularity": {"week"}}, 400, "bad_granularity"},
		{"limit zero", UsageRequestsPath, url.Values{"limit": {"0"}}, 400, "bad_limit"},
		{"limit too high", UsageRequestsPath, url.Values{"limit": {"201"}}, 400, "bad_limit"},
		{"limit not a number", UsageRequestsPath, url.Values{"limit": {"ten"}}, 400, "bad_limit"},
		{"bad cursor", UsageRequestsPath, url.Values{"cursor": {"!!!notbase64"}}, 400, "bad_cursor"},
		{"cursor wrong shape", UsageRequestsPath, url.Values{"cursor": {base64.RawURLEncoding.EncodeToString([]byte("junk"))}}, 400, "bad_cursor"},
		{"cursor empty id", UsageRequestsPath, url.Values{"cursor": {base64.RawURLEncoding.EncodeToString([]byte("1700:"))}}, 400, "bad_cursor"},
		{"bad kind", UsageExportPath, url.Values{"kind": {"bogus"}}, 400, "bad_kind"},
		{"bad format", UsageExportPath, url.Values{"kind": {"models"}, "format": {"json"}}, 400, "bad_format"},
		{"dimension too long", UsageSummaryPath, url.Values{"virtual_model": {tooLongDim}}, 400, "bad_virtual_model"},
		{"dimension control char", UsageSummaryPath, url.Values{"provider": {"a\nb"}}, 400, "bad_provider"},
		{"bad virtuals flag", UsageModelsPath, url.Values{"virtuals": {"maybe"}}, 400, "bad_virtuals"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := usageHandle(t, http.MethodGet, tc.path, tc.q, newBackend())
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d body=%.160s", resp.StatusCode, resp.Body)
			}
			if code := usageErrorCode(t, resp); code != tc.code {
				t.Fatalf("code = %q, want %q (body=%.160s)", code, tc.code, resp.Body)
			}
		})
	}
}

func TestUsageMethodNotAllowed(t *testing.T) {
	paths := []string{
		UsageStatusPath, UsageSummaryPath, UsageTimeseriesPath,
		UsageVirtualModelsPath, UsageModelsPath, UsageRequestsPath, UsageExportPath,
	}
	for _, path := range paths {
		resp := usageHandle(t, http.MethodPost, path, nil, newBackend())
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s: status = %d", path, resp.StatusCode)
		}
		if code := usageErrorCode(t, resp); code != "method_not_allowed" {
			t.Fatalf("%s: code = %q", path, code)
		}
	}
}

// bareUsageBackend satisfies Backend but not UsageBackend.
type bareUsageBackend struct{ Backend }

func TestUsageBackendMissing(t *testing.T) {
	resp := usageHandle(t, http.MethodGet, UsageSummaryPath, nil, &bareUsageBackend{})
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	if code := usageErrorCode(t, resp); code != "internal" {
		t.Fatalf("code = %q", code)
	}
	if strings.Contains(string(resp.Body), "bareUsageBackend") {
		t.Fatalf("error leaked backend details: %.160s", resp.Body)
	}
}

func TestUsageBackendUnavailable(t *testing.T) {
	b := newBackend()
	b.err = Err(http.StatusServiceUnavailable, "usage_unavailable", "usage analytics is not available")
	resp := usageHandle(t, http.MethodGet, UsageSummaryPath, nil, b)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	if code := usageErrorCode(t, resp); code != "usage_unavailable" {
		t.Fatalf("code = %q", code)
	}
}

func TestUsageBackendGenericErrorSanitized(t *testing.T) {
	b := newBackend()
	b.err = errors.New("sqlite: /secret/path/provider-hub.usage.db locked")
	resp := usageHandle(t, http.MethodGet, UsageVirtualModelsPath, nil, b)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if strings.Contains(string(resp.Body), "secret") || strings.Contains(string(resp.Body), "sqlite") {
		t.Fatalf("raw backend error leaked: %.160s", resp.Body)
	}
}

func TestUsageUnknownRoute(t *testing.T) {
	resp := usageHandle(t, http.MethodGet, "/usage/nope", nil, newBackend())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d body=%.120s", resp.StatusCode, resp.Body)
	}
	if code := usageErrorCode(t, resp); code != "unknown_route" {
		t.Fatalf("code = %q", code)
	}
}
