package usage

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
)

// exportRowCap bounds CSV exports; crossing it yields ErrExportTooLarge.
// It is a variable so tests can lower it without generating 50k rows.
var exportRowCap int64 = 50000

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// CSV headers are shared with the header-only export used when the
// database has not been created yet (open-on-first-write).
var (
	csvHeaderRequests = []string{
		"timestamp", "request_id", "attempt_id", "virtual_model", "actual_model",
		"provider", "reasoning", "input_tokens", "output_tokens", "cached_tokens",
		"cache_write_tokens", "reasoning_tokens", "total_tokens", "reported_total_tokens",
		"duration_ms", "status", "error_category", "error_status", "may_have_consumed",
		"usage_source", "usage_completeness",
	}
	csvHeaderVirtual = []string{
		"row_type", "virtual_model", "virtual_name", "target_model", "provider",
		"reasoning", "input_tokens", "output_tokens", "cached_tokens",
		"reasoning_tokens", "total_tokens", "requests", "attempts", "share",
		"missing_usage",
	}
	csvHeaderModels = []string{
		"target_model", "provider", "input_tokens", "output_tokens",
		"cached_tokens", "reasoning_tokens", "total_tokens", "attempts",
		"missing_usage",
	}
)

func csvHeader(kind string) ([]string, bool) {
	switch kind {
	case ExportRequests:
		return csvHeaderRequests, true
	case ExportVirtual:
		return csvHeaderVirtual, true
	case ExportModels:
		return csvHeaderModels, true
	}
	return nil, false
}

// writeCSVHeaderOnly writes the BOM and header for kind with zero data
// rows. It is the closed-store ExportCSV path so exporting before the
// first write yields a valid, empty CSV instead of creating a file.
func writeCSVHeaderOnly(kind string, w io.Writer) (int64, error) {
	header, ok := csvHeader(kind)
	if !ok {
		return 0, fmt.Errorf("usage: unknown export kind %q", kind)
	}
	if _, err := w.Write(utf8BOM); err != nil {
		return 0, fmt.Errorf("usage: write csv bom: %w", err)
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(header); err != nil {
		return 0, fmt.Errorf("usage: write csv header: %w", err)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return 0, fmt.Errorf("usage: write csv: %w", err)
	}
	return 0, nil
}

// ExportCSV implements Exporter for the management layer. Output is
// UTF-8 with a BOM and CRLF line endings; every text cell passes the
// formula-injection guard and no column can carry secrets (the schema
// stores none).
func (s *Store) ExportCSV(ctx context.Context, kind string, f Filter, w io.Writer) (int64, error) {
	if _, ok := csvHeader(kind); !ok {
		return 0, fmt.Errorf("usage: unknown export kind %q", kind)
	}
	if _, err := w.Write(utf8BOM); err != nil {
		return 0, fmt.Errorf("usage: write csv bom: %w", err)
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	var count int64
	var err error
	switch kind {
	case ExportRequests:
		count, err = s.exportRequests(ctx, f, cw)
	case ExportVirtual:
		count, err = s.exportVirtualModels(ctx, f, cw)
	case ExportModels:
		count, err = s.exportModels(ctx, f, cw)
	}
	if err != nil {
		return 0, err
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return 0, fmt.Errorf("usage: write csv: %w", err)
	}
	return count, nil
}

// exportRequests emits one row per attempt (requests without attempts
// have no token data and are not exported).
func (s *Store) exportRequests(ctx context.Context, f Filter, cw *csv.Writer) (int64, error) {
	if err := cw.Write(csvHeaderRequests); err != nil {
		return 0, fmt.Errorf("usage: write csv header: %w", err)
	}

	af := attemptFilter(f)
	aliases := aliasSet(f.VirtualAliases)
	args := append(append([]any{}, af.args...), exportRowCap+1)
	var count int64
	err := s.scanRows(ctx, `SELECT
			a.started_at, a.request_id, a.attempt_id, a.virtual_model_id,
			a.target_model_id, a.target_provider, a.reasoning,
			a.input_tokens, a.output_tokens, a.cached_input_tokens,
			a.cache_write_tokens, a.reasoning_tokens, a.total_tokens, a.reported_total_tokens,
			a.duration_ms, a.status, a.error_category, a.error_status,
			a.may_have_consumed, a.usage_source, a.usage_completeness
		FROM usage_attempts a`+af.where()+`
		ORDER BY a.started_at DESC, a.attempt_id DESC
		LIMIT ?`, args, func(rows *sql.Rows) error {
		var (
			started, duration, errorStatus, mayConsume           int64
			requestID, attemptID, virtual, model, provider       string
			reasoning, status, category, source, completeness    string
			in, out, cached, cacheWrite, reason, total, reported sql.NullInt64
		)
		if err := rows.Scan(&started, &requestID, &attemptID, &virtual, &model, &provider,
			&reasoning, &in, &out, &cached, &cacheWrite, &reason, &total, &reported,
			&duration, &status, &category, &errorStatus, &mayConsume, &source, &completeness); err != nil {
			return err
		}
		count++
		if count > exportRowCap {
			return ErrExportTooLarge
		}
		return cw.Write([]string{
			formatMillis(started), csvCell(requestID), csvCell(attemptID),
			csvCell(normalizeVirtualID(virtual, aliases)), csvCell(model), csvCell(provider),
			csvCell(reasoning), optInt(in), optInt(out), optInt(cached),
			optInt(cacheWrite), optInt(reason), optInt(total), optInt(reported),
			strconv.FormatInt(duration, 10), csvCell(status), csvCell(category),
			strconv.FormatInt(errorStatus, 10), boolWord(mayConsume != 0),
			csvCell(source), csvCell(completeness),
		})
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// exportVirtualModels writes one "virtual" summary row per virtual
// model followed by its "target" rows.
func (s *Store) exportVirtualModels(ctx context.Context, f Filter, cw *csv.Writer) (int64, error) {
	if err := cw.Write(csvHeaderVirtual); err != nil {
		return 0, fmt.Errorf("usage: write csv header: %w", err)
	}
	rows, err := s.VirtualModels(ctx, f)
	if err != nil {
		return 0, err
	}
	var count int64
	write := func(cells []string) error {
		count++
		if count > exportRowCap {
			return ErrExportTooLarge
		}
		return cw.Write(cells)
	}
	for i := range rows {
		v := &rows[i]
		if err := write([]string{
			"virtual", csvCell(v.VirtualModelID), csvCell(v.VirtualModelName), "", "", "",
			strconv.FormatInt(v.InputTokens, 10), strconv.FormatInt(v.OutputTokens, 10),
			strconv.FormatInt(v.CachedTokens, 10), strconv.FormatInt(v.ReasoningTokens, 10),
			strconv.FormatInt(v.TotalTokens, 10), strconv.FormatInt(v.Requests, 10),
			strconv.FormatInt(v.Attempts, 10), "1", strconv.FormatInt(v.MissingUsage, 10),
		}); err != nil {
			return 0, fmt.Errorf("usage: write csv row: %w", err)
		}
		for _, t := range v.Targets {
			if err := write([]string{
				"target", csvCell(v.VirtualModelID), csvCell(v.VirtualModelName),
				csvCell(t.TargetModelID),
				csvCell(t.TargetProvider), csvCell(t.Reasoning),
				strconv.FormatInt(t.InputTokens, 10), strconv.FormatInt(t.OutputTokens, 10),
				strconv.FormatInt(t.CachedTokens, 10), strconv.FormatInt(t.ReasoningTokens, 10),
				strconv.FormatInt(t.TotalTokens, 10), "", strconv.FormatInt(t.Attempts, 10),
				strconv.FormatFloat(t.Share, 'f', 4, 64), strconv.FormatInt(t.MissingUsage, 10),
			}); err != nil {
				return 0, fmt.Errorf("usage: write csv row: %w", err)
			}
		}
	}
	return count, nil
}

// exportModels writes one row per actual target model + provider.
func (s *Store) exportModels(ctx context.Context, f Filter, cw *csv.Writer) (int64, error) {
	if err := cw.Write(csvHeaderModels); err != nil {
		return 0, fmt.Errorf("usage: write csv header: %w", err)
	}
	rows, err := s.Models(ctx, f, false)
	if err != nil {
		return 0, err
	}
	var count int64
	for _, m := range rows {
		count++
		if count > exportRowCap {
			return 0, ErrExportTooLarge
		}
		if err := cw.Write([]string{
			csvCell(m.TargetModelID), csvCell(m.TargetProvider),
			strconv.FormatInt(m.InputTokens, 10), strconv.FormatInt(m.OutputTokens, 10),
			strconv.FormatInt(m.CachedTokens, 10), strconv.FormatInt(m.ReasoningTokens, 10),
			strconv.FormatInt(m.TotalTokens, 10), strconv.FormatInt(m.Attempts, 10),
			strconv.FormatInt(m.MissingUsage, 10),
		}); err != nil {
			return 0, fmt.Errorf("usage: write csv row: %w", err)
		}
	}
	return count, nil
}

// csvCell guards against spreadsheet formula injection: values whose
// first rune is = + - @, tab or CR are prefixed with an apostrophe.
func csvCell(v string) string {
	if v == "" {
		return ""
	}
	switch v[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + v
	}
	return v
}

func optInt(v sql.NullInt64) string {
	if !v.Valid {
		return ""
	}
	return strconv.FormatInt(v.Int64, 10)
}

func boolWord(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
