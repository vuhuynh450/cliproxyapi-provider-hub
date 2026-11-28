package usage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreSchemaAndMigrationIdempotent(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := st.Migrate(ctx); err != nil {
			t.Fatalf("Migrate #%d: %v", i, err)
		}
	}
	var version int
	if err := st.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != schemaVersion {
		t.Fatalf("user_version = %d, want %d", version, schemaVersion)
	}
	for _, table := range []string{"usage_requests", "usage_attempts", "usage_meta"} {
		var name string
		err := st.db.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name)
		if err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}
	var journal string
	if err := st.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if journal != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journal)
	}
	info, err := os.Stat(st.Path())
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("db permissions = %#o, want 0600", perm)
	}
}

func TestStoreReopenPersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mustStart(t, st, Request{
		RequestID: "r1", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress,
	})
	mustAttempt(t, st, Attempt{
		AttemptID: "r1:0", RequestID: "r1", Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(10 * time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(10, 5),
	})
	mustFinish(t, st, Request{
		RequestID: "r1", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(10 * time.Millisecond),
		Status: RequestSuccess, AttemptCount: 1,
	})
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	st2, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	sum, err := st2.Summary(context.Background(), Filter{})
	if err != nil {
		t.Fatalf("Summary after reopen: %v", err)
	}
	if sum.Totals.Requests != 1 || sum.Totals.Attempts != 1 {
		t.Fatalf("after reopen requests=%d attempts=%d, want 1/1", sum.Totals.Requests, sum.Totals.Attempts)
	}
	if sum.Totals.InputTokens != 10 || sum.Totals.OutputTokens != 5 || sum.Totals.TotalTokens != 15 {
		t.Fatalf("after reopen tokens = %+v", sum.Totals)
	}
}

func TestStoreInsertAttemptIdempotent(t *testing.T) {
	st := openTestStore(t)
	a := Attempt{
		AttemptID: "r1:0", RequestID: "r1", Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Second),
		Status: StatusSuccess, Counters: testCounters(10, 5),
	}
	mustAttempt(t, st, a)
	mustAttempt(t, st, a)
	var count int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM usage_attempts`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("attempt rows = %d, want 1 (idempotent)", count)
	}
}

func TestStoreRequestStartFinish(t *testing.T) {
	st := openTestStore(t)
	r := Request{
		RequestID: "r1", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress, Stream: true,
	}
	mustStart(t, st, r)
	var status string
	var completed *int64
	var duration *int64
	if err := st.db.QueryRow(`SELECT status, completed_at, duration_ms FROM usage_requests WHERE request_id='r1'`).
		Scan(&status, &completed, &duration); err != nil {
		t.Fatalf("read started row: %v", err)
	}
	if status != RequestInProgress || completed != nil || duration != nil {
		t.Fatalf("started row status=%q completed=%v duration=%v", status, completed, duration)
	}

	// Duplicate start must not overwrite the snapshot.
	mustStart(t, st, Request{
		RequestID: "r1", VirtualModelID: "changed", VirtualModelName: "Changed",
		StartedAt: scenarioBase.Add(time.Hour), Status: RequestInProgress,
	})
	var virtual string
	if err := st.db.QueryRow(`SELECT virtual_model_id FROM usage_requests WHERE request_id='r1'`).Scan(&virtual); err != nil {
		t.Fatalf("read after duplicate start: %v", err)
	}
	if virtual != "smart/a" {
		t.Fatalf("duplicate start overwrote snapshot: %q", virtual)
	}

	mustFinish(t, st, Request{
		RequestID: "r1", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(250 * time.Millisecond),
		Status: RequestSuccess, AttemptCount: 2, SkippedTargets: 1,
		SelectedTarget: "m1", FallbackReason: ErrorQuota, Stream: true,
	})
	var stream int
	if err := st.db.QueryRow(`SELECT status, completed_at, duration_ms, stream, attempt_count, skipped_targets,
		selected_target, fallback_reason FROM usage_requests WHERE request_id='r1'`).
		Scan(&status, &completed, &duration, &stream, new(int), new(int), new(string), new(string)); err != nil {
		t.Fatalf("read finished row: %v", err)
	}
	if status != RequestSuccess {
		t.Fatalf("status = %q", status)
	}
	if completed == nil || *completed != scenarioBase.Add(250*time.Millisecond).UnixMilli() {
		t.Fatalf("completed_at = %v", completed)
	}
	if duration == nil || *duration != 250 {
		t.Fatalf("duration_ms = %v, want 250", duration)
	}
	if stream != 1 {
		t.Fatalf("stream = %d, want 1", stream)
	}
}

func TestStoreFinishWithoutStartUpserts(t *testing.T) {
	st := openTestStore(t)
	mustFinish(t, st, Request{
		RequestID: "orphan", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Second),
		Status: RequestFailed, AttemptCount: 1,
	})
	sum, err := st.Summary(context.Background(), Filter{})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if sum.Totals.Requests != 1 {
		t.Fatalf("requests = %d, want 1", sum.Totals.Requests)
	}
}

func TestStoreMarkInterrupted(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"a", "b"} {
		mustStart(t, st, Request{
			RequestID: id, VirtualModelID: "smart/a", VirtualModelName: "A",
			StartedAt: scenarioBase, Status: RequestInProgress,
		})
	}
	mustStart(t, st, Request{
		RequestID: "done", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestSuccess,
	})
	n, err := st.MarkInterrupted(ctx)
	if err != nil {
		t.Fatalf("MarkInterrupted: %v", err)
	}
	if n != 2 {
		t.Fatalf("interrupted rows = %d, want 2", n)
	}
	var interrupted, success int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM usage_requests WHERE status='interrupted'`).Scan(&interrupted); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM usage_requests WHERE status='success'`).Scan(&success); err != nil {
		t.Fatal(err)
	}
	if interrupted != 2 || success != 1 {
		t.Fatalf("interrupted=%d success=%d, want 2/1", interrupted, success)
	}
}

func TestStoreFilters(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	ctx := context.Background()
	a, b, _, d := scenarioTimes()

	cases := []struct {
		name string
		f    Filter
		want int64
	}{
		{"virtual", Filter{VirtualModel: "smart/vision"}, 1},
		{"target", Filter{TargetModel: "m2"}, 1},
		{"provider", Filter{Provider: "provider-c"}, 1},
		{"status", Filter{Status: RequestFailed}, 2},
		{"time range A", Filter{From: a, To: a.Add(30 * time.Second)}, 1},
		{"time range B", Filter{From: b, To: d.Add(time.Hour)}, 5},
		{"virtual name", Filter{VirtualModel: "Vision"}, 1},
	}
	for _, tc := range cases {
		sum, err := st.Summary(ctx, tc.f)
		if err != nil {
			t.Fatalf("%s: Summary: %v", tc.name, err)
		}
		if sum.Totals.Attempts != tc.want {
			t.Fatalf("%s: attempts = %d, want %d", tc.name, sum.Totals.Attempts, tc.want)
		}
	}
}

func TestStoreTimezoneBuckets(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	// 18:30 UTC is already the next day in +07:00.
	at := time.Date(2026, 1, 15, 18, 30, 0, 0, time.UTC)
	mustAttempt(t, st, Attempt{
		AttemptID: "tz:0", RequestID: "tz", Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: at, CompletedAt: at.Add(time.Second),
		Status: StatusSuccess, Counters: testCounters(10, 5),
	})
	from := at.Add(-12 * time.Hour)
	to := at.Add(12 * time.Hour)

	ts, err := st.Timeseries(ctx, Filter{From: from, To: to, Timezone: "Asia/Ho_Chi_Minh"}, GranularityHour)
	if err != nil {
		t.Fatalf("Timeseries hour: %v", err)
	}
	if len(ts.Buckets) != 1 || ts.Buckets[0].Bucket != "2026-01-16T01:00:00" {
		t.Fatalf("hour buckets = %+v, want 2026-01-16T01:00:00", ts.Buckets)
	}
	ts, err = st.Timeseries(ctx, Filter{From: from, To: to, Timezone: "Asia/Ho_Chi_Minh"}, GranularityDay)
	if err != nil {
		t.Fatalf("Timeseries day: %v", err)
	}
	if len(ts.Buckets) != 1 || ts.Buckets[0].Bucket != "2026-01-16" {
		t.Fatalf("day buckets = %+v, want 2026-01-16", ts.Buckets)
	}
	ts, err = st.Timeseries(ctx, Filter{From: from, To: to, Timezone: "UTC"}, GranularityHour)
	if err != nil {
		t.Fatalf("Timeseries utc: %v", err)
	}
	if len(ts.Buckets) != 1 || ts.Buckets[0].Bucket != "2026-01-15T18:00:00" {
		t.Fatalf("utc buckets = %+v, want 2026-01-15T18:00:00", ts.Buckets)
	}

	// Auto picks hour for a 24h range and day beyond 48h.
	ts, err = st.Timeseries(ctx, Filter{From: from, To: to}, GranularityAuto)
	if err != nil {
		t.Fatal(err)
	}
	if ts.Granularity != GranularityHour {
		t.Fatalf("auto granularity = %q, want hour", ts.Granularity)
	}
	ts, err = st.Timeseries(ctx, Filter{From: from, To: from.Add(72 * time.Hour)}, GranularityAuto)
	if err != nil {
		t.Fatal(err)
	}
	if ts.Granularity != GranularityDay {
		t.Fatalf("auto granularity = %q, want day", ts.Granularity)
	}
}

func TestStoreRetention(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-100 * 24 * time.Hour)
	fresh := now.Add(-10 * 24 * time.Hour)
	for i, at := range []time.Time{old, fresh} {
		id := []string{"old", "fresh"}[i]
		mustStart(t, st, Request{
			RequestID: id, VirtualModelID: "smart/a", VirtualModelName: "A",
			StartedAt: at, Status: RequestInProgress,
		})
		mustAttempt(t, st, Attempt{
			AttemptID: id + ":0", RequestID: id, Index: 0,
			VirtualModelID: "smart/a", VirtualModelName: "A",
			TargetModelID: "m1", TargetProvider: "p1",
			StartedAt: at, CompletedAt: at.Add(time.Second),
			Status: StatusSuccess, Counters: testCounters(10, 5),
		})
	}
	attempts, requests, err := st.Prune(ctx, 30)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if attempts != 1 || requests != 1 {
		t.Fatalf("pruned attempts=%d requests=%d, want 1/1", attempts, requests)
	}
	sum, err := st.Summary(ctx, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Requests != 1 || sum.Totals.Attempts != 1 {
		t.Fatalf("after prune requests=%d attempts=%d, want 1/1", sum.Totals.Requests, sum.Totals.Attempts)
	}
	if v, err := st.Meta(ctx, metaLastRetentionAt); err != nil || v == "" {
		t.Fatalf("last_retention_at = %q err=%v", v, err)
	}
}

func TestStoreMetaRoundtrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if v, err := st.Meta(ctx, "missing"); err != nil || v != "" {
		t.Fatalf("missing meta = %q err=%v", v, err)
	}
	if err := st.SetMeta(ctx, "k", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, "k", "v2"); err != nil {
		t.Fatal(err)
	}
	if v, err := st.Meta(ctx, "k"); err != nil || v != "v2" {
		t.Fatalf("meta = %q err=%v, want v2", v, err)
	}
}

func TestStoreOldestRetainedAtAndSize(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	ctx := context.Background()
	oldest, ok, err := st.OldestRetainedAt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !oldest.Equal(scenarioBase) {
		t.Fatalf("oldest = %v ok=%v, want %v", oldest, ok, scenarioBase)
	}
	size, err := st.SizeBytes()
	if err != nil {
		t.Fatal(err)
	}
	if size <= 0 {
		t.Fatalf("SizeBytes = %d, want > 0", size)
	}
}

func TestStoreOpenInvalidPath(t *testing.T) {
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(filepath.Join(blocker, "usage.db")); err == nil {
		t.Fatal("OpenStore under a regular file must fail")
	}
}

func TestStoreClampBounds(t *testing.T) {
	if got := clampRetention(0); got != DefaultRetentionDays {
		t.Fatalf("clampRetention(0) = %d", got)
	}
	if got := clampRetention(5000); got != 3650 {
		t.Fatalf("clampRetention(5000) = %d", got)
	}
	if got := clampRetention(7); got != 7 {
		t.Fatalf("clampRetention(7) = %d", got)
	}
	if got := clampQueueSize(0); got != DefaultQueueSize {
		t.Fatalf("clampQueueSize(0) = %d", got)
	}
	if got := clampQueueSize(10); got != minQueueSize {
		t.Fatalf("clampQueueSize(10) = %d", got)
	}
	if got := clampQueueSize(1 << 20); got != maxQueueSize {
		t.Fatalf("clampQueueSize(1<<20) = %d", got)
	}
}
