// Package core implements the provider-hub service: one native plugin
// serving multiple upstream OpenAI-compatible providers whose credentials
// are managed by the host's native auth conductor (one auth file per key).
//
// The package is the orchestration layer between the ABI glue
// (internal/cliproxy) and the leaf packages (config, auth, catalog,
// executor). All cross-package domain types live here.
package core

import (
	"encoding/json"
	"fmt"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// ProviderID is the auth provider key and executor identifier claimed by
// this plugin. The plugin ID (file name) is also provider-hub.
const ProviderID = auth.ProviderID

// Re-export leaf types so the ABI glue and tests depend on one domain
// package instead of three.
type (
	// Config is the validated plugin configuration.
	Config = config.Config
	// Instance is one configured upstream provider.
	Instance = config.Instance
	// Issue is a non-fatal validation problem surfaced via /status.
	Issue = config.Issue
	// Credential is the credential JSON document the plugin mints/parses.
	Credential = auth.Credential
	// Trust classifies a credential's binding to its claimed instance.
	Trust = auth.Trust
	// ParsedAuth is the auth record handed back to the host.
	ParsedAuth = auth.ParsedAuth
	// AuthFileEntry is one host.auth.list entry (subset used here).
	AuthFileEntry = auth.FileEntry
)

// Trust levels re-exported for the executor tests.
const (
	TrustSigned          = auth.TrustSigned
	TrustKeyDropped      = auth.TrustKeyDropped
	TrustConfigured      = auth.TrustConfigured
	TrustAdHoc           = auth.TrustAdHoc
	TrustForeignKey      = auth.TrustForeignKey
	TrustBadSig          = auth.TrustBadSig
	TrustUnknownInstance = auth.TrustUnknownInstance
)

// StatusError maps to the RPC envelope error {code, message, http_status,
// retryable}. The concrete type lives in executor (which produces most of
// them); it is aliased here so the whole module shares one type and
// errors.As works uniformly at the dispatcher.
type StatusError = executor.StatusError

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
	AuthList() ([]auth.FileEntry, error)
	// AuthSave persists a credential file in auth-dir (host.auth.save) and
	// returns the absolute path written.
	AuthSave(name string, doc json.RawMessage) (string, error)
	// ModelCaller returns the RPC caller used for host.model.* executions
	// (smart routing). It may be nil out-of-host — the router treats a nil
	// caller as upstream_unavailable rather than panicking.
	ModelCaller() upstream.Caller
}
