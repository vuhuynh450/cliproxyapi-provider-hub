// Package management implements the plugin's Management API surface:
// authenticated JSON routes under /v0/management plus public resource
// routes under /v0/resource/plugins/provider-hub/ (the embedded UI).
//
// Host routing is EXACT match on (method, path) — no path params — so
// instance-scoped operations take the id from ?id= or the JSON body's
// "id" field instead of /instances/{id} segments.
package management

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
)

// Request mirrors the host's pluginapi.ManagementRequest (subset).
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
}

// Response mirrors pluginapi.ManagementResponse (Body is []byte -> base64
// on the wire).
type Response struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// Registration mirrors rpcManagementRegistrationResponse. There is no
// "menus" field on the wire: host builds the CPAMC menu from
// resources[].Menu. A GET route with a non-empty Menu is diverted by the
// host into a public resource route, so authenticated GET routes keep Menu
// empty.
type Registration struct {
	Routes    []Route
	Resources []ResourceRoute
}

// Route is one authenticated route under /v0/management/.
type Route struct {
	Method      string
	Path        string
	Menu        string
	Description string
}

// ResourceRoute is a public GET route under /v0/resource/plugins/<id>/.
type ResourceRoute struct {
	Path        string
	Menu        string
	Description string
}

const (
	routePrefix = "/plugins/" + auth.ProviderID
	// StatusPath is the authenticated JSON status endpoint.
	StatusPath = routePrefix + "/status"
	// InstancesPath lists (GET) and creates (POST) instances.
	InstancesPath = routePrefix + "/instances"
	// Instance sub-actions (id via ?id= or body "id"): the host matches
	// routes exactly, so path parameters cannot be used.
	InstanceDisablePath = InstancesPath + "/disable"
	InstanceEnablePath  = InstancesPath + "/enable"
	InstanceRefreshPath = InstancesPath + "/refresh"
	// InstanceQuotaPath force-refreshes per-key balance reads (POST ?id=):
	// the adapter's balance cache is dropped and the live quota is
	// returned inside the instance view.
	InstanceQuotaPath  = InstancesPath + "/quota"
	InstanceModelsPath = InstancesPath + "/models"
	// InstancePlanRefreshPath force-refreshes the commandcode account
	// plan (POST ?id=): plan + adapter caches are dropped, the account
	// view re-resolved live, returned as {account: ...}.
	InstancePlanRefreshPath = InstancesPath + "/plan-refresh"
	// InstanceKeysPath appends (POST {"keys":[...]}) and removes (DELETE
	// ?index=N) single upstream keys without touching the rest of the
	// instance spec — the UI never sees raw keys, so whole-list PUT
	// cannot express key edits safely.
	InstanceKeysPath = InstancesPath + "/keys"
	// InstanceConnectPath starts the browser connect flow for account-key
	// adapters (commandcode): POST ?id= -> {authorize_url, expires_at}.
	InstanceConnectPath = InstancesPath + "/connect"
	// InstanceConnectStatusPath polls the connect session state (GET ?id=):
	// {state: idle|waiting|connected|expired|error, detail?}.
	InstanceConnectStatusPath = InstancesPath + "/connect-status"
	// InstanceDisconnectPath removes the ad-hoc account credential of an
	// instance (POST ?id=) — config-listed keys are never touched.
	InstanceDisconnectPath = InstancesPath + "/disconnect"
	// InstanceConnectCancelPath aborts the instance's in-flight browser
	// connect session (POST ?id=) — frees the loopback listener port;
	// stored credentials are never touched.
	InstanceConnectCancelPath = InstancesPath + "/connect-cancel"
	// RoutingStatusPath renders (GET) the slim routing-sync status surface
	// consumed by the routing tab's 5s poll: routing.record + sync +
	// overlay + catalog_native + bare instance ids — WITHOUT the
	// per-instance views (no AuthList/quota RPCs). /status stays the full
	// payload for the other tabs.
	RoutingStatusPath = RoutingPath + "/status"
	// RoutingPath renders (GET) the smart-routing config+live state and
	// toggles (PUT {"enabled":bool}) the whole routing section.
	RoutingPath = routePrefix + "/routing"
	// RoutingAliasesPath creates (POST), updates (PUT) and deletes
	// (DELETE) one virtual-model alias. Like instances, the host matches
	// routes exactly, so the alias travels in the JSON body's "alias"
	// field (or ?alias= on DELETE).
	RoutingAliasesPath = RoutingPath + "/aliases"
	// RoutingAliasesPreviewPath dry-runs an alias declaration (POST, body
	// shaped like the aliases create/update payloads) and reports
	// validation + the reasoning-level intersection WITHOUT persisting.
	RoutingAliasesPreviewPath = RoutingAliasesPath + "/preview"
	// RoutingModelsPath lists (GET) the REAL models registered on the host
	// — the target datalist of the routing UI. Virtual aliases are
	// excluded server-side (nested routing is not allowed).
	RoutingModelsPath = RoutingPath + "/models"
	// RoutingOpenCodePath renders (GET) the OpenCode V2 provider config
	// fragment for one alias (?alias=&provider=&baseURL=).
	RoutingOpenCodePath = RoutingPath + "/opencode"

	// Usage analytics read endpoints (all GET). Shared query params:
	// from,to (RFC3339 or YYYY-MM-DD), timezone (IANA), virtual_model,
	// target_model, provider, status. See usage.go for per-route params.
	usagePathBase          = routePrefix + "/usage"
	UsageStatusPath        = usagePathBase + "/status"
	UsageSummaryPath       = usagePathBase + "/summary"
	UsageTimeseriesPath    = usagePathBase + "/timeseries"
	UsageVirtualModelsPath = usagePathBase + "/virtual-models"
	UsageModelsPath        = usagePathBase + "/models"
	UsageRequestsPath      = usagePathBase + "/requests"
	UsageExportPath        = usagePathBase + "/export"

	// UIResourcePath is the public embedded UI resource.
	UIResourcePath = "/ui"

	// maxBodyBytes caps management request payloads (64KB).
	maxBodyBytes = 64 << 10

	// Field bounds for API-supplied instance data. Generous but bounded so
	// a malformed request cannot push unbounded key/model material into
	// the persisted overlay.
	maxKeys        = 64
	maxKeyLen      = 512
	maxListEntries = 512
	maxNameLen     = 256
	// maxAliasLen bounds virtual-model alias ids; maxTargets bounds one
	// alias's fallback list. The semantic checks (charset, collisions,
	// nested smart/ targets, reasoning length) live in config.BuildRouting.
	maxAliasLen = 128
	maxTargets  = 64
)

var (
	// createIDRe is the strict id policy for API-created instances — a
	// conservative subset of the config charset (alphanumeric start, no
	// dots, <=64 chars) so minted auth filenames and public model
	// prefixes stay tightly controlled. Config-YAML ids remain more
	// permissive.
	createIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	// refIDRe validates an instance reference (?id= or body "id") on
	// existing-instance operations — config-owned ids may legally carry
	// dots and run to 128 chars, matching config.validateInstanceID.
	refIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

// Error is the structured error returned by backend operations; it maps
// to {"error":{"code","message"}} plus the HTTP status.
type Error struct {
	HTTPStatus int
	Code       string
	Message    string
}

func (e *Error) Error() string { return e.Message }

// Err builds an Error.
func Err(status int, code, message string) *Error {
	return &Error{HTTPStatus: status, Code: code, Message: message}
}

// InstanceSpec is the JSON body of POST /instances. Field names accept
// both snake_case and the YAML-style kebab-case (base-url,
// refresh-interval, allow-private-upstream).
type InstanceSpec struct {
	ID      string   `json:"id"`
	Adapter string   `json:"adapter"`
	BaseURL string   `json:"base_url"`
	Keys    []string `json:"keys"`
	Models  []string `json:"models"`
	Exclude []string `json:"exclude"`
	// RefreshInterval is a Go duration ("30s", "5m") or seconds.
	RefreshInterval      string `json:"refresh_interval"`
	AllowPrivateUpstream bool   `json:"allow_private_upstream"`
	Disabled             bool   `json:"disabled"`

	// kebab-case aliases (merged in Normalize).
	BaseURLKebab      string `json:"base-url"`
	RefreshKebab      string `json:"refresh-interval"`
	AllowPrivateKebab *bool  `json:"allow-private-upstream"`
}

// Normalize folds kebab-case aliases into the canonical fields.
func (s *InstanceSpec) Normalize() {
	if s.BaseURL == "" {
		s.BaseURL = s.BaseURLKebab
	}
	if s.RefreshInterval == "" {
		s.RefreshInterval = s.RefreshKebab
	}
	if s.AllowPrivateKebab != nil && *s.AllowPrivateKebab {
		s.AllowPrivateUpstream = true
	}
	s.BaseURLKebab, s.RefreshKebab, s.AllowPrivateKebab = "", "", nil
}

// InstancePatch is the JSON body of PUT /instances (id via ?id= or "id").
// Nil fields keep their current value; non-nil replaces (empty slice
// clears). Adapter is immutable — delete + re-add to change it.
type InstancePatch struct {
	ID                   string    `json:"id"`
	BaseURL              *string   `json:"base_url"`
	BaseURLKebab         *string   `json:"base-url"`
	Keys                 *[]string `json:"keys"`
	Models               *[]string `json:"models"`
	Exclude              *[]string `json:"exclude"`
	RefreshInterval      *string   `json:"refresh_interval"`
	RefreshKebab         *string   `json:"refresh-interval"`
	AllowPrivateUpstream *bool     `json:"allow_private_upstream"`
	AllowPrivateKebab    *bool     `json:"allow-private-upstream"`
}

// InstanceKeysRequest is the JSON body of POST /instances/keys (id via
// ?id= or "id"). Keys are appended to the instance's existing set —
// entries are trimmed, empties and duplicates (within the request and
// against stored keys) are dropped by the backend.
type InstanceKeysRequest struct {
	ID   string   `json:"id"`
	Keys []string `json:"keys"`
}

// ---------------------------------------------------------------------------
// Smart routing request types (routing.virtual-models management)
// ---------------------------------------------------------------------------

// RoutingTargetRequest declares one fallback target inside an alias
// request. Enabled defaults to true when absent (matching config spec
// semantics); the persisted overlay form carries `disabled` instead.
// ContextWindow/MaxOutput are optional metadata overrides (0 = none).
type RoutingTargetRequest struct {
	Model         string `json:"model"`
	Provider      string `json:"provider,omitempty"`
	Reasoning     string `json:"reasoning,omitempty"`
	ContextWindow int64  `json:"context_window,omitempty"`
	MaxOutput     int64  `json:"max_output,omitempty"`
	Enabled       *bool  `json:"enabled,omitempty"`
}

// disabled folds the API's enabled field into the spec form's flag.
func (t RoutingTargetRequest) disabled() bool { return t.Enabled != nil && !*t.Enabled }

// RoutingAliasRequest is the JSON body of POST /routing/aliases: a whole
// virtual-model declaration. Enabled defaults to true when absent.
// ContextPolicy is one of "", "safe", "adaptive", "custom" ("" = legacy,
// no context gate); context_window is only valid on custom, which also
// requires output_budget. CapabilityPolicy is one of "", "safe",
// "adaptive" ("" = legacy; declared now, enforced by a later pass). The
// semantic checks run in config.BuildRouting.
type RoutingAliasRequest struct {
	Alias            string `json:"alias"`
	DisplayName      string `json:"display_name,omitempty"`
	ContextPolicy    string `json:"context_policy,omitempty"`
	ContextWindow    int64  `json:"context_window,omitempty"`
	OutputBudget     int64  `json:"output_budget,omitempty"`
	CapabilityPolicy string `json:"capability_policy,omitempty"`
	// ReasoningMode is "" (derive legacy/auto), "auto" or "fixed";
	// FixedEffort is the single enforced level under "fixed".
	ReasoningMode string `json:"reasoning_mode,omitempty"`
	FixedEffort   string `json:"fixed_effort,omitempty"`
	// ReasoningModeSet/FixedEffortSet are transport metadata set ONLY by
	// the preview endpoint from the raw key set (the JSON shape cannot
	// distinguish absent from empty, and save treats a present "" as
	// clear while an absent key keeps the stored value). Never
	// serialized; zero-value keeps the legacy "empty means keep" fold.
	ReasoningModeSet bool                   `json:"-"`
	FixedEffortSet   bool                   `json:"-"`
	Enabled          *bool                  `json:"enabled,omitempty"`
	Targets          []RoutingTargetRequest `json:"targets"`
}

// RoutingAliasPatch is the JSON body of PUT /routing/aliases (alias via
// ?alias= or "alias"). Nil fields keep their current value; a non-nil
// Targets replaces the whole target list. A ContextPolicy or
// CapabilityPolicy pointer to "" clears the policy back to legacy.
type RoutingAliasPatch struct {
	Alias            string  `json:"alias"`
	DisplayName      *string `json:"display_name,omitempty"`
	ContextPolicy    *string `json:"context_policy,omitempty"`
	ContextWindow    *int64  `json:"context_window,omitempty"`
	OutputBudget     *int64  `json:"output_budget,omitempty"`
	CapabilityPolicy *string `json:"capability_policy,omitempty"`
	// ReasoningMode/FixedEffort patch the reasoning contract; a pointer
	// to "" clears the field (mode back to derived, effort dropped —
	// required when leaving "fixed" since fixed_effort is only valid
	// under reasoning_mode=fixed).
	ReasoningMode *string                 `json:"reasoning_mode,omitempty"`
	FixedEffort   *string                 `json:"fixed_effort,omitempty"`
	Enabled       *bool                   `json:"enabled,omitempty"`
	Targets       *[]RoutingTargetRequest `json:"targets,omitempty"`
}

// empty reports whether the patch carries no mutable field (alias-only or
// entirely empty bodies are rejected so a fat-fingered PUT cannot be
// mistaken for a no-op update).
func (p *RoutingAliasPatch) empty() bool {
	return p.DisplayName == nil && p.ContextPolicy == nil &&
		p.ContextWindow == nil && p.OutputBudget == nil &&
		p.CapabilityPolicy == nil && p.ReasoningMode == nil &&
		p.FixedEffort == nil && p.Enabled == nil && p.Targets == nil
}

// RoutingToggleRequest is the JSON body of PUT /routing.
type RoutingToggleRequest struct {
	Enabled *bool `json:"enabled"`
}

// RoutingModel is one candidate target model (GET /routing/models): the
// model id as registered in the host's global registry plus the distinct
// provider keys of the credentials serving it (the UI hints
// forced_provider with these).
type RoutingModel struct {
	ID        string   `json:"id"`
	Providers []string `json:"providers"`
}

// OpenCodeWarning is one caveat attached to an OpenCode export. Code is
// a stable machine key; Message is the human-readable detail.
type OpenCodeWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// OpenCodeExportMeta mirrors the alias's advertised metadata (the same
// record /v1/models publishes): each value carries its provenance.
type OpenCodeExportMeta struct {
	Context          int64    `json:"context,omitempty"`
	ContextSource    string   `json:"context_source,omitempty"`
	Output           int64    `json:"output,omitempty"`
	OutputSource     string   `json:"output_source,omitempty"`
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
	Tools            bool     `json:"tools"`
	Confidence       string   `json:"confidence"`
	Advertised       bool     `json:"advertised"`
}

// OpenCodeExport is the OpenCode V2 config fragment for one routing
// alias: the model config to merge into opencode.json, the providers
// fragment, and the fully rendered provider block when a base URL is
// given.
type OpenCodeExport struct {
	Alias            string             `json:"alias"`
	DisplayName      string             `json:"display_name"`
	PublicModelID    string             `json:"public_model_id"`
	QualifiedModelID string             `json:"qualified_model_id"`
	ProviderID       string             `json:"provider_id"`
	BaseURL          string             `json:"base_url"`
	EnvVar           string             `json:"env_var"`
	ModelsPath       string             `json:"models_path"`
	Metadata         OpenCodeExportMeta `json:"metadata"`
	ModelConfig      map[string]any     `json:"model_config"`
	ModelsFragment   map[string]any     `json:"models_fragment"`
	FullConfig       map[string]any     `json:"full_config"`
	Published        bool               `json:"published"`
	Warnings         []OpenCodeWarning  `json:"warnings"`
}

// Normalize folds kebab-case aliases.
func (p *InstancePatch) Normalize() {
	if p.BaseURL == nil {
		p.BaseURL = p.BaseURLKebab
	}
	if p.RefreshInterval == nil {
		p.RefreshInterval = p.RefreshKebab
	}
	if p.AllowPrivateUpstream == nil {
		p.AllowPrivateUpstream = p.AllowPrivateKebab
	}
	p.BaseURLKebab, p.RefreshKebab, p.AllowPrivateKebab = nil, nil, nil
}

// Backend supplies the management operations. Implemented by core.Service;
// all returned views must already be redacted (no raw keys).
type Backend interface {
	// StatusPayload renders GET /status.
	StatusPayload() map[string]any
	// ListInstances renders GET /instances.
	ListInstances() map[string]any
	// CreateInstance validates + persists + applies a new instance.
	CreateInstance(spec InstanceSpec) (map[string]any, error)
	// UpdateInstance patches mutable fields of an existing instance.
	UpdateInstance(id string, patch InstancePatch) (map[string]any, error)
	// AddInstanceKeys appends keys to an instance (deduplicated against
	// the existing set and within the input); a no-new-keys request still
	// returns the current view.
	AddInstanceKeys(id string, keys []string) (map[string]any, error)
	// RemoveInstanceKey drops keys[index] — 400 bad_index out of range,
	// 409 last_key when it would leave the instance keyless.
	RemoveInstanceKey(id string, index int) (map[string]any, error)
	// DeleteInstance removes the instance and its auth files.
	DeleteInstance(id string) error
	// SetInstanceDisabled retracts (true) or restores (false) the
	// instance's credentials and models.
	SetInstanceDisabled(id string, disabled bool) (map[string]any, error)
	// RefreshInstance forces an immediate discovery pass.
	RefreshInstance(ctx context.Context, id string) error
	// RefreshInstanceQuota drops the adapter's cached balances for the
	// instance and returns the instance view with live quota (works for
	// disabled instances too — a disabled credential still has a balance).
	RefreshInstanceQuota(ctx context.Context, id string) (map[string]any, error)
	// InstanceModels renders the published model set for one instance.
	InstanceModels(id string) (map[string]any, error)
	// ConnectInstance starts (or returns the live) browser connect
	// session for an account-credential adapter instance, returning
	// {authorize_url, expires_at}.
	ConnectInstance(ctx context.Context, id string) (map[string]any, error)
	// DisconnectInstance removes the instance's ad-hoc account credential.
	DisconnectInstance(id string) (map[string]any, error)
	// ConnectInstanceStatus reports the current connect session state.
	ConnectInstanceStatus(id string) (map[string]any, error)
	// ConnectCancelInstance aborts the instance's in-flight browser
	// connect session (credentials are never removed).
	ConnectCancelInstance(id string) (map[string]any, error)
	// RefreshInstancePlan drops the instance's cached plan/balance reads
	// and returns the freshly re-resolved {account: ...} view
	// (commandcode-gated; idempotent and single-flighted).
	RefreshInstancePlan(ctx context.Context, id string) (map[string]any, error)
	// RoutingPayload renders GET /routing: enabled flag, per-alias views
	// (targets + live cooldown state) and recent route events.
	RoutingPayload() map[string]any
	// RoutingStatusPayload renders GET /routing/status: the slim
	// routing-sync surface (routing.record, sync, overlay, catalog_native,
	// instance ids) WITHOUT instance views — safe for the routing tab's
	// 5s poll because it performs no AuthList/quota upstream calls.
	RoutingStatusPayload() map[string]any
	// SetRoutingEnabled toggles the whole routing section and returns the
	// updated routing view.
	SetRoutingEnabled(enabled bool) (map[string]any, error)
	// CreateVirtualModel validates + persists + applies a new alias —
	// 409 alias_exists when the alias is already configured.
	CreateVirtualModel(spec RoutingAliasRequest) (map[string]any, error)
	// UpdateVirtualModel patches mutable fields of an existing alias
	// (display_name, enabled, targets) — works on config-owned aliases
	// too: the overlay becomes authoritative for the routing section.
	UpdateVirtualModel(alias string, patch RoutingAliasPatch) (map[string]any, error)
	// DeleteVirtualModel removes an alias (404 alias_not_found). The
	// overlay spec replaces the base routing section, so config-owned
	// aliases can be deleted through the API as well.
	DeleteVirtualModel(alias string) error
	// PreviewVirtualModel validates an alias declaration against the
	// effective config + metadata without persisting anything. aliasSet
	// distinguishes a create-shaped body (alias in the body: the alias
	// must NOT exist) from an update-shaped one (alias via ?alias= or a
	// body that names an existing alias: it must exist).
	PreviewVirtualModel(alias string, aliasSet bool, req RoutingAliasRequest) (map[string]any, error)
	// RoutingCandidateModels lists the real models registered on the host
	// (via host.auth.models), unioned by model id; virtual aliases are
	// filtered out. 502 host_models_unavailable when the host callback
	// fails; a nil host channel yields an empty list.
	RoutingCandidateModels() ([]RoutingModel, error)
	// OpenCodeExport renders the OpenCode V2 config fragment for one
	// alias (?alias=&provider=&baseURL=).
	OpenCodeExport(alias, provider, baseURL string) (*OpenCodeExport, error)
}

// Routes returns the management registration: authenticated JSON routes
// plus one public resource route mounted at
// /v0/resource/plugins/provider-hub/ui.
func Routes() Registration {
	return Registration{
		Routes: []Route{
			{Method: http.MethodGet, Path: StatusPath, Description: "provider-hub status overview (keys redacted)"},
			{Method: http.MethodGet, Path: InstancesPath, Description: "list provider instances (redacted)"},
			{Method: http.MethodPost, Path: InstancesPath, Description: "add a provider instance (mints credentials)"},
			{Method: http.MethodPut, Path: InstancesPath, Description: "update mutable instance fields (?id=)"},
			{Method: http.MethodDelete, Path: InstancesPath, Description: "remove a UI-managed instance (?id=)"},
			{Method: http.MethodPost, Path: InstanceDisablePath, Description: "disable an instance (?id=)"},
			{Method: http.MethodPost, Path: InstanceEnablePath, Description: "re-enable a disabled instance (?id=)"},
			{Method: http.MethodPost, Path: InstanceRefreshPath, Description: "force model discovery refresh (?id=)"},
			{Method: http.MethodPost, Path: InstanceQuotaPath, Description: "force quota/balance refresh (?id=)"},
			{Method: http.MethodGet, Path: InstanceModelsPath, Description: "published model set for one instance (?id=)"},
			{Method: http.MethodPost, Path: InstanceKeysPath, Description: "append upstream keys to an instance (?id=)"},
			{Method: http.MethodDelete, Path: InstanceKeysPath, Description: "remove one upstream key by index (?id=&index=)"},
			{Method: http.MethodPost, Path: InstanceConnectPath, Description: "start browser connect flow (?id=)"},
			{Method: http.MethodGet, Path: InstanceConnectStatusPath, Description: "connect session state (?id=)"},
			{Method: http.MethodPost, Path: InstanceDisconnectPath, Description: "remove the ad-hoc account credential (?id=)"},
			{Method: http.MethodPost, Path: InstanceConnectCancelPath, Description: "abort the in-flight browser connect session (?id=)"},
			{Method: http.MethodPost, Path: InstancePlanRefreshPath, Description: "force account plan refresh (?id=, commandcode)"},
			{Method: http.MethodGet, Path: RoutingPath, Description: "smart-routing config + live target state"},
			{Method: http.MethodGet, Path: RoutingStatusPath, Description: "slim routing sync status (no instance views/quota)"},
			{Method: http.MethodPut, Path: RoutingPath, Description: "toggle smart routing ({\"enabled\":bool})"},
			{Method: http.MethodPost, Path: RoutingAliasesPath, Description: "create a virtual-model alias"},
			{Method: http.MethodPut, Path: RoutingAliasesPath, Description: "update an alias (?alias=)"},
			{Method: http.MethodDelete, Path: RoutingAliasesPath, Description: "delete an alias (?alias=)"},
			{Method: http.MethodPost, Path: RoutingAliasesPreviewPath, Description: "dry-run an alias declaration (validation + reasoning intersection, no persist)"},
			{Method: http.MethodGet, Path: RoutingModelsPath, Description: "host-registered target models for routing targets"},
			{Method: http.MethodGet, Path: RoutingOpenCodePath, Description: "OpenCode V2 config fragment for one alias (?alias=&provider=&baseURL=)"},
			{Method: http.MethodGet, Path: UsageStatusPath, Description: "usage analytics collector health (enabled/healthy/retention/queue)"},
			{Method: http.MethodGet, Path: UsageSummaryPath, Description: "usage totals + coverage over a filtered window (?from=&to=&timezone=&...)"},
			{Method: http.MethodGet, Path: UsageTimeseriesPath, Description: "usage time series per target model (?granularity=auto|hour|day)"},
			{Method: http.MethodGet, Path: UsageVirtualModelsPath, Description: "usage aggregated per virtual model with target breakdown"},
			{Method: http.MethodGet, Path: UsageModelsPath, Description: "usage aggregated per target model+provider (?virtuals=1 adds virtual breakdown)"},
			{Method: http.MethodGet, Path: UsageRequestsPath, Description: "paginated request history with attempts (?limit=1..200&cursor=)"},
			{Method: http.MethodGet, Path: UsageExportPath, Description: "CSV export (?kind=requests|virtual-models|models&format=csv, max 90d)"},
		},
		Resources: []ResourceRoute{
			{Path: UIResourcePath, Menu: "Provider Hub", Description: "Provider Hub manager UI"},
		},
	}
}

// Handle implements `management.handle` for both route kinds. Resource
// requests arrive with Path under /v0/resource/plugins/<id>/.
func Handle(ctx context.Context, method, path string, query url.Values, body []byte, b Backend) Response {
	if strings.HasSuffix(path, UIResourcePath) {
		return uiResponse()
	}
	if len(body) > maxBodyBytes {
		return errResp(Err(http.StatusRequestEntityTooLarge, "payload_too_large", "body exceeds 64KB"))
	}
	// The host sends the full mounted path (/v0/management/plugins/<id>/…);
	// route kinds are distinguished by suffix.
	var suffix string
	for _, cand := range []string{
		// Usage analytics routes first: "/usage/status" would otherwise be
		// swallowed by the generic "/status" suffix match below.
		"/usage/virtual-models", "/usage/timeseries", "/usage/summary",
		"/usage/requests", "/usage/export", "/usage/status", "/usage/models",
		// "/routing/status" MUST precede "/status": the path literally ends
		// with "/status", so the generic status candidate would swallow it.
		"/routing/status",
		"/instances/disable", "/instances/enable", "/instances/plan-refresh",
		"/instances/refresh", "/instances/quota", "/instances/models",
		"/instances/keys", "/instances/connect-status",
		"/instances/connect-cancel", "/instances/connect",
		"/instances/disconnect", "/instances", "/status",
		// "/routing/aliases/preview" and "/routing/aliases" are distinct
		// suffixes — a preview path does NOT end with "/routing/aliases"
		// — but the longer candidate is kept first so the dispatch table
		// below stays unambiguous about which route owns the path.
		"/routing/aliases/preview", "/routing/aliases",
		"/routing/models", "/routing/opencode", "/routing",
	} {
		if strings.HasSuffix(path, cand) {
			suffix = cand
			break
		}
	}
	switch {
	case suffix == "/status":
		if !isMethod(method, http.MethodGet) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET only"))
		}
		return JSON(http.StatusOK, b.StatusPayload())

	case suffix == "/instances":
		switch {
		case isMethod(method, http.MethodGet):
			return JSON(http.StatusOK, b.ListInstances())
		case isMethod(method, http.MethodPost):
			var spec InstanceSpec
			if err := decodeBody(body, &spec); err != nil {
				return errResp(err)
			}
			spec.Normalize()
			if err := validateSpec(spec); err != nil {
				return errResp(err)
			}
			view, err := b.CreateInstance(spec)
			if err != nil {
				return errResp(err)
			}
			return JSON(http.StatusCreated, view)
		case isMethod(method, http.MethodPut):
			var patch InstancePatch
			if err := decodeBody(body, &patch); err != nil {
				return errResp(err)
			}
			patch.Normalize()
			id := firstNonEmpty(query.Get("id"), patch.ID)
			if id == "" {
				return errResp(Err(http.StatusBadRequest, "missing_id", "instance id required (?id= or \"id\" in body)"))
			}
			if err := checkRefID(id); err != nil {
				return errResp(err)
			}
			if patch.empty() {
				return errResp(Err(http.StatusBadRequest, "empty_patch", "no fields to update"))
			}
			if err := validatePatch(patch); err != nil {
				return errResp(err)
			}
			view, err := b.UpdateInstance(id, patch)
			if err != nil {
				return errResp(err)
			}
			return JSON(http.StatusOK, view)
		case isMethod(method, http.MethodDelete):
			id, err := instanceID(query, body)
			if err != nil {
				return errResp(err)
			}
			if err := b.DeleteInstance(id); err != nil {
				return errResp(err)
			}
			return JSON(http.StatusOK, map[string]any{"status": "deleted", "id": id})
		}
		return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET/POST/PUT/DELETE only"))

	case suffix == "/instances/disable", suffix == "/instances/enable":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.SetInstanceDisabled(id, suffix == "/instances/disable")
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/instances/refresh":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		if err := b.RefreshInstance(ctx, id); err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, map[string]any{"status": "refreshed", "id": id})

	case suffix == "/instances/quota":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.RefreshInstanceQuota(ctx, id)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/instances/plan-refresh":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.RefreshInstancePlan(ctx, id)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/instances/models":
		if !isMethod(method, http.MethodGet) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.InstanceModels(id)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/instances/keys":
		switch {
		case isMethod(method, http.MethodPost):
			var req InstanceKeysRequest
			if err := decodeBody(body, &req); err != nil {
				return errResp(err)
			}
			id := firstNonEmpty(query.Get("id"), req.ID)
			if id == "" {
				return errResp(Err(http.StatusBadRequest, "missing_id", "instance id required (?id= or \"id\" in body)"))
			}
			if err := checkRefID(id); err != nil {
				return errResp(err)
			}
			// API-surface bounds only (count + per-key length); empty
			// entries are trimmed/dropped by the backend — unlike create,
			// the UI legitimately sends stray empty rows here.
			if len(req.Keys) > maxKeys {
				return errResp(Err(http.StatusBadRequest, "invalid_keys", fmt.Sprintf("keys: at most %d entries", maxKeys)))
			}
			for _, k := range req.Keys {
				if len(k) > maxKeyLen {
					return errResp(Err(http.StatusBadRequest, "invalid_keys", fmt.Sprintf("keys: each entry at most %d chars", maxKeyLen)))
				}
			}
			view, err := b.AddInstanceKeys(id, req.Keys)
			if err != nil {
				return errResp(err)
			}
			return JSON(http.StatusOK, view)
		case isMethod(method, http.MethodDelete):
			id, err := instanceID(query, body)
			if err != nil {
				return errResp(err)
			}
			index, err := strconv.Atoi(strings.TrimSpace(query.Get("index")))
			if err != nil || index < 0 {
				return errResp(Err(http.StatusBadRequest, "bad_index", "index query param must be a non-negative integer"))
			}
			view, err := b.RemoveInstanceKey(id, index)
			if err != nil {
				return errResp(err)
			}
			return JSON(http.StatusOK, view)
		}
		return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST/DELETE only"))

	case suffix == "/instances/connect":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.ConnectInstance(ctx, id)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/instances/disconnect":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.DisconnectInstance(id)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/instances/connect-cancel":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.ConnectCancelInstance(id)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/instances/connect-status":
		if !isMethod(method, http.MethodGet) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET only"))
		}
		id, err := instanceID(query, body)
		if err != nil {
			return errResp(err)
		}
		view, err := b.ConnectInstanceStatus(id)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/routing/status":
		if !isMethod(method, http.MethodGet) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET only"))
		}
		return JSON(http.StatusOK, b.RoutingStatusPayload())

	case suffix == "/routing":
		switch {
		case isMethod(method, http.MethodGet):
			return JSON(http.StatusOK, b.RoutingPayload())
		case isMethod(method, http.MethodPut):
			var req RoutingToggleRequest
			if err := decodeBody(body, &req); err != nil {
				return errResp(err)
			}
			if req.Enabled == nil {
				return errResp(Err(http.StatusBadRequest, "invalid_routing", `{"enabled": bool} required`))
			}
			view, err := b.SetRoutingEnabled(*req.Enabled)
			if err != nil {
				return errResp(err)
			}
			return JSON(http.StatusOK, view)
		}
		return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET/PUT only"))

	case suffix == "/routing/aliases/preview":
		if !isMethod(method, http.MethodPost) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		}
		var req RoutingAliasRequest
		if err := decodeBody(body, &req); err != nil {
			return errResp(err)
		}
		// RoutingAliasRequest cannot express absent-vs-empty, but the
		// preview of an update must mirror save semantics: a PRESENT
		// empty reasoning_mode/fixed_effort clears the stored value on
		// save (pointer-to-""), while an ABSENT key keeps it. Decode the
		// raw key set so PreviewVirtualModel can tell the two apart.
		var rawKeys map[string]json.RawMessage
		if json.Unmarshal(body, &rawKeys) == nil {
			_, req.ReasoningModeSet = rawKeys["reasoning_mode"]
			_, req.FixedEffortSet = rawKeys["fixed_effort"]
		}
		// Update-shaped bodies name the alias via ?alias= (or carry it in
		// the body); everything else previews a create. The backend
		// enforces the matching existence rule.
		alias := strings.TrimSpace(firstNonEmpty(query.Get("alias"), req.Alias))
		if alias == "" {
			return errResp(Err(http.StatusBadRequest, "missing_alias", "alias required (?alias= or \"alias\" in body)"))
		}
		if err := validateAliasRef(alias); err != nil {
			return errResp(err)
		}
		aliasSet := strings.TrimSpace(query.Get("alias")) != ""
		view, err := b.PreviewVirtualModel(alias, aliasSet, req)
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case suffix == "/routing/aliases":
		switch {
		case isMethod(method, http.MethodPost):
			var req RoutingAliasRequest
			if err := decodeBody(body, &req); err != nil {
				return errResp(err)
			}
			if err := validateAliasRequest(req); err != nil {
				return errResp(err)
			}
			view, err := b.CreateVirtualModel(req)
			if err != nil {
				return errResp(err)
			}
			return JSON(http.StatusCreated, view)
		case isMethod(method, http.MethodPut):
			var patch RoutingAliasPatch
			if err := decodeBody(body, &patch); err != nil {
				return errResp(err)
			}
			alias := firstNonEmpty(query.Get("alias"), patch.Alias)
			if alias == "" {
				return errResp(Err(http.StatusBadRequest, "missing_alias", "alias required (?alias= or \"alias\" in body)"))
			}
			if patch.empty() {
				return errResp(Err(http.StatusBadRequest, "empty_patch", "no fields to update"))
			}
			if err := validateAliasRef(alias); err != nil {
				return errResp(err)
			}
			if err := validateAliasTargets(patch.Targets); err != nil {
				return errResp(err)
			}
			view, err := b.UpdateVirtualModel(alias, patch)
			if err != nil {
				return errResp(err)
			}
			return JSON(http.StatusOK, view)
		case isMethod(method, http.MethodDelete):
			alias, err := aliasRef(query, body)
			if err != nil {
				return errResp(err)
			}
			if err := b.DeleteVirtualModel(alias); err != nil {
				return errResp(err)
			}
			return JSON(http.StatusOK, map[string]any{"status": "deleted", "alias": alias})
		}
		return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "POST/PUT/DELETE only"))

	case suffix == "/routing/models":
		if !isMethod(method, http.MethodGet) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET only"))
		}
		models, err := b.RoutingCandidateModels()
		if err != nil {
			return errResp(err)
		}
		if models == nil {
			// Keep the wire shape {"models":[]} even on an empty host view.
			models = []RoutingModel{}
		}
		return JSON(http.StatusOK, map[string]any{"models": models})

	case suffix == "/routing/opencode":
		if !isMethod(method, http.MethodGet) {
			return errResp(Err(http.StatusMethodNotAllowed, "method_not_allowed", "GET only"))
		}
		alias := strings.TrimSpace(query.Get("alias"))
		if alias == "" {
			return errResp(Err(http.StatusBadRequest, "missing_alias", "alias required (?alias=)"))
		}
		view, err := b.OpenCodeExport(alias, query.Get("provider"), query.Get("baseURL"))
		if err != nil {
			return errResp(err)
		}
		return JSON(http.StatusOK, view)

	case strings.HasPrefix(suffix, "/usage/"):
		return handleUsage(method, suffix, query, b)
	}
	return errResp(Err(http.StatusNotFound, "unknown_route", "unknown provider-hub route: "+path))
}

func isMethod(method, want string) bool {
	return method == "" || strings.EqualFold(method, want)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// empty reports whether the patch carries no mutable field (id-only or
// entirely empty bodies are rejected so a fat-fingered PUT cannot be
// mistaken for a no-op update).
func (p *InstancePatch) empty() bool {
	return p.BaseURL == nil && p.Keys == nil && p.Models == nil &&
		p.Exclude == nil && p.RefreshInterval == nil &&
		p.AllowPrivateUpstream == nil
}

// validateSpec applies the API-surface input bounds that go beyond the
// shared config validation in config.BuildInstance (id charset/length,
// non-empty bounded keys, bounded model/exclude names). SSRF checks and
// the adapter registry live in BuildInstance.
func validateSpec(s InstanceSpec) error {
	if !createIDRe.MatchString(s.ID) {
		return Err(http.StatusBadRequest, "invalid_id", "id must match ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")
	}
	if err := validateKeys(s.Keys); err != nil {
		return err
	}
	if err := validateNames(s.Models); err != nil {
		return err
	}
	return validateNames(s.Exclude)
}

// validateKeys enforces per-key bounds. Empty entries are rejected instead
// of silently dropped, so the accepted keyset always matches the request.
func validateKeys(keys []string) error {
	if len(keys) > maxKeys {
		return Err(http.StatusBadRequest, "invalid_keys", fmt.Sprintf("keys: at most %d entries", maxKeys))
	}
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			return Err(http.StatusBadRequest, "invalid_keys", "keys: entries must be non-empty")
		}
		if len(k) > maxKeyLen {
			return Err(http.StatusBadRequest, "invalid_keys", fmt.Sprintf("keys: each entry at most %d chars", maxKeyLen))
		}
	}
	return nil
}

func validateNames(list []string) error {
	if len(list) > maxListEntries {
		return Err(http.StatusBadRequest, "invalid_models", fmt.Sprintf("at most %d model entries", maxListEntries))
	}
	for _, m := range list {
		if len(m) > maxNameLen {
			return Err(http.StatusBadRequest, "invalid_models", fmt.Sprintf("model name too long (max %d chars)", maxNameLen))
		}
	}
	return nil
}

// validatePatch applies the same field bounds to update payloads.
func validatePatch(p InstancePatch) error {
	if p.Keys != nil {
		if err := validateKeys(*p.Keys); err != nil {
			return err
		}
	}
	if p.Models != nil {
		if err := validateNames(*p.Models); err != nil {
			return err
		}
	}
	if p.Exclude != nil {
		if err := validateNames(*p.Exclude); err != nil {
			return err
		}
	}
	return nil
}

// checkRefID validates an instance reference on existing-instance
// operations. The config charset (dots allowed, 128 max) applies because
// config-owned ids are managed through the same routes.
func checkRefID(id string) error {
	if !refIDRe.MatchString(id) {
		return Err(http.StatusBadRequest, "invalid_id", "invalid instance id")
	}
	return nil
}

// ---------------------------------------------------------------------------
// routing helpers
// ---------------------------------------------------------------------------

// validateAliasRef applies the API-surface bound to an alias reference —
// the semantic charset/collision checks run backend-side in
// config.BuildRouting.
func validateAliasRef(alias string) error {
	if len(alias) > maxAliasLen {
		return Err(http.StatusBadRequest, "invalid_routing", fmt.Sprintf("alias: at most %d chars", maxAliasLen))
	}
	return nil
}

// validateAliasRequest applies the API-surface bounds to a create body:
// non-empty bounded alias, bounded non-empty target list with bounded
// field lengths. Charset/collision/nesting checks stay in BuildRouting.
func validateAliasRequest(req RoutingAliasRequest) error {
	if strings.TrimSpace(req.Alias) == "" {
		return Err(http.StatusBadRequest, "missing_alias", "alias required")
	}
	if err := validateAliasRef(strings.TrimSpace(req.Alias)); err != nil {
		return err
	}
	if len(req.Targets) == 0 {
		return Err(http.StatusBadRequest, "invalid_target", "targets must not be empty")
	}
	targets := req.Targets
	if err := validateAliasTargets(&targets); err != nil {
		return err
	}
	if len(req.ReasoningMode) > 32 || len(req.FixedEffort) > 32 {
		return Err(http.StatusBadRequest, "invalid_routing", "reasoning_mode/fixed_effort too long")
	}
	return nil
}

// validateAliasTargets applies per-target API bounds (nil keeps the
// current list — PUT semantics).
func validateAliasTargets(targets *[]RoutingTargetRequest) error {
	if targets == nil {
		return nil
	}
	if len(*targets) == 0 {
		return Err(http.StatusBadRequest, "invalid_target", "targets must not be empty")
	}
	if len(*targets) > maxTargets {
		return Err(http.StatusBadRequest, "invalid_target", fmt.Sprintf("targets: at most %d entries", maxTargets))
	}
	for _, t := range *targets {
		if strings.TrimSpace(t.Model) == "" {
			return Err(http.StatusBadRequest, "invalid_target", "target model must not be empty")
		}
		if len(t.Model) > maxNameLen || len(t.Provider) > maxAliasLen || len(t.Reasoning) > 32 {
			return Err(http.StatusBadRequest, "invalid_target", "target field too long")
		}
		if t.ContextWindow < 0 || t.MaxOutput < 0 {
			return Err(http.StatusBadRequest, "invalid_target", "target context_window/max_output must not be negative")
		}
	}
	return nil
}

// aliasRef resolves the target alias from ?alias= or the body's "alias"
// (same conventions as instanceID).
func aliasRef(query url.Values, body []byte) (string, error) {
	if a := strings.TrimSpace(query.Get("alias")); a != "" {
		if err := validateAliasRef(a); err != nil {
			return "", err
		}
		return a, nil
	}
	if len(body) > 0 {
		var doc struct {
			Alias string `json:"alias"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return "", Err(http.StatusBadRequest, "invalid_body", "invalid JSON body")
		}
		if a := strings.TrimSpace(doc.Alias); a != "" {
			if err := validateAliasRef(a); err != nil {
				return "", err
			}
			return a, nil
		}
	}
	return "", Err(http.StatusBadRequest, "missing_alias", "alias required (?alias= or \"alias\" in body)")
}

// instanceID resolves the target instance id from ?id= or the body's "id".
func instanceID(query url.Values, body []byte) (string, error) {
	if id := strings.TrimSpace(query.Get("id")); id != "" {
		if err := checkRefID(id); err != nil {
			return "", err
		}
		return id, nil
	}
	if len(body) > 0 {
		var doc struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return "", Err(http.StatusBadRequest, "invalid_body", "invalid JSON body")
		}
		if id := strings.TrimSpace(doc.ID); id != "" {
			if err := checkRefID(id); err != nil {
				return "", err
			}
			return id, nil
		}
	}
	return "", Err(http.StatusBadRequest, "missing_id", "instance id required (?id= or \"id\" in body)")
}

func decodeBody(body []byte, v any) error {
	if len(body) == 0 {
		return Err(http.StatusBadRequest, "empty_body", "JSON body required")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Err(http.StatusBadRequest, "invalid_body", "invalid JSON body: "+err.Error())
	}
	if dec.More() {
		return Err(http.StatusBadRequest, "invalid_body", "unexpected data after JSON body")
	}
	return nil
}

func errResp(err error) Response {
	if e, ok := err.(*Error); ok {
		return JSON(e.HTTPStatus, map[string]any{"error": map[string]any{"code": e.Code, "message": e.Message}})
	}
	// Generic errors are sanitized: the backend surfaces only structured
	// *Error values, so anything else could carry internals (paths,
	// wrapped errors) that must not leave the process.
	return JSON(http.StatusInternalServerError, map[string]any{"error": map[string]any{"code": "internal", "message": "internal error"}})
}

func uiResponse() Response {
	return Response{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type":    []string{"text/html; charset=utf-8"},
			"Cache-Control":   []string{"no-store"},
			"Referrer-Policy": []string{"no-referrer"},
			// frame-ancestors 'self' keeps the page embeddable by the
			// same-origin CPAMC iframe while blocking foreign-origin
			// clickjacking. X-Frame-Options SAMEORIGIN is the legacy
			// fallback for clients without CSP2.
			"Content-Security-Policy": []string{"default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'self'; base-uri 'none'; form-action 'self'"},
			"X-Frame-Options":         []string{"SAMEORIGIN"},
			"X-Content-Type-Options":  []string{"nosniff"},
		},
		Body: []byte(uiHTML),
	}
}

// JSON renders a JSON response.
func JSON(status int, v any) Response {
	body, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"error":{"code":"encode_failed","message":"encode failed"}}`)
	}
	return Response{
		StatusCode: status,
		Headers: http.Header{
			"Content-Type":           []string{"application/json; charset=utf-8"},
			"X-Content-Type-Options": []string{"nosniff"},
			"Cache-Control":          []string{"no-store"},
		},
		Body: body,
	}
}
