package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Host callback methods (verified against host v8.0.35
// internal/pluginhost/host_callbacks.go + pluginabi method names).
const (
	methodHTTPDo            = "host.http.do"
	methodHTTPDoStream      = "host.http.do_stream"
	methodHTTPOperationOpen = "host.http.operation_open"
	methodHTTPCancel        = "host.http.cancel"
	methodHTTPStreamRead    = "host.http.stream_read"
	methodHTTPStreamClose   = "host.http.stream_close"
)

// host.model.* callbacks (host v8.0.35+; verified against v8.1.4
// internal/pluginhost/host_callbacks.go + host_model_stream_callbacks.go).
// They run a request against a REAL published model through the host
// conductor — the smart-routing layer's transport. Exported because both
// internal/cliproxy (name table) and internal/core/router (call sites)
// reference them.
const (
	MethodHostModelExecute       = "host.model.execute"
	MethodHostModelExecuteStream = "host.model.execute_stream"
	MethodHostModelStreamRead    = "host.model.stream_read"
	MethodHostModelStreamClose   = "host.model.stream_close"
)

// host.auth.* callbacks reached through the generic Caller (the bridge's
// name table in internal/cliproxy carries the same constants).
//
// MethodHostAuthModels (host v8.1.4+, pluginabi/types.go) returns the
// models every credential registered in the host's global model
// registry — the routing UI's target datalist (native provider models
// and plugin-published models alike).
const MethodHostAuthModels = "host.auth.models"

// MethodHostModelCatalog (host v8.1.40, pluginapi/types.go
// HostModelCatalogRequest/Response) returns the host's currently
// published model catalog with per-model metadata (context length,
// completion limit, modalities, supported parameters, thinking levels).
// The plugin->host request is {model?, provider?}; the result is
// {models: [HostModelCatalogEntry]}. Verified against host v8.1.40
// (internal/pluginhost/model_catalog_callbacks.go): the provider filter
// is lowercased host-side, the model filter is an exact id match, and a
// negative answer is an empty models list — never an error. Hosts that
// predate the callback fail the RPC with an "unsupported host callback"
// host_call_failed envelope.
const MethodHostModelCatalog = "host.model.catalog"

// Caller performs one plugin->host RPC and returns the result payload of
// the host's success envelope (internal/cliproxy provides the cgo impl).
type Caller func(method string, payload any) (json.RawMessage, error)

// Wire schemas verified against rpcHostHTTP* structs in host_callbacks.go:
//   - request:  {host_callback_id?, operation_id?, method, url, headers, body(b64)}
//     (flat form; a nested "request" object is also accepted by the host
//     but the flat form matches pluginapi.HTTPRequest semantics)
//   - host.http.do        -> result is pluginapi.HTTPResponse marshalled
//     with Go field names: {StatusCode, Headers, Body(b64)}
//   - host.http.do_stream -> rpcHostHTTPStreamResponse
//     {status_code, headers?, stream_id}
//   - host.http.stream_read  {stream_id} -> {payload?(b64), error?, done?}
//   - host.http.stream_close {stream_id} -> {}
//   - host.http.operation_open {host_callback_id?} -> {operation_id}
//   - host.http.cancel       {host_callback_id?, operation_id} -> {}
type hostHTTPRequest struct {
	HostCallbackID string      `json:"host_callback_id,omitempty"`
	OperationID    string      `json:"operation_id,omitempty"`
	Method         string      `json:"method,omitempty"`
	URL            string      `json:"url,omitempty"`
	Headers        http.Header `json:"headers,omitempty"`
	Body           []byte      `json:"body,omitempty"`
}

// hostHTTPResponse matches pluginapi.HTTPResponse (no JSON tags host-side).
type hostHTTPResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers"`
	Body       []byte      `json:"Body"`
}

type hostHTTPStreamResponse struct {
	StatusCode int         `json:"status_code"`
	Headers    http.Header `json:"headers,omitempty"`
	StreamID   string      `json:"stream_id,omitempty"`
}

type hostStreamIDRequest struct {
	StreamID string `json:"stream_id"`
}

type hostHTTPStreamReadResponse struct {
	Payload []byte `json:"payload,omitempty"`
	Error   string `json:"error,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

type hostOperationOpenRequest struct {
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type hostOperationOpenResponse struct {
	OperationID string `json:"operation_id"`
}

type hostOperationCancelRequest struct {
	HostCallbackID string `json:"host_callback_id,omitempty"`
	OperationID    string `json:"operation_id"`
}

// HostHTTP implements Upstream through the host.http.* callbacks so all
// upstream traffic follows host transport policy and request logging.
type HostHTTP struct {
	Call Caller
}

// NewHostHTTP builds a HostHTTP over the given host caller.
func NewHostHTTP(call Caller) *HostHTTP { return &HostHTTP{Call: call} }

// withOperation makes a host HTTP call cancellable when ctx can be
// cancelled: it opens a host HTTP operation bound to the request's
// host_callback_id, runs call(operationID) and cancels the operation when
// ctx finishes first (deadline or client disconnect). When operation_open
// is unavailable the call degrades to an unbound host request — the host
// auto-creates an operation per call.
func (h *HostHTTP) withOperation(ctx context.Context, callbackID string, call func(operationID string) error) error {
	if ctx == nil || ctx.Done() == nil {
		return call("")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := h.Call(methodHTTPOperationOpen, hostOperationOpenRequest{HostCallbackID: callbackID})
	if err != nil {
		return call("")
	}
	var open hostOperationOpenResponse
	if err := json.Unmarshal(raw, &open); err != nil || strings.TrimSpace(open.OperationID) == "" {
		return call("")
	}
	finished := make(chan struct{})
	go func() {
		defer func() { _ = recover() }()
		select {
		case <-ctx.Done():
			_, _ = h.Call(methodHTTPCancel, hostOperationCancelRequest{HostCallbackID: callbackID, OperationID: open.OperationID})
		case <-finished:
		}
	}()
	errCall := call(open.OperationID)
	close(finished)
	if errCall != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return errCall
}

// Do implements Upstream via host.http.do.
func (h *HostHTTP) Do(ctx context.Context, req Request) (Response, error) {
	var resp hostHTTPResponse
	err := h.withOperation(ctx, req.HostCallbackID, func(operationID string) error {
		raw, err := h.Call(methodHTTPDo, hostHTTPRequest{
			HostCallbackID: req.HostCallbackID,
			OperationID:    operationID,
			Method:         req.Method,
			URL:            req.URL,
			Headers:        http.Header(req.Headers),
			Body:           req.Body,
		})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &resp)
	})
	if err != nil {
		return Response{}, err
	}
	return Response{StatusCode: resp.StatusCode, Headers: map[string][]string(resp.Headers), Body: resp.Body}, nil
}

// DoStream implements Upstream via host.http.do_stream; chunks flow through
// host.http.stream_read on the returned stream_id.
func (h *HostHTTP) DoStream(ctx context.Context, req Request) (Stream, error) {
	var resp hostHTTPStreamResponse
	var opID string
	err := h.withOperation(ctx, req.HostCallbackID, func(operationID string) error {
		opID = operationID
		raw, err := h.Call(methodHTTPDoStream, hostHTTPRequest{
			HostCallbackID: req.HostCallbackID,
			OperationID:    operationID,
			Method:         req.Method,
			URL:            req.URL,
			Headers:        http.Header(req.Headers),
			Body:           req.Body,
		})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &resp)
	})
	if err != nil {
		return nil, err
	}
	streamID := strings.TrimSpace(resp.StreamID)
	if streamID == "" {
		return nil, fmt.Errorf("host HTTP stream response has no stream_id")
	}
	return &hostStream{call: h.Call, id: streamID, status: resp.StatusCode, headers: resp.Headers, op: opID, callback: req.HostCallbackID}, nil
}

// hostStream adapts the host http stream bridge to the Stream interface.
// op/callback identify the host HTTP operation the stream was opened
// under (empty when no operation context existed); Close cancels it as
// belt-and-suspenders alongside stream_close.
type hostStream struct {
	call     Caller
	id       string
	status   int
	headers  http.Header
	op       string
	callback string
}

func (s *hostStream) StatusCode() int { return s.status }

func (s *hostStream) Headers() http.Header { return s.headers }

func (s *hostStream) Read() ([]byte, error) {
	raw, err := s.call(methodHTTPStreamRead, hostStreamIDRequest{StreamID: s.id})
	if err != nil {
		return nil, err
	}
	var resp hostHTTPStreamReadResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode host stream chunk: %w", err)
	}
	if resp.Error != "" {
		return resp.Payload, errors.New(resp.Error)
	}
	if resp.Done {
		return resp.Payload, io.EOF
	}
	return resp.Payload, nil
}

func (s *hostStream) Close() error {
	_, err := s.call(methodHTTPStreamClose, hostStreamIDRequest{StreamID: s.id})
	if s.op != "" {
		// The operation opened for do_stream stays bound until the stream
		// ends; cancel it explicitly so an early pump exit (emit failure,
		// upstream error document) releases host resources immediately.
		_, _ = s.call(methodHTTPCancel, hostOperationCancelRequest{
			HostCallbackID: s.callback,
			OperationID:    s.op,
		})
	}
	return err
}
