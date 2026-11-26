// Package router implements Phase-1 smart model routing: a virtual model
// alias ("<instance>/smart/<alias>") resolves to an ordered list of REAL
// published model ids and each execution walks that list through the
// host's own model executor (host.model.execute / execute_stream /
// stream_read / stream_close). Fallback happens only before the first
// emitted stream chunk; per-target cooldowns skip a failed target.
//
// Error classification (host v8.1.4-verified): host callback failures
// arrive as *upstream.HostError whose Code is always "host_call_failed" —
// the meaningful signal is HTTPStatus (the conductor propagates the real
// model-execution status, e.g. 429). Retry-After headers are not
// forwarded on the error path, so a 429 cooldown defaults to 30s unless
// the host emits retry_after_seconds. Non-2xx status_code results on a
// success envelope are classified the same way.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// OpenAIProto is the translator format the plugin's executor declares
// (executor_input_formats = chat-completions -> "openai"). Virtual-model
// executions forward the executor payload verbatim, so both sides of the
// nested execution are openai.
const OpenAIProto = "openai"

// Cooldown bounds: quota failures (429) hold at least this long; every
// other transient failure uses exactly this period. Phase 1 keeps a
// single conservative floor — there is no upstream Retry-After on the
// host error path, so 30s also covers the mock's 1s hints comfortably.
const defaultCooldown = 30 * time.Second

// Options wires a Router into the service.
type Options struct {
	// CallerFor resolves the host RPC channel lazily (the bridge may be
	// rebound by tests/registration); a nil result marks routing
	// unavailable for that request.
	CallerFor func() upstream.Caller
	// CheckBinding re-verifies the inbound credential against the current
	// snapshot (executor.CheckBinding) and returns its instance — the
	// virtual model's prefix must match it.
	CheckBinding func(executor.ExecRequest) (*config.Instance, error)
	// Logf receives routing decisions (fallback, cooldown, exhaustion).
	Logf func(level, format string, args ...any)
	// Now is the clock (tests may freeze it).
	Now func() time.Time
}

// Router resolves virtual aliases and executes them via the host.
type Router struct {
	opts Options

	mu        sync.Mutex
	cooldowns map[string]time.Time // target model id -> unavailable until
}

// New builds a Router; nil-caller Options still construct (calls then
// report upstream_unavailable).
func New(opts Options) *Router {
	if opts.Logf == nil {
		opts.Logf = func(string, string, ...any) {}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Router{opts: opts, cooldowns: map[string]time.Time{}}
}

func (r *Router) logf(format string, args ...any)  { r.opts.Logf("info", format, args...) }
func (r *Router) warnf(format string, args ...any) { r.opts.Logf("warn", format, args...) }

// caller resolves the current host transport (nil = unavailable).
func (r *Router) caller() upstream.Caller {
	if r.opts.CallerFor == nil {
		return nil
	}
	return r.opts.CallerFor()
}

// ---------------------------------------------------------------------------
// wire types (snake_case — verified against pluginapi.HostModel* in v8.1.4)
// ---------------------------------------------------------------------------

type hostModelExecRequest struct {
	EntryProtocol  string `json:"entry_protocol"`
	ExitProtocol   string `json:"exit_protocol"`
	Model          string `json:"model"`
	Stream         bool   `json:"stream"`
	Body           []byte `json:"body"`
	HostCallbackID string `json:"host_callback_id,omitempty"`
	Path           string `json:"path,omitempty"`
}

type hostModelExecResponse struct {
	StatusCode int         `json:"status_code"`
	Headers    http.Header `json:"headers"`
	Body       []byte      `json:"body"`
}

type hostModelStreamResponse struct {
	StatusCode int         `json:"status_code"`
	Headers    http.Header `json:"headers"`
	StreamID   string      `json:"stream_id"`
}

type hostModelStreamReadRequest struct {
	StreamID string `json:"stream_id"`
}

type hostModelStreamReadResponse struct {
	Payload []byte `json:"payload"`
	Error   string `json:"error"`
	Done    bool   `json:"done"`
}

// ---------------------------------------------------------------------------
// alias resolution
// ---------------------------------------------------------------------------

// splitVirtual inspects req.Model and reports whether it names a virtual
// alias under inst: "<inst>/smart/<alias>". It mirrors executor.Prepare's
// prefix rules: a prefix naming a DIFFERENT configured instance is a
// mismatch error; an unmatched prefix is tolerated and stripped.
func (r *Router) splitVirtual(req executor.ExecRequest, inst *config.Instance, deps executor.Deps) (string, error) {
	model := strings.TrimSpace(req.Model)
	// A bare "smart/<alias>" id has no instance prefix to check — the
	// published form is always qualified, but accept it rather than let
	// it launder to an upstream model named "smart".
	if alias, ok := strings.CutPrefix(model, config.SmartModelPrefix); ok && strings.TrimSpace(alias) != "" {
		return strings.TrimSpace(alias), nil
	}
	if slash := strings.IndexByte(model, '/'); slash >= 0 {
		prefix := model[:slash]
		if prefix != inst.ID {
			if deps != nil && deps.Instance(prefix) != nil {
				return "", &executor.StatusError{
					Code: "model_instance_mismatch", HTTPStatus: http.StatusBadRequest,
					Message: fmt.Sprintf("provider-hub: model %s belongs to instance %q but credential is bound to %q", model, prefix, inst.ID),
				}
			}
		}
		model = model[slash+1:]
	}
	alias, ok := strings.CutPrefix(model, config.SmartModelPrefix)
	if !ok || strings.TrimSpace(alias) == "" {
		return "", nil
	}
	return strings.TrimSpace(alias), nil
}

// ---------------------------------------------------------------------------
// cooldown bookkeeping
// ---------------------------------------------------------------------------

// down marks a target unavailable for the given duration.
func (r *Router) down(target string, d time.Duration, why string) {
	if d <= 0 {
		d = defaultCooldown
	}
	until := r.opts.Now().Add(d)
	r.mu.Lock()
	if cur, ok := r.cooldowns[target]; !ok || until.After(cur) {
		r.cooldowns[target] = until
	}
	r.mu.Unlock()
	r.warnf("provider-hub: smart: target %s in cooldown %s (%s)", target, d.Round(time.Second), why)
}

// downed reports whether the target is currently cooling down.
func (r *Router) downed(target string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.cooldowns[target]
	if !ok {
		return false
	}
	if r.opts.Now().Before(until) {
		return true
	}
	delete(r.cooldowns, target)
	return false
}

// Cooldowns reports the active cooldown table (alias -> target ->
// resume-at), for the management status surface.
func (r *Router) Cooldowns() map[string]time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]time.Time, len(r.cooldowns))
	now := r.opts.Now()
	for target, until := range r.cooldowns {
		if now.Before(until) {
			out[target] = until
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// error classification
// ---------------------------------------------------------------------------

// targetError describes why one target failed and whether the request
// should stop trying fallbacks.
type targetError struct {
	// status is the effective HTTP status (0 for transport/caller faults).
	status int
	// fatal 4xx: propagate to the client verbatim, no further targets.
	fatal bool
	// cooldown is how long the target is marked down (transient only).
	cooldown time.Duration
	// err is the *StatusError surfaced when no better target succeeds.
	err error
}

// classify maps a failure to the phase-1 policy:
//
//	429                    -> cooldown max(retry_after, 30s); try next
//	5xx, 408, transport    -> cooldown 30s; try next
//	other 4xx (incl. 400)  -> fatal: return immediately
//	anything else          -> transient, cooldown 30s
func classify(err error, status int) targetError {
	te := targetError{status: status}
	var he *upstream.HostError
	if errors.As(err, &he) {
		if te.status <= 0 {
			te.status = he.HTTPStatus
		}
		switch {
		case he.HTTPStatus == http.StatusTooManyRequests:
			te.cooldown = defaultCooldown
			if secs := he.RetryAfterSeconds; secs > 0 {
				if d := time.Duration(secs) * time.Second; d > te.cooldown {
					te.cooldown = d
				}
			}
		case he.HTTPStatus == http.StatusRequestTimeout || he.HTTPStatus >= 500:
			te.cooldown = defaultCooldown
		case he.HTTPStatus >= 400 && he.HTTPStatus < 500:
			te.fatal = true
		default:
			// status 0 / unrecognized: transient by default.
			te.cooldown = defaultCooldown
		}
	} else {
		// Status-code failures (non-2xx response on a success envelope)
		// and malformed results arrive as plain errors carrying status.
		switch {
		case status == http.StatusTooManyRequests:
			te.cooldown = defaultCooldown
		case status == http.StatusRequestTimeout || status >= 500:
			te.cooldown = defaultCooldown
		case status >= 400 && status < 500:
			te.fatal = true
		default:
			te.cooldown = defaultCooldown
		}
	}
	te.err = statusErrorOf(err, te.status)
	return te
}

// statusErrorOf normalizes a failure into the envelope error the client
// sees when routing cannot continue past it.
func statusErrorOf(err error, status int) *executor.StatusError {
	var he *upstream.HostError
	msg := err.Error()
	if errors.As(err, &he) {
		msg = he.Message
	}
	se := &executor.StatusError{Code: "upstream_error", Message: msg, HTTPStatus: status}
	switch {
	case status == http.StatusTooManyRequests:
		se.Code, se.Retryable = "quota_exceeded", true
	case status == http.StatusRequestTimeout || status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout:
		se.Code, se.Retryable = "upstream_unavailable", true
	case status >= 500:
		se.Code, se.Retryable = "upstream_error", true
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		se.Code = "invalid_api_key"
	case status == http.StatusNotFound:
		se.Code = "model_not_found"
	case status == http.StatusBadRequest:
		se.Code = "invalid_request"
	default:
		// status 0 transport/caller faults read as upstream_unavailable.
		se.Code, se.Retryable = "upstream_unavailable", true
		if se.HTTPStatus <= 0 {
			se.HTTPStatus = http.StatusServiceUnavailable
		}
	}
	return se
}

// allDown is returned when every target failed or is cooling down.
func allDown(alias string) *executor.StatusError {
	return &executor.StatusError{
		Code:       "all_targets_unavailable",
		Message:    fmt.Sprintf("provider-hub: smart: no available target for alias %q (all failed or in cooldown)", alias),
		HTTPStatus: http.StatusServiceUnavailable,
		Retryable:  true,
	}
}

// ---------------------------------------------------------------------------
// body rewrite
// ---------------------------------------------------------------------------

// targetBody rewrites the executor payload for one route target: the
// model field becomes the REAL target id, stream follows the request
// mode, and a configured reasoning level is stamped as reasoning_effort
// (the OpenAI wire field; the host executor adapters translate it for
// non-openai exits when needed). Non-JSON bodies pass through unchanged.
func targetBody(payload []byte, target config.RouteTarget, stream bool) []byte {
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		return payload
	}
	doc["model"] = target.Model
	doc["stream"] = stream
	if r := strings.TrimSpace(target.Reasoning); r != "" {
		doc["reasoning_effort"] = r
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return payload
	}
	return out
}

// rewriteResponseModel stamps the public virtual model id back onto a
// non-streaming response body (same rule as executor.rewriteModelFieldOnly).
func rewriteResponseModel(body []byte, public string) []byte {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return body
	}
	doc["model"] = public
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

// deframe strips SSE framing a translated nested stream may keep
// ("data: " prefixes); openai-protocol chunks arrive as bare JSON.
func deframe(payload []byte) string {
	s := strings.TrimSpace(string(payload))
	for strings.HasPrefix(s, "data:") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "data:"))
	}
	return s
}

// ---------------------------------------------------------------------------
// execution
// ---------------------------------------------------------------------------

// enabledTargets returns the alias's usable target list.
func enabledTargets(vm *config.VirtualModel) []config.RouteTarget {
	out := make([]config.RouteTarget, 0, len(vm.Targets))
	for _, t := range vm.Targets {
		if t.Enabled {
			out = append(out, t)
		}
	}
	return out
}

// payload picks the outbound body (Payload over OriginalRequest, matching
// the executor's rule).
func payload(req executor.ExecRequest) []byte {
	if len(bytes.TrimSpace(req.Payload)) > 0 {
		return req.Payload
	}
	return req.OriginalRequest
}

// requestPath forwards the inbound API path so the nested execution's
// stream framing and image/speech routes match the client's.
func requestPath(req executor.ExecRequest) string {
	if p, ok := req.Metadata[executor.RequestPathMetadataKey].(string); ok {
		return strings.TrimSpace(p)
	}
	return ""
}

// Execute resolves a virtual model alias and walks its target list,
// returning the first successful non-streaming response.
//
// Resolve order (defense-in-depth, mirrors executor.Prepare):
//  1. credential binding check (CheckBinding) + prefix/instance match
//  2. routing enabled + alias configured/enabled
//  3. per target: cooldown gate -> host.model.execute -> classify
//
// Returns (handled=false) when the model is not a virtual alias at all.
func (r *Router) Execute(ctx context.Context, req executor.ExecRequest, routing config.Routing, deps executor.Deps) (executor.ExecResponse, bool, error) {
	inst, vm, handled, err := r.resolve(req, routing, deps)
	if !handled {
		return executor.ExecResponse{}, false, nil
	}
	if err != nil {
		return executor.ExecResponse{}, true, err
	}
	if r.caller() == nil {
		return executor.ExecResponse{}, true, &executor.StatusError{
			Code: "upstream_unavailable", HTTPStatus: http.StatusServiceUnavailable, Retryable: true,
			Message: "provider-hub: smart: host model transport is unavailable",
		}
	}
	_ = inst // resolved already inside resolve(); kept for symmetry
	var lastErr error
	for _, target := range enabledTargets(vm) {
		if r.downed(target.Model) {
			continue
		}
		resp, terr := r.execOne(ctx, req, target)
		if terr == nil {
			r.logf("provider-hub: smart: %s -> %s OK", req.Model, target.Model)
			return executor.ExecResponse{
				Payload: rewriteResponseModel(resp.Body, req.Model),
				Headers: resp.Headers,
			}, true, nil
		}
		if terr.fatal {
			return executor.ExecResponse{}, true, terr.err
		}
		r.down(target.Model, terr.cooldown, errorSummary(terr.err))
		lastErr = terr.err
	}
	if lastErr == nil {
		r.logf("provider-hub: smart: %s: every target is in cooldown", req.Model)
	}
	return executor.ExecResponse{}, true, allDown(vm.Alias)
}

// execOne runs one host.model.execute call and classifies the outcome.
func (r *Router) execOne(ctx context.Context, req executor.ExecRequest, target config.RouteTarget) (*hostModelExecResponse, *targetError) {
	wireReq := hostModelExecRequest{
		EntryProtocol:  OpenAIProto,
		ExitProtocol:   OpenAIProto,
		Model:          target.Model,
		Stream:         false,
		Body:           targetBody(payload(req), target, false),
		HostCallbackID: req.HostCallbackID,
		Path:           requestPath(req),
	}
	_ = ctx // cancellation is host-side via host_callback_id
	raw, err := r.caller()(upstream.MethodHostModelExecute, wireReq)
	if err != nil {
		te := classify(err, 0)
		return nil, &te
	}
	var resp hostModelExecResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		te := classify(fmt.Errorf("decode host.model.execute result: %w", err), 0)
		return nil, &te
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		te := classify(fmt.Errorf("target %s returned status %d", target.Model, resp.StatusCode), resp.StatusCode)
		return nil, &te
	}
	return &resp, nil
}

// ExecuteStream resolves a virtual alias, opens a host model stream on
// the first usable target, verifies the FIRST chunk, then pumps the rest
// on a goroutine. Fallback applies only before the first emitted chunk:
// an opening failure or an errored first read cools the target down and
// moves on; once a payload chunk is emitted the stream is committed.
func (r *Router) ExecuteStream(ctx context.Context, req executor.ExecRequest, streamID string, sink executor.StreamSink, routing config.Routing, deps executor.Deps) (http.Header, bool, error) {
	_, vm, handled, err := r.resolve(req, routing, deps)
	if !handled {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	if r.caller() == nil {
		return nil, true, &executor.StatusError{
			Code: "upstream_unavailable", HTTPStatus: http.StatusServiceUnavailable, Retryable: true,
			Message: "provider-hub: smart: host model transport is unavailable",
		}
	}
	for _, target := range enabledTargets(vm) {
		if r.downed(target.Model) {
			continue
		}
		headers, terr := r.streamOne(ctx, req, streamID, sink, target)
		if terr == nil {
			r.logf("provider-hub: smart: %s -> %s stream opened", req.Model, target.Model)
			return headers, true, nil
		}
		if terr.fatal {
			return nil, true, terr.err
		}
		r.down(target.Model, terr.cooldown, errorSummary(terr.err))
	}
	return nil, true, allDown(vm.Alias)
}

// streamOne opens one target stream, commits it after the first payload
// chunk and starts the pump. A non-nil *targetError means the target
// failed before any chunk was emitted.
func (r *Router) streamOne(ctx context.Context, req executor.ExecRequest, streamID string, sink executor.StreamSink, target config.RouteTarget) (http.Header, *targetError) {
	wireReq := hostModelExecRequest{
		EntryProtocol:  OpenAIProto,
		ExitProtocol:   OpenAIProto,
		Model:          target.Model,
		Stream:         true,
		Body:           targetBody(payload(req), target, true),
		HostCallbackID: req.HostCallbackID,
		Path:           requestPath(req),
	}
	raw, err := r.caller()(upstream.MethodHostModelExecuteStream, wireReq)
	if err != nil {
		te := classify(err, 0)
		return nil, &te
	}
	var opened hostModelStreamResponse
	if err := json.Unmarshal(raw, &opened); err != nil {
		te := classify(fmt.Errorf("decode host.model.execute_stream result: %w", err), 0)
		return nil, &te
	}
	if opened.StatusCode < 200 || opened.StatusCode > 299 {
		te := classify(fmt.Errorf("target %s returned status %d", target.Model, opened.StatusCode), opened.StatusCode)
		return nil, &te
	}
	if strings.TrimSpace(opened.StreamID) == "" {
		te := classify(errors.New("host.model.execute_stream returned no stream_id"), 0)
		return nil, &te
	}

	// Pre-commit read: the stream is only handed to the client after one
	// payload chunk arrives. Failure here is still fall-back eligible.
	first, terr := r.readChunk(opened.StreamID, target.Model)
	if terr != nil {
		r.closeModelStream(opened.StreamID)
		return nil, terr
	}

	go r.pump(opened.StreamID, streamID, first, req, sink)
	return http.Header{"Content-Type": []string{"text/event-stream"}}, nil
}

// readChunk performs one host.model.stream_read and classifies the
// terminal states. A read carrying payload+done keeps the payload.
func (r *Router) readChunk(hostStreamID, target string) (hostModelStreamReadResponse, *targetError) {
	raw, err := r.caller()(upstream.MethodHostModelStreamRead, hostModelStreamReadRequest{StreamID: hostStreamID})
	if err != nil {
		te := classify(err, 0)
		return hostModelStreamReadResponse{}, &te
	}
	var resp hostModelStreamReadResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		te := classify(fmt.Errorf("decode host.model.stream_read result: %w", err), 0)
		return hostModelStreamReadResponse{}, &te
	}
	if resp.Error != "" {
		// Mid/open stream errors carry no status: treat as transient.
		te := classify(fmt.Errorf("target %s stream error: %s", target, resp.Error), 0)
		return resp, &te
	}
	return resp, nil
}

func (r *Router) closeModelStream(hostStreamID string) {
	_, err := r.caller()(upstream.MethodHostModelStreamClose, hostModelStreamReadRequest{StreamID: hostStreamID})
	if err != nil {
		r.warnf("provider-hub: smart: stream_close %s: %v", hostStreamID, err)
	}
}

// pump forwards the committed stream to the client sink. The first chunk
// was already read; afterwards each host.model.stream_read is emitted
// verbatim (with the configured framing) until done/error. The host model
// stream is always closed on exit (the request callback scope also closes
// it, but defer keeps the lifecycle explicit).
func (r *Router) pump(hostStreamID, streamID string, first hostModelStreamReadResponse, req executor.ExecRequest, sink executor.StreamSink) {
	defer r.closeModelStream(hostStreamID)
	ssePrefix := executor.NeedsSSEPrefix(req)
	closed := false
	finish := func(msg string) {
		if !closed {
			closed = true
			sink.Close(streamID, msg)
		}
	}
	emit := func(payload []byte) bool {
		data := deframe(payload)
		if data == "" {
			return true
		}
		data = string(executor.RewriteChunkModel(data, req.Model, r.warnf))
		if ssePrefix {
			data = "data: " + data
		}
		if err := sink.Emit(streamID, []byte(data)); err != nil {
			closed = true
			return false
		}
		return true
	}

	cur := first
	for {
		if len(cur.Payload) > 0 {
			// An upstream error document is terminal: emit verbatim, then
			// close with the error — same contract as executor.pump.
			if msg, isErr := upstreamErrDoc(cur.Payload); isErr {
				emit(cur.Payload)
				finish(fmt.Sprintf("provider-hub: smart: upstream stream error: %s", msg))
				return
			}
			if !emit(cur.Payload) {
				return
			}
		}
		if cur.Done {
			finish("")
			return
		}
		next, terr := r.readChunk(hostStreamID, "")
		if terr != nil {
			// Post-commit: fallback is off the table; surface the failure
			// as a terminal error document + error close.
			emit(errorDoc(errorSummary(terr.err)))
			finish(errorSummary(terr.err))
			return
		}
		cur = next
	}
}

// upstreamErrDoc extracts an {"error": ...} message from a payload chunk
// (mirror of executor.upstreamErrorDoc for the router's pump).
func upstreamErrDoc(payload []byte) (string, bool) {
	data := deframe(payload)
	var doc map[string]any
	if json.Unmarshal([]byte(data), &doc) != nil {
		return "", false
	}
	raw, ok := doc["error"]
	if !ok {
		return "", false
	}
	switch e := raw.(type) {
	case string:
		return e, true
	default:
		b, _ := json.Marshal(e)
		return string(b), true
	}
}

func errorDoc(msg string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": msg,
		"type":    "upstream_error",
	}})
	return b
}

func errorSummary(err error) string {
	if err == nil {
		return "unknown error"
	}
	return err.Error()
}

func statusErr(err error) *executor.StatusError {
	var se *executor.StatusError
	if errors.As(err, &se) {
		return se
	}
	return &executor.StatusError{Code: "upstream_error", Message: errorSummary(err), HTTPStatus: http.StatusBadGateway, Retryable: true}
}

// resolve runs the shared pre-flight: credential binding -> virtual alias
// split -> routing/alias enabled checks. handled=false means the request
// is not a virtual model and the normal executor path should run.
func (r *Router) resolve(req executor.ExecRequest, routing config.Routing, deps executor.Deps) (inst *config.Instance, vm *config.VirtualModel, handled bool, err error) {
	if r.opts.CheckBinding == nil {
		return nil, nil, false, nil
	}
	// Cheap shape check first: models without a "smart/" remainder never
	// hit the router (avoids a second binding check on the normal path).
	// Matches bare "smart/<alias>" too — splitVirtual makes it an alias.
	aliasShape := func() bool {
		m := strings.TrimSpace(req.Model)
		if _, ok := strings.CutPrefix(m, config.SmartModelPrefix); ok {
			return true
		}
		if i := strings.IndexByte(m, '/'); i >= 0 {
			m = m[i+1:]
		}
		_, ok := strings.CutPrefix(m, config.SmartModelPrefix)
		return ok
	}
	if !aliasShape() {
		return nil, nil, false, nil
	}
	inst, err = r.opts.CheckBinding(req)
	if err != nil {
		return nil, nil, true, err
	}
	alias, splitErr := r.splitVirtual(req, inst, deps)
	if splitErr != nil {
		return nil, nil, true, splitErr
	}
	if alias == "" {
		return nil, nil, false, nil
	}
	if !routing.Enabled {
		return nil, nil, true, &executor.StatusError{
			Code: "model_not_found", HTTPStatus: http.StatusNotFound,
			Message: fmt.Sprintf("provider-hub: smart routing is disabled (model %q)", req.Model),
		}
	}
	vm = routing.VirtualModels[alias]
	if vm == nil || !vm.Enabled {
		return nil, nil, true, &executor.StatusError{
			Code: "model_not_found", HTTPStatus: http.StatusNotFound,
			Message: fmt.Sprintf("provider-hub: unknown smart model alias %q (model %q)", alias, req.Model),
		}
	}
	if len(enabledTargets(vm)) == 0 {
		return nil, nil, true, &executor.StatusError{
			Code: "all_targets_unavailable", HTTPStatus: http.StatusServiceUnavailable, Retryable: true,
			Message: fmt.Sprintf("provider-hub: smart: alias %q has no enabled targets", alias),
		}
	}
	return inst, vm, true, nil
}

// ---------------------------------------------------------------------------
// status surface
// ---------------------------------------------------------------------------

// Status renders the routing state for the management /status payload:
// per-alias targets with their reasoning override and cooldown state.
func Status(cfg config.Routing, r *Router) []map[string]any {
	aliases := make([]string, 0, len(cfg.VirtualModels))
	for alias := range cfg.VirtualModels {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	var downs map[string]time.Time
	if r != nil {
		downs = r.Cooldowns()
	} else {
		downs = map[string]time.Time{}
	}
	out := make([]map[string]any, 0, len(aliases))
	for _, alias := range aliases {
		vm := cfg.VirtualModels[alias]
		targets := make([]map[string]any, 0, len(vm.Targets))
		for _, t := range vm.Targets {
			entry := map[string]any{
				"model":   t.Model,
				"enabled": t.Enabled,
			}
			if t.Reasoning != "" {
				entry["reasoning"] = t.Reasoning
			}
			if until, down := downs[t.Model]; down {
				entry["cooldown_until"] = until.UTC().Format(time.RFC3339)
			}
			targets = append(targets, entry)
		}
		out = append(out, map[string]any{
			"alias":        alias,
			"display_name": vm.DisplayName,
			"enabled":      vm.Enabled,
			"targets":      targets,
		})
	}
	return out
}
