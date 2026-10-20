package main

import (
	"encoding/json"
	"net/http"
	"net/url"
)

// schemaVersion is the host plugin RPC schema level implemented here.
// v6 keeps management response bodies raw (no HTML entity escaping).
const schemaVersion uint32 = 6

// RPC method names (host -> plugin), from CLIProxyAPI sdk/pluginabi/types.go.
const (
	methodPluginRegister    = "plugin.register"
	methodPluginQuiesce     = "plugin.quiesce"
	methodPluginReconfigure = "plugin.reconfigure"
	methodPluginShutdown    = "plugin.shutdown"

	methodModelStatic  = "model.static"
	methodModelForAuth = "model.for_auth"

	methodAuthIdentifier = "auth.identifier"
	methodAuthParse      = "auth.parse"
	methodAuthRefresh    = "auth.refresh"

	methodExecutorIdentifier    = "executor.identifier"
	methodExecutorExecute       = "executor.execute"
	methodExecutorExecuteStream = "executor.execute_stream"
	methodExecutorCountTokens   = "executor.count_tokens"
	methodExecutorHTTPRequest   = "executor.http_request"

	methodManagementRegister = "management.register"
	methodManagementHandle   = "management.handle"
)

// Host callback names (plugin -> host).
const (
	methodHostStreamEmit  = "host.stream.emit"
	methodHostStreamClose = "host.stream.close"
	methodHostLog         = "host.log"
	methodHostAuthList    = "host.auth.list"
	methodHostAuthSave    = "host.auth.save"
)

// envelope mirrors pluginabi.Envelope on the wire.
type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Retryable  bool   `json:"retryable,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

func okEnvelope(value any) ([]byte, error) {
	result, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: result})
}

func errorEnvelope(code, message string, status int, retryable bool) []byte {
	raw, _ := json.Marshal(envelope{
		OK: false,
		Error: &envelopeError{
			Code:       code,
			Message:    message,
			HTTPStatus: status,
			Retryable:  retryable,
		},
	})
	return raw
}

// lifecycleRequest is the host's rpcLifecycleRequest (rpc_schema.go:10).
// config_yaml is a []byte -> base64 string on the wire, YAML document bytes.
type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

// registration is the host's rpcRegistration (rpc_schema.go:15).
// Fields the host decodes via untagged struct fields must use the exact Go
// field names (case-insensitive matching only, no underscore folding).
type registration struct {
	SchemaVersion uint32           `json:"schema_version"`
	Metadata      wireMetadata     `json:"metadata"`
	Capabilities  wireCapabilities `json:"capabilities"`
}

type wireMetadata struct {
	Name             string            `json:"Name"`
	Version          string            `json:"Version"`
	Author           string            `json:"Author"`
	GitHubRepository string            `json:"GitHubRepository"`
	Logo             string            `json:"Logo,omitempty"`
	ConfigFields     []wireConfigField `json:"ConfigFields,omitempty"`
}

type wireConfigField struct {
	Name        string   `json:"Name"`
	Type        string   `json:"Type"`
	Default     any      `json:"Default,omitempty"`
	EnumValues  []string `json:"EnumValues,omitempty"`
	Description string   `json:"Description,omitempty"`
}

// wireCapabilities mirrors rpcCapabilities (rpc_schema.go:21).
type wireCapabilities struct {
	ModelProvider         bool     `json:"model_provider"`
	AuthProvider          bool     `json:"auth_provider"`
	Executor              bool     `json:"executor"`
	ExecutorModelScope    string   `json:"executor_model_scope"`
	ExecutorInputFormats  []string `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string `json:"executor_output_formats,omitempty"`
	ManagementAPI         bool     `json:"management_api"`
}

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

// authParseRequest mirrors pluginapi.AuthParseRequest (PascalCase fields).
type authParseRequest struct {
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
	Plugin         wireMetadata      `json:"Plugin"`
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
// (rpc_schema.go:131). There is no "menus" field: host builds the CPAMC menu
// from resources[].Menu.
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

func pluginRegistration() registration {
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: wireMetadata{
			Name:             "provider-hub",
			Version:          pluginVersion,
			Author:           "cliproxyapi-provider-hub poc",
			GitHubRepository: "https://github.com/router-for-me/CLIProxyAPI",
			ConfigFields: []wireConfigField{
				{Name: "instances", Type: "object", Description: `Map of instance-id -> {adapter, "base-url", keys[], models[]}. Each key mints one auth record (provider-hub-<instance>-*.json) managed by the native conductor.`},
			},
		},
		Capabilities: wireCapabilities{
			ModelProvider:         true,
			AuthProvider:          true,
			Executor:              true,
			ExecutorModelScope:    "oauth",
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
			ManagementAPI:         true,
		},
	}
}
