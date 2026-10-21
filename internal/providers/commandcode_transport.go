// Command Code transport — the dual-transport state machine ported from
// the reference command-code-model.ts transportStream + retry.ts. One
// synchronous loop owns: descriptor selection (Provider API vs legacy),
// the per-attempt retry ladder (failure-kind driven), the plan-gate
// upgrade_required flip (sticky, never a retry), pause_turn continuations
// (≤5), and terminal bookkeeping (held finish, synthesized-usage refusal,
// finish-less terminals).
package providers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// --- failure vocabulary (reference retry.ts) ---------------------------------

// ccFailureKind is why a request failed; the ladder replays a failure only
// when its kind is transient.
type ccFailureKind string

const (
	ccKindNetwork           ccFailureKind = "network"
	ccKindRetryableStat     ccFailureKind = "retryable-status"
	ccKindFatalStatus       ccFailureKind = "fatal-status"
	ccKindWindowLimit       ccFailureKind = "window-limit"
	ccKindRetryAfterCap     ccFailureKind = "retry-after-cap"
	ccKindUpgradeRequired   ccFailureKind = "upgrade-required"
	ccKindTruncation        ccFailureKind = "truncation"
	ccKindStreamError       ccFailureKind = "stream-error"
	ccKindPauseTurnLimit    ccFailureKind = "pause-turn-limit"
	ccKindResumeUnsupported ccFailureKind = "resume-unsupported"
)

type ccFailure struct {
	kind      ccFailureKind
	retryable bool
	waitMs    int64 // honoured Retry-After wait
	status    int
}

var (
	ccFailureNetwork           = ccFailure{kind: ccKindNetwork, retryable: true}
	ccFailureTruncation        = ccFailure{kind: ccKindTruncation, retryable: true, status: 502}
	ccFailureUpgradeRequired   = ccFailure{kind: ccKindUpgradeRequired, status: 403}
	ccFailureVersionGate       = ccFailure{kind: ccKindFatalStatus, status: 403}
	ccFailurePauseTurnLimit    = ccFailure{kind: ccKindPauseTurnLimit}
	ccFailureResumeUnsupported = ccFailure{kind: ccKindResumeUnsupported}
)

const ccTruncationMessage = "Stream ended unexpectedly before completion (no finish event) — response was truncated"

// ccTransportError is a failure the transport (or its codecs) classified
// itself (reference TransportFailureError): the failure rides on the error
// so the ladder reads the cause instead of the catch site. Messages are
// redacted where built.
type ccTransportError struct {
	message string
	failure ccFailure
	status  int
}

func (e *ccTransportError) Error() string { return e.message }
func (e *ccTransportError) ccTransport()  {}

// ccFailure exposes the classified failure. The named error types embed
// ccHTTPError/ccTransportError by VALUE, so errors.As cannot reach an
// inner *ccTransportError — a promoted method is the carrier instead.
func (e *ccTransportError) ccFailure() ccFailure { return e.failure }

// ccHTTPError carries the response facts an HTTP failure surfaces (status,
// url, headers, redacted body).
type ccHTTPError struct {
	ccTransportError
	url      string
	respBody string
	respHead map[string][]string
}

// ccUpgradeRequiredError is the plan-gate 403 — a transport flip signal,
// never surfaced while the flip can replay the call.
type ccUpgradeRequiredError struct{ ccHTTPError }

// ccVersionGateError is the legacy gateway's stale-client 403 — permanent
// for the running build, never a flip.
type ccVersionGateError struct{ ccHTTPError }

type ccTruncatedStreamError struct{ ccTransportError }
type ccMissingUsageError struct{ ccTransportError }
type ccPauseTurnLimitError struct{ ccTransportError }
type ccUnmodelledBlockPauseError struct{ ccTransportError }

// ccResumeError is a paused turn the continuation cannot represent —
// permanent for the turn.
func ccResumeError(shape string) error {
	return &ccTransportError{
		message: ccRedactText(fmt.Sprintf(
			"Command Code paused this turn with %s, which cannot be carried into the continuation — the turn did not finish",
			shape)),
		failure: ccFailureResumeUnsupported,
	}
}

func ccIsTransportError(err error) bool {
	var marked interface{ ccTransport() }
	return errors.As(err, &marked)
}

// ccFailureOf reads the classified failure a transport error carries.
func ccFailureOf(err error) (ccFailure, bool) {
	var se *ccStreamError
	if errors.As(err, &se) {
		return ccClassifyStreamError(se.facts), true
	}
	var c interface{ ccFailure() ccFailure }
	if errors.As(err, &c) {
		return c.ccFailure(), true
	}
	return ccFailure{}, false
}

// --- status / failure classification -----------------------------------------

func ccIsRetryableStatus(status int) bool {
	return status == 408 || status == 429 || (status >= 500 && status < 600)
}

// ccParseRetryAfter reads a Retry-After header (seconds or HTTP-date) as a
// wait in ms; -1 when absent/unparseable.
func ccParseRetryAfterMs(value string) int64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return -1
	}
	if secs, err := strconvParseFloat(value); err == nil && secs >= 0 {
		return int64(secs * 1000)
	}
	if t, err := http.ParseTime(value); err == nil {
		if d := time.Until(t); d > 0 {
			return d.Milliseconds()
		}
		return 0
	}
	return -1
}

func strconvParseFloat(s string) (float64, error) {
	var f float64
	_, err := fmt.Sscanf(s, "%g", &f)
	return f, err
}

// ccRetryBackoffMs is upstream's ladder shape: min(10s, max(1s,
// 500ms·2^attempt)), bounded by the max retry delay.
func ccRetryBackoffMs(attempt int, maxDelayMs int64) int64 {
	ladder := int64(500) << uint(attempt)
	if ladder < 1000 {
		ladder = 1000
	}
	if ladder > 10000 {
		ladder = 10000
	}
	if ladder > maxDelayMs {
		ladder = maxDelayMs
	}
	return ladder
}

// ccTerminalErrorMarkers name a state no retry can change (exhausted
// credits, a model outside the plan).
var ccTerminalErrorMarkers = []string{
	"premium_credits_exhausted", "model_not_in_plan", "insufficient credits",
}

func ccHasTerminalMarker(message string) bool {
	lower := strings.ToLower(message)
	for _, m := range ccTerminalErrorMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

var ccRateLimitWindows = map[string]string{
	"fiveHour": "5-hour", "weekly": "weekly", "daily": "daily",
}

var ccUsageLimitPhrase = regexp.MustCompile(`(?i)usage limit for your plan`)

// ccResolveUsageWindow returns the usage window a failure names, or "" when
// it names none — only a named window makes a 429 a plan limit.
func ccResolveUsageWindow(window any, message string) string {
	if s, ok := window.(string); ok {
		if label, ok := ccRateLimitWindows[s]; ok {
			return label
		}
	}
	if !ccUsageLimitPhrase.MatchString(message) {
		return ""
	}
	if strings.Contains(strings.ToLower(message), "weekly") {
		return "weekly"
	}
	return "5-hour"
}

// ccIsWindowLimit: a rate-limit status (429) or code (RATE_LIMITED) AND a
// named window — upstream's parseWindowLimitError gate.
func ccIsWindowLimit(status int, code string, window any, message string) bool {
	if ccResolveUsageWindow(window, message) == "" {
		return false
	}
	return code == "RATE_LIMITED" || status == 429
}

func ccErrorBodyFacts(body []byte) (code, message string, window any) {
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil || doc == nil {
		return "", "", nil
	}
	inner := asMap(doc["error"])
	code = firstNonEmpty(stringField(doc["code"]), stringField(inner["code"]))
	message = firstNonEmpty(stringField(doc["message"]), stringField(inner["message"]))
	if rl := asMap(doc["rateLimit"]); rl != nil {
		window = rl["window"]
	} else if rl := asMap(inner["rateLimit"]); rl != nil {
		window = rl["window"]
	}
	return code, message, window
}

// ccClassifyHTTPFailure is classifyHttpFailure: the window check runs first
// (a 429 naming a usage window is fatal even with a retryable Retry-After).
func ccClassifyHTTPFailure(status int, body []byte, retryAfter string, maxDelayMs int64) ccFailure {
	code, message, window := ccErrorBodyFacts(body)
	if ccIsWindowLimit(status, code, window, message) {
		return ccFailure{kind: ccKindWindowLimit, status: status}
	}
	if !ccIsRetryableStatus(status) {
		return ccFailure{kind: ccKindFatalStatus, status: status}
	}
	if waitMs := ccParseRetryAfterMs(retryAfter); waitMs >= 0 {
		if waitMs > maxDelayMs {
			return ccFailure{kind: ccKindRetryAfterCap, status: status, waitMs: waitMs}
		}
		return ccFailure{kind: ccKindRetryableStat, retryable: true, status: status, waitMs: waitMs}
	}
	return ccFailure{kind: ccKindRetryableStat, retryable: true, status: status}
}

// ccClassifyStreamError is classifyStreamError: the server's own flag
// decides when present, a reported status decides next, and an event that
// says nothing is retryable unless it says isRetryable:false or names a
// terminal marker. A window limit is fatal even when the event claims
// retryable.
func ccClassifyStreamError(facts ccStreamErrorFacts) ccFailure {
	status := 0
	if facts.hasStatus {
		status = facts.reportedStatus
	}
	if ccIsWindowLimit(status, facts.code, facts.window, facts.message) {
		return ccFailure{kind: ccKindWindowLimit, status: status}
	}
	if facts.retryableFlag != nil && *facts.retryableFlag {
		return ccFailure{kind: ccKindStreamError, retryable: true, status: status}
	}
	if facts.hasStatus {
		return ccFailure{kind: ccKindStreamError, retryable: ccIsRetryableStatus(facts.reportedStatus), status: status}
	}
	retryable := (facts.retryableFlag == nil || *facts.retryableFlag) && !ccHasTerminalMarker(facts.message)
	return ccFailure{kind: ccKindStreamError, retryable: retryable}
}

// --- surfaced error mapping ----------------------------------------------------

// ccToExecError maps a surfaced transport failure onto the executor's
// StatusError vocabulary. The upstream key is never included in messages.
func ccToExecError(err error, in *DriverInput) *ExecError {
	var ee *ExecError
	if errors.As(err, &ee) {
		return ee
	}
	model := in.Inst.ID + "/" + in.UpstreamModel
	failure, classified := ccFailureOf(err)
	msg := err.Error()
	if !ccIsTransportError(err) && !isStreamErr(err) {
		msg = ccRedactText(msg)
	}
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return &ExecError{Code: "upstream_unavailable", HTTPStatus: 503, Retryable: true,
			Message: fmt.Sprintf("provider-hub: Command Code request aborted for model %s", model)}
	}
	if !classified {
		return &ExecError{Code: "upstream_unavailable", HTTPStatus: 503, Retryable: true,
			Message: fmt.Sprintf("provider-hub: upstream %s unreachable for model %s", in.Inst.BaseURL, model)}
	}
	switch failure.kind {
	case ccKindUpgradeRequired:
		return &ExecError{Code: "invalid_api_key", HTTPStatus: 403,
			Message: fmt.Sprintf("provider-hub: Command Code Provider API requires a plan upgrade for model %s", model)}
	case ccKindWindowLimit:
		return &ExecError{Code: "quota_exceeded", HTTPStatus: orStatus(failure.status, 429),
			Message: fmt.Sprintf("provider-hub: Command Code usage-limit for model %s: %s", model, msg)}
	case ccKindRetryAfterCap:
		return &ExecError{Code: "quota_exceeded", HTTPStatus: orStatus(failure.status, 429),
			Message: fmt.Sprintf("provider-hub: Command Code error %d for model %s: Retry-After delay exceeds max retry delay", failure.status, model)}
	case ccKindFatalStatus:
		code := "upstream_error"
		switch {
		case failure.status == 400:
			code = "invalid_request"
		case failure.status == 401 || failure.status == 403:
			code = "invalid_api_key"
		case failure.status == 404:
			code = "model_not_found"
		}
		return &ExecError{Code: code, HTTPStatus: orStatus(failure.status, 500),
			Message: fmt.Sprintf("provider-hub: Command Code error %d for model %s: %s", failure.status, model, msg)}
	case ccKindTruncation:
		return &ExecError{Code: "upstream_error", HTTPStatus: 502, Retryable: true,
			Message: fmt.Sprintf("provider-hub: Command Code stream truncated for model %s: %s", model, msg)}
	case ccKindStreamError:
		return &ExecError{Code: "upstream_error", HTTPStatus: orStatus(failure.status, 500), Retryable: failure.retryable,
			Message: fmt.Sprintf("provider-hub: Command Code stream error for model %s: %s", model, msg)}
	case ccKindPauseTurnLimit, ccKindResumeUnsupported:
		return &ExecError{Code: "upstream_error", HTTPStatus: 502,
			Message: fmt.Sprintf("provider-hub: %s", msg)}
	default: // network, retryable-status left after ladder
		return &ExecError{Code: "upstream_unavailable", HTTPStatus: orStatus(failure.status, 503), Retryable: true,
			Message: fmt.Sprintf("provider-hub: Command Code upstream error for model %s: %s", model, msg)}
	}
}

func orStatus(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func isStreamErr(err error) bool {
	var se *ccStreamError
	return errors.As(err, &se)
}

// --- session bookkeeping --------------------------------------------------------

// ccSession carries the transport's per-call bookkeeping (reference
// transportStream start scope): what the consumer has seen, what the
// attempt emitted, the whole turn's content parts (for continuations), and
// whether an error part has ended the stream.
type ccSession struct {
	emit    func(ccPart) bool // live consumer; nil = collect-only
	collect bool
	parts   []ccPart // everything emitted, including finish/error parts

	visibleEmitted bool // any non-finish part reached the consumer
	attemptEmitted bool // same for the request in flight (reset per request)
	turnParts      []ccPart
	closed         bool // an error part ended the stream, or consumer is gone
}

func (s *ccSession) emitPart(p ccPart) {
	if p.Kind != ccPartFinish {
		s.visibleEmitted = true
		s.attemptEmitted = true
		s.turnParts = append(s.turnParts, p)
	}
	if s.collect {
		s.parts = append(s.parts, p)
	}
	if s.emit != nil && !s.emit(p) {
		// The consumer is gone: nothing else may be emitted. Mark closed so
		// the loops unwind quietly instead of failing a turn nobody sees.
		s.closed = true
	}
}

// fail emits the terminal error part. A transport-raised error is surfaced
// as-is (already redacted); anything else is re-wrapped with its message
// redacted.
func (s *ccSession) fail(err error) {
	if s.closed {
		return
	}
	if !ccIsTransportError(err) && !isStreamErr(err) {
		err = errors.New(ccRedactText(err.Error()))
	}
	s.emitPart(ccPart{Kind: ccPartError, Err: err})
	s.closed = true
}

// firstError returns the first error part's payload, when one ended the
// stream.
func (s *ccSession) firstError() error {
	for _, p := range s.parts {
		if p.Kind == ccPartError && p.Err != nil {
			return p.Err
		}
	}
	return nil
}

// --- descriptor -----------------------------------------------------------------

// ccDescriptor is one transport pass: endpoint, request builder, event
// parser factory, the finish-less terminal predicate (legacy only), and
// whether a plan-gate 403 flips the session (Provider API only).
type ccDescriptor struct {
	url                   string
	requestFor            func(turnParts []ccPart) (body []byte, headers map[string][]string, err error)
	newParser             func() ccParser
	isTerminalEvent       func(map[string]any) bool
	flipOnUpgradeRequired bool
}

// --- the transport loop ---------------------------------------------------------

// runTurn executes the whole call against the resolved transport(s) and
// returns the session's emitted parts. On failure the session's error part
// carries the surfaced error, also returned.
func (a *commandCode) runTurn(ctx context.Context, up upstream.Upstream, in DriverInput, emit func(ccPart) bool) ([]ccPart, error) {
	s := &ccSession{emit: emit, collect: emit == nil}
	if ctx == nil {
		ctx = context.Background()
	}

	dec, err := decodeChatRequest(in.Body, in.UpstreamModel, ccImageModels[in.UpstreamModel])
	if err != nil {
		return nil, err
	}

	isClaude := isClaudeModel(in.UpstreamModel)
	legacy := a.legacyDescriptor(&in, dec)
	var primary ccDescriptor
	var fallback *ccDescriptor
	if a.useProviderTransport(&in) {
		primary = a.providerDescriptor(&in, dec, isClaude)
		fb := legacy
		fallback = &fb
	} else {
		primary = legacy
	}

	err = a.runTransport(ctx, up, &in, primary, s)
	if err != nil {
		var flip *ccUpgradeRequiredError
		if fallback != nil && errors.As(err, &flip) {
			// The pin is unconditional: the plan gate is a statement about
			// the account, so later turns start on legacy either way. The
			// flip replays the call from the start, which only makes sense
			// while the consumer has seen nothing.
			a.pinLegacy(in.Inst.ID, in.UpstreamModel, in.Key)
			if !s.visibleEmitted {
				if ferr := a.runTransport(ctx, up, &in, *fallback, s); ferr != nil {
					return s.parts, ferr
				}
				return s.parts, s.firstError()
			}
		}
		return s.parts, err
	}
	return s.parts, s.firstError()
}

// legacyDescriptor freezes the body once per call — a pause_turn
// continuation re-POSTs these exact bytes (upstream's own behaviour on this
// endpoint); rebuilding would move the threadId under the continuation.
func (a *commandCode) legacyDescriptor(in *DriverInput, dec *ccRequestInput) ccDescriptor {
	body, _ := json.Marshal(ccBuildLegacyBody(dec, in.UpstreamModel))
	return ccDescriptor{
		url: ccLegacyEndpoint(BaseURL(in.Inst)),
		requestFor: func(_ []ccPart) ([]byte, map[string][]string, error) {
			return body, ccLegacyHeaders(in), nil
		},
		newParser:             func() ccParser { return ccLegacyParser{} },
		isTerminalEvent:       ccEventIsTerminal,
		flipOnUpgradeRequired: false,
	}
}

// providerDescriptor rebuilds the request per pass so a continuation
// re-sends the request with the paused assistant turn appended.
func (a *commandCode) providerDescriptor(in *DriverInput, dec *ccRequestInput, isClaude bool) ccDescriptor {
	return ccDescriptor{
		url: ccProviderEndpoint(BaseURL(in.Inst), in.UpstreamModel),
		requestFor: func(turnParts []ccPart) ([]byte, map[string][]string, error) {
			var body map[string]any
			if isClaude {
				body = ccBuildAnthropicBody(dec, in.UpstreamModel)
			} else {
				body = ccBuildOpenAIBody(dec, in.UpstreamModel)
			}
			withResume, err := ccWithResumedTurn(body, turnParts, isClaude)
			if err != nil {
				return nil, nil, err
			}
			raw, err := json.Marshal(withResume)
			if err != nil {
				return nil, nil, err
			}
			return raw, ccProviderHeaders(in), nil
		},
		newParser: func() ccParser {
			if isClaude {
				return newCCAnthropicParser()
			}
			return newCCOpenAIParser()
		},
		flipOnUpgradeRequired: true,
	}
}

// ccStreamRead adapts upstream.Stream (chunk-oriented) to io.Reader.
type ccStreamRead struct {
	s   upstream.Stream
	buf []byte
	err error
}

func (r *ccStreamRead) Read(p []byte) (int, error) {
	for len(r.buf) == 0 && r.err == nil {
		data, err := r.s.Read()
		if len(data) > 0 {
			r.buf = append(r.buf, data...)
		}
		if err != nil {
			r.err = err
		}
	}
	if len(r.buf) > 0 {
		n := copy(p, r.buf)
		r.buf = r.buf[n:]
		return n, nil
	}
	if r.err != nil {
		return 0, r.err
	}
	return 0, io.EOF
}

// runTransport is the reference transportStream's inner loop: one full
// request/read pass per request-loop iteration (continuations included),
// with the per-attempt retry ladder inside.
func (a *commandCode) runTransport(ctx context.Context, up upstream.Upstream, in *DriverInput, t ccDescriptor, s *ccSession) (retErr error) {
	maxRetries := ccDefaultMaxRetries
	maxDelayMs := int64(ccMaxRetryDelayMs)

	var heldFinish *ccPart
	terminalSeen := false
	terminalEndsRead := false
	turnSettled := func() bool {
		return terminalSeen && (heldFinish == nil || !heldFinish.Finish.SynthesizedUsage)
	}
	clearTerminalState := func() {
		heldFinish = nil
		terminalSeen = false
		terminalEndsRead = false
	}
	var turnUsage ccUsage
	var haveTurnUsage bool
	accumulateUsage := func(u ccUsage) ccUsage {
		if !haveTurnUsage {
			turnUsage = u
			haveTurnUsage = true
		} else {
			turnUsage = ccAddUsage(turnUsage, u)
		}
		return turnUsage
	}
	var parser ccParser
	closeOpenParts := func() {
		if parser == nil {
			return
		}
		for _, p := range parser.CloseStream() {
			s.emitPart(p)
		}
	}
	// A transport failure that escaped the ladder still closes the parts the
	// last attempt left open before the error part ends the stream.
	defer func() {
		if retErr != nil {
			closeOpenParts()
		}
	}()

	// handleEvent maps one SSE event, recording its terminal declaration. A
	// retryable mapper error propagates to the ladder; a fatal one is
	// surfaced after closing the parts this stream left open.
	handleEvent := func(event map[string]any) error {
		if event == nil || parser == nil {
			return nil
		}
		parts, err := parser.Parse(event)
		if err != nil {
			if failure, ok := ccFailureOf(err); ok && failure.retryable {
				return err
			}
			closeOpenParts()
			s.fail(err)
			terminalSeen = true
			return nil
		}
		for _, p := range parts {
			if p.Kind == ccPartFinish {
				cp := p
				heldFinish = &cp
			} else {
				s.emitPart(p)
			}
		}
		if t.isTerminalEvent != nil && t.isTerminalEvent(event) {
			terminalEndsRead = true
		}
		if terminalEndsRead || heldFinish != nil {
			terminalSeen = true
		}
		return nil
	}

	// doAttempt runs one fetch+read pass and returns its failure for the
	// ladder to classify (nil = the request read to its accepted end).
	doAttempt := func() error {
		parser = t.newParser()
		// Asked for before the attempt is classified: a builder that
		// refuses the request (a paused turn this build cannot resume) is a
		// statement about the request — never replayed.
		body, headers, err := t.requestFor(s.turnParts)
		if err != nil {
			return err
		}
		stream, err := up.DoStream(ctx, upstream.Request{
			Method: http.MethodPost, URL: t.url, Headers: headers, Body: body,
			HostCallbackID: in.HostCallbackID,
		})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &ccTransportError{message: ccRedactText(err.Error()), failure: ccFailureNetwork}
		}
		status := stream.StatusCode()
		if status < 200 || status > 299 {
			retryAfter := stream.Headers().Get("Retry-After")
			errBody := ccDrainBody(stream, 64<<10)
			_ = stream.Close()
			return classifyHTTPStatus(status, t.url, retryAfter, errBody, maxDelayMs, t.flipOnUpgradeRequired)
		}
		defer stream.Close()

		r := &ccStreamRead{s: stream}
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
		for scanner.Scan() {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if herr := handleEvent(ccParseStreamEventLine(scanner.Text())); herr != nil {
				return herr
			}
			// Do not break on a finish event: an OpenAI Provider stream may
			// send the terminal usage-only chunk after a finish_reason chunk.
			// A finish-less terminal and an error part do end the read.
			if s.closed || terminalEndsRead {
				return nil
			}
		}
		if err := scanner.Err(); err != nil && err != io.EOF {
			return &ccTransportError{message: ccRedactText(err.Error()), failure: ccFailureNetwork}
		}
		// The body ended. Only a terminal event completes a turn: a clean
		// close without one is a truncated response.
		if !terminalSeen && !s.closed {
			return &ccTruncatedStreamError{ccTransportError{
				message: ccRedactText(ccTruncationMessage), failure: ccFailureTruncation, status: 502}}
		}
		// A finish whose usage the codec synthesized carries no report: the
		// trailing usage chunk never arrived — retryable while nothing is
		// visible, unless the finish is a pause (the next request continues
		// it and the segment folds as unreported, not as zero).
		if !s.closed && heldFinish != nil && heldFinish.Finish.SynthesizedUsage && heldFinish.Finish.Raw != ccPauseTurnReason {
			return &ccMissingUsageError{ccTransportError{
				message: ccRedactText("Stream ended before the usage report arrived (no usage chunk) — response was truncated"),
				failure: ccFailureTruncation, status: 502}}
		}
		return nil
	}

requestLoop:
	for continuations := 0; ; continuations++ {
		clearTerminalState()
		s.attemptEmitted = false

	retryLoop:
		for attempt := 0; ; attempt++ {
			err := doAttempt()
			if err == nil {
				break retryLoop
			}
			// The plan-gate 403 is a transport flip, never a retry.
			var flip *ccUpgradeRequiredError
			if errors.As(err, &flip) {
				return err
			}
			if ctx.Err() != nil {
				return err
			}
			// The body died after an accepted terminal: the turn is already
			// in hand, so a read failure afterwards cannot change the answer.
			if turnSettled() && !s.closed {
				break retryLoop
			}
			failure, ok := ccFailureOf(err)
			if !ok {
				failure = ccFailureNetwork
			}
			canRetry := failure.retryable && !turnSettled() && !s.attemptEmitted && attempt < maxRetries
			if canRetry {
				clearTerminalState()
				waitMs := failure.waitMs
				if waitMs <= 0 {
					waitMs = ccRetryBackoffMs(attempt, maxDelayMs)
				}
				if waitMs > 0 {
					if serr := a.sleep(ctx, time.Duration(waitMs)*time.Millisecond); serr != nil {
						return err
					}
				}
				continue retryLoop
			}
			return err
		}

		// An error part already ended the stream; nothing else may follow it.
		if s.closed {
			return nil
		}

		// The provider paused the turn: the held finish is not emitted; the
		// same request is re-sent (up to the bound), and the response's usage
		// joins the turn's total.
		if heldFinish == nil || heldFinish.Finish.Raw != ccPauseTurnReason {
			break requestLoop
		}
		if continuations >= ccMaxPauseContinuations {
			return &ccPauseTurnLimitError{ccTransportError{
				message: ccRedactText(fmt.Sprintf(
					"Command Code kept pausing this turn after %d continuations (pause_turn) — the turn did not finish",
					ccMaxPauseContinuations)),
				failure: ccFailurePauseTurnLimit,
			}}
		}
		// A block the parser does not model is not among the turn's parts —
		// continuing would resume a turn the model never made.
		if unmodelled := parser.UnmodelledBlocks(); len(unmodelled) > 0 {
			return &ccUnmodelledBlockPauseError{ccTransportError{
				message: ccRedactText(fmt.Sprintf(
					"Command Code paused this turn with a content block this build does not model (%s) — the continuation cannot carry it, so the turn did not finish",
					strings.Join(unmodelled, ", "))),
				failure: ccFailureResumeUnsupported,
			}}
		}
		// The continuation is a new response: close whatever the paused one
		// left open before its successor opens its own parts.
		closeOpenParts()
		if !heldFinish.Finish.SynthesizedUsage {
			accumulateUsage(heldFinish.Finish.Usage)
		}
	}

	if s.closed {
		return nil
	}
	if heldFinish != nil {
		// The finish part is emitted after the body is fully drained, with
		// every continuation's usage folded in; the output split is
		// normalized at this boundary.
		fin := *heldFinish
		fin.Finish.Usage = ccNormalizeUsageSplit(accumulateUsage(fin.Finish.Usage))
		s.emitPart(fin)
	} else {
		// A terminal that carries no finish part (the legacy abort): the
		// stream ends cleanly; the parts left open are closed first.
		closeOpenParts()
	}
	return nil
}

// classifyHTTPStatus turns a non-2xx response into the right error: the
// version gate first (a client update, never a flip), then the plan gate
// (flip signal, provider descriptor only), then the general HTTP failure
// classification — which honors the response's Retry-After header
// (reference retry.ts:39-46; command-code-model.ts:1093) instead of the
// fixed ladder when the server names its wait.
func classifyHTTPStatus(status int, url, retryAfter string, body []byte, maxDelayMs int64, canFlip bool) error {
	var parsed any
	_ = json.Unmarshal(body, &parsed)
	var detail string
	if parsed != nil {
		detail = ccErrorMessage(parsed)
	}
	redacted := ccRedactText(string(body))
	if len(redacted) > 500 {
		redacted = redacted[:500]
	}
	gate := ccReadGate(status, body)
	if gate.VersionGate {
		floor := ""
		if gate.MinimumVersion != "" {
			floor = ", server minimum " + gate.MinimumVersion
		}
		return &ccVersionGateError{ccHTTPError{
			ccTransportError: ccTransportError{
				message: ccRedactText(fmt.Sprintf(
					"Command Code rejected this build as out of date (reported client version %s%s). Update the provider-hub plugin to continue.",
					ccCompatVersion, floor)),
				failure: ccFailureVersionGate,
				status:  status,
			},
			url: url, respBody: redacted,
		}}
	}
	if canFlip && gate.PlanGate {
		return &ccUpgradeRequiredError{ccHTTPError{
			ccTransportError: ccTransportError{
				message: "Command Code Provider API requires a plan upgrade (403 upgrade_required)",
				failure: ccFailureUpgradeRequired,
				status:  status,
			},
			url: url, respBody: redacted,
		}}
	}
	failure := ccClassifyHTTPFailure(status, body, retryAfter, maxDelayMs)
	if detail == "" {
		detail = redacted
		if detail == "" {
			detail = "Provider returned an error"
		}
	} else {
		detail = ccRedactText(detail)
	}
	msg := fmt.Sprintf("Command Code API error %d: %s", status, detail)
	if failure.kind == ccKindRetryAfterCap {
		msg = fmt.Sprintf("Command Code API error %d: Retry-After delay exceeds max retry delay", status)
	}
	return &ccHTTPError{ccTransportError: ccTransportError{
		message: msg, failure: failure, status: status,
	}, url: url, respBody: redacted}
}

// ccDrainBody reads a bounded error body out of a failed stream open.
func ccDrainBody(s upstream.Stream, limit int) []byte {
	var out []byte
	for len(out) < limit {
		chunk, err := s.Read()
		if len(chunk) > 0 {
			out = append(out, chunk...)
		}
		if err != nil {
			break
		}
	}
	return out
}

// ccSleep waits for d or until ctx is done.
func ccSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
