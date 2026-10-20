// Package hub implements the provider-hub POC service: one native plugin
// serving multiple upstream OpenAI-compatible providers whose credentials are
// managed by the host's native auth conductor (one auth file per key).
package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// ProviderID is the auth provider key and executor identifier claimed by this
// plugin. Plugin ID (file name) is also provider-hub.
const ProviderID = "provider-hub"

// StatusError maps to the RPC envelope error {code, message, http_status,
// retryable}.
type StatusError struct {
	Code       string
	Message    string
	HTTPStatus int
	Retryable  bool
}

func (e *StatusError) Error() string { return e.Message }

// Statusf builds a StatusError.
func Statusf(status int, code, format string, args ...any) *StatusError {
	return &StatusError{Code: code, Message: fmt.Sprintf(format, args...), HTTPStatus: status}
}

// Host abstracts the CLIProxyAPI host callbacks the plugin uses.
type Host interface {
	// EmitStream delivers one output chunk for an async executor stream.
	// Returning an error means the downstream is gone; callers must abort
	// upstream work immediately.
	EmitStream(streamID string, payload []byte) error
	// CloseOutput finishes an async stream; message is an optional error.
	CloseOutput(streamID, message string)
	// Log forwards a line to the host logger.
	Log(level, message string)
	// AuthList lists auth files known to the host (host.auth.list).
	AuthList() ([]AuthFileEntry, error)
	// AuthSave persists a credential file in auth-dir (host.auth.save) and
	// returns the absolute path written.
	AuthSave(name string, doc json.RawMessage) (string, error)
}

// AuthFileEntry is the subset of host.auth.list entries the plugin needs.
type AuthFileEntry struct {
	Name string
	Path string
}

// ExecRequest is the decoded executor request (host ExecutorRequest fields).
type ExecRequest struct {
	AuthID          string
	AuthProvider    string
	Model           string
	Stream          bool
	OriginalRequest []byte
	Payload         []byte
	Metadata        map[string]any
	StorageJSON     []byte
	AuthMetadata    map[string]any
	AuthAttributes  map[string]string
}

// ExecResponse is a non-streaming executor result.
type ExecResponse struct {
	Payload []byte
	Headers http.Header
}

// ManagementResponse mirrors the host's pluginapi.ManagementResponse.
type ManagementResponse struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// ManagementRegistration mirrors the host's rpcManagementRegistrationResponse.
type ManagementRegistration struct {
	Routes    []ManagementRoute
	Resources []ResourceRoute
}

// ManagementRoute is one authenticated route under /v0/management/.
// A GET route with a non-empty Menu is diverted by the host into a public
// resource route instead, so authenticated GET routes keep Menu empty.
type ManagementRoute struct {
	Method      string
	Path        string
	Menu        string
	Description string
}

// ResourceRoute is a public GET route under /v0/resource/plugins/provider-hub/.
type ResourceRoute struct {
	Path        string
	Menu        string
	Description string
}
