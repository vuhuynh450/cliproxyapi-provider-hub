package usage

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// recordOneRequest drives a full request lifecycle through c and waits
// until it is persisted.
func recordOneRequest(t *testing.T, c *Collector, id string, at time.Time) {
	t.Helper()
	c.RequestStarted(Request{
		RequestID: id, VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: at, Status: RequestInProgress,
	})
	c.AttemptFinished(Attempt{
		AttemptID: id + ":0", RequestID: id, Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: at, CompletedAt: at.Add(50 * time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(10, 5),
	})
	c.RequestFinished(Request{
		RequestID: id, VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: at, CompletedAt: at.Add(50 * time.Millisecond),
		Status: RequestSuccess, AttemptCount: 1, SelectedTarget: "m1",
	})
	waitFor(t, 5*time.Second, "request persisted", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == 1 && sum.Totals.Attempts == 1
	})
}

// TestCollectorRestartReadsExistingDB is the host-restart scenario: the
// first read on a fresh collector must open the pre-existing database
// and return the old rows without any new write.
func TestCollectorRestartReadsExistingDB(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	opts := func() Options {
		return Options{Enabled: true, Dir: func() string { return dir }}
	}

	c1 := NewCollector(opts())
	recordOneRequest(t, c1, "r1", time.Now().Add(-time.Minute))
	c1.Shutdown(2 * time.Second)

	// Restart: reads see the old data immediately, before any write.
	c2 := newTestCollector(t, opts())
	sum, err := c2.Summary(Filter{})
	if err != nil {
		t.Fatalf("Summary after restart: %v", err)
	}
	if sum.Totals.Requests != 1 || sum.Totals.Attempts != 1 || sum.Totals.TotalTokens != 15 {
		t.Fatalf("summary after restart = %+v", sum.Totals)
	}
	page, err := c2.Requests(Filter{}, 10, "")
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("Requests after restart = %+v err=%v", page, err)
	}
	if rows, err := c2.VirtualModels(Filter{}); err != nil || len(rows) != 1 {
		t.Fatalf("VirtualModels after restart = %+v err=%v", rows, err)
	}
	if rows, err := c2.Models(Filter{}, false); err != nil || len(rows) != 1 {
		t.Fatalf("Models after restart = %+v err=%v", rows, err)
	}
	ts, err := c2.Timeseries(Filter{}, GranularityDay)
	if err != nil || len(ts.Buckets) == 0 {
		t.Fatalf("Timeseries after restart = %+v err=%v", ts, err)
	}

	// The read opened the same file once; data stays consistent after
	// a new write lands through the read-opened store.
	c2.RequestStarted(Request{
		RequestID: "r2", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: time.Now(), Status: RequestInProgress,
	})
	waitFor(t, 5*time.Second, "post-restart write", func() bool {
		s, err := c2.Summary(Filter{})
		return err == nil && s.Totals.Requests == 2
	})
}

// TestCollectorRestartStatusReportsSize: db_size_bytes must reflect the
// on-disk file before any read or write opens it.
func TestCollectorRestartStatusReportsSize(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	opts := func() Options {
		return Options{Enabled: true, Dir: func() string { return dir }}
	}
	c1 := NewCollector(opts())
	recordOneRequest(t, c1, "r1", time.Now().Add(-time.Minute))
	c1.Shutdown(2 * time.Second)
	want := sizeBytesFor(filepath.Join(dir, dbFileName))
	if want == 0 {
		t.Fatal("precondition: database file missing after shutdown")
	}

	c2 := newTestCollector(t, opts())
	st := c2.Status()
	if !st.Enabled || !st.Healthy || st.Error != "" {
		t.Fatalf("status after restart = %+v", st)
	}
	if st.DBSizeBytes != want {
		t.Fatalf("db_size_bytes = %d, want on-disk %d", st.DBSizeBytes, want)
	}
	// A read opens the file once and restores collecting_since from the
	// meta row rather than inventing a fresh worker-start instant.
	if _, err := c2.Summary(Filter{}); err != nil {
		t.Fatalf("summary after restart: %v", err)
	}
	if got, wantSince := c2.Status().CollectingSince, c1.Status().CollectingSince; got != wantSince {
		t.Fatalf("collecting_since = %q, want persisted %q", got, wantSince)
	}
}

// TestCollectorFreshDirReadsStayEmpty: reads on a directory with no
// database must return zeros and must never create the file.
func TestCollectorFreshDirReadsStayEmpty(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{Enabled: true, Dir: func() string { return dir }})

	sum, err := c.Summary(Filter{})
	if err != nil || sum.Totals.Requests != 0 {
		t.Fatalf("summary on empty dir = %+v err=%v", sum, err)
	}
	if ts, err := c.Timeseries(Filter{}, GranularityDay); err != nil || len(ts.Buckets) != 0 {
		t.Fatalf("timeseries on empty dir = %+v err=%v", ts, err)
	}
	if rows, err := c.VirtualModels(Filter{}); err != nil || len(rows) != 0 {
		t.Fatalf("virtuals on empty dir = %+v err=%v", rows, err)
	}
	if rows, err := c.Models(Filter{}, true); err != nil || len(rows) != 0 {
		t.Fatalf("models on empty dir = %+v err=%v", rows, err)
	}
	if page, err := c.Requests(Filter{}, 10, ""); err != nil || len(page.Rows) != 0 {
		t.Fatalf("requests on empty dir = %+v err=%v", page, err)
	}
	var buf bytes.Buffer
	if n, err := c.ExportCSV(ExportRequests, Filter{}, &buf); err != nil || n != 0 {
		t.Fatalf("export on empty dir n=%d err=%v", n, err)
	}
	if rows := parseCSV(t, buf.Bytes()); len(rows) != 1 {
		t.Fatalf("export on empty dir lines = %d, want header only", len(rows))
	}
	if c.store.Load() != nil {
		t.Fatal("read on empty dir opened a store")
	}
	assertNoDBFiles(t, dir)
}

// TestCollectorRestartExportCSV: an existing file exports its rows on
// the first read; no file keeps the header-only behavior.
func TestCollectorRestartExportCSV(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	opts := func() Options {
		return Options{Enabled: true, Dir: func() string { return dir }}
	}
	c1 := NewCollector(opts())
	recordOneRequest(t, c1, "r1", time.Now().Add(-time.Minute))
	c1.Shutdown(2 * time.Second)

	c2 := newTestCollector(t, opts())
	var buf bytes.Buffer
	n, err := c2.ExportCSV(ExportRequests, Filter{}, &buf)
	if err != nil {
		t.Fatalf("export after restart: %v", err)
	}
	if n != 1 {
		t.Fatalf("export rows = %d, want 1", n)
	}
	rows := parseCSV(t, buf.Bytes())
	if len(rows) != 2 || rows[1][1] != "r1" {
		t.Fatalf("export after restart = %v", rows)
	}
}

// TestCollectorConcurrentFirstReads: racing reads on a fresh collector
// over an existing file open it exactly once and all see the data.
func TestCollectorConcurrentFirstReads(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	opts := func() Options {
		return Options{Enabled: true, Dir: func() string { return dir }}
	}
	c1 := NewCollector(opts())
	recordOneRequest(t, c1, "r1", time.Now().Add(-time.Minute))
	c1.Shutdown(2 * time.Second)

	c2 := newTestCollector(t, opts())
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sum, err := c2.Summary(Filter{})
			if err != nil {
				errs <- err
				return
			}
			if sum.Totals.Requests != 1 {
				errs <- errors.New("summary missing pre-restart request")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if c2.store.Load() == nil {
		t.Fatal("concurrent reads left the store closed")
	}
}

// TestCollectorReadOpenError: an existing but unreadable database makes
// reads fail with a sanitized error and exports report ErrNotReady.
func TestCollectorReadOpenError(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	path := filepath.Join(dir, dbFileName)
	if err := os.WriteFile(path, []byte("this is not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestCollector(t, Options{Enabled: true, Dir: func() string { return dir }})

	if _, err := c.Summary(Filter{}); err == nil {
		t.Fatal("summary on corrupt database must error")
	}
	if _, err := c.Requests(Filter{}, 10, ""); err == nil {
		t.Fatal("requests on corrupt database must error")
	}
	var buf bytes.Buffer
	if _, err := c.ExportCSV(ExportRequests, Filter{}, &buf); !errors.Is(err, ErrNotReady) {
		t.Fatalf("export on corrupt database err = %v, want ErrNotReady", err)
	}
	if st := c.Status(); st.Healthy || st.Error == "" {
		t.Fatalf("status on corrupt database = %+v", st)
	}
	if c.store.Load() != nil {
		t.Fatal("failed open must not install a store")
	}
}

// TestCollectorDisabledDoesNotReadOpen: a disabled collector must not
// open an existing database file either.
func TestCollectorDisabledDoesNotReadOpen(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c1 := NewCollector(Options{Enabled: true, Dir: func() string { return dir }})
	recordOneRequest(t, c1, "r1", time.Now().Add(-time.Minute))
	c1.Shutdown(2 * time.Second)

	c2 := newTestCollector(t, Options{Enabled: false, Dir: func() string { return dir }})
	sum, err := c2.Summary(Filter{})
	if err != nil || sum.Totals.Requests != 0 {
		t.Fatalf("disabled summary = %+v err=%v", sum, err)
	}
	if c2.store.Load() != nil {
		t.Fatal("disabled collector opened a store")
	}
}
