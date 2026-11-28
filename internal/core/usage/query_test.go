package usage

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestSummaryScenarioNumbers(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	sum, err := st.Summary(context.Background(), Filter{})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	g := sum.Totals
	assert := func(name string, got, want int64) {
		t.Helper()
		if got != want {
			t.Fatalf("%s = %d, want %d", name, got, want)
		}
	}
	assert("input", g.InputTokens, 1400)
	assert("output", g.OutputTokens, 550)
	assert("cached", g.CachedTokens, 300)
	assert("cache_write", g.CacheWriteTokens, 0)
	assert("reasoning", g.ReasoningTokens, 200)
	assert("total", g.TotalTokens, 1950)
	assert("reported", g.ReportedTotal, 1950)
	assert("requests", g.Requests, 4)
	assert("attempts", g.Attempts, 6)
	assert("success", g.Success, 3)
	assert("failed", g.Failed, 1)
	assert("fallback", g.FallbackRequests, 2)
	assert("primary", g.PrimarySelections, 2)
	assert("skipped", g.SkippedTargets, 1)
	assert("missing", g.MissingUsage, 2)
	assert("avg duration", g.AvgDurationMS, 165)
	if sum.Coverage.AttemptsTotal != 6 || sum.Coverage.AttemptsWithUsage != 4 {
		t.Fatalf("coverage = %+v", sum.Coverage)
	}
	if math.Abs(sum.Coverage.Ratio-4.0/6.0) > 1e-6 {
		t.Fatalf("coverage ratio = %f", sum.Coverage.Ratio)
	}
}

func TestVirtualModelsTotals(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	rows, err := st.VirtualModels(context.Background(), Filter{})
	if err != nil {
		t.Fatalf("VirtualModels: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("virtual rows = %d, want 2", len(rows))
	}
	// Sorted by total tokens desc: vision (1500) before coding-auto (450).
	vision := rows[0]
	if vision.VirtualModelID != "smart/vision" || vision.TotalTokens != 1500 ||
		vision.InputTokens != 1000 || vision.OutputTokens != 500 ||
		vision.Attempts != 1 || vision.Requests != 1 || vision.MissingUsage != 0 {
		t.Fatalf("vision row = %+v", vision)
	}
	if len(vision.Targets) != 1 {
		t.Fatalf("vision targets = %+v", vision.Targets)
	}
	if vision.Targets[0].TargetModelID != "m3" || vision.Targets[0].Reasoning != "high" {
		t.Fatalf("vision target = %+v", vision.Targets[0])
	}

	coding := rows[1]
	if coding.VirtualModelID != "smart/coding-auto" || coding.TotalTokens != 450 ||
		coding.InputTokens != 400 || coding.OutputTokens != 50 ||
		coding.Attempts != 5 || coding.Requests != 3 || coding.MissingUsage != 2 {
		t.Fatalf("coding row = %+v", coding)
	}
	if len(coding.Targets) != 2 {
		t.Fatalf("coding targets = %+v", coding.Targets)
	}
	m1, m2 := coding.Targets[0], coding.Targets[1]
	if m1.TargetModelID != "m1" || m1.TargetProvider != "provider-a" ||
		m1.TotalTokens != 450 || m1.Attempts != 4 || m1.MissingUsage != 1 ||
		m1.Reasoning != "low" {
		t.Fatalf("m1 target = %+v", m1)
	}
	if math.Abs(m1.Share-1.0) > 1e-6 {
		t.Fatalf("m1 share = %f, want 1.0", m1.Share)
	}
	if m2.TargetModelID != "m2" || m2.TargetProvider != "provider-b" ||
		m2.TotalTokens != 0 || m2.Attempts != 1 || m2.MissingUsage != 1 || m2.Share != 0 {
		t.Fatalf("m2 target = %+v", m2)
	}
}

func TestModelsTotals(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)

	rows, err := st.Models(context.Background(), Filter{}, false)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("model rows = %d, want 3", len(rows))
	}
	byID := map[string]ModelRow{}
	for _, r := range rows {
		byID[r.TargetModelID+"/"+r.TargetProvider] = r
	}
	m1 := byID["m1/provider-a"]
	if m1.InputTokens != 400 || m1.OutputTokens != 50 || m1.TotalTokens != 450 ||
		m1.Attempts != 4 || m1.MissingUsage != 1 {
		t.Fatalf("m1 = %+v", m1)
	}
	m2 := byID["m2/provider-b"]
	if m2.TotalTokens != 0 || m2.Attempts != 1 || m2.MissingUsage != 1 {
		t.Fatalf("m2 = %+v", m2)
	}
	m3 := byID["m3/provider-c"]
	if m3.InputTokens != 1000 || m3.OutputTokens != 500 || m3.TotalTokens != 1500 ||
		m3.Attempts != 1 || m3.ReasoningTokens != 200 || m3.CachedTokens != 300 {
		t.Fatalf("m3 = %+v", m3)
	}
	if rows[0].TotalTokens != 1500 || rows[1].TotalTokens != 450 || rows[2].TotalTokens != 0 {
		t.Fatalf("model order not by total desc: %+v", rows)
	}
	if len(m1.Virtuals) != 0 {
		t.Fatalf("virtuals must be omitted when includeVirtuals=false: %+v", m1.Virtuals)
	}

	rows, err = st.Models(context.Background(), Filter{}, true)
	if err != nil {
		t.Fatalf("Models includeVirtuals: %v", err)
	}
	var found bool
	for _, r := range rows {
		if r.TargetModelID == "m1" {
			found = true
			if len(r.Virtuals) != 1 || r.Virtuals[0].VirtualModelID != "smart/coding-auto" ||
				r.Virtuals[0].TotalTokens != 450 || r.Virtuals[0].Attempts != 4 {
				t.Fatalf("m1 virtuals = %+v", r.Virtuals)
			}
		}
	}
	if !found {
		t.Fatal("m1 missing in virtuals listing")
	}
}

func TestRequestsPaginationCursor(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	ctx := context.Background()

	page1, err := st.Requests(ctx, Filter{}, 2, "")
	if err != nil {
		t.Fatalf("Requests page1: %v", err)
	}
	if len(page1.Rows) != 2 || page1.NextCursor == "" {
		t.Fatalf("page1 rows=%d cursor=%q", len(page1.Rows), page1.NextCursor)
	}
	if page1.Rows[0].RequestID != "req-d" || page1.Rows[1].RequestID != "req-c" {
		t.Fatalf("page1 order = %s,%s", page1.Rows[0].RequestID, page1.Rows[1].RequestID)
	}
	// Attempts attach in index order; req-c has 2 attempts (0 then 1).
	if len(page1.Rows[1].Attempts) != 2 ||
		page1.Rows[1].Attempts[0].Index != 0 ||
		page1.Rows[1].Attempts[1].Index != 1 {
		t.Fatalf("req-c attempts = %+v", page1.Rows[1].Attempts)
	}
	if page1.Rows[1].Attempts[0].TotalTokens == nil || *page1.Rows[1].Attempts[0].TotalTokens != 110 {
		t.Fatalf("req-c attempt0 total = %+v", page1.Rows[1].Attempts[0].TotalTokens)
	}

	page2, err := st.Requests(ctx, Filter{}, 2, page1.NextCursor)
	if err != nil {
		t.Fatalf("Requests page2: %v", err)
	}
	if len(page2.Rows) != 2 || page2.NextCursor != "" {
		t.Fatalf("page2 rows=%d cursor=%q, want final page", len(page2.Rows), page2.NextCursor)
	}
	if page2.Rows[0].RequestID != "req-b" || page2.Rows[1].RequestID != "req-a" {
		t.Fatalf("page2 order = %s,%s", page2.Rows[0].RequestID, page2.Rows[1].RequestID)
	}
	// req-b attempt rows carry missing usage: counters must be NULL.
	b0 := page2.Rows[0].Attempts[0]
	if b0.InputTokens != nil || b0.TotalTokens != nil || b0.Completeness != string(CompletenessMissing) {
		t.Fatalf("req-b attempt0 = %+v", b0)
	}
	if b0.ErrorCategory != ErrorQuota || b0.ErrorStatus != 429 || !b0.MayHaveConsumed {
		t.Fatalf("req-b attempt0 error fields = %+v", b0)
	}

	if _, err := st.Requests(ctx, Filter{}, 2, "!!!bad-cursor!!!"); err == nil {
		t.Fatal("invalid cursor must error")
	}
}

func TestRequestsFilterByTargetAndStatus(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	ctx := context.Background()

	page, err := st.Requests(ctx, Filter{TargetModel: "m2"}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 1 || page.Rows[0].RequestID != "req-b" {
		t.Fatalf("target filter rows = %+v", page.Rows)
	}

	page, err = st.Requests(ctx, Filter{Status: RequestFailed}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 1 || page.Rows[0].RequestID != "req-b" {
		t.Fatalf("status filter rows = %+v", page.Rows)
	}

	page, err = st.Requests(ctx, Filter{VirtualModel: "smart/coding-auto"}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 3 {
		t.Fatalf("virtual filter rows = %d, want 3", len(page.Rows))
	}
}

func TestTimeseriesScenario(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	ctx := context.Background()
	_, _, _, d := scenarioTimes()

	ts, err := st.Timeseries(ctx, Filter{From: scenarioBase.Add(-time.Hour), To: d.Add(time.Hour), Timezone: "UTC"}, GranularityHour)
	if err != nil {
		t.Fatalf("Timeseries: %v", err)
	}
	if ts.Granularity != GranularityHour {
		t.Fatalf("granularity = %q", ts.Granularity)
	}
	if len(ts.Buckets) != 3 {
		t.Fatalf("buckets = %+v", ts.Buckets)
	}
	for _, b := range ts.Buckets {
		if b.Bucket != "2026-01-15T10:00:00" {
			t.Fatalf("bucket label = %q", b.Bucket)
		}
	}
	// Order within the bucket is total desc: m3, m1, m2.
	if ts.Buckets[0].TargetModelID != "m3" || ts.Buckets[0].TotalTokens != 1500 {
		t.Fatalf("first bucket = %+v", ts.Buckets[0])
	}
	if ts.Buckets[1].TargetModelID != "m1" || ts.Buckets[1].TotalTokens != 450 {
		t.Fatalf("second bucket = %+v", ts.Buckets[1])
	}
	if ts.Buckets[2].TargetModelID != "m2" || ts.Buckets[2].TotalTokens != 0 {
		t.Fatalf("third bucket = %+v", ts.Buckets[2])
	}

	// Day granularity groups everything into one date bucket.
	ts, err = st.Timeseries(ctx, Filter{From: scenarioBase.Add(-time.Hour), To: d.Add(time.Hour), Timezone: "UTC"}, GranularityDay)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts.Buckets) != 3 || ts.Buckets[0].Bucket != "2026-01-15" {
		t.Fatalf("day buckets = %+v", ts.Buckets)
	}

	// Auto resolves the same range to hour (<=48h).
	ts, err = st.Timeseries(ctx, Filter{From: scenarioBase.Add(-time.Hour), To: d.Add(time.Hour)}, GranularityAuto)
	if err != nil {
		t.Fatal(err)
	}
	if ts.Granularity != GranularityHour || len(ts.Buckets) != 3 {
		t.Fatalf("auto = %+v", ts)
	}
}

func TestSummaryEmpty(t *testing.T) {
	st := openTestStore(t)
	sum, err := st.Summary(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Requests != 0 || sum.Totals.Attempts != 0 || sum.Coverage.Ratio != 0 {
		t.Fatalf("empty summary = %+v", sum)
	}
}
