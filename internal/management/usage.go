package management

// Usage analytics read API. All routes are GET-only, share the same filter
// query (from/to/timezone/virtual_model/target_model/provider/status) and
// delegate to a UsageBackend implemented by internal/core. The backend owns
// SQL execution; this layer only validates input, bounds the window and
// renders JSON/CSV with the management conventions.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
)

const (
	usageRouteStatus        = "/usage/status"
	usageRouteSummary       = "/usage/summary"
	usageRouteTimeseries    = "/usage/timeseries"
	usageRouteVirtualModels = "/usage/virtual-models"
	usageRouteModels        = "/usage/models"
	usageRouteRequests      = "/usage/requests"
	usageRouteExport        = "/usage/export"
)

const (
	// usageMaxRange bounds a JSON query window (366 days).
	usageMaxRange = 366 * 24 * time.Hour
	// usageMaxExportRange bounds CSV exports (90 days).
	usageMaxExportRange = 90 * 24 * time.Hour
	// usageFutureSlack tolerates clock skew between browser and plugin.
	usageFutureSlack = 24 * time.Hour
	// usageDefaultRange is the window when from/to are absent (7 days).
	usageDefaultRange = 7 * 24 * time.Hour
	// usageDefaultLimit / usageMaxLimit bound request history pages.
	usageDefaultLimit = 50
	usageMaxLimit     = 200
	// usageMaxFilterLen bounds model/provider filter values (characters).
	usageMaxFilterLen = 200
)

// UsageBackend is the usage analytics read surface. *core.Service
// implements it; a backend without these methods yields a sanitized 500
// instead of a panic.
type UsageBackend interface {
	UsageStatus() usage.Status
	UsageSummary(usage.Filter) (usage.Summary, error)
	UsageTimeseries(usage.Filter, usage.Granularity) (usage.Timeseries, error)
	UsageVirtualModels(usage.Filter) ([]usage.VirtualRow, error)
	UsageModels(usage.Filter, bool) ([]usage.ModelRow, error)
	UsageRequests(usage.Filter, int, string) (usage.Page, error)
	UsageExport(string, usage.Filter, io.Writer) (int64, error)
}

// handleUsage dispatches one /usage/* GET request. The route suffix was
// matched by the management whitelist; unknown usage suffixes are 404.
func handleUsage(method, suffix string, query url.Values, b Backend) Response {
	if !isMethod(method, http.MethodGet) {
		return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET only"))
	}
	ub, ok := b.(UsageBackend)
	if !ok {
		// Never echo the backend type/value: generic errors are sanitized
		// by errResp to {"code":"internal"}.
		return errResp(Err(http.StatusInternalServerError, "internal", "internal error"))
	}

	switch suffix {
	case usageRouteStatus:
		return JSON(http.StatusOK, ub.UsageStatus())

	case usageRouteSummary:
		f, err := parseUsageFilter(query, false)
		if err != nil {
			return errResp(err)
		}
		sum, err := ub.UsageSummary(f)
		if err != nil {
			return errResp(usageBackendErr(err))
		}
		if sum.From == "" {
			sum.From = usageRFC(f.From)
		}
		if sum.To == "" {
			sum.To = usageRFC(f.To)
		}
		if sum.Timezone == "" {
			sum.Timezone = f.Timezone
		}
		return JSON(http.StatusOK, sum)

	case usageRouteTimeseries:
		f, err := parseUsageFilter(query, false)
		if err != nil {
			return errResp(err)
		}
		g, err := parseUsageGranularity(query)
		if err != nil {
			return errResp(err)
		}
		ts, err := ub.UsageTimeseries(f, g)
		if err != nil {
			return errResp(usageBackendErr(err))
		}
		if ts.From == "" {
			ts.From = usageRFC(f.From)
		}
		if ts.To == "" {
			ts.To = usageRFC(f.To)
		}
		if ts.Timezone == "" {
			ts.Timezone = f.Timezone
		}
		if ts.Granularity == "" {
			ts.Granularity = g
		}
		if ts.Buckets == nil {
			ts.Buckets = []usage.Bucket{}
		}
		return JSON(http.StatusOK, ts)

	case usageRouteVirtualModels:
		f, err := parseUsageFilter(query, false)
		if err != nil {
			return errResp(err)
		}
		rows, err := ub.UsageVirtualModels(f)
		if err != nil {
			return errResp(usageBackendErr(err))
		}
		if rows == nil {
			rows = []usage.VirtualRow{}
		}
		return JSON(http.StatusOK, usageRowsPayload(f, rows))

	case usageRouteModels:
		f, err := parseUsageFilter(query, false)
		if err != nil {
			return errResp(err)
		}
		include, err := usageBoolFlag(query.Get("virtuals"))
		if err != nil {
			return errResp(err)
		}
		rows, err := ub.UsageModels(f, include)
		if err != nil {
			return errResp(usageBackendErr(err))
		}
		if rows == nil {
			rows = []usage.ModelRow{}
		}
		return JSON(http.StatusOK, usageRowsPayload(f, rows))

	case usageRouteRequests:
		f, err := parseUsageFilter(query, false)
		if err != nil {
			return errResp(err)
		}
		limit, err := parseUsageLimit(query)
		if err != nil {
			return errResp(err)
		}
		cursor, err := parseUsageCursor(query)
		if err != nil {
			return errResp(err)
		}
		page, err := ub.UsageRequests(f, limit, cursor)
		if err != nil {
			return errResp(usageBackendErr(err))
		}
		if page.Rows == nil {
			page.Rows = []usage.RequestRow{}
		}
		return JSON(http.StatusOK, page)

	case usageRouteExport:
		return handleUsageExport(query, ub)
	}
	return errResp(Err(http.StatusNotFound, "unknown_route", "unknown usage route"))
}

// handleUsageExport streams a CSV download built by the backend. Headers are
// fixed here (never derived from user input) so the filename charset and the
// content type are safe.
func handleUsageExport(query url.Values, ub UsageBackend) Response {
	kind, err := parseUsageExport(query)
	if err != nil {
		return errResp(err)
	}
	f, err := parseUsageFilter(query, true)
	if err != nil {
		return errResp(err)
	}
	var buf bytes.Buffer
	if _, err := ub.UsageExport(kind, f, &buf); err != nil {
		if isExportTooLarge(err) {
			return errResp(Err(http.StatusBadRequest, "export_too_large", "export exceeds the 50000 row limit; narrow the date range"))
		}
		return errResp(usageBackendErr(err))
	}
	name := "provider-hub-usage-" + kind + "-" + time.Now().UTC().Format("2006-01-02") + ".csv"
	return Response{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type":           []string{"text/csv; charset=utf-8"},
			"Content-Disposition":    []string{`attachment; filename="` + name + `"`},
			"X-Content-Type-Options": []string{"nosniff"},
			"Cache-Control":          []string{"no-store"},
		},
		Body: buf.Bytes(),
	}
}

func usageRowsPayload(f usage.Filter, rows any) map[string]any {
	return map[string]any{
		"from":     usageRFC(f.From),
		"to":       usageRFC(f.To),
		"timezone": f.Timezone,
		"rows":     rows,
	}
}

// parseUsageFilter validates the shared filter and returns UTC instants.
// Date-only values are interpreted as 00:00 in the requested timezone.
func parseUsageFilter(q url.Values, export bool) (usage.Filter, error) {
	tz := strings.TrimSpace(q.Get("timezone"))
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return usage.Filter{}, usageBad("timezone", "timezone must be a valid IANA name")
	}

	now := time.Now().UTC()
	to := now
	if v := strings.TrimSpace(q.Get("to")); v != "" {
		to, err = parseUsageTime(v, loc)
		if err != nil {
			return usage.Filter{}, usageBad("to", "to must be RFC3339 or YYYY-MM-DD")
		}
	}
	from := to.Add(-usageDefaultRange)
	if v := strings.TrimSpace(q.Get("from")); v != "" {
		from, err = parseUsageTime(v, loc)
		if err != nil {
			return usage.Filter{}, usageBad("from", "from must be RFC3339 or YYYY-MM-DD")
		}
	}

	if !from.Before(to) {
		return usage.Filter{}, usageBad("range", "from must be before to")
	}
	if to.After(now.Add(usageFutureSlack)) {
		return usage.Filter{}, usageBad("range", "to must not be more than 1 day in the future")
	}
	max := usageMaxRange
	if export {
		max = usageMaxExportRange
	}
	if to.Sub(from) > max {
		if export {
			return usage.Filter{}, usageBad("range", "export range must be 90 days or less")
		}
		return usage.Filter{}, usageBad("range", "range must be 366 days or less")
	}

	f := usage.Filter{
		From:     from.UTC(),
		To:       to.UTC(),
		Timezone: tz,
	}
	if f.VirtualModel, err = usageDimension(q, "virtual_model"); err != nil {
		return usage.Filter{}, err
	}
	if f.TargetModel, err = usageDimension(q, "target_model"); err != nil {
		return usage.Filter{}, err
	}
	if f.Provider, err = usageDimension(q, "provider"); err != nil {
		return usage.Filter{}, err
	}
	status := strings.TrimSpace(q.Get("status"))
	if status != "" && !usageRequestStatus(status) {
		return usage.Filter{}, usageBad("status", "status must be success|failed|exhausted|interrupted")
	}
	f.Status = status
	return f, nil
}

func parseUsageTime(v string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", v, loc); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, usageBad("time", "invalid timestamp")
}

func parseUsageGranularity(q url.Values) (usage.Granularity, error) {
	switch strings.TrimSpace(q.Get("granularity")) {
	case "", string(usage.GranularityAuto):
		return usage.GranularityAuto, nil
	case string(usage.GranularityHour):
		return usage.GranularityHour, nil
	case string(usage.GranularityDay):
		return usage.GranularityDay, nil
	}
	return "", usageBad("granularity", "granularity must be auto|hour|day")
}

func parseUsageLimit(q url.Values) (int, error) {
	raw := strings.TrimSpace(q.Get("limit"))
	if raw == "" {
		return usageDefaultLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > usageMaxLimit {
		return 0, usageBad("limit", "limit must be an integer 1..200")
	}
	return n, nil
}

// parseUsageCursor only validates the opaque base64url encoding; the backend
// owns the decoded cursor format.
func parseUsageCursor(q url.Values) (string, error) {
	raw := strings.TrimSpace(q.Get("cursor"))
	if raw == "" {
		return "", nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(raw)
	}
	if err != nil || !usageCursorShapeOK(decoded) {
		return "", Err(http.StatusBadRequest, "bad_cursor", "cursor must be base64url")
	}
	return raw, nil
}

// usageCursorShapeOK pre-validates the opaque cursor so a malformed value
// fails as 400 here instead of a sanitized 500 from the backend decoder
// (which expects base64("<unix-ms>:<request-id>")).
func usageCursorShapeOK(decoded []byte) bool {
	if len(decoded) < 3 || len(decoded) > 128 {
		return false
	}
	i := 0
	for i < len(decoded) && decoded[i] >= '0' && decoded[i] <= '9' {
		i++
	}
	return i > 0 && i < len(decoded) && decoded[i] == ':' && len(decoded)-i > 1
}

func parseUsageExport(q url.Values) (string, error) {
	kind := strings.TrimSpace(q.Get("kind"))
	switch kind {
	case usage.ExportRequests, usage.ExportVirtual, usage.ExportModels:
	default:
		return "", usageBad("kind", "kind must be requests|virtual-models|models")
	}
	switch strings.ToLower(strings.TrimSpace(q.Get("format"))) {
	case "", "csv":
		return kind, nil
	}
	return "", usageBad("format", "format must be csv")
}

func usageDimension(q url.Values, name string) (string, error) {
	v := strings.TrimSpace(q.Get(name))
	if v == "" {
		return "", nil
	}
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > usageMaxFilterLen {
		return "", usageBad(name, name+" must be valid UTF-8 with at most 200 characters")
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", usageBad(name, name+" must not contain control characters")
		}
	}
	return v, nil
}

func usageBoolFlag(raw string) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, usageBad("virtuals", "virtuals must be a boolean")
	}
	return v, nil
}

func usageRequestStatus(v string) bool {
	switch v {
	case usage.RequestSuccess, usage.RequestFailed, usage.RequestExhausted, usage.RequestInterrupted:
		return true
	}
	return false
}

func usageRFC(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func usageBad(param, msg string) *Error {
	return Err(http.StatusBadRequest, "bad_"+param, msg)
}

// usageBackendErr maps backend errors to the wire. Structured management
// errors (including the core's usage_unavailable 503) pass through; anything
// else is sanitized by errResp.
func usageBackendErr(err error) error { return err }

// isExportTooLarge recognizes the backend's row-cap rejection. The usage
// package owns ErrExportTooLarge; the message match stays for defensive
// callers that hand us a different implementation.
func isExportTooLarge(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, usage.ErrExportTooLarge) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "export_too_large") ||
		strings.Contains(msg, "too large") ||
		strings.Contains(msg, "too many rows") ||
		strings.Contains(msg, "row limit") ||
		strings.Contains(msg, "50000")
}
