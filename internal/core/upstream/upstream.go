// Package upstream abstracts the transport used for upstream HTTP calls.
// The default implementation (HostHTTP) routes through the host's
// host.http.* callbacks so host transport policy (proxy, WireProfile,
// request logging) applies; Direct is a plain net/http fallback used only
// for out-of-host smoke tests.
package upstream

import "context"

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
