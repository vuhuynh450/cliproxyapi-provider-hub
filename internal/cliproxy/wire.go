// Package cliproxy implements the non-cgo half of the CLIProxyAPI plugin
// ABI: the JSON-RPC envelope codec, method dispatch and the host callback
// bridge. The cgo exports themselves live in cmd/provider-hub.
package cliproxy

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// SchemaVersion is the host plugin RPC schema level implemented here.
// v6 keeps management response bodies raw (no HTML entity escaping).
const SchemaVersion uint32 = 6

// RPC method names (host -> plugin), from CLIProxyAPI sdk/pluginabi/types.go.
const (
	MethodPluginRegister    = "plugin.register"
	MethodPluginQuiesce     = "plugin.quiesce"
	MethodPluginReconfigure = "plugin.reconfigure"
	MethodPluginShutdown    = "plugin.shutdown"

	MethodModelStatic  = "model.static"
	MethodModelForAuth = "model.for_auth"

	MethodAuthIdentifier = "auth.identifier"
	MethodAuthParse      = "auth.parse"
	MethodAuthRefresh    = "auth.refresh"

	MethodExecutorIdentifier    = "executor.identifier"
	MethodExecutorExecute       = "executor.execute"
	MethodExecutorExecuteStream = "executor.execute_stream"
	MethodExecutorCountTokens   = "executor.count_tokens"
	MethodExecutorHTTPRequest   = "executor.http_request"

	MethodResponseInterceptAfter = "response.intercept_after"

	MethodManagementRegister = "management.register"
	MethodManagementHandle   = "management.handle"

	MethodQuotaIdentifier = "quota.identifier"
	MethodQuotaDescribe   = "quota.describe"
	MethodQuotaFetch      = "quota.fetch"
	MethodQuotaReset      = "quota.reset"
)

// Host callback names (plugin -> host).
const (
	MethodHostStreamEmit  = "host.stream.emit"
	MethodHostStreamClose = "host.stream.close"
	MethodHostLog         = "host.log"
	MethodHostAuthList    = "host.auth.list"
	MethodHostAuthSave    = "host.auth.save"

	// host.auth.models (host v8.1.4+): models registered per credential
	// in the global registry — backs GET /plugins/provider-hub/
	// routing/models. The canonical name lives in internal/core/upstream
	// (shared host-wire table); this aliases it for the dispatch boundary.
	MethodHostAuthModels = upstream.MethodHostAuthModels

	// host.model.catalog (host v8.1.40+): the published model catalog
	// with per-model metadata — backs the P03 native-catalog cache
	// (internal/core/catalog.NativeCatalog). The canonical name lives in
	// internal/core/upstream; this aliases it for the dispatch boundary.
	MethodHostModelCatalog = upstream.MethodHostModelCatalog

	// host.model.* executes a request against a REAL model through the
	// host conductor (auth selection, cooldown, quota, retry). Used by the
	// smart-routing virtual model path (internal/core/router). The
	// canonical names live in internal/core/upstream (shared host-wire
	// table); these alias them for the dispatch boundary.
	MethodHostModelExecute       = upstream.MethodHostModelExecute
	MethodHostModelExecuteStream = upstream.MethodHostModelExecuteStream
	MethodHostModelStreamRead    = upstream.MethodHostModelStreamRead
	MethodHostModelStreamClose   = upstream.MethodHostModelStreamClose

	// Reserved for later smart-routing phases (quota awareness / admin
	// cooldown reset) — declared so call sites share one name table.
	MethodHostAuthGetRuntime       = "host.auth.get_runtime"
	MethodHostRoutingResetCooldown = "host.routing.reset_cooldown"
)

// Envelope mirrors pluginabi.Envelope on the wire.
type Envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *EnvelopeError  `json:"error,omitempty"`
}

// EnvelopeError mirrors pluginabi.Error (v8.0.35 EnvelopeError + the
// v8.1.4 retry_after_seconds / credential_scoped extensions — decode
// only; the plugin's own outbound errors keep the existing 4-field
// shape for compatibility).
type EnvelopeError struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	Retryable         bool   `json:"retryable,omitempty"`
	HTTPStatus        int    `json:"http_status,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
	CredentialScoped  bool   `json:"credential_scoped,omitempty"`
}

// OKEnvelope marshals a success envelope.
func OKEnvelope(value any) ([]byte, error) {
	result, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Envelope{OK: true, Result: result})
}

// ErrorEnvelope marshals an error envelope.
func ErrorEnvelope(code, message string, status int, retryable bool) []byte {
	raw, _ := json.Marshal(Envelope{
		OK: false,
		Error: &EnvelopeError{
			Code:       code,
			Message:    message,
			HTTPStatus: status,
			Retryable:  retryable,
		},
	})
	return raw
}

// LifecycleRequest is the host's rpcLifecycleRequest (rpc_schema.go:10).
// config_yaml is a []byte -> base64 string on the wire, YAML document bytes.
type LifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

// Registration is the host's rpcRegistration (rpc_schema.go:15). Fields the
// host decodes via untagged struct fields must use the exact Go field
// names (case-insensitive matching only, no underscore folding).
type Registration struct {
	SchemaVersion uint32           `json:"schema_version"`
	Metadata      WireMetadata     `json:"metadata"`
	Capabilities  WireCapabilities `json:"capabilities"`
}

// WireMetadata mirrors pluginapi.Metadata.
type WireMetadata struct {
	Name             string            `json:"Name"`
	Version          string            `json:"Version"`
	Author           string            `json:"Author"`
	GitHubRepository string            `json:"GitHubRepository"`
	Logo             string            `json:"Logo,omitempty"`
	ConfigFields     []WireConfigField `json:"ConfigFields,omitempty"`
}

// WireConfigField mirrors pluginapi.ConfigField.
type WireConfigField struct {
	Name        string   `json:"Name"`
	Type        string   `json:"Type"`
	Default     any      `json:"Default,omitempty"`
	EnumValues  []string `json:"EnumValues,omitempty"`
	Description string   `json:"Description,omitempty"`
}

// WireCapabilities mirrors rpcCapabilities (rpc_schema.go:21).
type WireCapabilities struct {
	ModelProvider         bool     `json:"model_provider"`
	AuthProvider          bool     `json:"auth_provider"`
	Executor              bool     `json:"executor"`
	ExecutorModelScope    string   `json:"executor_model_scope"`
	ExecutorInputFormats  []string `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string `json:"executor_output_formats,omitempty"`
	ResponseInterceptor   bool     `json:"response_interceptor,omitempty"`
	ManagementAPI         bool     `json:"management_api"`
	QuotaProvider         bool     `json:"quota_provider,omitempty"`
}

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

// AuthParseRequest mirrors pluginapi.AuthParseRequest (PascalCase fields).
type AuthParseRequest struct {
	Provider string `json:"Provider"`
	Path     string `json:"Path"`
	FileName string `json:"FileName"`
	RawJSON  []byte `json:"RawJSON"`
}

// authData mirrors pluginapi.AuthData.
type authData struct {
	Provider    string            `json:"Provider"`
	ID          string            `json:"ID,omitempty"`
	FileName    string            `json:"FileName,omitempty"`
	Label       string            `json:"Label,omitempty"`
	Prefix      string            `json:"Prefix,omitempty"`
	Disabled    bool              `json:"Disabled,omitempty"`
	StorageJSON []byte            `json:"StorageJSON,omitempty"`
	Metadata    map[string]any    `json:"Metadata,omitempty"`
	Attributes  map[string]string `json:"Attributes,omitempty"`
}

type authParseResponse struct {
	Handled bool       `json:"Handled"`
	Auth    authData   `json:"Auth,omitempty"`
	Auths   []authData `json:"Auths,omitempty"`
}

// authModelRequest mirrors pluginapi.AuthModelRequest (+ host_callback_id).
type authModelRequest struct {
	Plugin         WireMetadata      `json:"Plugin"`
	AuthID         string            `json:"AuthID"`
	AuthProvider   string            `json:"AuthProvider"`
	StorageJSON    []byte            `json:"StorageJSON"`
	Metadata       map[string]any    `json:"Metadata"`
	Attributes     map[string]string `json:"Attributes"`
	HostCallbackID string            `json:"host_callback_id,omitempty"`
}

// executorRequest mirrors rpcExecutorRequest: pluginapi.ExecutorRequest
// (PascalCase fields) plus stream_id/host_callback_id.
type executorRequest struct {
	AuthID          string            `json:"AuthID"`
	AuthProvider    string            `json:"AuthProvider"`
	Model           string            `json:"Model"`
	Format          string            `json:"Format"`
	Stream          bool              `json:"Stream"`
	Alt             string            `json:"Alt"`
	Headers         http.Header       `json:"Headers"`
	Query           url.Values        `json:"Query"`
	OriginalRequest []byte            `json:"OriginalRequest"`
	SourceFormat    string            `json:"SourceFormat"`
	Payload         []byte            `json:"Payload"`
	Metadata        map[string]any    `json:"Metadata"`
	StorageJSON     []byte            `json:"StorageJSON"`
	AuthMetadata    map[string]any    `json:"AuthMetadata"`
	AuthAttributes  map[string]string `json:"AuthAttributes"`
	StreamID        string            `json:"stream_id,omitempty"`
	HostCallbackID  string            `json:"host_callback_id,omitempty"`
}

// executorResponse mirrors pluginapi.ExecutorResponse.
type executorResponse struct {
	Payload  []byte         `json:"Payload"`
	Headers  http.Header    `json:"Headers,omitempty"`
	Metadata map[string]any `json:"Metadata,omitempty"`
}

// streamStartResponse is the async branch of rpcExecutorStreamResponse:
// headers are returned synchronously, chunks flow via host.stream.emit.
type streamStartResponse struct {
	Headers http.Header `json:"headers,omitempty"`
}

// managementRegistration mirrors rpcManagementRegistrationResponse
// (rpc_schema.go:131). There is no "menus" field: host builds the CPAMC
// menu from resources[].Menu.
type managementRegistration struct {
	Routes    []wireManagementRoute `json:"routes,omitempty"`
	Resources []wireResourceRoute   `json:"resources,omitempty"`
}

// wireManagementRoute mirrors pluginapi.ManagementRoute. Handler is never
// serialized (host assigns the RPC adapter itself).
type wireManagementRoute struct {
	Method      string `json:"Method"`
	Path        string `json:"Path"`
	Menu        string `json:"Menu,omitempty"`
	Description string `json:"Description,omitempty"`
}

// wireResourceRoute mirrors pluginapi.ResourceRoute.
type wireResourceRoute struct {
	Path        string `json:"Path"`
	Menu        string `json:"Menu,omitempty"`
	Description string `json:"Description,omitempty"`
}

// managementRequest mirrors rpcManagementRequest.
type managementRequest struct {
	Method         string      `json:"Method"`
	Path           string      `json:"Path"`
	Headers        http.Header `json:"Headers"`
	Query          url.Values  `json:"Query"`
	Body           []byte      `json:"Body"`
	HostCallbackID string      `json:"host_callback_id,omitempty"`
}

// managementResponse mirrors pluginapi.ManagementResponse (Body is []byte
// -> base64 on the wire).
type managementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers,omitempty"`
	Body       []byte      `json:"Body,omitempty"`
}

// quotaFetchRequest mirrors rpcQuotaFetchRequest:
// pluginapi.QuotaFetchRequest (snake_case) + host_callback_id.
type quotaFetchRequest struct {
	AuthIndex      string            `json:"auth_index"`
	AuthID         string            `json:"auth_id"`
	Provider       string            `json:"provider"`
	StorageJSON    []byte            `json:"storage_json,omitempty"`
	Metadata       map[string]any    `json:"metadata,omitempty"`
	Attributes     map[string]string `json:"attributes,omitempty"`
	HostCallbackID string            `json:"host_callback_id,omitempty"`
}

// quotaDescribeResponse mirrors pluginapi.QuotaDescribeResponse.
type quotaDescribeResponse struct {
	SupportedProviders []string `json:"supported_providers,omitempty"`
	DisplayName        string   `json:"display_name,omitempty"`
	SupportsReset      bool     `json:"supports_reset,omitempty"`
}

// quotaFetchResponse mirrors pluginapi.QuotaFetchResponse; summary metrics
// reuse the core type whose JSON tags already match the wire schema.
type quotaFetchResponse struct {
	Subscription       *quotaSubscription `json:"subscription,omitempty"`
	Summary            []core.QuotaMetric `json:"summary,omitempty"`
	ServerTimeOffsetMs int64              `json:"serverTimeOffsetMs,omitempty"`
	Groups             []quotaGroup       `json:"groups,omitempty"`
}

type quotaSubscription struct {
	Plan     string `json:"plan,omitempty"`
	TierName string `json:"tierName,omitempty"`
	TierID   string `json:"tierId,omitempty"`
}

type quotaGroup struct {
	DisplayName string        `json:"displayName,omitempty"`
	Buckets     []quotaBucket `json:"buckets,omitempty"`
}

type quotaBucket struct {
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime,omitempty"`
	Description       string  `json:"description,omitempty"`
}

// responseInterceptRequest mirrors rpcResponseInterceptRequest
// (internal/pluginhost/rpc_schema.go: pluginapi.ResponseInterceptRequest
// + host_callback_id). The upstream struct fields carry no JSON tags,
// so they marshal under their Go names (Kind stays first — the comment
// in pluginapi/types.go notes plugins may read it from the leading
// bytes without decoding the large body).
type responseInterceptRequest struct {
	Kind            string
	RequestID       string
	SourceFormat    string
	Model           string
	RequestedModel  string
	Stream          bool
	RequestHeaders  http.Header
	ResponseHeaders http.Header
	OriginalRequest []byte
	RequestBody     []byte
	Body            []byte
	StatusCode      int
	Metadata        map[string]any
	HostCallbackID  string `json:"host_callback_id,omitempty"`
}

// responseInterceptResponse mirrors pluginapi.ResponseInterceptResponse:
// Headers merges over current response headers, Body replaces only when
// non-empty, ClearHeaders drops before the merge.
type responseInterceptResponse struct {
	Headers      http.Header `json:"Headers,omitempty"`
	Body         []byte      `json:"Body,omitempty"`
	ClearHeaders []string    `json:"ClearHeaders,omitempty"`
}
