// Usage analytics hook: a tiny per-request tracker that hands immutable
// snapshots to a usage.Observer. It is deliberately side-effect free for
// routing: a nil observer (or an inactive one) yields a nil tracker and
// every method is a no-op, so the inference path pays nothing when
// analytics is disabled.
package router

import (
	"bytes"
	"net/http"
	"sync"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
)

// The normalizers are package variables so router tests can exercise the
// hook before/without the backend lane's parser. Production always uses
// the usage package implementation.
var (
	normalizeBody   = usage.NormalizeBody
	normalizeStream = usage.NormalizeStreamPayload
)

// usageTracker binds one logical request (virtual model) to the observer.
// All mutable bookkeeping is guarded by mu because the stream pump
// finishes attempts on its own goroutine.
type usageTracker struct {
	obs usage.Observer
	now func() time.Time
	req usage.Request // immutable identity + start time; copies are sent

	startOnce sync.Once
	finishOne sync.Once

	mu           sync.Mutex
	attempts     int
	skipped      int
	skippedFirst bool
	firstFailure string
	committed    bool
}

// newUsageTracker builds the request tracker, or nil when the observer is
// absent/inactive — callers then skip all bookkeeping.
func newUsageTracker(obs usage.Observer, reqModel, virtualName string, stream bool, now func() time.Time) *usageTracker {
	if obs == nil || !obs.Active() {
		return nil
	}
	if now == nil {
		now = time.Now
	}
	return &usageTracker{
		obs: obs,
		now: now,
		req: usage.Request{
			RequestID:        usage.NewRequestID(),
			VirtualModelID:   reqModel,
			VirtualModelName: virtualName,
			StartedAt:        now(),
			Status:           usage.RequestInProgress,
			Stream:           stream,
		},
	}
}

// start emits RequestStarted once (a request with every target skipped
// still produces a start/finish pair).
func (t *usageTracker) start() {
	if t == nil {
		return
	}
	t.startOnce.Do(func() { t.obs.RequestStarted(t.req) })
}

// beginAttempt allocates one attempt snapshot. index is the position in
// the enabled-target list (fallback priority), which makes the attempt ID
// deterministic.
func (t *usageTracker) beginAttempt(target config.RouteTarget, index int) *usageAttempt {
	if t == nil {
		return nil
	}
	t.start()
	t.mu.Lock()
	t.attempts++
	t.mu.Unlock()
	return &usageAttempt{
		tracker:   t,
		index:     index,
		target:    target,
		startedAt: t.now(),
	}
}

// skipTarget records a target that was never called (cooldown/hold).
func (t *usageTracker) skipTarget(index int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.skipped++
	if index == 0 {
		t.skippedFirst = true
	}
	t.mu.Unlock()
}

// markCommitted reports that the stream is now owned by the pump; the
// ExecuteStream defer then leaves request finalization to pump.
func (t *usageTracker) markCommitted() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.committed = true
	t.mu.Unlock()
}

// isCommitted reports whether a stream pump owns the request outcome.
func (t *usageTracker) isCommitted() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.committed
}

// finishRequest emits RequestFinished exactly once. fallbackReason is
// derived (first failing attempt's category, or "cooldown_skip" when the
// first target slot was skipped) unless the caller supplies one.
func (t *usageTracker) finishRequest(status, selectedTarget, fallbackReason string) {
	if t == nil {
		return
	}
	t.finishOne.Do(func() {
		t.mu.Lock()
		if fallbackReason == "" {
			if t.skippedFirst {
				fallbackReason = "cooldown_skip"
			} else {
				fallbackReason = t.firstFailure
			}
		}
		req := t.req
		req.Status = status
		req.CompletedAt = t.now()
		req.AttemptCount = t.attempts
		req.SkippedTargets = t.skipped
		req.SelectedTarget = selectedTarget
		req.FallbackReason = fallbackReason
		t.mu.Unlock()
		t.obs.RequestFinished(req)
	})
}

// usageAttempt is one target execution. acc holds the streaming usage
// accumulator (pump goroutine only); once makes finalization idempotent
// (duplicate terminal events, panic path, pre-commit + pump overlap).
type usageAttempt struct {
	tracker   *usageTracker
	index     int
	target    config.RouteTarget
	startedAt time.Time
	acc       usage.Counters
	once      sync.Once
}

// finish records a non-stream attempt outcome (or a pre-commit stream
// failure) from the targetError classification.
func (a *usageAttempt) finish(resp *hostModelExecResponse, terr *targetError, mayConsume bool) {
	if a == nil {
		return
	}
	var counters usage.Counters
	if resp != nil && len(resp.Body) > 0 {
		counters, _ = normalizeBody(resp.Body)
	}
	status, category, errorStatus := usage.StatusSuccess, "", 0
	if terr != nil {
		status = usage.StatusFailed
		category = usageErrorCategory(terr)
		errorStatus = terr.status
	}
	a.complete(status, category, errorStatus, counters, mayConsume)
}

// finishStream records the pump's final outcome from its own status
// (the stream has no targetError once committed) and accumulated usage.
func (a *usageAttempt) finishStream(status, category string, mayConsume bool) {
	if a == nil {
		return
	}
	a.complete(status, category, 0, a.acc, mayConsume)
}

func (a *usageAttempt) complete(status, category string, errorStatus int, counters usage.Counters, mayConsume bool) {
	if a == nil || a.tracker == nil {
		return
	}
	a.once.Do(func() {
		if counters.Completeness == "" {
			counters.Completeness = usage.CompletenessMissing
		}
		if counters.Source == "" {
			counters.Source = usage.SourceNone
		}
		t := a.tracker
		t.mu.Lock()
		if status == usage.StatusFailed && t.firstFailure == "" && category != "" {
			t.firstFailure = category
		}
		t.mu.Unlock()
		t.obs.AttemptFinished(usage.Attempt{
			AttemptID:        usage.AttemptID(t.req.RequestID, a.index),
			RequestID:        t.req.RequestID,
			Index:            a.index,
			VirtualModelID:   t.req.VirtualModelID,
			VirtualModelName: t.req.VirtualModelName,
			TargetModelID:    a.target.Model,
			TargetProvider:   a.target.Provider,
			Reasoning:        a.target.Reasoning,
			StartedAt:        a.startedAt,
			CompletedAt:      t.now(),
			Status:           status,
			ErrorCategory:    category,
			ErrorStatus:      errorStatus,
			MayHaveConsumed:  mayConsume,
			Counters:         counters,
		})
	})
}

// usageErrorCategory maps the router's targetError onto the stored error
// categories. Only the category is persisted — never the raw error text.
func usageErrorCategory(te *targetError) string {
	if te == nil {
		return ""
	}
	switch {
	case te.status == http.StatusTooManyRequests:
		return usage.ErrorQuota
	case te.fatal:
		return usage.ErrorFatal
	case te.noCooldown:
		return usage.ErrorCanceled
	case te.status == http.StatusRequestTimeout || te.status >= 500 || te.cooldown > 0:
		return usage.ErrorTransient
	default:
		return usage.ErrorUnknown
	}
}

// sniffStreamUsage feeds one deframed payload to the stream normalizer
// when it may carry a usage object. It never changes the emitted bytes.
func sniffStreamUsage(data []byte, acc *usage.Counters) bool {
	if acc == nil || !bytes.Contains(data, []byte("usage")) {
		return false
	}
	return normalizeStream(data, acc)
}
