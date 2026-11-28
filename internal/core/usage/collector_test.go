package usage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fastIntervals shortens worker timers for the duration of a test.
func fastIntervals(t *testing.T) {
	t.Helper()
	flush, retry := queueFlushInterval, storeRetryInterval
	queueFlushInterval = 10 * time.Millisecond
	storeRetryInterval = 20 * time.Millisecond
	t.Cleanup(func() {
		queueFlushInterval = flush
		storeRetryInterval = retry
	})
}

func newTestCollector(t *testing.T, opts Options) *Collector {
	t.Helper()
	c := NewCollector(opts)
	t.Cleanup(func() { c.Shutdown(2 * time.Second) })
	return c
}

// waitStore waits until the collector has an open store. With
// open-on-first-write the caller must have enqueued a record first.
func waitStore(t *testing.T, c *Collector) *Store {
	t.Helper()
	var st *Store
	waitFor(t, 5*time.Second, "collector store", func() bool {
		st = c.store.Load()
		return st != nil
	})
	return st
}

// waitAttempts waits until the collector's store reports n attempts.
func waitAttempts(t *testing.T, c *Collector, n int64) {
	t.Helper()
	waitFor(t, 5*time.Second, "collector attempts", func() bool {
		st := c.store.Load()
		if st == nil {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		sum, err := st.Summary(ctx, Filter{})
		cancel()
		return err == nil && sum.Totals.Attempts == n
	})
}

func TestCollectorActiveLifecycle(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{
		Enabled: false,
		Dir:     func() string { return dir },
	})
	if c.Active() {
		t.Fatal("disabled collector reports Active")
	}
	st := c.Status()
	if st.Enabled || st.Healthy {
		t.Fatalf("disabled status = %+v", st)
	}
	sum, err := c.Summary(Filter{})
	if err != nil {
		t.Fatalf("Summary on disabled collector err = %v", err)
	}
	if sum.Totals.Requests != 0 || sum.Totals.Attempts != 0 {
		t.Fatalf("disabled summary = %+v", sum.Totals)
	}

	c.Update(Options{Enabled: true, Dir: func() string { return dir }, RetentionDays: 30, QueueSize: 2048})
	if !c.Active() {
		t.Fatal("enabled collector reports inactive")
	}
	// Idle-but-enabled is healthy even though no database exists yet.
	waitFor(t, 5*time.Second, "healthy status", func() bool { return c.Status().Healthy })
	st = c.Status()
	if !st.Enabled || st.DBSizeBytes != 0 || st.LastWriteAt != "" {
		t.Fatalf("idle status = %+v", st)
	}
	if st.CollectingSince == "" {
		t.Fatal("idle status missing collecting_since")
	}
	assertAbsentFor(t, 100*time.Millisecond, filepath.Join(dir, dbFileName))

	c.Update(Options{Enabled: false, Dir: func() string { return dir }})
	if c.Active() {
		t.Fatal("collector still active after disable")
	}
	assertNoDBFiles(t, dir)
}

// TestCollectorNoFileBeforeFirstWrite is the core open-on-first-write
// guarantee: an idle collector creates nothing, serves empty reads and
// header-only exports, then creates the file on the first record.
func TestCollectorNoFileBeforeFirstWrite(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	path := filepath.Join(dir, dbFileName)
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir:     func() string { return dir },
	})
	assertAbsentFor(t, 150*time.Millisecond, path)

	st := c.Status()
	if !st.Enabled || !st.Healthy {
		t.Fatalf("pre-write status = %+v, want enabled+healthy", st)
	}
	if st.DBSizeBytes != 0 || st.LastWriteAt != "" || st.Error != "" || st.QueueDepth != 0 {
		t.Fatalf("pre-write status fields = %+v", st)
	}
	if st.CollectingSince == "" {
		t.Fatal("pre-write status missing collecting_since")
	}

	sum, err := c.Summary(Filter{})
	if err != nil || sum.Totals.Requests != 0 || sum.Totals.Attempts != 0 {
		t.Fatalf("pre-write Summary = %+v err=%v", sum, err)
	}
	ts, err := c.Timeseries(Filter{}, GranularityAuto)
	if err != nil || len(ts.Buckets) != 0 {
		t.Fatalf("pre-write Timeseries = %+v err=%v", ts, err)
	}
	if rows, err := c.VirtualModels(Filter{}); err != nil || len(rows) != 0 {
		t.Fatalf("pre-write VirtualModels = %+v err=%v", rows, err)
	}
	if rows, err := c.Models(Filter{}, true); err != nil || len(rows) != 0 {
		t.Fatalf("pre-write Models = %+v err=%v", rows, err)
	}
	if page, err := c.Requests(Filter{}, 10, ""); err != nil || len(page.Rows) != 0 {
		t.Fatalf("pre-write Requests = %+v err=%v", page, err)
	}

	for _, kind := range []string{ExportRequests, ExportVirtual, ExportModels} {
		var buf bytes.Buffer
		n, err := c.ExportCSV(kind, Filter{}, &buf)
		if err != nil || n != 0 {
			t.Fatalf("pre-write export %s n=%d err=%v", kind, n, err)
		}
		rows := parseCSV(t, buf.Bytes())
		if len(rows) != 1 {
			t.Fatalf("pre-write export %s lines = %d, want header only", kind, len(rows))
		}
	}
	var buf bytes.Buffer
	if _, err := c.ExportCSV("bogus", Filter{}, &buf); err == nil {
		t.Fatal("unknown export kind must error before first write")
	}
	assertAbsentFor(t, 50*time.Millisecond, path)

	// First record: the database is created and the write lands.
	c.RequestStarted(Request{
		RequestID: "r1", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress,
	})
	waitStore(t, c)
	waitFor(t, 5*time.Second, "first write persisted", func() bool {
		s, err := c.Summary(Filter{})
		return err == nil && s.Totals.Requests == 1
	})
	if dbFileMissing(path) {
		t.Fatal("database was not created on first write")
	}
	waitFor(t, 5*time.Second, "db size reported", func() bool { return c.Status().DBSizeBytes > 0 })
}

// TestCollectorShutdownBeforeFirstWrite must not materialize the file.
func TestCollectorShutdownBeforeFirstWrite(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := NewCollector(Options{Enabled: true, Dir: func() string { return dir }})
	waitFor(t, 2*time.Second, "idle healthy", func() bool { return c.Status().Healthy })
	assertNoDBFiles(t, dir)
	c.Shutdown(2 * time.Second)
	assertNoDBFiles(t, dir)
}

func TestCollectorIngestAndShutdownFlush(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	path := filepath.Join(dir, dbFileName)
	c := newTestCollector(t, Options{
		Enabled:   true,
		Dir:       func() string { return dir },
		QueueSize: 2048,
	})
	r := Request{
		RequestID: "r1", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress,
	}
	c.RequestStarted(r)
	c.AttemptFinished(Attempt{
		AttemptID: "r1:0", RequestID: "r1", Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(50 * time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(10, 5),
	})
	fin := r
	fin.CompletedAt = scenarioBase.Add(50 * time.Millisecond)
	fin.Status = RequestSuccess
	fin.AttemptCount = 1
	c.RequestFinished(fin)

	waitAttempts(t, c, 1)
	waitFor(t, 5*time.Second, "request persisted", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == 1 && sum.Totals.TotalTokens == 15
	})
	if got := c.Status().QueueDepth; got != 0 {
		t.Fatalf("queue depth = %d after flush", got)
	}
	c.Shutdown(2 * time.Second)

	st, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st.Close()
	sum, err := st.Summary(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Requests != 1 || sum.Totals.Attempts != 1 || sum.Totals.TotalTokens != 15 {
		t.Fatalf("after shutdown = %+v", sum.Totals)
	}
	// Second shutdown must be a no-op, not a hang.
	c.Shutdown(time.Second)
}

func TestCollectorQueueFullIsNonBlocking(t *testing.T) {
	fastIntervals(t)
	c := newTestCollector(t, Options{
		Enabled:   true,
		Dir:       func() string { return "/dev/null/unavailable" },
		QueueSize: 1024,
	})
	// The path resolves, so an idle worker is healthy; the failure only
	// surfaces when the first record triggers the open attempt.
	if st := c.Status(); !st.Healthy || st.Error != "" {
		t.Fatalf("idle status = %+v", st)
	}

	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		for i := 0; i < 4096; i++ {
			c.AttemptFinished(Attempt{
				AttemptID: AttemptID("req", i), RequestID: "req", Index: i,
				TargetModelID: "m1", TargetProvider: "p1",
				StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Second),
				Status: StatusSuccess, Counters: missingCounters(),
			})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("recording blocked on a full queue")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("recording 4096 records took %v", elapsed)
	}
	waitFor(t, 5*time.Second, "store error", func() bool { return c.Status().Error != "" })
	if c.dropped.Load() == 0 {
		t.Fatal("expected dropped records after overflowing the queue")
	}
	if depth := c.Status().QueueDepth; depth > 1024 {
		t.Fatalf("queue depth = %d, cap 1024", depth)
	}
	if c.Status().Healthy {
		t.Fatal("collector with a failing DB must not report healthy")
	}
}

func TestCollectorUpdateQueueSizeKeepsRecords(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{
		Enabled:   true,
		Dir:       func() string { return dir },
		QueueSize: 2048,
	})
	assertNoDBFiles(t, dir)
	for i := 0; i < 50; i++ {
		c.RequestStarted(Request{
			RequestID: "r" + itoa(i), VirtualModelID: "smart/a", VirtualModelName: "A",
			StartedAt: scenarioBase.Add(time.Duration(i) * time.Millisecond), Status: RequestInProgress,
		})
	}
	c.Update(Options{Enabled: true, Dir: func() string { return dir }, QueueSize: 4096})
	waitFor(t, 5*time.Second, "all requests written", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == 50
	})
	if c.dropped.Load() != 0 {
		t.Fatalf("records dropped during queue resize: %d", c.dropped.Load())
	}
}

// TestCollectorQueueResizeBeforeFirstWrite forces the resize while the
// database is still closed: the drain must hand records to the new
// worker instead of dropping them.
func TestCollectorQueueResizeBeforeFirstWrite(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	var mu sync.Mutex
	resolved := ""
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir: func() string {
			mu.Lock()
			defer mu.Unlock()
			return resolved
		},
		QueueSize: 2048,
	})
	for i := 0; i < 50; i++ {
		c.RequestStarted(Request{
			RequestID: "q" + itoa(i), VirtualModelID: "smart/a", VirtualModelName: "A",
			StartedAt: scenarioBase.Add(time.Duration(i) * time.Millisecond), Status: RequestInProgress,
		})
	}
	c.Update(Options{Enabled: true, QueueSize: 4096,
		Dir: func() string {
			mu.Lock()
			defer mu.Unlock()
			return resolved
		}})
	mu.Lock()
	resolved = dir
	mu.Unlock()
	waitFor(t, 5*time.Second, "requests written after resize", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == 50
	})
	if c.dropped.Load() != 0 {
		t.Fatalf("records dropped during pre-open resize: %d", c.dropped.Load())
	}
}

func TestCollectorUpdateDBPath(t *testing.T) {
	fastIntervals(t)
	dir1, dir2 := t.TempDir(), t.TempDir()
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir:     func() string { return dir1 },
	})
	c.RequestStarted(Request{
		RequestID: "first", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress,
	})
	st1 := waitStore(t, c)
	if st1.Path() != filepath.Join(dir1, dbFileName) {
		t.Fatalf("initial path = %s", st1.Path())
	}
	waitFor(t, 5*time.Second, "first request in db1", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == 1
	})

	c.Update(Options{Enabled: true, DBPath: filepath.Join(dir2, "custom.db")})
	// A path change is applied lazily; the next write swaps the store.
	c.RequestStarted(Request{
		RequestID: "second", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase.Add(time.Minute), Status: RequestInProgress,
	})
	waitFor(t, 5*time.Second, "second request in db2", func() bool {
		st := c.store.Load()
		if st == nil || st.Path() != filepath.Join(dir2, "custom.db") {
			return false
		}
		sum, err := st.Summary(context.Background(), Filter{})
		return err == nil && sum.Totals.Requests == 1
	})
	c.Shutdown(2 * time.Second)

	check := func(path string, want int64) {
		st, err := OpenStore(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		defer st.Close()
		sum, err := st.Summary(context.Background(), Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if sum.Totals.Requests != want {
			t.Fatalf("%s requests = %d, want %d", path, sum.Totals.Requests, want)
		}
	}
	check(filepath.Join(dir1, dbFileName), 1)
	check(filepath.Join(dir2, "custom.db"), 1)
}

// TestCollectorUpdateDBPathBeforeFirstWrite changes the path while the
// database is still closed: only the new file may ever be created.
func TestCollectorUpdateDBPathBeforeFirstWrite(t *testing.T) {
	fastIntervals(t)
	dir1, dir2 := t.TempDir(), t.TempDir()
	newPath := filepath.Join(dir2, "custom.db")
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir:     func() string { return dir1 },
	})
	assertNoDBFiles(t, dir1)
	c.Update(Options{Enabled: true, DBPath: newPath})
	assertNoDBFiles(t, dir1)

	c.RequestStarted(Request{
		RequestID: "only", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress,
	})
	waitFor(t, 5*time.Second, "store at new path", func() bool {
		st := c.store.Load()
		return st != nil && st.Path() == newPath
	})
	waitFor(t, 5*time.Second, "request in new db", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == 1
	})
	c.Shutdown(2 * time.Second)
	assertNoDBFiles(t, dir1)
	if dbFileMissing(newPath) {
		t.Fatal("new path was never created")
	}
}

// TestCollectorDBPathChangeKeepsPendingRecords enqueues a burst while
// the directory is still unknown, switches the database, then resolves
// the directory: every record must land in the configured database.
func TestCollectorDBPathChangeKeepsPendingRecords(t *testing.T) {
	fastIntervals(t)
	dir1, dir2 := t.TempDir(), t.TempDir()
	newPath := filepath.Join(dir2, "custom.db")
	var mu sync.Mutex
	resolved := ""
	c := newTestCollector(t, Options{
		Enabled:   true,
		Dir:       func() string { mu.Lock(); defer mu.Unlock(); return resolved },
		QueueSize: 8192,
	})
	const total = 300
	for i := 0; i < total; i++ {
		c.AttemptFinished(Attempt{
			AttemptID: AttemptID("pending", i), RequestID: "pending", Index: i,
			VirtualModelID: "smart/a", VirtualModelName: "A",
			TargetModelID: "m1", TargetProvider: "p1",
			StartedAt:   scenarioBase.Add(time.Duration(i) * time.Millisecond),
			CompletedAt: scenarioBase.Add(time.Duration(i+1) * time.Millisecond),
			Status:      StatusSuccess, Counters: testCounters(1, 1),
		})
	}
	c.Update(Options{Enabled: true, DBPath: newPath, QueueSize: 8192,
		Dir: func() string { mu.Lock(); defer mu.Unlock(); return resolved }})
	mu.Lock()
	resolved = dir1
	mu.Unlock()
	waitFor(t, 10*time.Second, "pending records flushed", func() bool {
		st := c.store.Load()
		if st == nil || st.Path() != newPath {
			return false
		}
		sum, err := st.Summary(context.Background(), Filter{})
		return err == nil && sum.Totals.Attempts == total
	})
	c.Shutdown(2 * time.Second)
	assertNoDBFiles(t, dir1)

	st, err := OpenStore(newPath)
	if err != nil {
		t.Fatalf("open new path: %v", err)
	}
	defer st.Close()
	sum, err := st.Summary(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Attempts != total {
		t.Fatalf("attempts = %d, want %d (record loss)", sum.Totals.Attempts, total)
	}
}

// TestCollectorLazyDirRetry verifies the collector waits for an auth
// directory instead of erroring permanently.
func TestCollectorLazyDirRetry(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	var mu sync.Mutex
	resolved := ""
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir: func() string {
			mu.Lock()
			defer mu.Unlock()
			return resolved
		},
	})
	waitFor(t, 2*time.Second, "not-ready status", func() bool {
		st := c.Status()
		return !st.Healthy && st.Error == "usage: auth-dir not found"
	})
	c.AttemptFinished(Attempt{
		AttemptID: "late:0", RequestID: "late", Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(2, 3),
	})
	// Pending records alone must not invent a path.
	time.Sleep(50 * time.Millisecond)
	assertNoDBFiles(t, dir)

	mu.Lock()
	resolved = dir
	mu.Unlock()
	waitFor(t, 5*time.Second, "lazy open after dir appears", func() bool {
		st := c.store.Load()
		if st == nil {
			return false
		}
		sum, err := st.Summary(context.Background(), Filter{})
		return err == nil && sum.Totals.Attempts == 1
	})
}

// TestCollectorWriteErrorIsolation closes the store underneath the
// collector: batches must fail counted, not panic, and the worker must
// stay alive.
func TestCollectorWriteErrorIsolation(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir:     func() string { return dir },
	})
	c.AttemptFinished(Attempt{
		AttemptID: "seed:0", RequestID: "seed", Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(1, 1),
	})
	st := waitStore(t, c)
	waitAttempts(t, c, 1)
	if err := st.db.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		c.AttemptFinished(Attempt{
			AttemptID: AttemptID("broken", i), RequestID: "broken", Index: i,
			VirtualModelID: "smart/a", VirtualModelName: "A",
			TargetModelID: "m1", TargetProvider: "p1",
			StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Millisecond),
			Status: StatusSuccess, Counters: testCounters(1, 1),
		})
	}
	waitFor(t, 5*time.Second, "write errors counted", func() bool {
		return c.Status().WriteErrors > 0
	})
	if c.Active() != true {
		t.Fatal("collector stopped after write errors")
	}
	if c.Status().Healthy {
		t.Fatal("collector reports healthy after write failures")
	}
}

func TestCollectorDBErrorIsolationAndRecovery(t *testing.T) {
	fastIntervals(t)
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A path under a regular file can never host a database.
	bad := filepath.Join(blocker, "usage.db")
	goodPath := filepath.Join(t.TempDir(), "usage.db")
	c := newTestCollector(t, Options{
		Enabled: true,
		DBPath:  bad,
	})
	// Before any record the path resolves and the worker is healthy; a
	// closed store exports a header-only CSV.
	var buf bytes.Buffer
	if n, err := c.ExportCSV(ExportRequests, Filter{}, &buf); err != nil || n != 0 {
		t.Fatalf("pre-failure export n=%d err=%v", n, err)
	}

	// Recording triggers the open attempt, which fails.
	c.RequestStarted(Request{
		RequestID: "lost", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress,
	})
	waitFor(t, 2*time.Second, "db error", func() bool { return c.Status().Error != "" })
	if c.Status().Healthy {
		t.Fatal("unhealthy collector reports healthy")
	}
	buf.Reset()
	if _, err := c.ExportCSV(ExportRequests, Filter{}, &buf); !errors.Is(err, ErrNotReady) {
		t.Fatalf("export during open failure err = %v, want ErrNotReady", err)
	}

	c.Update(Options{Enabled: true, DBPath: goodPath})
	waitFor(t, 5*time.Second, "recovery", func() bool { return c.Status().Healthy })
	c.RequestStarted(Request{
		RequestID: "kept", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase.Add(time.Minute), Status: RequestInProgress,
	})
	waitFor(t, 5*time.Second, "record after recovery", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests >= 1
	})
}

func TestCollectorLogPanicIsolated(t *testing.T) {
	fastIntervals(t)
	c := newTestCollector(t, Options{
		Enabled:   true,
		Dir:       func() string { return "/dev/null/unavailable" },
		QueueSize: 1024,
		Logf:      func(string, string) { panic("logger boom") },
	})
	for i := 0; i < 2048; i++ {
		c.AttemptFinished(Attempt{AttemptID: AttemptID("r", i), RequestID: "r", Index: i})
	}
	waitFor(t, 2*time.Second, "store error", func() bool { return c.Status().Error != "" })
	if c.Active() != true {
		t.Fatal("collector died after logger panic")
	}
}

func TestCollectorConcurrentRecordNoLostUpdates(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{
		Enabled:   true,
		Dir:       func() string { return dir },
		QueueSize: 8192,
	})

	const workers = 50
	const perWorker = 10
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := "r-" + itoa(w) + "-" + itoa(i)
				started := scenarioBase.Add(time.Duration(w*perWorker+i) * time.Millisecond)
				c.RequestStarted(Request{
					RequestID: id, VirtualModelID: "smart/a", VirtualModelName: "A",
					StartedAt: started, Status: RequestInProgress,
				})
				c.AttemptFinished(Attempt{
					AttemptID: id + ":0", RequestID: id, Index: 0,
					VirtualModelID: "smart/a", VirtualModelName: "A",
					TargetModelID: "m1", TargetProvider: "p1",
					StartedAt: started, CompletedAt: started.Add(time.Millisecond),
					Status: StatusSuccess, Counters: testCounters(1, 1),
				})
				fin := Request{
					RequestID: id, VirtualModelID: "smart/a", VirtualModelName: "A",
					StartedAt: started, CompletedAt: started.Add(time.Millisecond),
					Status: RequestSuccess, AttemptCount: 1,
				}
				c.RequestFinished(fin)
			}
		}(w)
	}
	wg.Wait()
	want := int64(workers * perWorker)
	waitFor(t, 10*time.Second, "all concurrent records", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == want && sum.Totals.Attempts == want
	})
	sum, err := c.Summary(Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.InputTokens != want || sum.Totals.OutputTokens != want || sum.Totals.TotalTokens != 2*want {
		t.Fatalf("totals = %+v, want input/output %d and total %d", sum.Totals, want, 2*want)
	}
	if c.dropped.Load() != 0 {
		t.Fatalf("dropped = %d", c.dropped.Load())
	}
}

// TestCollectorRetentionDoesNotOpenDB: the 6h retention job must not
// materialize the database while no record exists.
func TestCollectorRetentionDoesNotOpenDB(t *testing.T) {
	fastIntervals(t)
	old := retentionInterval
	retentionInterval = 5 * time.Millisecond
	t.Cleanup(func() { retentionInterval = old })

	dir := t.TempDir()
	_ = newTestCollector(t, Options{Enabled: true, Dir: func() string { return dir }})
	assertAbsentFor(t, 150*time.Millisecond, filepath.Join(dir, dbFileName))
	assertNoDBFiles(t, dir)
}

// TestCollectorDisableBeforeFirstWrite: disabling while the directory is
// unknown must stop the worker without ever creating the file, and the
// bounded drain reports the unsaved records as dropped.
func TestCollectorDisableBeforeFirstWrite(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	var mu sync.Mutex
	resolved := ""
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir: func() string {
			mu.Lock()
			defer mu.Unlock()
			return resolved
		},
	})
	for i := 0; i < 10; i++ {
		c.AttemptFinished(Attempt{
			AttemptID: AttemptID("off", i), RequestID: "off", Index: i,
			VirtualModelID: "smart/a", VirtualModelName: "A",
			TargetModelID: "m1", TargetProvider: "p1",
			StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Millisecond),
			Status: StatusSuccess, Counters: testCounters(1, 1),
		})
	}
	c.Update(Options{Enabled: false, Dir: func() string {
		mu.Lock()
		defer mu.Unlock()
		return resolved
	}})
	if c.store.Load() != nil {
		t.Fatal("store opened despite disable before first write")
	}
	mu.Lock()
	resolved = dir
	mu.Unlock()
	assertAbsentFor(t, 100*time.Millisecond, filepath.Join(dir, dbFileName))
	if c.dropped.Load() != 10 {
		t.Fatalf("dropped = %d, want 10", c.dropped.Load())
	}
}

// TestCollectorShutdownWithoutPathDropsPending: shutdown drains pending
// records bounded but never opens a database, counting them dropped.
func TestCollectorShutdownWithoutPathDropsPending(t *testing.T) {
	fastIntervals(t)
	c := NewCollector(Options{Enabled: true, Dir: func() string { return "" }})
	for i := 0; i < 10; i++ {
		c.AttemptFinished(Attempt{
			AttemptID: AttemptID("shut", i), RequestID: "shut", Index: i,
			VirtualModelID: "smart/a", VirtualModelName: "A",
			TargetModelID: "m1", TargetProvider: "p1",
			StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Millisecond),
			Status: StatusSuccess, Counters: testCounters(1, 1),
		})
	}
	c.Shutdown(2 * time.Second)
	if c.store.Load() != nil {
		t.Fatal("shutdown opened a database")
	}
	if c.dropped.Load() != 10 {
		t.Fatalf("dropped = %d, want 10", c.dropped.Load())
	}
}

func TestCollectorStatusShape(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{
		Enabled:       true,
		Dir:           func() string { return dir },
		RetentionDays: 7,
	})
	waitFor(t, 5*time.Second, "idle healthy", func() bool { return c.Status().Healthy })
	waitFor(t, 5*time.Second, "collecting since", func() bool { return c.Status().CollectingSince != "" })
	st := c.Status()
	if st.RetentionDays != 7 {
		t.Fatalf("retention days = %d", st.RetentionDays)
	}
	if st.DBSizeBytes != 0 {
		t.Fatalf("idle db size = %d", st.DBSizeBytes)
	}
	if st.DroppedRecords != 0 || st.WriteErrors != 0 {
		t.Fatalf("status counters = %+v", st)
	}
	assertNoDBFiles(t, dir)

	// Only a real record creates the database.
	c.RequestStarted(Request{
		RequestID: "r1", VirtualModelID: "smart/a", VirtualModelName: "A",
		StartedAt: scenarioBase, Status: RequestInProgress,
	})
	waitStore(t, c)
	waitFor(t, 5*time.Second, "first write recorded", func() bool {
		st := c.Status()
		return st.DBSizeBytes > 0 && st.LastWriteAt != ""
	})
}
