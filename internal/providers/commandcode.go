// Command Code adapter — native port of the reference TypeScript plugin
// (opencode-cmd-provider; see docs/COMMANDCODE_INTEGRATION_RESEARCH.md).
//
// Command Code serves two upstream transports from one base URL:
//
//   - Provider API: POST /provider/v1/chat/completions (OpenAI dialect) for
//     every model, and POST /provider/v1/messages (Anthropic dialect) for
//     `claude-*` models.
//   - Legacy gateway: POST /alpha/generate (the official CLI's wire format),
//     required for accounts on the "go" plan.
//
// Transport selection per (instance, model, key): an explicit plan:"go" pin
// on the instance selects legacy upfront; otherwise the session starts on
// the Provider API and the documented plan-gate 403 (code upgrade_required,
// or the "doesn't include API access" phrasing) pins it to legacy for the
// rest of the process. The flip is a transport decision, never a retry.
//
// The adapter owns the whole request path via ExecutionDriver: dialect body
// building, the three SSE codecs, pause_turn continuations (≤5), and the
// retry/failure vocabulary ported from the reference retry.ts.
package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

const (
	// ccMaxTokensCap caps every transport's max_tokens (reference
	// DEFAULT_GENERATE_MAX_TOKENS / DEFAULT_PROVIDER_MAX_TOKENS).
	ccMaxTokensCap = 64000
	// ccLegacyDefaultTemperature is what the legacy gateway has always been
	// sent when the request carries none (reference issue #173).
	ccLegacyDefaultTemperature = 0.3
	// ccMaxPauseContinuations bounds a paused turn's continuations
	// (reference MAX_PAUSE_CONTINUATIONS = 5).
	ccMaxPauseContinuations = 5
	// ccDefaultMaxRetries is the plugin ladder size (reference
	// DEFAULT_MAX_RETRIES = 2 — deliberately shorter than the host's).
	ccDefaultMaxRetries = 2
	// ccMaxRetryDelay bounds the retry ladder and an honoured Retry-After.
	ccMaxRetryDelayMs = 60_000
)

// commandCode is the adapter implementation. The only state is the sticky
// plan-gate flip pin: once the Provider API answers upgrade_required for a
// (instance, model, key) triple, that triple serves from the legacy
// transport for the adapter's lifetime — one flip per model-instance per
// account, so keys of different accounts on one instance cannot inherit
// each other's flip.
type commandCode struct {
	mu           sync.Mutex
	pinnedLegacy map[string]bool
	// auxBalance/auxUsage cache the account-level billing reads
	// (Balancer/UsageReporter) per BaseURL+"\x00"+key — same entry type
	// and TTL rules as ollamacloud (balanceTTL default, 429 Retry-After
	// override).
	auxBalance map[string]balanceEntry
	auxUsage   map[string]balanceEntry
	// planScope caches each credential's whoami org scope (BaseURL+
	// "\x00"+key -> {orgID, fetched}, "" orgID meaning verified
	// no-org/personal) for the PlanReporter chain: an answered whoami
	// serves until ccPlanScopeMaxAge or invalidation, a whoami failure
	// caches nothing so the next call retries it (reference #245).
	// Entries for credentials removed out-of-band age out lazily, the
	// same way the service-side planCache reclaims them — see
	// ccPlanOrgScope.
	planScope  map[string]ccPlanScopeEntry
	balanceTTL time.Duration
	// sleep is the retry-wait hook; tests replace it to keep the ladder
	// instant.
	sleep func(ctx context.Context, d time.Duration) error
}

func newCommandCode() *commandCode {
	return &commandCode{
		pinnedLegacy: map[string]bool{},
		auxBalance:   map[string]balanceEntry{},
		auxUsage:     map[string]balanceEntry{},
		planScope:    map[string]ccPlanScopeEntry{},
		balanceTTL:   time.Minute,
		sleep:        ccSleep,
	}
}

// pinKey identifies the (instance, model, account key) triple a flip pins.
// The key is hashed so the map never retains raw credential material.
func ccFlipPinKey(instID, model, key string) string {
	sum := sha256.Sum256([]byte(key))
	return instID + "\x00" + model + "\x00" + hex.EncodeToString(sum[:])[:8]
}

func (a *commandCode) isPinnedLegacy(instID, model, key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pinnedLegacy[ccFlipPinKey(instID, model, key)]
}

func (a *commandCode) pinLegacy(instID, model, key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pinnedLegacy[ccFlipPinKey(instID, model, key)] = true
}

// isClaudeModel selects the Anthropic Provider dialect (reference
// command-code-model.ts: `modelId.startsWith("claude-")`).
func isClaudeModel(modelID string) bool {
	return strings.HasPrefix(modelID, "claude-")
}

// ccPlanAliases maps the plan ids Command Code's API and CLI use onto the
// reference vocabulary (catalog/plans.ts PLAN_ALIASES). Transport selection
// only ever tests for "go", but the full table is cheap to carry so an
// explicit non-go pin still normalizes to its plan rather than to nothing.
var ccPlanAliases = map[string]string{
	"go": "go", "individual-go": "go",
	// individual-go-v1: live-verified planId on an active Go
	// subscription (2026-10); the new SKU analogous to the pro →
	// pro-v1 reprice (reference issue #162). Keep in sync with the
	// connect.go table.
	"individual-go-v1": "go",
	"goat":             "goat", "individual-goat": "goat",
	"pro": "pro", "individual-pro-v1": "pro",
	"prolegacy": "prolegacy", "pro-legacy": "prolegacy", "pro legacy": "prolegacy",
	"individual-pro": "prolegacy",
	"max":            "max", "max10": "max", "max-10x": "max", "max 10x": "max",
	"individual-max": "max",
	"max20":          "max20", "max-20x": "max20", "max 20x": "max20",
	"individual-ultra": "max20", "ultra": "max20",
	"teampro": "teampro", "team-pro": "teampro", "team pro": "teampro",
	"teams-pro": "teampro",
	"provider":  "provider", "individual-provider": "provider",
}

// ccNormalizePlan resolves a plan id/alias to the canonical plan id; ""
// when the value is not a known plan (reference normalizePlan never
// guesses).
func ccNormalizePlan(value string) string {
	if value == "" {
		return ""
	}
	return ccPlanAliases[strings.ToLower(value)]
}

// useProviderTransport mirrors the reference shouldUseProviderTransport:
// a flipped session stays on legacy, an explicit plan:"go" pin starts on
// legacy, and everything else starts on the Provider API.
func (a *commandCode) useProviderTransport(in *DriverInput) bool {
	if a.isPinnedLegacy(in.Inst.ID, in.UpstreamModel, in.Key) {
		return false
	}
	return ccNormalizePlan(in.Inst.Plan) != "go"
}

// ccProjectSlug derives the legacy x-project-slug header. The reference
// slugifies the process working directory; the hub has no project-path
// context on the request path, so the (already path-unsafe-charset
// restricted) instance ID is the stable, non-secret stand-in.
func ccProjectSlug(instID string) string {
	var b strings.Builder
	b.Grow(len(instID))
	lastDash := false
	for _, r := range strings.ToLower(instID) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "project"
	}
	return slug
}

// ccProviderEndpoint returns the Provider API endpoint for the model's
// dialect.
func ccProviderEndpoint(base, model string) string {
	if isClaudeModel(model) {
		return strings.TrimRight(base, "/") + "/provider/v1/messages"
	}
	return strings.TrimRight(base, "/") + "/provider/v1/chat/completions"
}

func ccLegacyEndpoint(base string) string {
	return strings.TrimRight(base, "/") + "/alpha/generate"
}

// ccLegacyHeaders are the /alpha/generate request headers (reference
// headersFor). x-command-code-version reports ccCompatVersion — a
// protocol-compat declaration tied to the embedded catalog (see the const
// in commandcode_catalog.go). User-Agent, x-session-id and traceparent stay
// out on purpose, as upstream does.
func ccLegacyHeaders(in *DriverInput) map[string][]string {
	return map[string][]string{
		"Content-Type":           {"application/json"},
		"Authorization":          {"Bearer " + in.Key},
		"X-Command-Code-Version": {ccCompatVersion},
		"X-Cli-Environment":      {"production"},
		"X-Project-Slug":         {ccProjectSlug(in.Inst.ID)},
		"X-Taste-Learning":       {"true"},
	}
}

// ccProviderHeaders are the Provider API request headers (reference
// providerHeadersFor). x-cmd-zdr is sent only when the instance opts in —
// and any caller-supplied x-cmd-zdr is stripped from a non-opted-in session
// by construction (no client header reaches this map at all).
func ccProviderHeaders(in *DriverInput) map[string][]string {
	h := map[string][]string{
		"Content-Type":  {"application/json"},
		"Authorization": {"Bearer " + in.Key},
	}
	if in.Inst.ZDR {
		h["X-Cmd-Zdr"] = []string{"1"}
	}
	return h
}

// DiscoverModels implements Adapter: the embedded 92-row catalog is the
// membership authority (the upstream model list is a refresh-time build
// input, never fetched at runtime). Account-level availability is enforced
// by the plan-gate flip, not by hiding models.
func (a *commandCode) DiscoverModels(_ context.Context, _ upstream.Upstream, inst *Instance) ([]Model, error) {
	out := make([]Model, 0, len(commandCodeCatalog))
	for _, e := range commandCodeCatalog {
		raw, _ := json.Marshal(e.wire())
		out = append(out, Model{
			ID:             e.id,
			DisplayName:    e.name,
			ContextLength:  e.contextLength,
			ThinkingLevels: append([]string(nil), e.efforts...),
			Capabilities: Capabilities{
				// The reference never gates tools per model — every
				// catalog model accepts them.
				Tools:    true,
				Thinking: len(e.efforts) > 0 || ccReasoningCapability[e.id],
				Vision:   ccImageModels[e.id],
			},
			Raw: json.RawMessage(raw),
		})
	}
	return out, nil
}

// wire is the catalog row as the reference snapshot records it (the Raw
// passthrough for callers that want cost/provenance metadata).
func (e ccCatalogEntry) wire() map[string]any {
	row := map[string]any{
		"id": e.id, "name": e.name,
		"contextSource": e.contextSource, "costSource": e.costSource,
	}
	if e.contextLength > 0 {
		row["contextLength"] = e.contextLength
	}
	if e.efforts != nil {
		row["efforts"] = e.efforts
	}
	if e.cost != nil {
		row["cost"] = map[string]any{
			"input": e.cost.input, "output": e.cost.output,
			"cacheRead": e.cost.cacheRead, "cacheWrite": e.cost.cacheWrite,
		}
	}
	return row
}

// compile-time interface checks.
var (
	_ Adapter         = (*commandCode)(nil)
	_ ExecutionDriver = (*commandCode)(nil)
)

// errMissingKey is the credential absence the reference surfaces before any
// request is built.
func errMissingKey() *ExecError {
	return &ExecError{
		Code:       "invalid_api_key",
		Message:    "provider-hub: no Command Code API key on the credential (upstream_key)",
		HTTPStatus: 401,
	}
}

// Drive implements ExecutionDriver: the whole request path (transport
// selection, retries, flip, pause_turn) runs inside, streaming internally;
// the assembled parts become one chat.completion JSON.
func (a *commandCode) Drive(ctx context.Context, up upstream.Upstream, in DriverInput) (*ExecResult, error) {
	if strings.TrimSpace(in.Key) == "" {
		return nil, errMissingKey()
	}
	parts, err := a.runTurn(ctx, up, in, nil)
	if err != nil {
		return nil, ccToExecError(err, &in)
	}
	payload, err := assembleCompletion(in, parts)
	if err != nil {
		return nil, err
	}
	return &ExecResult{Payload: payload}, nil
}

// DriveStream implements ExecutionDriver: the pump emits OpenAI-shaped
// chat.completion.chunk frames (bare JSON or "data: "-prefixed per the
// caller's protocol) synthesized from the internal parts.
func (a *commandCode) DriveStream(ctx context.Context, up upstream.Upstream, in DriverInput, sink ChunkSink) error {
	if strings.TrimSpace(in.Key) == "" {
		return errMissingKey()
	}
	emit := newChunkEmitter(in, sink)
	go a.pump(ctx, up, in, emit)
	return nil
}

// pump is the streaming lifecycle goroutine: it runs the turn, forwarding
// every internal part through the emitter, then closes the sink.
func (a *commandCode) pump(ctx context.Context, up upstream.Upstream, in DriverInput, emit *chunkEmitter) {
	_, err := a.runTurn(ctx, up, in, emit.emit)
	emit.finish(err)
}
