package usage

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// sqlFilter accumulates parameterized WHERE clauses. Input is never
// concatenated into SQL; only fixed column fragments and placeholders.
type sqlFilter struct {
	clauses []string
	args    []any
}

func (f *sqlFilter) add(clause string, args ...any) {
	f.clauses = append(f.clauses, clause)
	f.args = append(f.args, args...)
}

func (f *sqlFilter) where() string {
	if f == nil || len(f.clauses) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(f.clauses, " AND ")
}

func dimension(v string) string { return strings.TrimSpace(v) }

// attemptFilter translates a Filter for a query whose FROM table is
// usage_attempts aliased "a". Status is a request-level outcome, so it
// is matched through the owning request row.
func attemptFilter(f Filter) *sqlFilter {
	sf := &sqlFilter{}
	if !f.From.IsZero() {
		sf.add("a.started_at >= ?", f.From.UnixMilli())
	}
	if !f.To.IsZero() {
		sf.add("a.started_at <= ?", f.To.UnixMilli())
	}
	if v := dimension(f.VirtualModel); v != "" {
		sf.addVirtualClause("a.virtual_model_id", "a.virtual_model_name", v, aliasSet(f.VirtualAliases))
	}
	if v := dimension(f.TargetModel); v != "" {
		sf.add("a.target_model_id = ?", v)
	}
	if v := dimension(f.Provider); v != "" {
		sf.add("a.target_provider = ?", v)
	}
	if v := dimension(f.Status); v != "" {
		sf.add("EXISTS (SELECT 1 FROM usage_requests rq WHERE rq.request_id = a.request_id AND rq.status = ?)", v)
	}
	return sf
}

// requestFilter translates a Filter for a query whose FROM table is
// usage_requests aliased "r". Target/provider dimensions require an
// attempt, matched through EXISTS.
func requestFilter(f Filter) *sqlFilter {
	sf := &sqlFilter{}
	if !f.From.IsZero() {
		sf.add("r.started_at >= ?", f.From.UnixMilli())
	}
	if !f.To.IsZero() {
		sf.add("r.started_at <= ?", f.To.UnixMilli())
	}
	if v := dimension(f.VirtualModel); v != "" {
		sf.addVirtualClause("r.virtual_model_id", "r.virtual_model_name", v, aliasSet(f.VirtualAliases))
	}
	if v := dimension(f.Status); v != "" {
		sf.add("r.status = ?", v)
	}
	if tm, p := dimension(f.TargetModel), dimension(f.Provider); tm != "" || p != "" {
		clause := "EXISTS (SELECT 1 FROM usage_attempts ax WHERE ax.request_id = r.request_id"
		var args []any
		if tm != "" {
			clause += " AND ax.target_model_id = ?"
			args = append(args, tm)
		}
		if p != "" {
			clause += " AND ax.target_provider = ?"
			args = append(args, p)
		}
		clause += ")"
		sf.add(clause, args...)
	}
	return sf
}

// Summary aggregates tokens from attempts and request counts from
// usage_requests, never mixing the two.
func (s *Store) Summary(ctx context.Context, f Filter) (Summary, error) {
	sum := Summary{
		From:     isoOrEmpty(f.From),
		To:       isoOrEmpty(f.To),
		Timezone: timezoneOrUTC(f.Timezone),
	}

	af := attemptFilter(f)
	var attempts, missing, withUsage int64
	err := s.db.QueryRowContext(ctx, `SELECT
			COALESCE(SUM(a.input_tokens), 0),
			COALESCE(SUM(a.output_tokens), 0),
			COALESCE(SUM(a.cached_input_tokens), 0),
			COALESCE(SUM(a.cache_write_tokens), 0),
			COALESCE(SUM(a.reasoning_tokens), 0),
			COALESCE(SUM(a.total_tokens), 0),
			COALESCE(SUM(a.reported_total_tokens), 0),
			COUNT(*),
			COALESCE(SUM(CASE WHEN a.usage_completeness = 'missing' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.input_tokens IS NOT NULL OR a.output_tokens IS NOT NULL
				OR a.total_tokens IS NOT NULL OR a.reported_total_tokens IS NOT NULL THEN 1 ELSE 0 END), 0)
		FROM usage_attempts a`+af.where(),
		af.args...).Scan(
		&sum.Totals.InputTokens,
		&sum.Totals.OutputTokens,
		&sum.Totals.CachedTokens,
		&sum.Totals.CacheWriteTokens,
		&sum.Totals.ReasoningTokens,
		&sum.Totals.TotalTokens,
		&sum.Totals.ReportedTotal,
		&attempts,
		&missing,
		&withUsage,
	)
	if err != nil {
		return Summary{}, fmt.Errorf("usage: summary attempts: %w", err)
	}
	sum.Totals.Attempts = attempts
	sum.Totals.MissingUsage = missing
	sum.Coverage.AttemptsTotal = attempts
	sum.Coverage.AttemptsWithUsage = withUsage
	if attempts > 0 {
		sum.Coverage.Ratio = float64(withUsage) / float64(attempts)
	}

	rf := requestFilter(f)
	var avgDuration float64
	var requests, fallback, skipped, success, failed int64
	err = s.db.QueryRowContext(ctx, `SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN r.attempt_count > 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN r.skipped_targets > 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN r.status = 'success' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN r.status IN ('failed', 'exhausted', 'interrupted') THEN 1 ELSE 0 END), 0),
			COALESCE(AVG(r.duration_ms), 0)
		FROM usage_requests r`+rf.where(),
		rf.args...).Scan(&requests, &fallback, &skipped, &success, &failed, &avgDuration)
	if err != nil {
		return Summary{}, fmt.Errorf("usage: summary requests: %w", err)
	}
	sum.Totals.Requests = requests
	sum.Totals.FallbackRequests = fallback
	sum.Totals.SkippedTargets = skipped
	sum.Totals.Success = success
	sum.Totals.Failed = failed
	sum.Totals.AvgDurationMS = int64(avgDuration)

	var primary int64
	paf := attemptFilter(f)
	paf.add("a.attempt_index = 0")
	paf.add("a.status = 'success'")
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT a.request_id)
		FROM usage_attempts a`+paf.where(), paf.args...).Scan(&primary)
	if err != nil {
		return Summary{}, fmt.Errorf("usage: summary primary selections: %w", err)
	}
	sum.Totals.PrimarySelections = primary

	return sum, nil
}

// Timeseries buckets attempts per target model in the filter's timezone.
// Granularity auto selects hour for ranges up to 48h, otherwise day.
func (s *Store) Timeseries(ctx context.Context, f Filter, g Granularity) (Timeseries, error) {
	tz := timezoneOrUTC(f.Timezone)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc, tz = time.UTC, "UTC"
	}
	resolved := resolveGranularity(f, g)
	at := f.From
	if at.IsZero() {
		at = f.To
	}
	if at.IsZero() {
		at = time.Now()
	}
	layout := "%Y-%m-%d"
	if resolved == GranularityHour {
		layout = "%Y-%m-%dT%H:00:00"
	}
	af := attemptFilter(f)
	query := `SELECT strftime('` + layout + `', a.started_at / 1000, 'unixepoch', ?) AS bucket,
			a.target_model_id,
			COALESCE(SUM(a.input_tokens), 0),
			COALESCE(SUM(a.output_tokens), 0),
			COALESCE(SUM(a.total_tokens), 0)
		FROM usage_attempts a` + af.where() + `
		GROUP BY bucket, a.target_model_id
		ORDER BY bucket ASC, SUM(a.total_tokens) DESC, a.target_model_id ASC`
	args := append([]any{tzModifier(loc, at)}, af.args...)

	ts := Timeseries{
		From:        isoOrEmpty(f.From),
		To:          isoOrEmpty(f.To),
		Timezone:    tz,
		Granularity: resolved,
	}
	err = s.scanRows(ctx, query, args, func(rows *sql.Rows) error {
		var b Bucket
		if err := rows.Scan(&b.Bucket, &b.TargetModelID, &b.InputTokens, &b.OutputTokens, &b.TotalTokens); err != nil {
			return err
		}
		ts.Buckets = append(ts.Buckets, b)
		return nil
	})
	if err != nil {
		return Timeseries{}, fmt.Errorf("usage: timeseries: %w", err)
	}
	return ts, nil
}

// VirtualModels returns one row per virtual model with its target
// breakdown. Attempt-level totals and request-level counts are queried
// separately and merged by canonical virtual model id: stored rows may
// carry the legacy "<inst>/smart/<alias>" id, which normalizes onto its
// configured alias before grouping (no double counting — attempts are
// summed once, only grouped differently).
func (s *Store) VirtualModels(ctx context.Context, f Filter) ([]VirtualRow, error) {
	af := attemptFilter(f)
	aliases := aliasSet(f.VirtualAliases)
	type targetKey struct{ model, provider string }
	rowsByVirtual := map[string]*VirtualRow{}
	targetsByVirtual := map[string]map[targetKey]*TargetRow{}
	order := []string{}

	err := s.scanRows(ctx, `SELECT
			a.virtual_model_id,
			MAX(a.virtual_model_name),
			a.target_model_id,
			a.target_provider,
			CASE WHEN COUNT(DISTINCT a.reasoning) > 1 THEN 'mixed' ELSE MAX(a.reasoning) END,
			COALESCE(SUM(a.input_tokens), 0),
			COALESCE(SUM(a.output_tokens), 0),
			COALESCE(SUM(a.cached_input_tokens), 0),
			COALESCE(SUM(a.reasoning_tokens), 0),
			COALESCE(SUM(a.total_tokens), 0),
			COUNT(*),
			COALESCE(SUM(CASE WHEN a.usage_completeness = 'missing' THEN 1 ELSE 0 END), 0)
		FROM usage_attempts a`+af.where()+`
		GROUP BY a.virtual_model_id, a.target_model_id, a.target_provider
		ORDER BY a.virtual_model_id ASC, SUM(a.total_tokens) DESC, a.target_model_id ASC`,
		af.args, func(rows *sql.Rows) error {
			var id, name, model, provider, reasoning string
			var in, out, cached, reason, total, count, missing int64
			if err := rows.Scan(&id, &name, &model, &provider, &reasoning,
				&in, &out, &cached, &reason, &total, &count, &missing); err != nil {
				return err
			}
			canon := normalizeVirtualID(id, aliases)
			vr := rowsByVirtual[canon]
			if vr == nil {
				vr = &VirtualRow{VirtualModelID: canon, VirtualModelName: name}
				rowsByVirtual[canon] = vr
				targetsByVirtual[canon] = map[targetKey]*TargetRow{}
				order = append(order, canon)
			}
			// Prefer the canonical row's display name (the legacy group
			// orders first alphabetically but carries an older label).
			if vr.VirtualModelName == "" || (id == canon && name != "") {
				vr.VirtualModelName = name
			}
			key := targetKey{model, provider}
			tr := targetsByVirtual[canon][key]
			if tr == nil {
				tr = &TargetRow{TargetModelID: model, TargetProvider: provider, Reasoning: reasoning}
				targetsByVirtual[canon][key] = tr
			} else if tr.Reasoning != reasoning {
				tr.Reasoning = "mixed"
			}
			tr.InputTokens += in
			tr.OutputTokens += out
			tr.CachedTokens += cached
			tr.ReasoningTokens += reason
			tr.TotalTokens += total
			tr.Attempts += count
			tr.MissingUsage += missing
			vr.InputTokens += in
			vr.OutputTokens += out
			vr.CachedTokens += cached
			vr.ReasoningTokens += reason
			vr.TotalTokens += total
			vr.Attempts += count
			vr.MissingUsage += missing
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("usage: virtual models: %w", err)
	}

	rf := requestFilter(f)
	err = s.scanRows(ctx, `SELECT r.virtual_model_id, MAX(r.virtual_model_name), COUNT(*)
		FROM usage_requests r`+rf.where()+`
		GROUP BY r.virtual_model_id`, rf.args, func(rows *sql.Rows) error {
		var id, name string
		var count int64
		if err := rows.Scan(&id, &name, &count); err != nil {
			return err
		}
		canon := normalizeVirtualID(id, aliases)
		vr := rowsByVirtual[canon]
		if vr == nil {
			vr = &VirtualRow{VirtualModelID: canon, VirtualModelName: name}
			rowsByVirtual[canon] = vr
			targetsByVirtual[canon] = map[targetKey]*TargetRow{}
			order = append(order, canon)
		}
		if vr.VirtualModelName == "" || (id == canon && name != "") {
			vr.VirtualModelName = name
		}
		vr.Requests += count
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("usage: virtual model requests: %w", err)
	}

	out := make([]VirtualRow, 0, len(order))
	for _, id := range order {
		vr := rowsByVirtual[id]
		targets := make([]TargetRow, 0, len(targetsByVirtual[id]))
		for _, tr := range targetsByVirtual[id] {
			if vr.TotalTokens > 0 {
				tr.Share = float64(tr.TotalTokens) / float64(vr.TotalTokens)
			}
			targets = append(targets, *tr)
		}
		sort.Slice(targets, func(i, j int) bool {
			if targets[i].TotalTokens != targets[j].TotalTokens {
				return targets[i].TotalTokens > targets[j].TotalTokens
			}
			if targets[i].TargetModelID != targets[j].TargetModelID {
				return targets[i].TargetModelID < targets[j].TargetModelID
			}
			return targets[i].TargetProvider < targets[j].TargetProvider
		})
		vr.Targets = targets
		out = append(out, *vr)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		if out[i].Attempts != out[j].Attempts {
			return out[i].Attempts > out[j].Attempts
		}
		return out[i].VirtualModelID < out[j].VirtualModelID
	})
	return out, nil
}

// Models aggregates attempts per actual target model + provider. With
// includeVirtuals, per-virtual shares are grouped by canonical virtual
// id, merging legacy ids onto their configured alias.
func (s *Store) Models(ctx context.Context, f Filter, includeVirtuals bool) ([]ModelRow, error) {
	af := attemptFilter(f)
	aliases := aliasSet(f.VirtualAliases)
	type modelKey struct{ model, provider string }
	rowsByModel := map[modelKey]*ModelRow{}
	order := []modelKey{}

	err := s.scanRows(ctx, `SELECT
			a.target_model_id,
			a.target_provider,
			COALESCE(SUM(a.input_tokens), 0),
			COALESCE(SUM(a.output_tokens), 0),
			COALESCE(SUM(a.cached_input_tokens), 0),
			COALESCE(SUM(a.reasoning_tokens), 0),
			COALESCE(SUM(a.total_tokens), 0),
			COUNT(*),
			COALESCE(SUM(CASE WHEN a.usage_completeness = 'missing' THEN 1 ELSE 0 END), 0)
		FROM usage_attempts a`+af.where()+`
		GROUP BY a.target_model_id, a.target_provider
		ORDER BY SUM(a.total_tokens) DESC, COUNT(*) DESC, a.target_model_id ASC`,
		af.args, func(rows *sql.Rows) error {
			var model, provider string
			var in, out, cached, reason, total, count, missing int64
			if err := rows.Scan(&model, &provider, &in, &out, &cached, &reason, &total, &count, &missing); err != nil {
				return err
			}
			key := modelKey{model, provider}
			rowsByModel[key] = &ModelRow{
				TargetModelID:   model,
				TargetProvider:  provider,
				InputTokens:     in,
				OutputTokens:    out,
				CachedTokens:    cached,
				ReasoningTokens: reason,
				TotalTokens:     total,
				Attempts:        count,
				MissingUsage:    missing,
			}
			order = append(order, key)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("usage: models: %w", err)
	}

	if includeVirtuals && len(order) > 0 {
		type virtualKey struct {
			model modelKey
			id    string
		}
		byModel := map[modelKey][]ModelVirtual{}
		merged := map[virtualKey]*ModelVirtual{}
		virtualOrder := []virtualKey{}
		err = s.scanRows(ctx, `SELECT
				a.target_model_id,
				a.target_provider,
				a.virtual_model_id,
				MAX(a.virtual_model_name),
				COALESCE(SUM(a.total_tokens), 0),
				COUNT(*)
			FROM usage_attempts a`+af.where()+`
			GROUP BY a.target_model_id, a.target_provider, a.virtual_model_id
			ORDER BY SUM(a.total_tokens) DESC, a.virtual_model_id ASC`,
			af.args, func(rows *sql.Rows) error {
				var model, provider, id, name string
				var total, count int64
				if err := rows.Scan(&model, &provider, &id, &name, &total, &count); err != nil {
					return err
				}
				mkey := modelKey{model, provider}
				canon := normalizeVirtualID(id, aliases)
				key := virtualKey{model: mkey, id: canon}
				mv := merged[key]
				if mv == nil {
					mv = &ModelVirtual{VirtualModelID: canon, VirtualModelName: name}
					merged[key] = mv
					virtualOrder = append(virtualOrder, key)
				}
				if mv.VirtualModelName == "" || (id == canon && name != "") {
					mv.VirtualModelName = name
				}
				mv.TotalTokens += total
				mv.Attempts += count
				return nil
			})
		if err != nil {
			return nil, fmt.Errorf("usage: model virtuals: %w", err)
		}
		for _, key := range virtualOrder {
			byModel[key.model] = append(byModel[key.model], *merged[key])
		}
		for key, list := range byModel {
			sort.SliceStable(list, func(i, j int) bool {
				if list[i].TotalTokens != list[j].TotalTokens {
					return list[i].TotalTokens > list[j].TotalTokens
				}
				return list[i].VirtualModelID < list[j].VirtualModelID
			})
			byModel[key] = list
		}
		for key, row := range rowsByModel {
			row.Virtuals = byModel[key]
		}
	}

	out := make([]ModelRow, 0, len(order))
	for _, key := range order {
		out = append(out, *rowsByModel[key])
	}
	return out, nil
}

// Requests returns one page of request history ordered newest first,
// with attempts attached. The cursor is opaque base64url("ts:id").
func (s *Store) Requests(ctx context.Context, f Filter, limit int, cursor string) (Page, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	rf := requestFilter(f)
	aliases := aliasSet(f.VirtualAliases)
	if cursor != "" {
		ms, id, err := decodeCursor(cursor)
		if err != nil {
			return Page{}, err
		}
		rf.add("(r.started_at < ? OR (r.started_at = ? AND r.request_id < ?))", ms, ms, id)
	}
	args := append(append([]any{}, rf.args...), limit+1)
	var page Page
	type rowPos struct {
		idx int
		ms  int64
		id  string
	}
	var ordered []rowPos
	err := s.scanRows(ctx, `SELECT
			r.request_id, r.virtual_model_id, r.virtual_model_name, r.started_at,
			r.duration_ms, r.status, r.stream, r.attempt_count, r.skipped_targets,
			r.selected_target, r.fallback_reason
		FROM usage_requests r`+rf.where()+`
		ORDER BY r.started_at DESC, r.request_id DESC
		LIMIT ?`, args, func(rows *sql.Rows) error {
		var (
			row      RequestRow
			started  int64
			duration sql.NullInt64
			stream   int
			selected sql.NullString
			fallback sql.NullString
		)
		if err := rows.Scan(&row.RequestID, &row.VirtualModelID, &row.VirtualModelName,
			&started, &duration, &row.Status, &stream, &row.AttemptCount, &row.SkippedTargets,
			&selected, &fallback); err != nil {
			return err
		}
		// The stored id keeps its legacy form; the API reports the
		// canonical "smart/<alias>" identity.
		row.VirtualModelID = normalizeVirtualID(row.VirtualModelID, aliases)
		row.StartedAt = formatMillis(started)
		if duration.Valid {
			row.DurationMS = duration.Int64
		}
		row.Stream = stream != 0
		row.SelectedTarget = selected.String
		row.FallbackReason = fallback.String
		page.Rows = append(page.Rows, row)
		ordered = append(ordered, rowPos{idx: len(page.Rows) - 1, ms: started, id: row.RequestID})
		return nil
	})
	if err != nil {
		return Page{}, fmt.Errorf("usage: requests: %w", err)
	}
	if len(page.Rows) > limit {
		page.Rows = page.Rows[:limit]
		last := ordered[limit-1]
		page.NextCursor = encodeCursor(last.ms, last.id)
	}

	if len(page.Rows) == 0 {
		return page, nil
	}
	ids := make([]any, 0, len(page.Rows))
	placeholders := make([]string, 0, len(page.Rows))
	rowIndex := make(map[string]int, len(page.Rows))
	for i := range page.Rows {
		ids = append(ids, page.Rows[i].RequestID)
		placeholders = append(placeholders, "?")
		rowIndex[page.Rows[i].RequestID] = i
	}
	query := `SELECT
			a.request_id, a.attempt_id, a.attempt_index, a.target_model_id, a.target_provider,
			a.reasoning, a.started_at, a.duration_ms, a.status, a.error_category, a.error_status,
			a.may_have_consumed, a.input_tokens, a.output_tokens, a.cached_input_tokens,
			a.cache_write_tokens, a.reasoning_tokens, a.total_tokens, a.reported_total_tokens,
			a.usage_source, a.usage_completeness
		FROM usage_attempts a
		WHERE a.request_id IN (` + strings.Join(placeholders, ",") + `)
		ORDER BY a.request_id ASC, a.attempt_index ASC`
	err = s.scanRows(ctx, query, ids, func(rows *sql.Rows) error {
		var (
			requestID, attemptID, model, provider, reasoning, status string
			category, source, completeness                           string
			attemptIndex                                             int
			started, duration                                        int64
			errorStatus, mayConsume                                  int
			in, out, cached, cacheWrite, reason, total, reported     sql.NullInt64
		)
		if err := rows.Scan(&requestID, &attemptID, &attemptIndex, &model, &provider,
			&reasoning, &started, &duration, &status, &category, &errorStatus,
			&mayConsume, &in, &out, &cached, &cacheWrite, &reason, &total, &reported,
			&source, &completeness); err != nil {
			return err
		}
		i, ok := rowIndex[requestID]
		if !ok {
			return nil
		}
		page.Rows[i].Attempts = append(page.Rows[i].Attempts, AttemptRow{
			AttemptID:        attemptID,
			Index:            attemptIndex,
			TargetModelID:    model,
			TargetProvider:   provider,
			Reasoning:        reasoning,
			StartedAt:        formatMillis(started),
			DurationMS:       duration,
			Status:           status,
			ErrorCategory:    category,
			ErrorStatus:      errorStatus,
			MayHaveConsumed:  mayConsume != 0,
			InputTokens:      nullInt64(in),
			OutputTokens:     nullInt64(out),
			CachedTokens:     nullInt64(cached),
			CacheWriteTokens: nullInt64(cacheWrite),
			ReasoningTokens:  nullInt64(reason),
			TotalTokens:      nullInt64(total),
			ReportedTotal:    nullInt64(reported),
			UsageSource:      source,
			Completeness:     completeness,
		})
		return nil
	})
	if err != nil {
		return Page{}, fmt.Errorf("usage: request attempts: %w", err)
	}
	return page, nil
}

// scanRows runs a query and hands every row to scan, closing rows before
// returning so the single pooled connection is free for the next query.
func (s *Store) scanRows(ctx context.Context, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func nullInt64(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func resolveGranularity(f Filter, g Granularity) Granularity {
	switch g {
	case GranularityHour, GranularityDay:
		return g
	}
	to := f.To
	if to.IsZero() {
		to = time.Now()
	}
	if f.From.IsZero() {
		return GranularityDay
	}
	if to.Sub(f.From) <= 48*time.Hour {
		return GranularityHour
	}
	return GranularityDay
}

// tzModifier renders the timezone offset at a reference instant as a
// SQLite date modifier ("+25200 seconds"). SQLite has no TZ database, so
// a DST transition inside the range shifts later buckets (documented).
func tzModifier(loc *time.Location, at time.Time) string {
	_, offset := at.In(loc).Zone()
	return fmt.Sprintf("%+d seconds", offset)
}

func timezoneOrUTC(tz string) string {
	if strings.TrimSpace(tz) == "" {
		return "UTC"
	}
	return tz
}

func isoOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func encodeCursor(ms int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(ms, 10) + ":" + id))
}

func decodeCursor(cursor string) (int64, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(cursor)
	}
	if err != nil {
		return 0, "", fmt.Errorf("invalid cursor")
	}
	parts := strings.SplitN(string(raw), ":", 2)
	if len(parts) != 2 || parts[1] == "" {
		return 0, "", fmt.Errorf("invalid cursor")
	}
	ms, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || ms < 0 {
		return 0, "", fmt.Errorf("invalid cursor")
	}
	return ms, parts[1], nil
}
