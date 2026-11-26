// Package executor proxies executor.execute / executor.execute_stream to
// the configured upstream instance over an upstream.Upstream transport.
// It resolves the credential's instance (from the auth fields the host
// echoes back), strips the instance prefix from the public model ID, and
// rewrites the JSON payload's model field to the upstream name.
package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/providers"
)

// requestPathMetadataKey is set by the host to the inbound API path so the
// plugin can tell which client protocol a stream feeds.
const RequestPathMetadataKey = "request_path"

const (
	chatCompletionsPath = "/v1/chat/completions"
	// upstreamTimeout bounds non-streaming upstream calls; streams have no
	// overall timeout (cancellation propagates via ctx / stream close).
	upstreamTimeout   = 120 * time.Second
	maxErrorBodyBytes = 4096
)

// StatusError maps to the RPC envelope error {code, message, http_status,
// retryable}. It lives here (not in the service package) so executor errors
// keep a concrete type the dispatcher can unwrap with errors.As — the
// dispatcher unwraps any error exposing {Code, HTTPStatus, Retryable}
// fields via the StatusError in this package.
type StatusError struct {
	Code       string
	Message    string
	HTTPStatus int
	Retryable  bool
}

func (e *StatusError) Error() string { return e.Message }

func statusf(status int, code, format string, args ...any) *StatusError {
	return &StatusError{Code: code, Message: fmt.Sprintf(format, args...), HTTPStatus: status}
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
	// HostCallbackID carries the host_callback_id from the inbound request;
	// the upstream call is bound to it so host-side cancellation works.
	HostCallbackID string
	// Format is the target protocol format of Payload (what the prepared
	// body is written in). SourceFormat is the original client format of
	// OriginalRequest. The smart router derives the nested execution's
	// entry_protocol from them (empty defaults to "openai").
	Format       string
	SourceFormat string
}

// ExecResponse is a non-streaming executor result.
type ExecResponse struct {
	Payload []byte
	Headers http.Header
}

// Deps supplies the instance config and credential binding check the
// executor needs from the service snapshot. Implemented by core.Service.
type Deps interface {
	// Instance returns the configured instance or nil.
	Instance(id string) *config.Instance
	// ConfigError is non-empty when the last applied config was rejected.
	ConfigError() string
	// Classify evaluates (instance, key, sig) against the current snapshot.
	Classify(instance, key, sig string) auth.Trust
}

// Executor routes one request through one credential to one upstream.
type Executor struct {
	Deps     Deps
	Upstream upstream.Upstream
	// Warnf receives adapter preparation warnings (dropped fields,
	// downgraded features). Nil is fine — warnings are dropped.
	Warnf func(level, format string, args ...any)
}

// Prepared is a resolved execution context for one request.
type Prepared struct {
	Inst          *config.Instance
	UpstreamKey   string
	UpstreamModel string
	Payload       []byte
	// Warnings are adapter preparation notes for this request.
	Warnings []string
}

func (e *Executor) warnf(format string, args ...any) {
	if e.Warnf != nil {
		e.Warnf("warn", format, args...)
	}
}

// CheckBinding resolves the credential's instance + upstream key and
// re-verifies the binding (contract §7.9) — the credential half of
// Prepare, shared with the smart-routing path, which performs the same
// credential checks but routes the model itself instead of rewriting it.
// It returns the bound instance and key; the model is NOT examined.
func (e *Executor) CheckBinding(req ExecRequest) (*config.Instance, string, error) {
	if cfgErr := e.Deps.ConfigError(); cfgErr != "" {
		return nil, "", statusf(http.StatusServiceUnavailable, "upstream_unavailable", "provider-hub: config rejected: %s", cfgErr)
	}

	instanceID := ResolveInstanceID(req.AuthAttributes, req.AuthMetadata, req.StorageJSON)
	if instanceID == "" {
		return nil, "", statusf(http.StatusBadRequest, "invalid_credential", "provider-hub: credential %s has no instance binding", req.AuthID)
	}
	inst := e.Deps.Instance(instanceID)
	if inst == nil {
		return nil, "", statusf(http.StatusNotFound, "unknown_instance", "provider-hub: credential %s references unknown instance %q", req.AuthID, instanceID)
	}
	key := ResolveUpstreamKey(req.AuthAttributes, req.AuthMetadata, req.StorageJSON)
	if key == "" {
		return nil, "", statusf(http.StatusBadRequest, "invalid_credential", "provider-hub: credential %s carries no upstream_key", req.AuthID)
	}
	// Defense in depth (contract §7.9): re-verify the credential binding at
	// execution time — a valid sig or a config-trusted key for THIS
	// instance. A credential that slipped past auth.parse (e.g. unsigned,
	// hand-edited) still cannot execute against the wrong upstream.
	if trust := e.Deps.Classify(instanceID, key, auth.SigOf(req.StorageJSON)); !trust.Accepted() {
		return nil, "", statusf(http.StatusForbidden, "invalid_credential",
			"provider-hub: credential %s failed binding check (%s) for instance %q", req.AuthID, trust, instanceID)
	}
	return inst, key, nil
}

// Prepare resolves the credential's instance, re-verifies the binding, and
// rewrites the payload's model field to the upstream name.
func (e *Executor) Prepare(req ExecRequest, stream bool) (Prepared, error) {
	inst, key, err := e.CheckBinding(req)
	if err != nil {
		return Prepared{}, err
	}

	// Defense in depth: the model prefix must match the credential's
	// instance.
	model := strings.TrimSpace(req.Model)
	if slash := strings.IndexByte(model, '/'); slash >= 0 {
		prefix := model[:slash]
		if prefix != inst.ID {
			if other := e.Deps.Instance(prefix); other != nil {
				return Prepared{}, statusf(http.StatusBadRequest, "model_instance_mismatch",
					"provider-hub: model %s belongs to instance %q but credential is bound to %q", model, prefix, inst.ID)
			}
		}
		model = model[slash+1:]
	}
	if model == "" {
		return Prepared{}, statusf(http.StatusBadRequest, "invalid_model", "provider-hub: empty upstream model in %q", req.Model)
	}

	payload := req.Payload
	if len(bytes.TrimSpace(payload)) == 0 {
		payload = req.OriginalRequest
	}
	body, err := RewriteModel(payload, model, stream)
	if err != nil {
		return Prepared{}, statusf(http.StatusBadRequest, "invalid_request", "provider-hub: cannot rewrite model field: %v", err)
	}
	p := Prepared{Inst: inst, UpstreamKey: key, UpstreamModel: model, Payload: body}
	// Adapter-specific request preparation (field restrictions,
	// stream_options injection). Warnings are logged; the request
	// itself is never failed by preparation. NormalizeAdapter covers
	// legacy aliases in hand-built (non-parsed) instances.
	if adapterID, _ := config.NormalizeAdapter(inst.Adapter); adapterID != "" {
		if adapter := providers.Lookup(adapterID); adapter != nil {
			// An adapter that owns its whole request path (ExecutionDriver)
			// shapes the wire body itself — preparer rules do not apply.
			_, drives := adapter.(providers.ExecutionDriver)
			if prep, ok := adapter.(providers.RequestPreparer); ok && !drives {
				if out, warnings := prep.PrepareChatRequest(body, stream); len(out) > 0 {
					p.Payload = out
					p.Warnings = warnings
					for _, w := range warnings {
						e.warnf("provider-hub: %s/%s: %s", inst.ID, model, w)
					}
				}
			}
		}
	}
	return p, nil
}

// RewriteModel sets payload["model"]=upstream and forces "stream" to the
// requested mode. Non-JSON payloads are passed through untouched.
func RewriteModel(payload []byte, upstreamModel string, stream bool) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		return payload, nil
	}
	doc["model"] = upstreamModel
	doc["stream"] = stream
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func rewriteModelFieldOnly(body []byte, publicModel string) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return body, nil // non-JSON passthrough
	}
	if strings.TrimSpace(publicModel) != "" {
		doc["model"] = publicModel
	}
	return json.Marshal(doc)
}

// driverFor resolves the adapter's ExecutionDriver hook, when the
// instance's adapter owns its request path.
func (p Prepared) driverFor() providers.ExecutionDriver {
	adapterID, _ := config.NormalizeAdapter(p.Inst.Adapter)
	if adapterID == "" {
		return nil
	}
	if adapter := providers.Lookup(adapterID); adapter != nil {
		if d, ok := adapter.(providers.ExecutionDriver); ok {
			return d
		}
	}
	return nil
}

// driverInput assembles the DriverInput for one resolved request.
func (p Prepared) driverInput(req ExecRequest, ssePrefix bool) providers.DriverInput {
	return providers.DriverInput{
		Inst:           p.Inst,
		Key:            p.UpstreamKey,
		UpstreamModel:  p.UpstreamModel,
		PublicModel:    req.Model,
		Body:           p.Payload,
		HostCallbackID: req.HostCallbackID,
		SSEPrefix:      ssePrefix,
	}
}

// classifyDriverError maps a driver's error onto the envelope. The
// adapter's own ExecError carries its classification verbatim; anything
// else falls back to the generic unreachable-upstream mapping (transport
// errors are transient from the host's view).
func (p Prepared) classifyDriverError(err error) *StatusError {
	var ee *providers.ExecError
	if errors.As(err, &ee) {
		status := ee.HTTPStatus
		if status <= 0 {
			status = http.StatusBadGateway
		}
		return &StatusError{Code: ee.Code, Message: ee.Message, HTTPStatus: status, Retryable: ee.Retryable}
	}
	return classifyTransportError(p, err)
}

// upstreamRequest builds the transport-neutral upstream POST.
func (p Prepared) upstreamRequest(callbackID string) upstream.Request {
	return upstream.Request{
		Method: http.MethodPost,
		URL:    p.Inst.BaseURL + chatCompletionsPath,
		Headers: map[string][]string{
			"Content-Type":  {"application/json"},
			"Authorization": {"Bearer " + p.UpstreamKey},
		},
		Body:           p.Payload,
		HostCallbackID: callbackID,
	}
}

// Execute proxies POST <base-url>/v1/chat/completions (non-streaming).
func (e *Executor) Execute(ctx context.Context, req ExecRequest) (ExecResponse, error) {
	p, err := e.Prepare(req, false)
	if err != nil {
		return ExecResponse{}, err
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	// Transports that enforce the SSRF policy per request (Direct) read
	// the instance's allow-private-upstream flag off the context.
	callCtx = upstream.WithAllowPrivate(callCtx, p.Inst.AllowPrivateUpstream)
	callCtx, cancel := context.WithTimeout(callCtx, upstreamTimeout)
	defer cancel()
	// Adapter-owned request path: the driver performs the whole exchange
	// (transport selection, retries) and returns the assembled document.
	if d := p.driverFor(); d != nil {
		res, err := d.Drive(callCtx, e.Upstream, p.driverInput(req, false))
		if err != nil {
			return ExecResponse{}, p.classifyDriverError(err)
		}
		return ExecResponse{
			Payload: res.Payload,
			Headers: http.Header{"Content-Type": []string{"application/json"}},
		}, nil
	}
	resp, err := e.Upstream.Do(callCtx, p.upstreamRequest(req.HostCallbackID))
	if err != nil {
		return ExecResponse{}, classifyTransportError(p, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return ExecResponse{}, upstreamStatusError(p, resp.StatusCode, http.Header(resp.Headers), resp.Body)
	}
	if len(bytes.TrimSpace(resp.Body)) == 0 {
		// A 2xx with an empty body is an upstream contract violation;
		// forwarding it would hand the client a success-shaped empty
		// response. Surface a non-retryable gateway error instead.
		return ExecResponse{}, statusf(http.StatusBadGateway, "upstream_error",
			"provider-hub: upstream %s returned an empty body for model %s", p.Inst.BaseURL, p.Inst.ID+"/"+p.UpstreamModel)
	}
	// Echo the public model ID back to the client (upstream bodies carry
	// the bare upstream name).
	body := resp.Body
	if out, err := rewriteModelFieldOnly(body, req.Model); err == nil {
		body = out
	}
	return ExecResponse{
		Payload: body,
		Headers: http.Header{"Content-Type": []string{"application/json"}},
	}, nil
}

// NeedsSSEPrefix reports whether emitted chunks must keep their SSE
// "data: " framing instead of going out as bare JSON. Decision table over
// the inbound request_path metadata:
//
//	request_path                              emit
//	----------------------------------------  ------------------------------
//	*/chat/completions, */completions         bare JSON (host adds "data: ")
//	*/responses  (OpenAI Responses API)       "data: " prefix (translator)
//	*/messages   (Claude API)                 "data: " prefix (translator)
//	any other non-empty path                  "data: " prefix (safe default)
//	absent/empty                              bare JSON (POC/openai default)
//
// The OpenAI chat/completions path is the only one whose host handler
// passes payloads through verbatim and frames them itself; every
// translated protocol expects framed SSE from the executor.
func NeedsSSEPrefix(req ExecRequest) bool {
	if path, ok := req.Metadata[RequestPathMetadataKey].(string); ok && strings.TrimSpace(path) != "" {
		path = strings.TrimRight(strings.TrimSpace(path), "/")
		return !(strings.HasSuffix(path, "/chat/completions") || strings.HasSuffix(path, "/completions"))
	}
	return false
}

// ResolveInstanceID prefers Attributes (immutable, set by auth.parse),
// then Metadata, then the credential storage document.
func ResolveInstanceID(attributes map[string]string, metadata map[string]any, storageJSON []byte) string {
	if v := strings.TrimSpace(attributes["instance"]); v != "" {
		return v
	}
	if v, ok := metadata["instance"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return auth.InstanceOf(storageJSON)
}

// ResolveUpstreamKey extracts the credential the same way: the storage
// document first (it is the authoritative copy), then attributes/metadata.
func ResolveUpstreamKey(attributes map[string]string, metadata map[string]any, storageJSON []byte) string {
	if v := auth.KeyOf(storageJSON); v != "" {
		return v
	}
	if v := strings.TrimSpace(attributes["upstream_key"]); v != "" {
		return v
	}
	if v, ok := metadata["upstream_key"].(string); ok {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
