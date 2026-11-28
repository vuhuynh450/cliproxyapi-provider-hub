// Package providers holds the upstream adapter registry. Each adapter
// knows how to discover the model list of one instance through the
// upstream.Upstream transport (production: host.http.* callbacks), plus
// optional hooks (request preparation, quota reads).
package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// Instance is one configured upstream (alias of the config type so adapter
// signatures stay short).
type Instance = config.Instance

// BaseURL returns the instance's effective upstream base URL (config
// value or the adapter default from config.DefaultBaseURLs).
func BaseURL(inst *Instance) string {
	if inst == nil {
		return ""
	}
	if strings.TrimSpace(inst.BaseURL) != "" {
		return inst.BaseURL
	}
	return config.DefaultBaseURLs[inst.Adapter]
}

// Capabilities describes what a discovered model can do, mapped from
// upstream-specific capability names.
type Capabilities struct {
	Tools    bool
	Thinking bool
	Vision   bool
}

// Model is one discovered upstream model (upstream name, not the public
// <instance>/<name> ID).
type Model struct {
	ID           string
	DisplayName  string
	Capabilities Capabilities
	// ContextLength is the model's combined context window when the
	// adapter could enrich it (0 = unknown).
	ContextLength int64
	// MaxCompletionTokens is the model's maximum generated output tokens
	// when the adapter could enrich it (0 = unknown; the spec resolver
	// fills the gap).
	MaxCompletionTokens int64
	// ThinkingLevels lists accepted reasoning effort values (e.g.
	// ["low","medium","high"]) when the adapter could enrich them.
	ThinkingLevels []string
	// Raw carries the adapter-specific discovery record for callers that
	// want extra metadata (digest, sizes, owner...). Optional.
	Raw json.RawMessage
}

// Adapter discovers upstream models for one adapter family.
type Adapter interface {
	// DiscoverModels lists the models the instance currently serves.
	// Upstream errors are returned so the caller can keep last-known-good.
	DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error)
}

// RequestPreparer is an optional adapter hook that rewrites the outbound
// /v1/chat/completions payload after the model field has been rewritten.
// body is the marshalled JSON request; stream mirrors the forced
// "stream" flag. The returned warnings describe dropped or downgraded
// fields (logged by the executor); preparation never fails the request —
// unsupported fields are stripped instead.
type RequestPreparer interface {
	PrepareChatRequest(body []byte, stream bool) (out []byte, warnings []string)
}

// Balancer is an optional adapter hook that reads account balance/quota
// for one credential. Results should be cached briefly by the adapter —
// upstreams rate-limit balance endpoints (Ollama Cloud: 10 req/min/user).
type Balancer interface {
	// Balance returns the raw balance document (adapter-specific shape)
	// for key; errors are surfaced, not fatal.
	Balance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error)
}

// BalanceInvalidator is an optional companion to Balancer: adapters that
// cache balance results implement it so callers (e.g. the management
// quota force-refresh) can drop the cached entries of one instance and
// force a live re-fetch.
type BalanceInvalidator interface {
	// InvalidateBalance drops any cached balance entries belonging to
	// inst. It is a no-op for adapters without a balance cache.
	InvalidateBalance(inst *Instance)
}

// CredentialInvalidator is an optional companion to the cached
// account-read interfaces: adapters that cache per-credential reads
// (balance/usage composites, plan scope, …) implement it so callers can
// drop exactly one credential's cached entries when it is removed —
// disconnect, keyset prune, instance deletion — without nuking every
// sibling credential's cache the way InvalidateBalance does. Adapters
// without per-credential caches never implement it; a nil inst is a
// no-op.
type CredentialInvalidator interface {
	// InvalidateCredential drops any cached entries belonging to key on
	// inst.
	InvalidateCredential(inst *Instance, key string)
}

// PlanReporter is an optional adapter hook resolving the account plan of
// one credential without paying for the whole balance composite. It
// returns the raw upstream planId (alias normalization is the caller's)
// plus the subscription status that carried it ("" when the plan came
// from a non-subscription fallback or no subscription record answered).
// Failures should return *PlanError so callers can classify per-cause
// error codes instead of one opaque "fetch failed".
type PlanReporter interface {
	// Plan resolves (planID, subStatus) for key. planID "" with nil
	// error means the account verifiably carries no plan id.
	Plan(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (planID, subStatus string, err error)
}

// PlanError is the typed plan-chain failure a PlanReporter surfaces:
// which leg failed, the HTTP status it answered (0 = transport/timeout,
// a 2xx code = body unparseable or success=false), and whether the leg
// deadline elapsed. Callers map it onto their error taxonomy; Cause is
// the underlying error for logging (never rendered raw to users).
type PlanError struct {
	Leg     string
	Status  int
	Timeout bool
	Cause   error
}

func (e *PlanError) Error() string {
	if e == nil {
		return "plan fetch failed"
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "plan fetch failed on " + e.Leg
}

func (e *PlanError) Unwrap() error { return e.Cause }

// NormalizedBalance is the UI-facing quota snapshot an adapter derives
// from its raw balance document; optional fields stay absent (not zero)
// when the upstream omits them, so the UI never renders fabricated data.
type NormalizedBalance struct {
	Session   *QuotaWindow  `json:"session,omitempty"`
	Weekly    *QuotaWindow  `json:"weekly,omitempty"`
	Credits   *CreditsQuota `json:"credits,omitempty"`
	Purchased *MoneyQuota   `json:"purchased,omitempty"`
}

// QuotaWindow is one percent-based quota window (session/weekly).
// RemainingPercent is the upstream remaining figure verbatim (0–100);
// UsedPercent is 100-remaining, clamped — the UI must never guess.
type QuotaWindow struct {
	RemainingPercent float64 `json:"remaining_percent"`
	UsedPercent      float64 `json:"used_percent"`
	ResetsAt         string  `json:"resets_at,omitempty"`
}

// CreditsQuota is the allowance-based ("credits" plan) quota: the
// period's remaining credit plus the computed usage when an allowance
// is known. balance_usd 0 is a real value, not an absence.
type CreditsQuota struct {
	AllowanceUSD float64 `json:"allowance_usd,omitempty"`
	BalanceUSD   float64 `json:"balance_usd"`
	UsedUSD      float64 `json:"used_usd,omitempty"` // allowance-balance when allowance>0
	PeriodFrom   string  `json:"period_from,omitempty"`
	PeriodUntil  string  `json:"period_until,omitempty"`
}

// MoneyQuota is a plain credit balance (the "purchased" bucket).
type MoneyQuota struct {
	BalanceUSD float64 `json:"balance_usd"`
}

// UsageStats is the normalized view of an account-scoped usage report
// (e.g. Ollama Cloud GET /api/usage?range=7d&group_by=model). Token/cost
// figures are pointers: legacy plans omit them entirely and absent must
// stay distinguishable from 0.
type UsageStats struct {
	RequestCount int              `json:"request_count"`
	UsageUSD     *float64         `json:"usage_usd,omitempty"`
	InputTokens  *int64           `json:"input_tokens,omitempty"`
	OutputTokens *int64           `json:"output_tokens,omitempty"`
	From         string           `json:"from,omitempty"`
	Until        string           `json:"until,omitempty"`
	Groups       []UsageModelStat `json:"groups,omitempty"`
	Buckets      []UsageBucket    `json:"buckets,omitempty"`
	// Weekly is the current quota-week window derived from the balance
	// document's weekly.resets_at plus this report's per-bucket groups.
	// Unlike the report range (a trailing span), it answers "usage in the
	// quota window that resets at Until". It is absent unless a parseable
	// weekly reset timestamp accompanied the report — the hub never
	// guesses window boundaries.
	Weekly *UsageWindow `json:"weekly,omitempty"`
}

// UsageWindow is the derived current quota-week view: the 7-day window
// ending at the upstream reset time, recomputed from the usage report's
// per-bucket model groups. Because upstream exposes only the reset
// instant (never the window start), AssumedStart is always true and
// Approximate marks resets_at values that are not exactly 00:00:00 UTC
// (the containing day bucket then straddles the window boundary and is
// excluded — the sum undercounts by that bucket's out-of-window share).
type UsageWindow struct {
	From         string           `json:"from"`          // Until − 7d (RFC3339)
	Until        string           `json:"until"`         // the weekly resets_at, verbatim
	AssumedStart bool             `json:"assumed_start"` // always true — derived, not upstream
	Approximate  bool             `json:"approximate,omitempty"`
	RequestCount int              `json:"request_count"`
	Groups       []UsageModelStat `json:"groups,omitempty"`
}

// UsageModelStat is one model's share of the account usage.
type UsageModelStat struct {
	Model        string   `json:"model"`
	RequestCount int      `json:"request_count"`
	UsageUSD     *float64 `json:"usage_usd,omitempty"`
}

// UsageBucket is one time slice of the usage report. Groups carries the
// upstream per-bucket model breakdown verbatim (present when the report
// was requested with group_by=model); sum(Groups) can be smaller than
// RequestCount — the remainder went to models the report does not name.
type UsageBucket struct {
	From         string           `json:"from"`
	RequestCount int              `json:"request_count"`
	Groups       []UsageModelStat `json:"groups,omitempty"`
}

// BalanceNormalizer is an optional adapter hook translating the raw
// balance document Balancer returns into the UI-facing normalized shape
// (upstream shapes differ per plan; the UI consumes only the normalized
// view). A nil result means "not normalizable" — callers keep the raw
// document for diagnostics.
type BalanceNormalizer interface {
	NormalizeBalance(raw json.RawMessage) *NormalizedBalance
}

// UsageReporter is an optional adapter hook reporting account usage for
// one credential. The document is account-scoped — keys of one account
// return identical responses and must never be aggregated. Adapters
// should cache briefly (same rate limits as balance apply).
type UsageReporter interface {
	// Usage returns the raw usage document for key; errors are surfaced
	// on their own field, never fatal to the quota entry.
	Usage(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error)
}

// --- Execution driver (adapter-owned request path) -------------------------

// ExecError is an adapter's classified execution failure. The executor maps
// it onto the RPC envelope error verbatim ({Code,Message,HTTPStatus,
// Retryable}); adapters return it for failures whose classification the
// generic upstreamStatusError table cannot express (plan gates, usage-window
// limits, truncated streams). Any non-ExecError a driver returns falls back
// to the generic mapping.
type ExecError struct {
	Code       string
	Message    string
	HTTPStatus int
	Retryable  bool
}

func (e *ExecError) Error() string { return e.Message }

// DriverInput carries the prepared request context an ExecutionDriver
// needs. Body is the client's chat-completions JSON after model rewrite
// and stream forcing (the same Prepared.Payload the generic path would
// POST); the driver is responsible for converting it into the adapter's
// own wire shape.
type DriverInput struct {
	Inst          *Instance
	Key           string
	UpstreamModel string
	// PublicModel is the "<instance>/<model>" id stamped onto emitted
	// chunks and the assembled non-stream response.
	PublicModel string
	Body        []byte
	// HostCallbackID binds host-side cancellation (client disconnect) to
	// the upstream call; propagated onto every request the driver sends.
	HostCallbackID string
	// SSEPrefix reports whether stream chunks keep their "data: " framing
	// (translated client protocols) or go out as bare JSON (chat
	// completions path — the host frames them itself).
	SSEPrefix bool
}

// ExecResult is a completed non-streaming exchange: the assembled
// chat.completion JSON the client receives.
type ExecResult struct {
	Payload []byte
}

// ChunkSink receives one downstream frame per call; a non-nil error means
// the client is gone and the driver must stop the upstream work. Close is
// exactly-once, message "" on success or the failure wording on error.
// Matches executor.StreamSink semantics.
type ChunkSink interface {
	Emit(payload []byte) error
	Close(message string)
}

// ExecutionDriver is an optional adapter hook that owns the whole request
// path for an instance: transport selection, request shaping, streaming
// decode, retry and continuation policies. The executor delegates to it
// instead of its own single-shot POST when the resolved adapter implements
// it. Adapters with dialects the generic OpenAI passthrough cannot express
// (Command Code's dual Provider-API/legacy transport) implement it; plain
// OpenAI-compatible adapters never need it.
type ExecutionDriver interface {
	// Drive performs the request end-to-end and returns the assembled
	// response. Retries and transport flips are the driver's own policy.
	Drive(ctx context.Context, up upstream.Upstream, in DriverInput) (*ExecResult, error)
	// DriveStream performs the streaming request end-to-end: it opens the
	// upstream stream, decodes it, and emits client-shaped chunks to sink —
	// including retries, transport flips and turn continuations — then
	// closes the sink. It may return an error before the stream opens
	// (envelope error); once open, failures are delivered through the sink
	// instead. Implementation may spawn a goroutine for the pump.
	DriveStream(ctx context.Context, up upstream.Upstream, in DriverInput, sink ChunkSink) error
}

// discoveryTimeout bounds one catalog fetch; discovery is a background
// poll, never on the request path.
const discoveryTimeout = 30 * time.Second

// callTimeout bounds auxiliary adapter calls (/api/show enrich, balance)
// — never the request path.
const callTimeout = 8 * time.Second

// registry maps canonical adapter IDs to implementations. Registration is
// package-static (adapters ship inside the .so; config-only providers use
// openai-compat).
var registry = map[string]Adapter{
	config.AdapterOpenAICompat: openAICompat{},
	config.AdapterOllamaCloud:  newOllamaCloud(),
	config.AdapterCommandCode:  newCommandCode(),
}

// Lookup returns the adapter for a canonical adapter ID (see
// config.NormalizeAdapter).
func Lookup(adapter string) Adapter {
	return registry[adapter]
}

// Adapters lists the canonical registered adapter IDs (sorted, for status
// output/tests).
func Adapters() []string {
	out := make([]string, 0, len(registry))
	for id := range registry {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// get performs one GET through the transport, with optional Bearer auth
// taken from the instance's first configured key.
func get(ctx context.Context, up upstream.Upstream, inst *Instance, path string, timeout time.Duration) (upstream.Response, error) {
	return roundTrip(ctx, up, inst, upstream.Request{Method: http.MethodGet, URL: BaseURL(inst) + path}, timeout, keyHeader(inst, ""))
}

// post performs one JSON POST through the transport (e.g. /api/show).
func post(ctx context.Context, up upstream.Upstream, inst *Instance, path string, payload []byte, timeout time.Duration) (upstream.Response, error) {
	req := upstream.Request{
		Method:  http.MethodPost,
		URL:     BaseURL(inst) + path,
		Headers: map[string][]string{"Content-Type": {"application/json"}},
		Body:    payload,
	}
	return roundTrip(ctx, up, inst, req, timeout, keyHeader(inst, ""))
}

// keyHeader returns an Authorization header for an explicit key, or for
// the instance's first configured key when key is empty ("" = no header).
func keyHeader(inst *Instance, key string) map[string][]string {
	if key == "" && inst != nil && len(inst.Keys) > 0 {
		key = inst.Keys[0]
	}
	if key == "" {
		return nil
	}
	return map[string][]string{"Authorization": {"Bearer " + key}}
}

func roundTrip(ctx context.Context, up upstream.Upstream, inst *Instance, req upstream.Request, timeout time.Duration, auth map[string][]string) (upstream.Response, error) {
	if up == nil {
		return upstream.Response{}, fmt.Errorf("no upstream transport configured")
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	if timeout <= 0 {
		timeout = discoveryTimeout
	}
	// Discovery/auxiliary calls go to the instance's own endpoints; carry
	// its private-upstream allowance so redirect validation (Direct)
	// applies the same policy the instance was configured with.
	if inst != nil {
		callCtx = upstream.WithAllowPrivate(callCtx, inst.AllowPrivateUpstream)
	}
	callCtx, cancel := context.WithTimeout(callCtx, timeout)
	defer cancel()
	if req.Headers == nil {
		req.Headers = map[string][]string{}
	}
	for k, vs := range auth {
		req.Headers[k] = vs
	}
	resp, err := up.Do(callCtx, req)
	if err != nil {
		return upstream.Response{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return upstream.Response{}, fmt.Errorf("%s %s: status %d", req.Method, req.URL, resp.StatusCode)
	}
	return resp, nil
}

func trimName(s string) string { return strings.TrimSpace(s) }

// ensureStreamUsage injects stream_options.include_usage so streaming
// clients still receive a usage chunk on upstreams that support it
// (Ollama Cloud does — RESEARCH-OLLAMA §5). A client-supplied
// stream_options object is left untouched.
func ensureStreamUsage(doc map[string]any, stream bool) {
	if !stream {
		return
	}
	raw, exists := doc["stream_options"]
	if !exists || raw == nil {
		doc["stream_options"] = map[string]any{"include_usage": true}
		return
	}
	if opts, ok := raw.(map[string]any); ok {
		if _, has := opts["include_usage"]; !has {
			opts["include_usage"] = true
		}
	}
}
