package cliproxy

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// RawCaller performs one plugin->host RPC and returns the raw envelope
// bytes plus the host's return code. cmd/provider-hub binds the cgo
// implementation.
type RawCaller func(method string, payload []byte) ([]byte, int)

// Call invokes a host callback and unwraps its envelope. It is the
// upstream.Caller behind upstream.HostHTTP and the router's
// host.model.* transport. Envelope failures surface as *upstream.HostError
// so callers can classify on {code, http_status, retryable} (errors.As).
func Call(raw RawCaller) upstream.Caller {
	return func(method string, payload any) (json.RawMessage, error) {
		rawReq, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		out, rc := raw(method, rawReq)
		if len(out) == 0 {
			if rc != 0 {
				return nil, fmt.Errorf("host callback %s failed (rc=%d)", method, rc)
			}
			return nil, nil
		}
		var env Envelope
		if err := json.Unmarshal(out, &env); err != nil {
			return nil, fmt.Errorf("decode host callback %s: %w", method, err)
		}
		if !env.OK {
			if env.Error != nil {
				return nil, &upstream.HostError{
					Method:            method,
					Code:              env.Error.Code,
					Message:           env.Error.Message,
					HTTPStatus:        env.Error.HTTPStatus,
					Retryable:         env.Error.Retryable,
					RetryAfterSeconds: env.Error.RetryAfterSeconds,
					CredentialScoped:  env.Error.CredentialScoped,
				}
			}
			return nil, fmt.Errorf("host callback %s failed", method)
		}
		if rc != 0 {
			return nil, fmt.Errorf("host callback %s failed (rc=%d)", method, rc)
		}
		return env.Result, nil
	}
}

// HostBridge implements core.Host over host callbacks: host.stream.emit /
// host.stream.close, host.log and host.auth.*.
type HostBridge struct {
	Call upstream.Caller
}

// NewHostBridge builds a HostBridge on a raw host caller.
func NewHostBridge(raw RawCaller) *HostBridge {
	return &HostBridge{Call: Call(raw)}
}

type hostStreamEmitRequest struct {
	StreamID string `json:"stream_id"`
	Payload  []byte `json:"payload,omitempty"`
	Error    string `json:"error,omitempty"`
}

type hostStreamCloseRequest struct {
	StreamID string `json:"stream_id"`
	Error    string `json:"error,omitempty"`
}

type hostLogRequest struct {
	Level   string `json:"level,omitempty"`
	Message string `json:"message,omitempty"`
}

// hostAuthFileEntry is the host.auth.list response entry subset
// (HostAuthFileEntry, pluginapi/types.go). unavailable/next_retry_after
// carry the host conductor's cooldown state — the smart-routing quota
// gate reads them to hold a target until a credential can serve again.
type hostAuthFileEntry struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Path           string    `json:"path"`
	Provider       string    `json:"provider"`
	Label          string    `json:"label"`
	Disabled       bool      `json:"disabled"`
	Unavailable    bool      `json:"unavailable"`
	NextRetryAfter time.Time `json:"next_retry_after"`
	AuthIndex      string    `json:"auth_index"`
}

type hostAuthListResponse struct {
	Files []hostAuthFileEntry `json:"files"`
}

// hostAuthSaveRequest/Response mirrors HostAuthSaveRequest
// (pluginapi/types.go).
type hostAuthSaveRequest struct {
	Name string          `json:"name"`
	JSON json.RawMessage `json:"json"`
}

type hostAuthSaveResponse struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// ModelCaller implements core.Host: the upstream.Caller the smart-routing
// layer uses for host.model.* executions (same envelope codec as Call).
func (b *HostBridge) ModelCaller() upstream.Caller { return b.Call }

// EmitStream implements core.Host.
func (b *HostBridge) EmitStream(streamID string, payload []byte) error {
	_, err := b.Call(MethodHostStreamEmit, hostStreamEmitRequest{StreamID: streamID, Payload: payload})
	return err
}

// CloseOutput implements core.Host.
func (b *HostBridge) CloseOutput(streamID, message string) {
	_, _ = b.Call(MethodHostStreamClose, hostStreamCloseRequest{StreamID: streamID, Error: message})
}

// Log implements core.Host.
func (b *HostBridge) Log(level, message string) {
	_, _ = b.Call(MethodHostLog, hostLogRequest{Level: level, Message: message})
}

// AuthList implements core.Host.
func (b *HostBridge) AuthList() ([]auth.FileEntry, error) {
	raw, err := b.Call(MethodHostAuthList, struct{}{})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var resp hostAuthListResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode host.auth.list: %w", err)
	}
	out := make([]auth.FileEntry, 0, len(resp.Files))
	for _, f := range resp.Files {
		out = append(out, auth.FileEntry{
			Name:           f.Name,
			Path:           f.Path,
			Provider:       f.Provider,
			Disabled:       f.Disabled,
			Unavailable:    f.Unavailable,
			NextRetryAfter: f.NextRetryAfter,
		})
	}
	return out, nil
}

// AuthSave implements core.Host.
func (b *HostBridge) AuthSave(name string, doc json.RawMessage) (string, error) {
	raw, err := b.Call(MethodHostAuthSave, hostAuthSaveRequest{Name: name, JSON: doc})
	if err != nil {
		return "", err
	}
	var resp hostAuthSaveResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("decode host.auth.save: %w", err)
	}
	return resp.Path, nil
}

// Static check.
var _ core.Host = (*HostBridge)(nil)
