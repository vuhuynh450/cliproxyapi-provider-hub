package usage

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestConcurrentIngestIntegrity hammers the collector from many
// goroutines and verifies every record survives, summed correctly,
// without races (run with -race).
func TestConcurrentIngestIntegrity(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{
		Enabled:   true,
		Dir:       func() string { return dir },
		QueueSize: 8192,
	})

	const workers = 50
	const perWorker = 8
	const attemptsPer = 2
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := "req-" + itoa(w) + "-" + itoa(i)
				started := scenarioBase.Add(time.Duration((w*perWorker+i)*attemptsPer) * time.Millisecond)
				c.RequestStarted(Request{
					RequestID: id, VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding",
					StartedAt: started, Status: RequestInProgress, Stream: i%3 == 0,
				})
				for a := 0; a < attemptsPer; a++ {
					c.AttemptFinished(Attempt{
						AttemptID: id + ":" + itoa(a), RequestID: id, Index: a,
						VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding",
						TargetModelID: "m" + itoa(a%2), TargetProvider: "p" + itoa(a%2),
						StartedAt:   started.Add(time.Duration(a) * time.Millisecond),
						CompletedAt: started.Add(time.Duration(a+1) * time.Millisecond),
						Status:      StatusSuccess, Counters: testCounters(2, 3),
					})
				}
				c.RequestFinished(Request{
					RequestID: id, VirtualModelID: "smart/coding-auto", VirtualModelName: "Coding",
					StartedAt: started, CompletedAt: started.Add(2 * time.Millisecond),
					Status: RequestSuccess, AttemptCount: attemptsPer,
				})
			}
		}(w)
	}
	wg.Wait()

	wantRequests := int64(workers * perWorker)
	wantAttempts := wantRequests * attemptsPer
	waitFor(t, 15*time.Second, "concurrent ingest", func() bool {
		sum, err := c.Summary(Filter{})
		return err == nil && sum.Totals.Requests == wantRequests && sum.Totals.Attempts == wantAttempts
	})
	sum, err := c.Summary(Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.InputTokens != 2*wantAttempts || sum.Totals.OutputTokens != 3*wantAttempts ||
		sum.Totals.TotalTokens != 5*wantAttempts {
		t.Fatalf("totals = %+v", sum.Totals)
	}
	if c.dropped.Load() != 0 {
		t.Fatalf("dropped = %d", c.dropped.Load())
	}
	c.Shutdown(2 * time.Second)

	// After a clean shutdown the data must be on disk, not just in WAL
	// buffers of a live handle.
	st, err := OpenStore(dir + "/provider-hub.usage.db")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st.Close()
	sum, err = st.Summary(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Requests != wantRequests || sum.Totals.Attempts != wantAttempts {
		t.Fatalf("persisted requests=%d attempts=%d, want %d/%d",
			sum.Totals.Requests, sum.Totals.Attempts, wantRequests, wantAttempts)
	}
}

// TestConcurrentReadsWhileWriting exercises readers racing the writer on
// the single-connection store.
func TestConcurrentReadsWhileWriting(t *testing.T) {
	fastIntervals(t)
	dir := t.TempDir()
	c := newTestCollector(t, Options{
		Enabled: true,
		Dir:     func() string { return dir },
	})
	// First record opens the database; wait so readers exercise the
	// real single-connection path.
	c.AttemptFinished(Attempt{
		AttemptID: "seed:0", RequestID: "seed", Index: 0,
		VirtualModelID: "smart/a", VirtualModelName: "A",
		TargetModelID: "m1", TargetProvider: "p1",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(1, 1),
	})
	waitStore(t, c)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = c.Summary(Filter{})
					_, _ = c.VirtualModels(Filter{})
					_, _ = c.Requests(Filter{}, 10, "")
					_ = c.Status()
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		c.AttemptFinished(Attempt{
			AttemptID: AttemptID("rr", i), RequestID: "rr", Index: i,
			VirtualModelID: "smart/a", VirtualModelName: "A",
			TargetModelID: "m1", TargetProvider: "p1",
			StartedAt:   scenarioBase.Add(time.Duration(i) * time.Millisecond),
			CompletedAt: scenarioBase.Add(time.Duration(i+1) * time.Millisecond),
			Status:      StatusSuccess, Counters: testCounters(1, 1),
		})
	}
	close(stop)
	wg.Wait()
	c.Shutdown(2 * time.Second)
}
