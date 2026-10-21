// Package upstream abstracts the transport used for upstream HTTP calls.
// The default implementation (HostHTTP) routes through the host's
// host.http.* callbacks so host transport policy (proxy, WireProfile,
// request logging) applies; Direct is a plain net/http fallback used only
// for out-of-host smoke tests.
package upstream

import (
	"context"
	"net/http"
)

// privKey is the context key carrying the per-request allow-private flag
// read by Direct's redirect guard. It lives in the context (not on
// Request) because it describes the caller's security policy, not the
// wire payload — and host.http.* never sees it.
type privKey struct{}

// WithAllowPrivate marks ctx so transports that can enforce the SSRF
// policy per request (Direct) accept private/link-local redirect targets
// for calls made on behalf of an instance configured with
// allow-private-upstream. Callers stamp it whenever the prepared instance
// permits private upstreams; absent means public-only.
func WithAllowPrivate(ctx context.Context, allow bool) context.Context {
	if !allow || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, privKey{}, true)
}

// allowPrivateCtx reports whether ctx permits private upstream targets.
func allowPrivateCtx(ctx context.Context) bool {
	v, _ := ctx.Value(privKey{}).(bool)
	return v
}

// Request describes one upstream HTTP call.
type Request struct {
	Method  string
	URL     string
	Headers map[string][]string
	Body    []byte
	// HostCallbackID is the host_callback_id of the inbound request that
	// triggered this call. It binds the host HTTP operation to the client
	// request's lifetime (client disconnect -> host cancels upstream).
	// Optional; empty for calls not tied to a client request.
	HostCallbackID string
}

// Response is a non-streaming upstream result.
type Response struct {
	StatusCode int
	Headers    map[string][]string
	Body       []byte
}

// Stream is an opened streaming response; Read returns raw body chunks.
type Stream interface {
	// StatusCode is the upstream HTTP status.
	StatusCode() int
	// Headers returns the upstream response headers (nil when the
	// transport did not surface them). Callers may consult them before
	// the first Read — a failed open still carries e.g. Retry-After.
	Headers() http.Header
	// Read returns the next raw chunk. io.EOF ends the stream; any other
	// error aborts it.
	Read() ([]byte, error)
	// Close aborts the stream and releases the upstream connection. It is
	// idempotent.
	Close() error
}

// Upstream executes upstream HTTP through a transport implementation.
type Upstream interface {
	Do(ctx context.Context, req Request) (Response, error)
	DoStream(ctx context.Context, req Request) (Stream, error)
}
