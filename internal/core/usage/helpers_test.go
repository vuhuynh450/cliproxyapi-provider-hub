package usage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// intp returns a pointer to v, for optional counters.
func intp(v int64) *int64 { return &v }

// testCounters builds complete reported counters with a canonical total.
func testCounters(in, out int64) Counters {
	total := in + out
	return Counters{
		Input:        intp(in),
		Output:       intp(out),
		Total:        &total,
		ReportedTot:  &total,
		Source:       SourceResponseBody,
		Completeness: CompletenessReported,
	}
}

// missingCounters is what the router stores when no usage was observed.
func missingCounters() Counters {
	return Counters{Source: SourceNone, Completeness: CompletenessMissing}
}

// openTestStore opens a store in a fresh temp dir and closes it on cleanup.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenStore(filepath.Join(t.TempDir(), "usage.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func mustStart(t *testing.T, st *Store, r Request) {
	t.Helper()
	if err := st.InsertRequestStart(context.Background(), r); err != nil {
		t.Fatalf("InsertRequestStart(%s): %v", r.RequestID, err)
	}
}

func mustAttempt(t *testing.T, st *Store, a Attempt) {
	t.Helper()
	if err := st.InsertAttempt(context.Background(), a); err != nil {
		t.Fatalf("InsertAttempt(%s): %v", a.AttemptID, err)
	}
}

func mustFinish(t *testing.T, st *Store, r Request) {
	t.Helper()
	if err := st.UpsertRequestFinish(context.Background(), r); err != nil {
		t.Fatalf("UpsertRequestFinish(%s): %v", r.RequestID, err)
	}
}

// scenarioBase is the fixed reference instant for the A-D scenario.
var scenarioBase = time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)

// scenarioTimes exposes the request start times for range filters.
func scenarioTimes() (a, b, c, d time.Time) {
	return scenarioBase,
		scenarioBase.Add(time.Minute),
		scenarioBase.Add(2 * time.Minute),
		scenarioBase.Add(3 * time.Minute)
}

// seedScenario writes the plan's A-D scenarios:
//
//	A: single success with 100/20 tokens.
//	B: fallback with both attempts missing usage (quota then success).
//	C: fallback where both attempts report tokens.
//	D: cached+reasoning, canonical total must stay input+output.
func seedScenario(t *testing.T, st *Store) {
	t.Helper()
	a, b, c, d := scenarioTimes()

	// A — single successful attempt.
	mustStart(t, st, Request{
		RequestID: "req-a", VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		StartedAt: a, Status: RequestInProgress,
	})
	mustAttempt(t, st, Attempt{
		AttemptID: "req-a:0", RequestID: "req-a", Index: 0,
		VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		TargetModelID: "m1", TargetProvider: "provider-a", Reasoning: "low",
		StartedAt: a, CompletedAt: a.Add(100 * time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(100, 20),
	})
	mustFinish(t, st, Request{
		RequestID: "req-a", VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		StartedAt: a, CompletedAt: a.Add(100 * time.Millisecond), Status: RequestSuccess,
		AttemptCount: 1, SelectedTarget: "m1",
	})

	// B — fallback, no usage reported by either attempt.
	mustStart(t, st, Request{
		RequestID: "req-b", VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		StartedAt: b, Status: RequestInProgress,
	})
	mustAttempt(t, st, Attempt{
		AttemptID: "req-b:0", RequestID: "req-b", Index: 0,
		VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		TargetModelID: "m1", TargetProvider: "provider-a", Reasoning: "low",
		StartedAt: b, CompletedAt: b.Add(100 * time.Millisecond),
		Status: StatusFailed, ErrorCategory: ErrorQuota, ErrorStatus: 429,
		MayHaveConsumed: true, Counters: missingCounters(),
	})
	mustAttempt(t, st, Attempt{
		AttemptID: "req-b:1", RequestID: "req-b", Index: 1,
		VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		TargetModelID: "m2", TargetProvider: "provider-b", Reasoning: "low",
		StartedAt: b.Add(100 * time.Millisecond), CompletedAt: b.Add(300 * time.Millisecond),
		Status: StatusSuccess, Counters: missingCounters(),
	})
	mustFinish(t, st, Request{
		RequestID: "req-b", VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		StartedAt: b, CompletedAt: b.Add(300 * time.Millisecond), Status: RequestFailed,
		AttemptCount: 2, SkippedTargets: 1, SelectedTarget: "m2", FallbackReason: ErrorQuota,
	})

	// C — fallback where both attempts report usage.
	mustStart(t, st, Request{
		RequestID: "req-c", VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		StartedAt: c, Status: RequestInProgress,
	})
	mustAttempt(t, st, Attempt{
		AttemptID: "req-c:0", RequestID: "req-c", Index: 0,
		VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		TargetModelID: "m1", TargetProvider: "provider-a", Reasoning: "low",
		StartedAt: c, CompletedAt: c.Add(80 * time.Millisecond),
		Status: StatusFailed, ErrorCategory: ErrorTransient, ErrorStatus: 503,
		Counters: testCounters(100, 10),
	})
	mustAttempt(t, st, Attempt{
		AttemptID: "req-c:1", RequestID: "req-c", Index: 1,
		VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		TargetModelID: "m1", TargetProvider: "provider-a", Reasoning: "low",
		StartedAt: c.Add(80 * time.Millisecond), CompletedAt: c.Add(200 * time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(200, 20),
	})
	mustFinish(t, st, Request{
		RequestID: "req-c", VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding Auto",
		StartedAt: c, CompletedAt: c.Add(200 * time.Millisecond), Status: RequestSuccess,
		AttemptCount: 2, SelectedTarget: "m1", FallbackReason: ErrorTransient,
	})

	// D — cached + reasoning are subsets, never added to the total.
	dCounters := testCounters(1000, 500)
	dCounters.Cached = intp(300)
	dCounters.Reasoning = intp(200)
	mustStart(t, st, Request{
		RequestID: "req-d", VirtualModelID: "smart/vision", VirtualModelName: "Vision",
		StartedAt: d, Status: RequestInProgress,
	})
	mustAttempt(t, st, Attempt{
		AttemptID: "req-d:0", RequestID: "req-d", Index: 0,
		VirtualModelID: "smart/vision", VirtualModelName: "Vision",
		TargetModelID: "m3", TargetProvider: "provider-c", Reasoning: "high",
		StartedAt: d, CompletedAt: d.Add(60 * time.Millisecond),
		Status: StatusSuccess, Counters: dCounters,
	})
	mustFinish(t, st, Request{
		RequestID: "req-d", VirtualModelID: "smart/vision", VirtualModelName: "Vision",
		StartedAt: d, CompletedAt: d.Add(60 * time.Millisecond), Status: RequestSuccess,
		AttemptCount: 1, SelectedTarget: "m3",
	})
}

// waitFor polls cond until it is true or the timeout elapses.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// dbFileMissing reports that neither the database nor its WAL/SHM
// sidecars exist at path.
func dbFileMissing(path string) bool {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err == nil {
			return false
		} else if !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

// assertNoDBFiles asserts no database file exists under dir.
func assertNoDBFiles(t *testing.T, dir string) {
	t.Helper()
	if !dbFileMissing(filepath.Join(dir, dbFileName)) {
		t.Fatalf("unexpected database files in %s", dir)
	}
}

// assertAbsentFor asserts cond stays false for the whole window — the
// idle collector must not create the database.
func assertAbsentFor(t *testing.T, window time.Duration, path string) {
	t.Helper()
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		if !dbFileMissing(path) {
			t.Fatalf("database file appeared at %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
