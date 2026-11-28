// Package usage implements the Smart Routing usage analytics observer:
// per-attempt token accounting, local persistence and read queries.
//
// The package is deliberately independent from routing: the router hands
// it immutable snapshots through Observer, and it never influences a
// routing decision. A nil Observer disables collection with zero cost.
package usage

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// Completeness describes how much of an attempt's usage the upstream
// actually reported. Missing never becomes zero.
type Completeness string

const (
	// CompletenessReported means input and output (and therefore the
	// canonical total) were reported.
	CompletenessReported Completeness = "reported"
	// CompletenessPartial means some counters were reported but the
	// breakdown is incomplete.
	CompletenessPartial Completeness = "partial"
	// CompletenessMissing means no usage object was observed.
	CompletenessMissing Completeness = "missing"
)

// Usage source values stored on an attempt.
const (
	SourceResponseBody = "response_body"
	SourceStreamChunk  = "stream_chunk"
	SourceNone         = "none"
)

// Attempt status values.
const (
	StatusSuccess = "success"
	StatusFailed  = "failed"
)

// Request status values.
const (
	RequestInProgress  = "in_progress"
	RequestSuccess     = "success"
	RequestFailed      = "failed"
	RequestExhausted   = "exhausted"
	RequestInterrupted = "interrupted"
)

// Error categories mirror the router's classification, without storing
// any raw error text.
const (
	ErrorQuota     = "quota"
	ErrorTransient = "transient"
	ErrorFatal     = "fatal"
	ErrorCanceled  = "canceled"
	ErrorUnknown   = "unknown"
)

// Counters is the normalized token usage of one attempt. Nil means the
// upstream did not report that counter (distinct from a reported zero).
// Cached and reasoning are components of input/output respectively and
// must never be added to the canonical total.
type Counters struct {
	Input        *int64
	Output       *int64
	Cached       *int64
	CacheWrite   *int64
	Reasoning    *int64
	ReportedTot  *int64
	Total        *int64
	Source       string
	Completeness Completeness
}

// Attempt is one target execution inside a logical request.
type Attempt struct {
	AttemptID        string
	RequestID        string
	Index            int
	VirtualModelID   string
	VirtualModelName string
	TargetModelID    string
	TargetProvider   string
	Reasoning        string
	StartedAt        time.Time
	CompletedAt      time.Time
	Status           string
	ErrorCategory    string
	ErrorStatus      int
	MayHaveConsumed  bool
	Counters         Counters
}

// DurationMS returns the attempt duration in milliseconds.
func (a Attempt) DurationMS() int64 {
	if a.CompletedAt.Before(a.StartedAt) {
		return 0
	}
	return a.CompletedAt.Sub(a.StartedAt).Milliseconds()
}

// Request is the logical client request (one virtual model, N attempts).
type Request struct {
	RequestID        string
	VirtualModelID   string
	VirtualModelName string
	StartedAt        time.Time
	CompletedAt      time.Time
	Status           string
	Stream           bool
	AttemptCount     int
	SkippedTargets   int
	SelectedTarget   string
	FallbackReason   string
}

// DurationMS returns the request duration in milliseconds.
func (r Request) DurationMS() int64 {
	if r.CompletedAt.IsZero() || r.CompletedAt.Before(r.StartedAt) {
		return 0
	}
	return r.CompletedAt.Sub(r.StartedAt).Milliseconds()
}

// Observer receives immutable usage snapshots. Implementations must
// never block the caller and must isolate their own failures.
type Observer interface {
	// Active reports whether recording is enabled; false means every
	// call is a no-op and the router can skip tracker bookkeeping.
	Active() bool
	RequestStarted(Request)
	AttemptFinished(Attempt)
	RequestFinished(Request)
}

// NewRequestID returns a 128-bit random opaque identifier (32 hex
// characters). It deliberately carries no model, client or credential
// information.
func NewRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand never fails on supported platforms; this fallback
		// keeps the observer total if it ever does.
		return "00000000000000000000000000000000"
	}
	return hex.EncodeToString(b[:])
}

// AttemptID derives the deterministic attempt identifier. Re-processing
// the same attempt (duplicate terminal event, retry) yields the same id
// and is ignored by the store.
func AttemptID(requestID string, index int) string {
	return requestID + ":" + itoa(index)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
