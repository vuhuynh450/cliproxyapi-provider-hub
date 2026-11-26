package upstream

import (
	"errors"
	"fmt"
)

// HostError is the structured failure of a plugin->host RPC: the host's
// error envelope {code, message, http_status, retryable} decoded as a Go
// error so callers can classify (e.g. 429 quota vs transient 5xx vs
// client-fault 4xx) instead of pattern-matching message strings.
//
// The host's generic callback handler (callFromPlugin ->
// marshalRPCError) always uses code "host_call_failed"; the meaningful
// signal is HTTPStatus, mapped from the underlying error via
// clienterror.HTTPStatusFromError (ExecuteModel status codes propagate).
// Retryable is currently never set by that path — classify on HTTPStatus.
type HostError struct {
	// Method is the host callback that failed (host.model.execute, ...).
	Method string
	// Code is the envelope error code ("host_call_failed" for host-side
	// failures; the plugin's own codes when the host relays them).
	Code string
	// Message is the envelope error message.
	Message string
	// HTTPStatus is the envelope http_status (0 when absent).
	HTTPStatus int
	// Retryable is the envelope retryable flag.
	Retryable bool
	// RetryAfterSeconds carries the v8.1.4+ retry_after_seconds hint when
	// the host emits it (0 when absent — the common case for
	// host_call_failed envelopes).
	RetryAfterSeconds int
	// CredentialScoped reports the v8.1.4+ credential_scoped flag.
	CredentialScoped bool
}

// Error implements error. Format is kept identical to the pre-typed
// "host callback <m>: <msg>" string existing callers surface.
func (e *HostError) Error() string {
	return fmt.Sprintf("host callback %s: %s", e.Method, e.Message)
}

// AsHostError unwraps err into a *HostError, or reports nil.
func AsHostError(err error) *HostError {
	var he *HostError
	if errors.As(err, &he) {
		return he
	}
	return nil
}
