// Package router implements Phase-2 smart model routing: a virtual model
// alias ("smart/<alias>", the instance-independent canonical id) resolves
// to an ordered list of REAL published model ids and each execution walks
// that list through the host's own model executor (host.model.execute /
// execute_stream / stream_read / stream_close). Fallback happens only
// before the first emitted stream chunk.
//
// Target health is tracked per (provider|model) key — a target naming an
// explicit provider shares its cooldown with the same model id executed
// under it, while the same model under another provider stays healthy.
// Failures apply bounded exponential backoff (30s << failures, capped at
// 5m, floored by the host's Retry-After hint) and reset on success. After
// a cooldown expires the NEXT real request is the half-open probe: it
// claims the slot via a CAS-style flag, concurrent requests treat the
// target as still down (anti-probe-storm), and the outcome either clears
// the state or applies the next backoff step.
//
// Recovery is quota-aware, lazily: the cooldown-expiry check refreshes
// host.auth.list (single-flight, >=5s between fetches). When every auth
// that can serve the target is still unavailable it extends the cooldown
// to the earliest next_retry_after — the auth list never clears cooldown
// by itself, a successful probe does.
//
// Error classification (host v8.1.4-verified): host callback failures
// arrive as *upstream.HostError whose Code is always "host_call_failed" —
// the meaningful signal is HTTPStatus (the conductor propagates the real
// model-execution status, e.g. 429). Retry-After is recovered from
// success-envelope headers on non-2xx results (the error path drops it).
// Stream-read errors arrive as flattened strings; a small classifier
// maps quota/cancellation phrases onto the same classes.
//
// Target-resolution failures (the host can no longer resolve the target
// model/provider — "unknown provider for model", structured
// model_not_found documents, 400/404/422 model-support replies) are
// translated to a transient 503 before classification continues: the
// host conductor would otherwise apply its 12h model-support auth
// cooldown, killing every alias on the serving credential (P02-D2R2).
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
)

// OpenAIProto is the translator format the plugin's executor declares
// (executor_input_formats = chat-completions -> "openai"). It is the
// fallback entry/exit protocol when the inbound request carries no
// Format/SourceFormat.
const OpenAIProto = "openai"

const (
	// defaultCooldown is the backoff floor and the single-step period for
	// generic transient failures.
	defaultCooldown = 30 * time.Second
	// maxCooldown bounds the exponential backoff (30s -> ... -> 300s).
	maxCooldown = 300 * time.Second
	// authListMinInterval rate-limits host.auth.list refreshes at
	// cooldown-expiry evaluation (single-flight; a fresh snapshot is
	// reused by every concurrent request).
	authListMinInterval = 5 * time.Second
	// historyCap bounds the in-memory route-decision ring buffer.
	historyCap = 256
)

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
	// RoutingRecordAuth reports whether req's credential storage is a
	// plugin-owned P02 routing record with a VALID signature (the service
	// re-parses StorageJSON and verifies against the secret ring — the
	// role="routing" marker alone is never proof). A non-nil record lets
	// resolve bypass CheckBinding (the record has no instance/key); the
	// record still only serves while routing.independent is on, routing
	// is enabled and the record's own disabled flag is clear. Nil disables
	// record recognition entirely — such requests then take the ordinary
	// binding path and fail invalid_credential.
	RoutingRecordAuth func(executor.ExecRequest) (*auth.RoutingRecord, bool)
	// AuthList lists host auth files (host.auth.list); used only at
	// cooldown-expiry evaluation to keep a target held while every
	// serving credential is still unavailable. Nil skips the gate.
	AuthList func() ([]auth.FileEntry, error)
	// Logf receives routing decisions (fallback, cooldown, exhaustion).
	Logf func(level, format string, args ...any)
	// MetaFor resolves per-target context metadata (window, max output)
	// for the status view. Nil reports unknown/zero — values are never
	// guessed. The routing gate does not read it yet: this feeds the
	// management read path, not admission.
	MetaFor func(config.RouteTarget) modelmeta.Meta
	// MetaForView is the P03 single-generation variant: it returns a
	// per-resolution meta resolver bound to ONE metadata generation
	// (one catalog view), so an intersection never mixes pre- and
	// post-refresh values mid-flight (contract §2.4). When set it takes
	// precedence over MetaFor for request-path resolutions; MetaFor
	// remains the status-path fallback.
	MetaForView func() func(config.RouteTarget) modelmeta.Meta
	// Now is the clock (tests may freeze it).
	Now func() time.Time
	// Usage receives per-request/per-attempt analytics snapshots. Nil (or
	// an observer with Active()==false) disables collection with zero
	// bookkeeping — routing behavior never depends on it.
	Usage usage.Observer
}

// targetState is the recorded health of one (provider|model) target.
// An entry exists only while the target is down or being probed — a
// successful probe removes it (HEALTHY is the absence of an entry).
type targetState struct {
	// until is the cooldown deadline. Expired + probing=false means the
	// next admitted request is the half-open probe.
	until time.Time
	// probing marks the single in-flight half-open request.
	probing bool
	// failures counts consecutive failures, driving the backoff step.
	failures int
}

// TargetState is the read-only status view of targetState.
type TargetState struct {
	Until    time.Time
	Probing  bool
	Failures int
}

// RouteEvent is one recorded routing decision (ring buffer, newest last).
type RouteEvent struct {
	Time   time.Time `json:"ts"`
	Alias  string    `json:"alias"`
	Target string    `json:"target"`
	Event  string    `json:"event"`
	Status string    `json:"status,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// Router resolves virtual aliases and executes them via the host.
type Router struct {
	opts Options

	mu        sync.Mutex
	cooldowns map[string]*targetState // "provider\x00model" -> health record

	// authMu serializes host.auth.list refreshes (single-flight);
	// authAt is the last fetch time for the >=5s min interval.
	authMu  sync.Mutex
	authAt  time.Time
	history []RouteEvent

	// streamReads counts host.model.stream_read calls — observability for
	// the pull-rate audit (a healthy host blocks per read; a busy-poll
	// loop would inflate this counter far beyond the emitted chunks).
	streamReads atomic.Uint64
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
	return &Router{opts: opts, cooldowns: map[string]*targetState{}}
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

// record appends one event to the bounded history ring.
func (r *Router) record(alias, target, event, status, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.history) >= historyCap {
		copy(r.history, r.history[1:])
		r.history = r.history[:len(r.history)-1]
	}
	r.history = append(r.history, RouteEvent{
		Time:   r.opts.Now().UTC(),
		Alias:  alias,
		Target: target,
		Event:  event,
		Status: status,
		Reason: reason,
	})
}

// Recent returns the newest history events (max n, newest first).
func (r *Router) Recent(n int) []RouteEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 || n > len(r.history) {
		n = len(r.history)
	}
	out := make([]RouteEvent, 0, n)
	for i := len(r.history) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, r.history[i])
	}
	return out
}

// StreamReads reports the total host.model.stream_read calls issued —
// the pull-rate observability counter.
func (r *Router) StreamReads() uint64 { return r.streamReads.Load() }

// ---------------------------------------------------------------------------
// wire types (snake_case — verified against pluginapi.HostModel* in v8.1.4)
// ---------------------------------------------------------------------------

type hostModelExecRequest struct {
	EntryProtocol  string `json:"entry_protocol"`
	ExitProtocol   string `json:"exit_protocol"`
	Model          string `json:"model"`
	Stream         bool   `json:"stream"`
	Body           []byte `json:"body"`
	ForcedProvider string `json:"forced_provider,omitempty"`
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

// splitVirtual inspects req.Model and reports whether it names the
// canonical virtual alias "smart/<alias>". Instance-qualified ids
// ("<inst>/smart/<alias>") are deliberately NOT virtual: the legacy
// instance-scoped form is gone, so such a request falls through to the
// ordinary executor path (which applies its own instance-prefix rules).
func splitVirtual(req executor.ExecRequest) string {
	model := strings.TrimSpace(req.Model)
	alias, ok := strings.CutPrefix(model, config.SmartModelPrefix)
	if !ok {
		return ""
	}
	return strings.TrimSpace(alias)
}

// ---------------------------------------------------------------------------
// cooldown bookkeeping
// ---------------------------------------------------------------------------

// keyOf is the shared health-map key: provider + "\x00" + model. A target
// without an explicit provider key falls back to the bare model id.
func keyOf(t config.RouteTarget) string {
	if p := strings.TrimSpace(t.Provider); p != "" {
		return p + "\x00" + t.Model
	}
	return t.Model
}

// backoff returns the cooldown for the failure count: 30s << (failures-1)
// bounded by maxCooldown — 30s, 60s, 120s, 240s, 300s, 300s...
func backoff(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	d := defaultCooldown << (failures - 1)
	if d <= 0 || d > maxCooldown {
		return maxCooldown
	}
	return d
}

// admit decides whether the next request may attempt target. It returns
// (ok, probe) where probe marks the claimed half-open slot: only the
// first request past an expired cooldown wins it; concurrent callers see
// the target as still down. Cooldown-expiry is also where the lazy quota
// gate runs: a fresh host.auth.list that shows EVERY serving credential
// still unavailable extends the cooldown to the earliest
// next_retry_after instead of burning a probe.
//
// The mutex is NEVER held across host calls: the auth list refresh and
// the execution itself happen outside r.mu.
func (r *Router) admit(alias string, t config.RouteTarget, deps executor.Deps) (bool, bool) {
	key := keyOf(t)
	now := r.opts.Now()

	r.mu.Lock()
	st := r.cooldowns[key]
	switch {
	case st == nil:
		r.mu.Unlock()
		return true, false // never failed — plain attempt
	case now.Before(st.until) || st.probing:
		r.mu.Unlock()
		return false, false // still down, or a probe is already in flight
	}
	r.mu.Unlock()

	// Cooldown just expired: lazy quota gate first. A hold extends the
	// cooldown — no probe is spent while no credential can serve anyway.
	if holdUntil, why := r.quotaHold(t, deps); !holdUntil.IsZero() {
		r.mu.Lock()
		if cur := r.cooldowns[key]; cur != nil && !cur.probing && holdUntil.After(cur.until) {
			cur.until = holdUntil
		}
		r.mu.Unlock()
		r.record(alias, t.Model, "quota_hold", "", why)
		r.logf("provider-hub: smart: target %s held by quota gate until %s (%s)",
			t.Model, holdUntil.UTC().Format(time.RFC3339), why)
		return false, false
	}

	r.mu.Lock()
	st = r.cooldowns[key]
	if st == nil {
		// Concurrent probe already succeeded and cleared the record —
		// treat the target as healthy for this request too.
		r.mu.Unlock()
		return true, false
	}
	if r.opts.Now().Before(st.until) || st.probing {
		r.mu.Unlock()
		return false, false
	}
	st.probing = true
	r.mu.Unlock()
	r.record(alias, t.Model, "probe_start", "", "")
	return true, true
}

// clearProbe releases the half-open slot without touching the health
// verdict (used on local/cancel failures that say nothing about the
// target, and on fatal errors that propagate without fallback).
func (r *Router) clearProbe(key string) {
	r.mu.Lock()
	if st := r.cooldowns[key]; st != nil {
		st.probing = false
	}
	r.mu.Unlock()
}

// markDown applies the cooldown verdict: consecutive failures drive the
// backoff step; the failure's own floor (Retry-After) raises it. The
// probe flag is always released.
func (r *Router) markDown(key string, te *targetError) time.Duration {
	r.mu.Lock()
	st := r.cooldowns[key]
	if st == nil {
		st = &targetState{}
		r.cooldowns[key] = st
	}
	st.probing = false
	st.failures++
	d := backoff(st.failures)
	if te.cooldown > d {
		d = te.cooldown
	}
	st.until = r.opts.Now().Add(d)
	r.mu.Unlock()
	r.warnf("provider-hub: smart: target %s in cooldown %s (failures=%d, %s)",
		strings.ReplaceAll(key, "\x00", "|"), d.Round(time.Second), st.failures, errorSummary(te.err))
	return d
}

// markHealthy clears all recorded failure state (probe success or any
// successful attempt) — the target returns to HEALTHY.
func (r *Router) markHealthy(key string) {
	r.mu.Lock()
	delete(r.cooldowns, key)
	r.mu.Unlock()
}

// settle applies an attempt's outcome: success clears the record; a
// cooldown verdict backs off; a no-cooldown failure (local cancel) only
// releases the probe slot.
func (r *Router) settle(alias, key string, probe bool, terr *targetError) {
	if terr == nil {
		r.markHealthy(key)
		if probe {
			r.record(alias, key, "probe_ok", "", "")
		}
		return
	}
	if terr.noCooldown {
		r.clearProbe(key)
		return
	}
	r.markDown(key, terr)
	if probe {
		r.record(alias, key, "probe_fail", statusText(terr.status), errorSummary(terr.err))
	}
}

// TargetStates snapshots the recorded per-target health for the status
// surface (keyed by the same "provider\x00model" form; model-only keys
// appear bare).
func (r *Router) TargetStates() map[string]TargetState {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]TargetState, len(r.cooldowns))
	for key, st := range r.cooldowns {
		out[key] = TargetState{Until: st.until, Probing: st.probing, Failures: st.failures}
	}
	return out
}

// Prune drops health records whose (provider,model) no longer names an
// enabled target in cfg — cooldown state survives reconfigures but stale
// keys never linger. Called on every effective-config swap.
func (r *Router) Prune(cfg config.Routing) {
	keep := map[string]struct{}{}
	for _, vm := range cfg.VirtualModels {
		if vm == nil || !vm.Enabled {
			continue
		}
		for _, t := range vm.Targets {
			if t.Enabled {
				keep[keyOf(t)] = struct{}{}
			}
		}
	}
	r.mu.Lock()
	for key := range r.cooldowns {
		if _, ok := keep[key]; !ok {
			delete(r.cooldowns, key)
		}
	}
	r.mu.Unlock()
}

// ---------------------------------------------------------------------------
// quota-aware recovery (lazy host.auth.list gate)
// ---------------------------------------------------------------------------

// authSnapshot refreshes the auth file list at most once per
// authListMinInterval (single-flight). A refresh failure returns nil —
// the gate fails OPEN so a transient auth-list outage cannot pin targets.
func (r *Router) authSnapshot() []auth.FileEntry {
	if r.opts.AuthList == nil {
		return nil
	}
	r.authMu.Lock()
	defer r.authMu.Unlock()
	if r.opts.Now().Sub(r.authAt) < authListMinInterval && !r.authAt.IsZero() {
		return nil // fresh-enough snapshot already evaluated by a peer
	}
	entries, err := r.opts.AuthList()
	if err != nil {
		r.warnf("provider-hub: smart: host.auth.list failed (quota gate open): %v", err)
		return nil
	}
	r.authAt = r.opts.Now()
	return entries
}

// quotaHold reports whether the target must stay cooled because every
// credential that could serve it is still unavailable. It returns the
// earliest next_retry_after (capped at now+maxCooldown) — the hold
// deadline — or the zero time when a probe may run.
//
// Credential scoping is best-effort — the serving set is as narrow as the
// target allows:
//   - "<inst>/<m>" where inst is a configured provider-hub instance (with
//     no provider or provider=provider-hub): the instance's minted files
//     provider-hub-<inst>-*.json — the only creds that can serve it.
//   - provider set otherwise: entries of that host provider key.
//   - anything else: no determinable set; the gate stays open.
//
// A determinable set with ZERO candidates does not hold the target (auth
// files may be re-minted at any time; blocking forever on a transient
// empty listing would wedge the alias).
func (r *Router) quotaHold(t config.RouteTarget, deps executor.Deps) (time.Time, string) {
	if r.opts.AuthList == nil {
		return time.Time{}, ""
	}
	provider := strings.TrimSpace(t.Provider)
	instID := ""
	if slash := strings.IndexByte(t.Model, '/'); slash > 0 {
		if deps != nil && deps.Instance(t.Model[:slash]) != nil {
			instID = t.Model[:slash]
		}
	}
	if provider == "" && instID == "" {
		return time.Time{}, "" // cannot name a serving set — gate open
	}
	entries := r.authSnapshot()
	if entries == nil {
		return time.Time{}, ""
	}
	now := r.opts.Now()
	candidates := 0
	var holdUntil time.Time
	prefix := "provider-hub-" + instID + "-"
	for _, e := range entries {
		if instID != "" && (provider == "" || provider == auth.ProviderID) {
			// Instance-scoped target: only the instance's minted files
			// can serve it (a provider-hub pin narrows to the same set).
			if e.Provider != auth.ProviderID || !strings.HasPrefix(e.Name, prefix) {
				continue
			}
		} else {
			// provider-pinned target outside our instances (native or
			// foreign provider), or no scoping info at all.
			if provider == "" || e.Provider != provider {
				continue
			}
		}
		candidates++
		if e.Disabled || e.Unavailable {
			if e.NextRetryAfter.After(now) && (holdUntil.IsZero() || e.NextRetryAfter.Before(holdUntil)) {
				holdUntil = e.NextRetryAfter
			}
			continue
		}
		// At least one serving credential is usable right now — a probe
		// may run.
		return time.Time{}, ""
	}
	if candidates == 0 {
		return time.Time{}, ""
	}
	if holdUntil.IsZero() || holdUntil.After(now.Add(maxCooldown)) {
		// No retry hint (or one beyond the cap): re-check on the floor
		// cadence instead of pinning indefinitely.
		holdUntil = now.Add(defaultCooldown)
	}
	return holdUntil, fmt.Sprintf("all %d auth(s) unavailable", candidates)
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
	// cooldown is the minimum hold this failure asks for (Retry-After
	// hint or a hard quota floor); the backoff step raises it.
	cooldown time.Duration
	// noCooldown marks failures that carry no health signal (context
	// canceled, local faults): never penalize the target.
	noCooldown bool
	// err is the *StatusError surfaced when no better target succeeds.
	err error
}

// streamQuotaRe maps flattened stream_read error strings to the quota
// class (429) — the host drops structured status on the stream path.
var streamQuotaRe = regexp.MustCompile(`(?i)429|rate.?limit|quota|resource_exhausted|insufficient_quota`)

// classify maps a failure to the routing policy:
//
//	context canceled          -> noCooldown; try next (local cancel)
//	target-resolution failure -> 503 transient; try next (P02-D2R2)
//	429 / stream-quota-phrase -> floor retry_after/30s; try next
//	5xx, 408, transport       -> floor 30s; try next
//	other 4xx (incl. 400)     -> fatal: return immediately
//	anything else             -> transient, floor 30s
func classify(err error, status int) targetError {
	te := targetError{status: status}
	var he *upstream.HostError
	if errors.As(err, &he) {
		if te.status <= 0 {
			te.status = he.HTTPStatus
		}
		if canceledMsg(he.Message) {
			te.noCooldown = true
			te.err = statusErrorOf(err, 0)
			return te
		}
		// A target the host can no longer resolve is a service-side
		// condition, not a client fault: translate to a transient 503 so
		// the host conductor applies its short self-clearing cooldown
		// instead of the 12h model-support one (P02-D2R2).
		if isTargetResolutionError(te.status, he.Message) {
			te.status = http.StatusServiceUnavailable
			te.cooldown = defaultCooldown
			te.err = targetResolutionStatusError(he.Message)
			return te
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
		if isTargetResolutionError(status, err.Error()) {
			te.status = http.StatusServiceUnavailable
			te.cooldown = defaultCooldown
			te.err = targetResolutionStatusError(err.Error())
			return te
		}
		switch {
		case status == http.StatusTooManyRequests:
			te.cooldown = defaultCooldown
		case status == http.StatusRequestTimeout || status >= 500:
			te.cooldown = defaultCooldown
		case status >= 400 && status < 500:
			te.fatal = true
		case status <= 0 && canceledMsg(err.Error()):
			te.noCooldown = true
		default:
			te.cooldown = defaultCooldown
		}
	}
	te.err = statusErrorOf(err, te.status)
	return te
}

// classifyStreamFailure maps a flattened stream_read error string onto
// the same classes. Stream errors carry no status; the quota regex
// restores the 429 signal (quota_exceeded) and "context canceled" is
// recognized as the no-health-signal case. target != "" marks a PRE-COMMIT
// read (streamOne passes the target model; the post-commit pump passes "")
// — only pre-commit failures may translate to the 503 class; post-commit
// errors surface verbatim (no replay, contract).
func classifyStreamFailure(target, msg string) targetError {
	err := fmt.Errorf("target %s stream error: %s", target, msg)
	switch {
	case canceledMsg(msg):
		return targetError{noCooldown: true, err: statusErrorOf(err, 0)}
	case target != "" && isTargetResolutionError(0, msg):
		return targetError{
			status:   http.StatusServiceUnavailable,
			cooldown: defaultCooldown,
			err:      targetResolutionStatusError(msg),
		}
	case streamQuotaRe.MatchString(msg):
		return targetError{status: http.StatusTooManyRequests, cooldown: defaultCooldown, err: statusErrorOf(err, http.StatusTooManyRequests)}
	default:
		return targetError{cooldown: defaultCooldown, err: statusErrorOf(err, 0)}
	}
}

func canceledMsg(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "context canceled") || strings.Contains(m, "context cancelled")
}

// ---------------------------------------------------------------------------
// target-resolution translation (P02-D2R2)
// ---------------------------------------------------------------------------
//
// A smart-alias target names a REAL published model the host executes via
// host.model.*. When that target disappears host-side (provider
// unregistered, model removed) the nested execution fails with a
// model-resolution error: a 400 "unknown provider for model <id>" whose
// body carries {"code":"model_not_found"}, a structured model_not_found
// document, a 404/422 model-support reply, or the same signal flattened
// into a stream_read error string. That is a SERVICE-side condition of
// the target — the client asked for the alias, which exists.
//
// Propagating the raw 4xx is dangerous: the host conductor classifies
// model-support failures (conductor_cooldown.go isModelSupportResultError
// — status 400/404/422 + support phrases, or a structured model_not_found
// payload at ANY status) as a 12h AUTH-level cooldown on the credential
// that served the request. For the P02 routing record that kills EVERY
// alias for 12h, violating the contract that one bad alias must not
// disable the rest. Translating the failure to 503 keeps it a transient
// cooldown (<=60s, self-clearing) while the router's own per-target
// backoff still marks the target down and falls back to the next one.
//
// The matchers below mirror the host's classifiers (host v8.1.x
// conductor_cooldown.go + handlers_routing.go) closely enough to catch
// every shape that would trigger the 12h path — plus the flattened
// variants stream_read produces.

// modelNotFoundIdentifiers are the normalized code/type tokens the host
// treats as an explicit model-not-found signal
// (isModelNotFoundIdentifier).
var modelNotFoundIdentifiers = map[string]bool{
	"model_not_found":       true,
	"model_not_found_error": true,
	"unknown_model":         true,
	"model_does_not_exist":  true,
	"model_not_exist":       true,
}

// modelSupportPhrases mirror isModelSupportErrorMessage: message
// substrings that mark a model-support failure. The host only honors them
// on 400/404/422, so callers must status-gate (stream-read text has no
// status and is checked ungated only for the explicit phrases).
var modelSupportPhrases = []string{
	"model_not_supported",
	"requested model is not supported",
	"requested model is unsupported",
	"requested model is unavailable",
	"model is not supported",
	"model not supported",
	"unsupported model",
	"model unavailable",
	"not available for your plan",
	"not available for your account",
}

// isTargetResolutionError reports whether a host.model.* failure names a
// target the host can no longer resolve. raw is the fullest available
// description: the HostError message (often a JSON error document), an
// envelope error body, or a flattened stream_read string.
//
// Two tiers, mirroring the host's own gating:
//   - UNGATED (any status, including 0): structured model-not-found
//     documents and explicit model-not-found phrasing — the host's
//     explicit check is not status-gated, so neither is ours.
//   - GATED to 400/404/422: the looser model-support phrases.
func isTargetResolutionError(status int, raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	var doc any
	if err := json.Unmarshal([]byte(s), &doc); err == nil && structuredModelNotFound(doc) {
		return true
	}
	text := extractErrorMessage(s)
	if text == "" {
		text = s
	}
	if explicitModelNotFoundMessage(text) ||
		strings.Contains(strings.ToLower(text), "unknown provider for model") {
		return true
	}
	if status != http.StatusBadRequest && status != http.StatusNotFound && status != http.StatusUnprocessableEntity {
		return false
	}
	return isModelSupportMessage(text) || isModelSupportMessage(s)
}

// structuredModelNotFound scans a decoded JSON error document for the
// host's explicit model-not-found signals: a code/type field carrying a
// model-not-found identifier, or a message-ish field matching the
// explicit phrasing — recursively (port of containsStructuredModelNotFound
// with no requested-model narrowing: the target id is not known here and
// the strong identifiers suffice).
func structuredModelNotFound(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for key, item := range t {
			if s, ok := item.(string); ok {
				switch strings.ToLower(strings.TrimSpace(key)) {
				case "code", "type":
					norm := strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(s)))
					if modelNotFoundIdentifiers[norm] {
						return true
					}
				case "error", "message", "detail", "error_description", "title":
					if explicitModelNotFoundMessage(s) {
						return true
					}
				}
			}
			switch item.(type) {
			case map[string]any, []any:
				if structuredModelNotFound(item) {
					return true
				}
			}
		}
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && explicitModelNotFoundMessage(s) {
				return true
			}
			if structuredModelNotFound(item) {
				return true
			}
		}
	}
	return false
}

// explicitModelNotFoundMessage is a port of the host's
// isExplicitModelNotFoundMessage evaluated without a requested-model
// reference: normalized model_not_found/unknown_model markers, the bare
// "no such model"/"unknown model" prefixes, and "<model-phrase> not
// found / does not exist / is unknown" shapes. The "in request"/"in
// body" exclusions keep client-fault phrasing out.
func explicitModelNotFoundMessage(message string) bool {
	lower := strings.Trim(strings.ToLower(strings.TrimSpace(message)), " .!;\t\r\n")
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "in request") || strings.Contains(lower, "in body") || strings.Contains(lower, "request body") {
		return false
	}
	normalized := strings.ReplaceAll(lower, "-", "_")
	if strings.Contains(normalized, "model_not_found") || strings.Contains(normalized, "unknown_model") {
		return true
	}
	for _, prefix := range []string{"no such model", "unknown model"} {
		if lower != prefix && !strings.HasPrefix(lower, prefix+" ") && !strings.HasPrefix(lower, prefix+":") {
			continue
		}
		// Any remainder still names a model the host could not resolve —
		// via host.model.* the only model in scope IS the target.
		return true
	}
	for _, prefix := range []string{"the requested model", "requested model", "the model", "model"} {
		if lower != prefix && !strings.HasPrefix(lower, prefix+" ") && !strings.HasPrefix(lower, prefix+":") {
			continue
		}
		remainder := strings.TrimSpace(strings.TrimPrefix(lower, prefix))
		remainder = strings.TrimSpace(strings.TrimPrefix(remainder, ":"))
		return isMissingModelPhrase(remainder)
	}
	return false
}

// isMissingModelPhrase ports the host's missing-model tail phrases.
func isMissingModelPhrase(value string) bool {
	switch strings.Trim(value, " .!;\t\r\n") {
	case "not found", "was not found", "could not be found", "does not exist",
		"doesn't exist", "not exist", "is unknown",
		"does not exist or you do not have access to it":
		return true
	default:
		return false
	}
}

// isModelSupportMessage reports whether msg contains one of the host's
// model-support phrases (status-gated by the caller).
func isModelSupportMessage(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	for _, pattern := range modelSupportPhrases {
		if strings.Contains(lower, pattern) {
			return true
		}
	}
	return false
}

// extractErrorMessage pulls the human-readable message out of an upstream
// error document: {"error":"..."}, {"error":{"message":"..."}} or a bare
// {"message":"..."}. Plain text passes through; a JSON document without a
// usable message yields "" — the raw structure is never surfaced because
// it can carry structured model_not_found markers the host would
// re-classify (see targetResolutionStatusError).
func extractErrorMessage(body string) string {
	s := strings.TrimSpace(body)
	if s == "" {
		return ""
	}
	var doc any
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		return s
	}
	return errorMessageFromJSON(doc)
}

// errorMessageFromJSON extracts a plain-text message from a decoded JSON
// error document. A message that is itself JSON is refused: surfacing it
// verbatim would let a double-encoded {"code":"model_not_found"} reach
// the host's structured classifier and re-trigger the 12h cooldown.
func errorMessageFromJSON(doc any) string {
	m, ok := doc.(map[string]any)
	if !ok {
		return ""
	}
	msg := ""
	if e, ok := m["error"]; ok {
		switch ev := e.(type) {
		case string:
			msg = ev
		case map[string]any:
			if s, ok := ev["message"].(string); ok {
				msg = s
			}
		}
	}
	if msg == "" {
		if s, ok := m["message"].(string); ok {
			msg = s
		}
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	var inner any
	if json.Unmarshal([]byte(msg), &inner) == nil {
		return ""
	}
	return msg
}

// targetResolutionStatusError builds the client-facing error for a
// translated target-resolution failure: 503 + retryable + the ORIGINAL
// upstream message (extracted to plain text — never the raw JSON
// envelope, which would re-arm the host's model-not-found classifier).
func targetResolutionStatusError(detail string) *executor.StatusError {
	msg := extractErrorMessage(detail)
	if msg == "" {
		msg = "provider-hub: smart: target could not be resolved by the host (model/provider unavailable)"
	}
	return &executor.StatusError{
		Code:       "upstream_unavailable",
		Message:    msg,
		HTTPStatus: http.StatusServiceUnavailable,
		Retryable:  true,
	}
}

// retryAfterFloor parses the Retry-After response header (delta-seconds
// or HTTP-date) into a cooldown floor; absent/unparseable/negative yields 0.
func retryAfterFloor(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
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

// requestPath forwards the inbound API path so the nested execution's
// stream framing and image/speech routes match the client's.
func requestPath(req executor.ExecRequest) string {
	if p, ok := req.Metadata[executor.RequestPathMetadataKey].(string); ok {
		return strings.TrimSpace(p)
	}
	return ""
}

// entryProtocol derives entry_protocol for the nested execution from the
// inbound executor request: the payload's own format first (Payload is
// forwarded verbatim, so its format is what the nested executor receives),
// then the original client format, finally the openai default.
func entryProtocol(req executor.ExecRequest) string {
	if f := strings.TrimSpace(req.Format); f != "" {
		return f
	}
	if f := strings.TrimSpace(req.SourceFormat); f != "" {
		return f
	}
	return OpenAIProto
}

// Execute resolves a virtual model alias and walks its target list,
// returning the first successful non-streaming response.
//
// Resolve order (defense-in-depth):
//  1. canonical "smart/<alias>" shape + credential binding check
//     (CheckBinding) — qualified "<inst>/smart/<alias>" ids never get here
//  2. routing enabled + alias configured/enabled
//  3. per target: admit gate (cooldown/backoff/half-open/quota) ->
//     host.model.execute -> classify -> settle
//
// Returns (handled=false) when the model is not a virtual alias at all.
func (r *Router) Execute(ctx context.Context, req executor.ExecRequest, routing config.Routing, deps executor.Deps) (executor.ExecResponse, bool, error) {
	_, vm, handled, err := r.resolve(req, routing, deps)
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
	// Reasoning-effort decision: one parse + one level-intersection
	// snapshot shared by every attempt of this request (spec §4-§5).
	// Rejections return BEFORE the first host.model.* call.
	doc := parsePayload(payload(req))
	decision, rerr := r.resolveReasoning(vm, doc)
	if rerr != nil {
		return executor.ExecResponse{}, true, rerr
	}
	tracker := newUsageTracker(r.opts.Usage, req.Model, vm.DisplayName, false, r.opts.Now)
	tracker.start()
	requestStatus := usage.RequestExhausted
	selectedTarget := ""
	defer func() { tracker.finishRequest(requestStatus, selectedTarget, "") }()

	var lastErr error
	for i, target := range enabledTargets(vm) {
		key := keyOf(target)
		ok, probe := r.admit(vm.Alias, target, deps)
		if !ok {
			tracker.skipTarget(i)
			continue
		}
		attempt := tracker.beginAttempt(target, i)
		resp, terr := r.execOne(ctx, req, doc, target, decision)
		attempt.finish(resp, terr, false)
		r.settle(vm.Alias, key, probe, terr)
		if terr == nil {
			r.logf("provider-hub: smart: %s -> %s OK", req.Model, target.Model)
			r.record(vm.Alias, target.Model, "success", statusText(resp.StatusCode), "")
			requestStatus = usage.RequestSuccess
			selectedTarget = target.Model
			return executor.ExecResponse{
				Payload: rewriteResponseModel(resp.Body, req.Model),
				Headers: resp.Headers,
			}, true, nil
		}
		if terr.fatal {
			requestStatus = usage.RequestFailed
			return executor.ExecResponse{}, true, terr.err
		}
		r.record(vm.Alias, target.Model, "fallback", statusText(terr.status), errorSummary(terr.err))
		lastErr = terr.err
	}
	r.record(vm.Alias, "", "exhausted", "503", "all targets down or cooling")
	if lastErr == nil {
		r.logf("provider-hub: smart: %s: every target is in cooldown", req.Model)
	}
	return executor.ExecResponse{}, true, allDown(vm.Alias)
}

// execOne runs one host.model.execute call and classifies the outcome.
// The effort stamped into the body comes from the request-scoped
// reasoningDecision: legacy mode re-derives it per target (the
// pre-feature per-target override), every other mode uses the single
// validated level for the whole retry chain.
func (r *Router) execOne(ctx context.Context, req executor.ExecRequest, doc *payloadDoc, target config.RouteTarget, decision *reasoningDecision) (*hostModelExecResponse, *targetError) {
	effort, clean := "", false
	if decision.mode == config.ReasoningModeLegacy {
		effort, clean = target.Reasoning, false
	} else {
		effort, clean = decision.effort, true
	}
	wireReq := hostModelExecRequest{
		EntryProtocol:  entryProtocol(req),
		ExitProtocol:   OpenAIProto,
		Model:          target.Model,
		Stream:         false,
		Body:           doc.TargetBody(target, false, effort, clean),
		ForcedProvider: target.Provider,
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
		// Non-2xx on a success envelope carries headers — Retry-After is
		// honored here (the error-envelope path drops it). The body is the
		// upstream error document: a target-resolution failure translates
		// to 503 (P02-D2R2); other failures keep their status and now
		// surface the real upstream message for debugging. The response
		// (and its error body, which may still carry usage) is returned
		// alongside the targetError; callers ignore resp when terr != nil.
		detail := string(resp.Body)
		if isTargetResolutionError(resp.StatusCode, detail) {
			te := targetError{
				status:   http.StatusServiceUnavailable,
				cooldown: defaultCooldown,
				err:      targetResolutionStatusError(detail),
			}
			return &resp, &te
		}
		msg := fmt.Sprintf("target %s returned status %d", target.Model, resp.StatusCode)
		if inner := extractErrorMessage(detail); inner != "" {
			msg += ": " + inner
		}
		te := classify(errors.New(msg), resp.StatusCode)
		if floor := retryAfterFloor(resp.Headers); floor > te.cooldown {
			te.cooldown = floor
		}
		return &resp, &te
	}
	return &resp, nil
}

// ExecuteStream resolves a virtual alias, opens a host model stream on
// the first usable target, verifies the FIRST chunk, then pumps the rest
// on a goroutine. Fallback applies only before the first emitted chunk:
// an opening failure, an errored first read or a first chunk that IS an
// upstream error document cools the target down and moves on; once a
// payload chunk is emitted the stream is committed.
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
	// Same reasoning-effort gate as Execute: validated once, before the
	// first host.model.execute_stream call.
	doc := parsePayload(payload(req))
	decision, rerr := r.resolveReasoning(vm, doc)
	if rerr != nil {
		return nil, true, rerr
	}
	tracker := newUsageTracker(r.opts.Usage, req.Model, vm.DisplayName, true, r.opts.Now)
	tracker.start()
	requestStatus := usage.RequestExhausted
	defer func() {
		// Once a stream commits, the pump goroutine owns the outcome.
		if !tracker.isCommitted() {
			tracker.finishRequest(requestStatus, "", "")
		}
	}()
	for i, target := range enabledTargets(vm) {
		key := keyOf(target)
		ok, probe := r.admit(vm.Alias, target, deps)
		if !ok {
			tracker.skipTarget(i)
			continue
		}
		attempt := tracker.beginAttempt(target, i)
		headers, terr := r.streamOne(ctx, req, doc, streamID, sink, target, attempt, tracker, decision)
		r.settle(vm.Alias, key, probe, terr)
		if terr == nil {
			r.logf("provider-hub: smart: %s -> %s stream opened", req.Model, target.Model)
			r.record(vm.Alias, target.Model, "success", "stream", "")
			return headers, true, nil
		}
		if terr.fatal {
			requestStatus = usage.RequestFailed
			return nil, true, terr.err
		}
		r.record(vm.Alias, target.Model, "fallback", statusText(terr.status), errorSummary(terr.err))
	}
	r.record(vm.Alias, "", "exhausted", "503", "all targets down or cooling")
	return nil, true, allDown(vm.Alias)
}

// streamOne opens one target stream, commits it after the first payload
// chunk and starts the pump. A non-nil *targetError means the target
// failed before any chunk was emitted.
func (r *Router) streamOne(ctx context.Context, req executor.ExecRequest, doc *payloadDoc, streamID string, sink executor.StreamSink, target config.RouteTarget, attempt *usageAttempt, tracker *usageTracker, decision *reasoningDecision) (http.Header, *targetError) {
	// fail finalizes the attempt before any fallback/return. The stream
	// RPC was already initiated, so the upstream may have consumed tokens
	// even when it failed.
	fail := func(te *targetError) (http.Header, *targetError) {
		attempt.finish(nil, te, true)
		return nil, te
	}
	effort, clean := "", false
	if decision.mode == config.ReasoningModeLegacy {
		effort, clean = target.Reasoning, false
	} else {
		effort, clean = decision.effort, true
	}
	wireReq := hostModelExecRequest{
		EntryProtocol:  entryProtocol(req),
		ExitProtocol:   OpenAIProto,
		Model:          target.Model,
		Stream:         true,
		Body:           doc.TargetBody(target, true, effort, clean),
		ForcedProvider: target.Provider,
		HostCallbackID: req.HostCallbackID,
		Path:           requestPath(req),
	}
	raw, err := r.caller()(upstream.MethodHostModelExecuteStream, wireReq)
	if err != nil {
		te := classify(err, 0)
		return fail(&te)
	}
	var opened hostModelStreamResponse
	if err := json.Unmarshal(raw, &opened); err != nil {
		te := classify(fmt.Errorf("decode host.model.execute_stream result: %w", err), 0)
		return fail(&te)
	}
	if opened.StatusCode < 200 || opened.StatusCode > 299 {
		te := classify(fmt.Errorf("target %s returned status %d", target.Model, opened.StatusCode), opened.StatusCode)
		if floor := retryAfterFloor(opened.Headers); floor > te.cooldown {
			te.cooldown = floor
		}
		return fail(&te)
	}
	if strings.TrimSpace(opened.StreamID) == "" {
		te := classify(errors.New("host.model.execute_stream returned no stream_id"), 0)
		return fail(&te)
	}

	// Pre-commit read: the stream is only handed to the client after one
	// payload chunk arrives. Failure here is still fall-back eligible.
	first, terr := r.readChunk(opened.StreamID, target.Model)
	if terr != nil {
		r.closeModelStream(opened.StreamID)
		return fail(terr)
	}
	// First-read terminal states that still count as pre-commit failures:
	//   - an {"error": ...} document as the first chunk (upstream failure
	//     surfaced inside the stream, e.g. providers that answer 200 then
	//     emit the error document)
	//   - {done: true} with an empty payload (stream ended before any
	//     content — nothing to commit to)
	if len(first.Payload) > 0 {
		if msg, isErr := upstreamErrDoc(first.Payload); isErr {
			r.closeModelStream(opened.StreamID)
			te := classifyStreamFailure(target.Model, msg)
			return fail(&te)
		}
	}
	if first.Done && len(first.Payload) == 0 {
		r.closeModelStream(opened.StreamID)
		te := classify(fmt.Errorf("target %s stream ended before first chunk", target.Model), 0)
		return fail(&te)
	}

	// Commit before spawning the pump so ExecuteStream's defer never races
	// the pump's own finalize.
	tracker.markCommitted()
	go r.pump(opened.StreamID, streamID, first, req, sink, attempt, tracker)
	return http.Header{"Content-Type": []string{"text/event-stream"}}, nil
}

// readChunk performs one host.model.stream_read and classifies the
// terminal states. A read carrying payload+done keeps the payload.
func (r *Router) readChunk(hostStreamID, target string) (hostModelStreamReadResponse, *targetError) {
	r.streamReads.Add(1)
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
		te := classifyStreamFailure(target, resp.Error)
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
func (r *Router) pump(hostStreamID, streamID string, first hostModelStreamReadResponse, req executor.ExecRequest, sink executor.StreamSink, attempt *usageAttempt, tracker *usageTracker) {
	defer r.closeModelStream(hostStreamID)
	// The stream outcome is only known here, not at open: the defer is the
	// single finalize point (normal return AND panic path — the panic
	// itself is intentionally not recovered, matching existing behavior).
	emitFailed := false
	failureMsg := ""
	defer func() {
		if attempt == nil {
			return
		}
		status, category := usage.StatusSuccess, ""
		switch {
		case emitFailed: // sink.Emit failed: client is gone
			status, category = usage.StatusFailed, usage.ErrorCanceled
		case failureMsg != "": // upstream error doc / stream_read failure
			status, category = usage.StatusFailed, usage.ErrorTransient
		}
		attempt.finishStream(status, category, true)
		reqStatus, selected := usage.RequestSuccess, attempt.target.Model
		if status == usage.StatusFailed {
			reqStatus, selected = usage.RequestFailed, ""
		}
		tracker.finishRequest(reqStatus, selected, "")
	}()
	ssePrefix := executor.NeedsSSEPrefix(req)
	closed := false
	finish := func(msg string) {
		if msg != "" && failureMsg == "" {
			failureMsg = msg
		}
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
			// Usage sniffing is read-only: the bytes sent to the client
			// are untouched (last-wins accumulation, error docs/[DONE]
			// skipped by the normalizer).
			if attempt != nil {
				sniffStreamUsage([]byte(deframe(cur.Payload)), &attempt.acc)
			}
			if !emit(cur.Payload) {
				emitFailed = true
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
			if !emit(errorDoc(errorSummary(terr.err))) {
				emitFailed = true
			}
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

func statusText(status int) string {
	if status <= 0 {
		return ""
	}
	return strconv.Itoa(status)
}

// resolve runs the shared pre-flight: credential binding -> virtual alias
// split -> routing/alias enabled checks. handled=false means the request
// is not a virtual model and the normal executor path should run.
func (r *Router) resolve(req executor.ExecRequest, routing config.Routing, deps executor.Deps) (inst *config.Instance, vm *config.VirtualModel, handled bool, err error) {
	if r.opts.CheckBinding == nil {
		return nil, nil, false, nil
	}
	// Cheap shape check first: only the canonical "smart/<alias>" id hits
	// the router (avoids a binding check on the normal executor path).
	// Instance-qualified "<inst>/smart/<alias>" ids are ordinary model
	// ids — they are not handled here.
	alias := splitVirtual(req)
	if alias == "" {
		return nil, nil, false, nil
	}
	// P02 credential classification BEFORE binding: a signature-verified
	// routing record has no instance/key, so CheckBinding can never
	// serve it — it bypasses binding entirely but ONLY while independent
	// mode is on, routing is enabled and the record is not disabled.
	// Every other presentation (custom credential, forged/expired record,
	// independent OFF) takes the ordinary binding path and fails closed.
	var rec *auth.RoutingRecord
	isRecord := false
	if r.opts.RoutingRecordAuth != nil {
		rec, isRecord = r.opts.RoutingRecordAuth(req)
	}
	if isRecord {
		if rec == nil || rec.Disabled || !routing.Independent || !routing.Enabled {
			return nil, nil, true, &executor.StatusError{
				Code: "invalid_credential", HTTPStatus: http.StatusBadRequest,
				Message: fmt.Sprintf("provider-hub: routing record credential %s is not active", req.AuthID),
			}
		}
	} else {
		var err error
		inst, err = r.opts.CheckBinding(req)
		if err != nil {
			return nil, nil, true, err
		}
		// P02 single-owner: under independent mode with a live alias set
		// the routing record owns smart/* — a custom credential may not
		// execute them. Rejected BEFORE the alias lookup so custom creds
		// cannot enumerate alias state; OFF keeps the v0.9.1 behavior.
		if routing.Independent && routing.Active() {
			return nil, nil, true, &executor.StatusError{
				Code: "routing_owned_by_record", HTTPStatus: http.StatusForbidden,
				Message: fmt.Sprintf("provider-hub: smart model %q is owned by the routing record, not this credential", req.Model),
			}
		}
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
// per-alias targets with their reasoning override, cooldown/backoff state
// and probe flag — plus the reasoning-mode surface (effective +
// configured mode, fixed effort, per-target level support and the
// enabled-target level intersection the runtime enforces).
func Status(cfg config.Routing, r *Router) []map[string]any {
	return StatusWithMeta(cfg, r, nil)
}

// StatusWithMeta is Status with an explicit per-target metadata resolver
// (P03-R L1): the management layer passes a resolver bound to ONE
// catalog view so every target of the render resolves against the same
// metadata generation — and so the per-target lookup does not re-read
// the live config snapshot through r.opts.MetaFor for every row. A nil
// metaFor falls back to the router's wired MetaFor (status-path
// fallback), preserving Status's exact behavior for direct callers.
func StatusWithMeta(cfg config.Routing, r *Router, metaFor func(config.RouteTarget) modelmeta.Meta) []map[string]any {
	aliases := make([]string, 0, len(cfg.VirtualModels))
	for alias := range cfg.VirtualModels {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	var downs map[string]TargetState
	if r != nil {
		downs = r.TargetStates()
	} else {
		downs = map[string]TargetState{}
	}
	now := time.Now()
	out := make([]map[string]any, 0, len(aliases))
	for _, alias := range aliases {
		vm := cfg.VirtualModels[alias]
		if vm == nil {
			continue
		}
		targets := make([]map[string]any, 0, len(vm.Targets))
		metas := make([]modelmeta.Meta, 0, len(vm.Targets))
		for _, t := range vm.Targets {
			meta := statusTargetMeta(r, t, metaFor)
			if t.Enabled {
				metas = append(metas, meta)
			}
			entry := map[string]any{
				"model":                   t.Model,
				"enabled":                 t.Enabled,
				"context_window":          meta.ContextWindow,
				"max_output":              meta.MaxOutput,
				"context_source":          meta.ContextSource.String(),
				"max_output_source":       meta.MaxOutputSource.String(),
				"reasoning_state":         reasoningStateForMeta(meta),
				"reasoning_levels_source": meta.LevelsSource.String(),
			}
			// Levels are only claimed when a real source reported them —
			// an unknown source never publishes a set.
			if meta.LevelsSource != modelmeta.SourceUnknown {
				if levels := levelsCanonical(meta.Levels); len(levels) > 0 {
					entry["reasoning_levels"] = levels
				}
			}
			if t.Provider != "" {
				entry["provider"] = t.Provider
			}
			if t.Reasoning != "" {
				entry["reasoning"] = t.Reasoning
			}
			if st, down := downs[keyOf(t)]; down {
				if now.Before(st.Until) || st.Probing {
					entry["cooldown_until"] = st.Until.UTC().Format(time.RFC3339)
				}
				if st.Failures > 0 {
					entry["failures"] = st.Failures
				}
				if st.Probing {
					entry["probing"] = true
				}
			}
			targets = append(targets, entry)
		}
		aliasMeta := statusAliasMeta(vm, metas)
		// The reasoning surface (mode/intersection/levels/warnings) is
		// merged onto these views by the management layer
		// (manage.enrichRoutingViews), which resolves metadata through
		// the catalog — the single computation shared with preview and
		// publication. Duplicating it here would compute the same
		// intersection twice per status request through a different
		// resolver.
		aliasEntry := map[string]any{
			"alias":             alias,
			"display_name":      vm.DisplayName,
			"enabled":           vm.Enabled,
			"context_policy":    vm.ContextPolicy,
			"context_window":    aliasMeta.ContextWindow,
			"max_output":        aliasMeta.MaxOutput,
			"context_source":    aliasMeta.ContextSource.String(),
			"max_output_source": aliasMeta.MaxOutputSource.String(),
			"targets":           targets,
		}
		entry := aliasEntry
		// Policy aliases advertise their resolved input modalities (the
		// same list /v1/models publishes); legacy advertises none.
		if vm.ContextPolicy != config.ContextPolicyLegacy {
			entry["input_modalities"] = aliasMeta.InputModalities()
		}
		out = append(out, entry)
	}
	return out
}

// statusTargetMeta resolves the displayed metadata for one target. An
// explicit metaFor (StatusWithMeta — one catalog view per render) wins;
// otherwise the router's wired MetaFor answers; with neither it surfaces
// only explicit per-target overrides — the status view never guesses
// values.
func statusTargetMeta(r *Router, t config.RouteTarget, metaFor func(config.RouteTarget) modelmeta.Meta) modelmeta.Meta {
	if metaFor != nil {
		return metaFor(t)
	}
	if r != nil && r.opts.MetaFor != nil {
		return r.opts.MetaFor(t)
	}
	var m modelmeta.Meta
	if t.ContextWindow > 0 {
		m.ContextWindow, m.ContextSource = t.ContextWindow, modelmeta.SourceOverride
	}
	if t.MaxOutput > 0 {
		m.MaxOutput, m.MaxOutputSource = t.MaxOutput, modelmeta.SourceOverride
	}
	return m
}

// statusAliasMeta folds the alias's context policy into its advertised
// metadata: custom uses the declared window/budget as overrides;
// safe/adaptive aggregate the enabled targets' resolved metadata (the
// same derivation VirtualMeta applies for /v1/models); legacy — and any
// other policy — advertises zero/unknown.
func statusAliasMeta(vm *config.VirtualModel, targets []modelmeta.Meta) modelmeta.Meta {
	switch vm.ContextPolicy {
	case config.ContextPolicyCustom:
		var m modelmeta.Meta
		if vm.ContextWindow > 0 {
			m.ContextWindow, m.ContextSource = vm.ContextWindow, modelmeta.SourceOverride
		}
		if vm.OutputBudget > 0 {
			m.MaxOutput, m.MaxOutputSource = vm.OutputBudget, modelmeta.SourceOverride
		}
		return m
	case config.ContextPolicySafe, config.ContextPolicyAdaptive:
		return modelmeta.ResolveAlias(vm.ContextPolicy, targets)
	default:
		return modelmeta.Meta{}
	}
}
