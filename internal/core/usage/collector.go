package usage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Options configures a Collector. Dir resolves the persistent directory
// (the host auth-dir) lazily; it may be empty before any credential
// exists, in which case the collector stays in a retrying, not-error
// state until a directory appears. DBPath overrides Dir when set.
type Options struct {
	// Enabled gates collection entirely. When false the collector is a
	// no-op that reports Enabled=false.
	Enabled bool
	// DBPath is an explicit database file path; empty uses
	// Dir()/provider-hub.usage.db.
	DBPath string
	// Dir resolves the persistent directory on demand (never nil).
	Dir func() string
	// RetentionDays bounds detailed rows; 0 applies the default.
	RetentionDays int
	// QueueSize bounds pending records; 0 applies the default.
	QueueSize int
	// Logf receives rate-limited diagnostics; nil logs nothing.
	Logf func(level, msg string)
}

// Defaults applied to Options zero values.
const (
	DefaultRetentionDays = 90
	DefaultQueueSize     = 8192
)

const (
	minRetentionDays = 1
	maxRetentionDays = 3650
	minQueueSize     = 1024
	maxQueueSize     = 65536

	queueBatchSize     = 256
	maxBatchRetries    = 5
	drainBound         = 2 * time.Second
	flushTimeout       = 2 * time.Second
	queryTimeout       = 10 * time.Second
	statusQueryTimeout = 2 * time.Second
)

// Tunables are variables so tests can shorten them; production values
// are the plan's (1s flush, 30s open retry, 6h retention).
var (
	queueFlushInterval = time.Second
	storeRetryInterval = 30 * time.Second
	retentionInterval  = 6 * time.Hour
)

// queueKind identifies the record a queueItem carries.
type queueKind uint8

const (
	queueRequestStart queueKind = iota
	queueRequestFinish
	queueAttempt
)

// queueItem is one pending write; records are immutable snapshots.
type queueItem struct {
	kind    queueKind
	request Request
	attempt Attempt
}

// chanBox wraps the pending-record channel in a pointer so the channel
// can be swapped atomically on a queue-size change.
type chanBox struct{ ch chan queueItem }

// workerState tracks one worker goroutine generation.
type workerState struct {
	cancel context.CancelFunc
	done   chan struct{}
	// leftover holds records the drain could not write; written before
	// done is closed, consumed by the caller (transplant or dropped).
	leftover []queueItem
}

// Collector is the singleton usage sink. It is safe for concurrent use
// and implements Observer, Querier and Exporter. All Observer calls are
// non-blocking; failure is isolated to the collector.
type Collector struct {
	mu           sync.Mutex // guards opts, closed, shutdownDone
	opts         Options
	closed       bool
	shutdownDone chan struct{}

	lifecycleMu sync.Mutex // serializes worker start/stop from Update/Shutdown
	openMu      sync.Mutex // serializes store open/swap/close

	ch     atomic.Pointer[chanBox]
	worker atomic.Pointer[workerState]
	store  atomic.Pointer[Store]

	dropped      atomic.Int64
	writeErrors  atomic.Int64
	lastWriteMs  atomic.Int64
	retentionRan atomic.Int64 // unix ms of last retention run
	openTried    atomic.Int64 // unix ms of last open attempt
	openFailed   atomic.Bool  // last open attempt failed (vs not opened yet)
	pathDirty    atomic.Bool  // configured DB path changed while open
	lastError    atomic.Value // string
	collectSince atomic.Value // string

	logMu  sync.Mutex // rate-limits Logf
	logAt  time.Time
	logKey string
}

// NewCollector builds a collector. The database is opened lazily (never
// on the request path); Dir errors only move the collector into retry.
func NewCollector(opts Options) *Collector {
	c := &Collector{opts: normalizeOptions(opts)}
	c.lastError.Store("")
	c.collectSince.Store("")
	c.ch.Store(&chanBox{ch: make(chan queueItem, clampQueueSize(c.opts.QueueSize))})
	if c.opts.Enabled {
		c.startWorker()
	}
	return c
}

func normalizeOptions(o Options) Options {
	o.RetentionDays = clampRetention(o.RetentionDays)
	o.QueueSize = clampQueueSize(o.QueueSize)
	if o.Dir == nil {
		o.Dir = func() string { return "" }
	}
	return o
}

func (c *Collector) currentOpts() Options {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts
}

// Update applies a new Options without losing pending records. Retention
// and logging changes apply live (the worker reads options per tick);
// a queue-size change swaps the channel and restarts the worker, while
// a DB-path change is picked up by the running worker's ensureStore.
func (c *Collector) Update(opts Options) {
	opts = normalizeOptions(opts)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	old := c.opts
	c.opts = opts
	c.mu.Unlock()

	// An explicit DB-path change supersedes the retry throttle and any
	// remembered open failure: the next pending record tries the new
	// path immediately.
	if old.DBPath != opts.DBPath {
		c.openTried.Store(0)
		c.openFailed.Store(false)
		c.pathDirty.Store(true)
	}

	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	ws := c.worker.Load()
	if ws == nil {
		if old.QueueSize != opts.QueueSize {
			oldBox := c.ch.Load()
			c.ch.Store(&chanBox{ch: make(chan queueItem, opts.QueueSize)})
			c.transplant(oldBox)
		}
		if opts.Enabled {
			c.startWorker()
		}
		return
	}
	if !opts.Enabled {
		c.stopWorker(ws, drainBound)
		c.dropped.Add(int64(len(ws.leftover)))
		ws.leftover = nil
		return
	}
	if old.QueueSize != opts.QueueSize {
		// Swap the channel first so new records never land in the
		// draining one; the old worker drains within its bound.
		oldBox := c.ch.Load()
		c.ch.Store(&chanBox{ch: make(chan queueItem, opts.QueueSize)})
		c.stopWorker(ws, drainBound)
		c.transplantPending(ws.leftover)
		ws.leftover = nil
		c.transplant(oldBox)
		c.startWorker()
	}
	// A DBPath change needs no restart: the worker resolves the wanted
	// path every tick and swaps the store underneath (no record loss).
}

// Shutdown flushes pending records bounded by d and stops the worker.
// The database is closed after the worker exits.
func (c *Collector) Shutdown(d time.Duration) {
	c.mu.Lock()
	if c.closed {
		done := c.shutdownDone
		c.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	c.closed = true
	c.shutdownDone = make(chan struct{})
	done := c.shutdownDone
	c.mu.Unlock()

	c.lifecycleMu.Lock()
	ws := c.worker.Load()
	c.lifecycleMu.Unlock()

	if ws != nil {
		c.stopWorker(ws, maxDuration(d, drainBound))
		c.dropped.Add(int64(len(ws.leftover)))
		ws.leftover = nil
	}

	c.openMu.Lock()
	st := c.store.Swap(nil)
	if st != nil {
		_ = st.Close()
	}
	c.openMu.Unlock()

	c.mu.Lock()
	close(done)
	c.mu.Unlock()
}

// stopWorker cancels one worker generation and waits bounded by bound.
// The worker's own drain is bounded, so this never blocks indefinitely.
func (c *Collector) stopWorker(ws *workerState, bound time.Duration) {
	ws.cancel()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-ws.done:
	case <-timer.C:
		// Unstick a flush blocked on the database: closing the handle
		// makes the in-flight call fail and the worker exit.
		c.openMu.Lock()
		st := c.store.Swap(nil)
		c.openMu.Unlock()
		if st != nil {
			_ = st.Close()
		}
		<-ws.done
	}
}

// transplant moves leftovers from a drained-but-not-empty old channel
// into the current one; overflows are counted as dropped.
func (c *Collector) transplant(old *chanBox) {
	box := c.ch.Load()
	if old == nil || box == nil {
		return
	}
	for {
		select {
		case it := <-old.ch:
			select {
			case box.ch <- it:
			default:
				c.dropped.Add(1)
			}
		default:
			return
		}
	}
}

// transplantPending moves a slice of unsaved records into the current
// channel; overflows are counted as dropped.
func (c *Collector) transplantPending(items []queueItem) {
	if len(items) == 0 {
		return
	}
	box := c.ch.Load()
	if box == nil {
		c.dropped.Add(int64(len(items)))
		return
	}
	for _, it := range items {
		select {
		case box.ch <- it:
		default:
			c.dropped.Add(1)
		}
	}
}

// startWorker launches one worker generation on the current channel.
// Callers hold lifecycleMu (or run inside NewCollector before sharing).
func (c *Collector) startWorker() {
	if v, _ := c.collectSince.Load().(string); v == "" {
		c.collectSince.Store(isoMillis(time.Now()))
	}
	box := c.ch.Load()
	if box == nil {
		box = &chanBox{ch: make(chan queueItem, clampQueueSize(c.currentOpts().QueueSize))}
		c.ch.Store(box)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ws := &workerState{cancel: cancel, done: make(chan struct{})}
	c.worker.Store(ws)
	go c.runWorker(ctx, ws, box.ch)
}

// runWorker is the single writer goroutine: it batches records (256 or
// 1s) and flushes them with failure isolation. The database is opened
// only when the first record is pending — an idle worker never creates
// the file (open-on-first-write).
func (c *Collector) runWorker(ctx context.Context, ws *workerState, ch <-chan queueItem) {
	defer func() {
		if r := recover(); r != nil {
			c.logf("error", "usage: worker panic")
		}
		c.worker.CompareAndSwap(ws, nil)
		close(ws.done)
	}()

	var batch []queueItem
	fails := 0
	flushBatch := func() {
		if len(batch) == 0 || c.store.Load() == nil {
			// No database yet: keep the batch untouched; the open
			// retry (not a write failure) owns this state.
			return
		}
		out := c.flush(batch)
		if len(out) == 0 {
			fails = 0
			batch = out
			return
		}
		fails++
		if fails > maxBatchRetries {
			// A persistently failing batch (e.g. constraint errors)
			// must not wedge the queue forever; it is dropped and
			// counted rather than retried without bound.
			c.dropped.Add(int64(len(out)))
			batch = batch[:0]
			fails = 0
			return
		}
		batch = out
	}
	ticker := time.NewTicker(queueFlushInterval)
	defer ticker.Stop()

	for {
		var in <-chan queueItem
		if len(batch) < queueBatchSize {
			in = ch
		}
		select {
		case it := <-in:
			batch = append(batch, it)
			if c.needStore() {
				// First pending record (or a changed DB path): this is
				// the only trigger that opens the database; the retry
				// interval inside ensureStore keeps failures cheap.
				c.ensureStore()
			}
			if len(batch) >= queueBatchSize {
				flushBatch()
			}
		case <-ticker.C:
			if len(batch) > 0 && c.needStore() {
				// Retry a pending batch's open (throttled); an empty
				// queue never opens the file.
				c.ensureStore()
			}
			c.retentionTick()
			flushBatch()
		case <-ctx.Done():
			c.drain(ch, ws, batch)
			return
		}
	}
}

// drain best-effort flushes pending records within drainBound. Records
// the bound cannot save are collected into ws.leftover — Update
// transplants them into the next generation, Shutdown counts them
// dropped; the channel itself is never closed.
func (c *Collector) drain(ch <-chan queueItem, ws *workerState, batch []queueItem) {
	deadline := time.Now().Add(drainBound)
	fails := 0
	for {
		// Top-up the batch from the channel without blocking.
		for len(batch) < queueBatchSize {
			select {
			case it := <-ch:
				batch = append(batch, it)
			default:
				goto topped
			}
		}
	topped:
		if len(batch) == 0 {
			return
		}
		if !time.Now().Before(deadline) || fails > maxBatchRetries {
			ws.leftover = collectPending(batch, ch)
			return
		}
		out := c.flush(batch)
		if len(out) == 0 {
			batch = out
			fails = 0
			continue
		}
		fails++
		batch = out
		select {
		case it := <-ch:
			batch = append(batch, it)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// collectPending returns batch plus every record still waiting in ch.
func collectPending(batch []queueItem, ch <-chan queueItem) []queueItem {
	out := batch
	for {
		select {
		case it := <-ch:
			out = append(out, it)
		default:
			return out
		}
	}
}

// flush attempts one batch write. It returns an empty slice on success
// and the unchanged batch when there is no store or the write failed,
// so callers keep data for retry. It never panics.
func (c *Collector) flush(batch []queueItem) (out []queueItem) {
	out = batch
	if len(batch) == 0 {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			c.writeErrors.Add(1)
			c.setError("usage: write failed")
		}
	}()
	st := c.store.Load()
	if st == nil {
		// No store: not a write error — the batch waits for lazy open
		// while the bounded channel provides backpressure.
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	err := st.applyBatch(ctx, batch)
	cancel()
	if err != nil {
		c.writeErrors.Add(1)
		c.setError("usage: write failed")
		c.logf("warn", "usage: batch write failed")
		return out
	}
	c.lastWriteMs.Store(time.Now().UnixMilli())
	c.clearError()
	return out[:0]
}

// needStore reports whether the worker must (re)open the database:
// either there is none yet or the configured path changed. It never
// opens anything by itself.
func (c *Collector) needStore() bool {
	return c.store.Load() == nil || c.pathDirty.Load()
}

// ensureStore opens the database when records are pending: lazily,
// throttled to one attempt per storeRetryInterval, and it swaps the
// handle when the wanted path changed (DBPath config update). Worker
// goroutine only; an unresolvable directory is reported by Status and
// is not an open failure.
func (c *Collector) ensureStore() {
	want := c.dbPath(c.currentOpts())
	if want == "" {
		// No resolvable directory yet: keep any existing store and keep
		// waiting (throttled). Status derives "auth-dir not found" on
		// its own, so no error is recorded here.
		if c.store.Load() != nil {
			return
		}
		now := time.Now()
		if tried := c.openTried.Load(); tried != 0 && now.UnixMilli()-tried < storeRetryInterval.Milliseconds() {
			return
		}
		c.openTried.Store(now.UnixMilli())
		return
	}
	cur := c.store.Load()
	if cur != nil && cur.Path() == want {
		c.pathDirty.Store(false)
		return
	}
	now := time.Now()
	// Throttle retries only when there is no open store; an explicit
	// DB-path change must take effect immediately.
	if cur == nil {
		if tried := c.openTried.Load(); tried != 0 && now.UnixMilli()-tried < storeRetryInterval.Milliseconds() {
			return
		}
	}
	if !c.openMu.TryLock() {
		return
	}
	defer c.openMu.Unlock()
	if st := c.store.Load(); st != nil && st.Path() == want {
		c.pathDirty.Store(false)
		return
	}
	c.openTried.Store(now.UnixMilli())

	st, err := OpenStore(want)
	if err != nil {
		c.openFailed.Store(true)
		c.setError("usage: database unavailable")
		c.logf("warn", "usage: database open failed")
		return
	}
	c.openFailed.Store(false)
	old := c.store.Swap(st)
	c.pathDirty.Store(false)
	if old != nil {
		// Close outside the lock; in-flight reads on the old handle
		// finish on a closed DB and callers retry on the new one.
		go func() { _ = old.Close() }()
	}
	c.initStore(st)
}

// dbPath resolves the configured database path: DBPath wins, otherwise
// Dir()/provider-hub.usage.db; "" means the directory is unknown yet.
func (c *Collector) dbPath(opts Options) string {
	if p := strings.TrimSpace(opts.DBPath); p != "" {
		return p
	}
	if opts.Dir == nil {
		return ""
	}
	if dir := strings.TrimSpace(opts.Dir()); dir != "" {
		return filepath.Join(dir, dbFileName)
	}
	return ""
}

// initStore performs one-time setup on a freshly opened database:
// crash recovery, collecting_since and the retention pass.
func (c *Collector) initStore(st *Store) {
	ctx, cancel := context.WithTimeout(context.Background(), statusQueryTimeout)
	defer cancel()

	if _, err := st.MarkInterrupted(ctx); err != nil {
		c.setError("usage: database unavailable")
		c.logf("warn", "usage: crash recovery failed")
		return
	}
	since, err := st.Meta(ctx, metaCollectingSince)
	if err != nil {
		c.logf("warn", "usage: read collecting_since failed")
	}
	if since == "" {
		// Persist the worker-start instant so a restarted collector
		// keeps one collecting_since across the database's life.
		since, _ = c.collectSince.Load().(string)
		if since == "" {
			since = isoMillis(time.Now())
			c.collectSince.Store(since)
		}
		if err := st.SetMeta(ctx, metaCollectingSince, since); err != nil {
			c.logf("warn", "usage: write collecting_since failed")
		}
	} else {
		c.collectSince.Store(since)
	}

	if v, err := st.Meta(ctx, metaLastWriteAt); err == nil && v != "" {
		if t, terr := time.Parse("2006-01-02T15:04:05.000Z", v); terr == nil {
			c.lastWriteMs.Store(t.UnixMilli())
		}
	}
	c.runRetention(st)
	c.clearError()
}

// runRetention executes one pruning pass on the open store.
func (c *Collector) runRetention(st *Store) {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	_, _, err := st.Prune(ctx, c.currentOpts().RetentionDays)
	cancel()
	c.retentionRan.Store(time.Now().UnixMilli())
	if err != nil {
		c.setError("usage: database unavailable")
		c.logf("warn", "usage: retention failed")
	}
}

// retentionTick runs the 6h retention pass when the store is open.
func (c *Collector) retentionTick() {
	last := c.retentionRan.Load()
	if last != 0 && time.Now().UnixMilli()-last < retentionInterval.Milliseconds() {
		return
	}
	st := c.store.Load()
	if st == nil {
		return
	}
	c.runRetention(st)
}

// Active implements Observer; false when disabled or shut down so the
// router can skip tracker bookkeeping entirely.
func (c *Collector) Active() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts.Enabled && !c.closed
}

// RequestStarted implements Observer; non-blocking, failure-isolated.
func (c *Collector) RequestStarted(r Request) {
	c.enqueue(queueItem{kind: queueRequestStart, request: r})
}

// AttemptFinished implements Observer; non-blocking, failure-isolated.
func (c *Collector) AttemptFinished(a Attempt) {
	c.enqueue(queueItem{kind: queueAttempt, attempt: a})
}

// RequestFinished implements Observer; non-blocking, failure-isolated.
func (c *Collector) RequestFinished(r Request) {
	c.enqueue(queueItem{kind: queueRequestFinish, request: r})
}

func (c *Collector) enqueue(it queueItem) {
	defer func() { _ = recover() }() // observer callbacks never panic inference
	if !c.Active() {
		return
	}
	box := c.ch.Load()
	if box == nil {
		c.dropped.Add(1)
		return
	}
	select {
	case box.ch <- it:
	default:
		c.dropped.Add(1)
		c.logf("warn", "usage: queue full, record dropped")
	}
}

// Status implements Querier. It never opens the database: an idle
// collector with a resolvable directory is healthy with zero size, and
// only a failed open attempt or unresolvable directory is unhealthy.
func (c *Collector) Status() Status {
	opts := c.currentOpts()
	s := Status{
		Enabled:        opts.Enabled && !c.isClosed(),
		RetentionDays:  opts.RetentionDays,
		DroppedRecords: c.dropped.Load(),
		WriteErrors:    c.writeErrors.Load(),
	}
	if v, ok := c.collectSince.Load().(string); ok {
		s.CollectingSince = v
	}
	if ms := c.lastWriteMs.Load(); ms != 0 {
		s.LastWriteAt = formatMillis(ms)
	}
	if box := c.ch.Load(); box != nil {
		s.QueueDepth = len(box.ch)
	}
	if v, ok := c.lastError.Load().(string); ok {
		s.Error = v
	}
	st := c.store.Load()
	if st == nil {
		if !s.Enabled {
			return s
		}
		want := c.dbPath(opts)
		switch {
		case want == "":
			s.Error = "usage: auth-dir not found"
			s.Healthy = false
		case c.openFailed.Load():
			if s.Error == "" {
				s.Error = "usage: database unavailable"
			}
			s.Healthy = false
		default:
			// Enabled, directory known, no record yet: the worker is
			// running normally. A database file from a previous run
			// reports its on-disk size without being opened.
			s.DBSizeBytes = sizeBytesFor(want)
			s.Healthy = true
		}
		return s
	}
	if size, err := st.SizeBytes(); err == nil {
		s.DBSizeBytes = size
	}
	ctx, cancel := context.WithTimeout(context.Background(), statusQueryTimeout)
	t, ok, err := st.OldestRetainedAt(ctx)
	cancel()
	switch {
	case err != nil:
		s.Error = "usage: database unavailable"
	case ok:
		s.OldestRetainedAt = formatMillis(t.UnixMilli())
	}
	s.Healthy = s.Error == ""
	return s
}

func (c *Collector) queryCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), queryTimeout)
}

// errDBUnavailable is the sanitized error returned to readers when an
// existing database cannot be opened; details go to Logf only.
var errDBUnavailable = errors.New("usage: database unavailable")

// storeForRead returns the open store, opening an existing database
// file on first read. It never creates the file: a disabled or closed
// collector, an unresolvable directory, or a missing file yields
// (nil, nil); a failed open yields (nil, error). The worker's
// ensureStore shares openMu, so the file can only be opened once.
func (c *Collector) storeForRead() (*Store, error) {
	if st := c.store.Load(); st != nil {
		return st, nil
	}
	if !c.Active() {
		return nil, nil
	}
	want := c.dbPath(c.currentOpts())
	if want == "" {
		return nil, nil
	}
	_, statErr := os.Stat(want)
	if c.openFailed.Load() {
		// A known failure is reported to readers until a retry
		// succeeds; only an existing file is worth retrying eagerly.
		if statErr != nil {
			return nil, errDBUnavailable
		}
		if tried := c.openTried.Load(); tried != 0 &&
			time.Now().UnixMilli()-tried < storeRetryInterval.Milliseconds() {
			return nil, errDBUnavailable
		}
	} else if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) || errors.Is(statErr, syscall.ENOTDIR) {
			// No file: stay in open-on-first-write mode — reads report
			// empty and the database is only created by a real record.
			return nil, nil
		}
		// Any other stat failure falls through to OpenStore, which
		// reports the concrete error.
	}
	c.openMu.Lock()
	defer c.openMu.Unlock()
	if st := c.store.Load(); st != nil {
		return st, nil
	}
	if !c.Active() {
		// Disabled or shut down while acquiring the lock: never open.
		return nil, nil
	}
	// A recent failed open is not retried eagerly: report the failure
	// until the retry interval lets the next attempt through.
	if c.openFailed.Load() {
		if tried := c.openTried.Load(); tried != 0 &&
			time.Now().UnixMilli()-tried < storeRetryInterval.Milliseconds() {
			return nil, errDBUnavailable
		}
	}
	c.openTried.Store(time.Now().UnixMilli())
	st, err := OpenStore(want)
	if err != nil {
		c.openFailed.Store(true)
		c.setError("usage: database unavailable")
		c.logf("warn", "usage: database open failed")
		return nil, errDBUnavailable
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		// Shutdown raced the open: it already closed the store slot
		// and will not run again, so this handle must go.
		_ = st.Close()
		return nil, nil
	}
	c.openFailed.Store(false)
	c.store.Store(st)
	c.pathDirty.Store(false)
	c.initStore(st)
	return st, nil
}

// Summary implements Querier. When no database exists yet it returns an
// empty result ("no data" is the truthful answer); an existing file is
// opened on this first read; a failed open returns the sanitized error.
func (c *Collector) Summary(f Filter) (Summary, error) {
	st, err := c.storeForRead()
	if err != nil {
		return Summary{}, err
	}
	if st == nil {
		return Summary{
			From:     isoOrEmpty(f.From),
			To:       isoOrEmpty(f.To),
			Timezone: timezoneOrUTC(f.Timezone),
		}, nil
	}
	ctx, cancel := c.queryCtx()
	defer cancel()
	return st.Summary(ctx, f)
}

// Timeseries implements Querier; see Summary for the closed-store case.
func (c *Collector) Timeseries(f Filter, g Granularity) (Timeseries, error) {
	st, err := c.storeForRead()
	if err != nil {
		return Timeseries{}, err
	}
	if st == nil {
		return Timeseries{
			From:        isoOrEmpty(f.From),
			To:          isoOrEmpty(f.To),
			Timezone:    timezoneOrUTC(f.Timezone),
			Granularity: resolveGranularity(f, g),
		}, nil
	}
	ctx, cancel := c.queryCtx()
	defer cancel()
	return st.Timeseries(ctx, f, g)
}

// VirtualModels implements Querier; see Summary for the closed-store case.
func (c *Collector) VirtualModels(f Filter) ([]VirtualRow, error) {
	st, err := c.storeForRead()
	if err != nil {
		return nil, err
	}
	if st == nil {
		return []VirtualRow{}, nil
	}
	ctx, cancel := c.queryCtx()
	defer cancel()
	return st.VirtualModels(ctx, f)
}

// Models implements Querier; see Summary for the closed-store case.
func (c *Collector) Models(f Filter, includeVirtuals bool) ([]ModelRow, error) {
	st, err := c.storeForRead()
	if err != nil {
		return nil, err
	}
	if st == nil {
		return []ModelRow{}, nil
	}
	ctx, cancel := c.queryCtx()
	defer cancel()
	return st.Models(ctx, f, includeVirtuals)
}

// Requests implements Querier; see Summary for the closed-store case.
func (c *Collector) Requests(f Filter, limit int, cursor string) (Page, error) {
	st, err := c.storeForRead()
	if err != nil {
		return Page{}, err
	}
	if st == nil {
		return Page{}, nil
	}
	ctx, cancel := c.queryCtx()
	defer cancel()
	return st.Requests(ctx, f, limit, cursor)
}

// ExportCSV implements Exporter. With no database yet it writes a
// header-only CSV (consistent with the empty Querier results); an
// existing file is opened on first read; a failed open reports
// ErrNotReady so the caller does not mistake an outage for "no data".
func (c *Collector) ExportCSV(kind string, f Filter, w io.Writer) (int64, error) {
	st, err := c.storeForRead()
	if err != nil {
		return 0, ErrNotReady
	}
	if st == nil {
		return writeCSVHeaderOnly(kind, w)
	}
	ctx, cancel := c.queryCtx()
	defer cancel()
	return st.ExportCSV(ctx, kind, f, w)
}

func (c *Collector) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *Collector) setError(msg string) {
	c.lastError.Store(msg)
}

func (c *Collector) clearError() {
	c.lastError.Store("")
}

// logf emits rate-limited diagnostics (one message per 30s per key) and
// never panics, even when the configured logger does.
func (c *Collector) logf(level, msg string) {
	logf := c.currentOpts().Logf
	if logf == nil {
		return
	}
	c.logMu.Lock()
	defer c.logMu.Unlock()
	key := level + "|" + msg
	if key == c.logKey && time.Since(c.logAt) < storeRetryInterval {
		return
	}
	c.logKey, c.logAt = key, time.Now()
	defer func() { _ = recover() }()
	logf(level, msg)
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// Compile-time interface assertions (the API contract with other lanes).
var (
	_ Observer = (*Collector)(nil)
	_ Querier  = (*Collector)(nil)
	_ Exporter = (*Collector)(nil)
)
