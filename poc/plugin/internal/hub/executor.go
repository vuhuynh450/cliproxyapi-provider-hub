package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// requestPathMetadataKey is set by the host to the inbound API path so the
// plugin can tell which client protocol a stream feeds.
const requestPathMetadataKey = "request_path"

const (
	chatCompletionsPath = "/v1/chat/completions"
	upstreamTimeout     = 120 * time.Second
	maxErrorBodyBytes   = 4096
)

var (
	// upstreamHTTPClient bounds the whole request (non-streaming).
	upstreamHTTPClient = &http.Client{Timeout: upstreamTimeout}
	// streamHTTPClient has no overall timeout: SSE responses stay open;
	// cancellation happens via the request context (emit failure / client gone).
	streamHTTPClient = &http.Client{}
)

// prepared is a resolved execution context for one request.
type prepared struct {
	inst          *Instance
	upstreamKey   string
	upstreamModel string
	payload       []byte
}

// prepare resolves the credential's instance (from the auth fields the host
// echoes back), strips the instance prefix from the public model ID, and
// rewrites the JSON payload's model field to the upstream name.
func (s *Service) prepare(req ExecRequest, stream bool) (prepared, error) {
	snap := s.current()
	if snap.ConfigError != "" {
		return prepared{}, Statusf(http.StatusServiceUnavailable, "upstream_unavailable", "provider-hub: config rejected: %s", snap.ConfigError)
	}

	instanceID := resolveInstanceID(req.AuthAttributes, req.AuthMetadata, req.StorageJSON)
	if instanceID == "" {
		return prepared{}, Statusf(http.StatusBadRequest, "invalid_credential", "provider-hub: credential %s has no instance binding", req.AuthID)
	}
	inst := snap.Config.Instances[instanceID]
	if inst == nil {
		return prepared{}, Statusf(http.StatusNotFound, "unknown_instance", "provider-hub: credential %s references unknown instance %q", req.AuthID, instanceID)
	}
	key := resolveUpstreamKey(req.AuthAttributes, req.AuthMetadata, req.StorageJSON)
	if key == "" {
		return prepared{}, Statusf(http.StatusBadRequest, "invalid_credential", "provider-hub: credential %s carries no upstream_key", req.AuthID)
	}
	// Defense in depth (contract §7.9): re-verify the credential binding at
	// execution time — a valid sig or a config-trusted key for THIS instance.
	// A credential that slipped past auth.parse (e.g. unsigned, hand-edited)
	// still cannot execute against the wrong upstream.
	if trust := s.classifyCredential(instanceID, key, resolveSig(req.StorageJSON)); !trust.accepted() {
		return prepared{}, Statusf(http.StatusForbidden, "invalid_credential",
			"provider-hub: credential %s failed binding check (%s) for instance %q", req.AuthID, trust, instanceID)
	}

	// Defense in depth: the model prefix must match the credential's instance.
	model := strings.TrimSpace(req.Model)
	if slash := strings.IndexByte(model, '/'); slash >= 0 {
		prefix := model[:slash]
		if prefix != inst.ID {
			if _, other := snap.Config.Instances[prefix]; other {
				return prepared{}, Statusf(http.StatusBadRequest, "model_instance_mismatch",
					"provider-hub: model %s belongs to instance %q but credential is bound to %q", model, prefix, inst.ID)
			}
		}
		model = model[slash+1:]
	}
	if model == "" {
		return prepared{}, Statusf(http.StatusBadRequest, "invalid_model", "provider-hub: empty upstream model in %q", req.Model)
	}

	payload := req.Payload
	if len(bytes.TrimSpace(payload)) == 0 {
		payload = req.OriginalRequest
	}
	body, err := rewriteModel(payload, model, stream)
	if err != nil {
		return prepared{}, Statusf(http.StatusBadRequest, "invalid_request", "provider-hub: cannot rewrite model field: %v", err)
	}
	return prepared{inst: inst, upstreamKey: key, upstreamModel: model, payload: body}, nil
}

// rewriteModel sets payload["model"]=upstream and forces "stream" to the
// requested mode. Non-JSON payloads are passed through untouched.
func rewriteModel(payload []byte, upstreamModel string, stream bool) ([]byte, error) {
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

// Execute proxies POST <base-url>/v1/chat/completions. POC note: upstream
// HTTP uses net/http directly — production should route via host.http.* so
// host transport policy/proxy/logging applies (documented debt).
func (s *Service) Execute(ctx context.Context, req ExecRequest) (ExecResponse, error) {
	p, err := s.prepare(req, false)
	if err != nil {
		return ExecResponse{}, err
	}
	httpReq, err := p.newRequest(ctx, false)
	if err != nil {
		return ExecResponse{}, err
	}
	resp, err := upstreamHTTPClient.Do(httpReq)
	if err != nil {
		return ExecResponse{}, classifyTransportError(p, err)
	}
	defer resp.Body.Close()
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if errRead != nil {
		return ExecResponse{}, Statusf(http.StatusBadGateway, "upstream_error", "provider-hub: read upstream body: %v", errRead)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return ExecResponse{}, upstreamStatusError(p, resp.StatusCode, body)
	}
	// Echo the public model ID back to the client (upstream bodies carry the
	// bare upstream name).
	if out, err := rewriteModelFieldOnly(body, req.Model); err == nil {
		body = out
	}
	return ExecResponse{
		Payload: body,
		Headers: http.Header{"Content-Type": []string{"application/json"}},
	}, nil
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

// ExecuteStream opens the upstream SSE stream synchronously (errors map to
// http_status), then pumps chunks to the host via host.stream.emit on the
// request's stream_id and finishes with host.stream.close.
func (s *Service) ExecuteStream(ctx context.Context, req ExecRequest, streamID string) (http.Header, error) {
	if strings.TrimSpace(streamID) == "" {
		return nil, Statusf(http.StatusInternalServerError, "executor_error", "provider-hub: stream_id is required for execute_stream")
	}
	p, err := s.prepare(req, true)
	if err != nil {
		return nil, err
	}

	// net/http has no host operation handle; cancellation propagates through
	// this context: when host.stream.emit fails (downstream gone) we cancel
	// and close the upstream body immediately.
	streamCtx, cancel := context.WithCancel(context.Background())
	httpReq, err := p.newRequest(streamCtx, true)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := streamHTTPClient.Do(httpReq)
	if err != nil {
		cancel()
		return nil, classifyTransportError(p, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		cancel()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return nil, upstreamStatusError(p, resp.StatusCode, body)
	}

	ssePrefix := needsSSEPrefix(req)
	go s.pump(p, streamCtx, cancel, resp.Body, streamID, ssePrefix)
	return http.Header{"Content-Type": []string{"text/event-stream"}}, nil
}

// newRequest builds the upstream POST /v1/chat/completions call.
func (p prepared) newRequest(ctx context.Context, _ bool) (*http.Request, error) {
	url := p.inst.BaseURL + chatCompletionsPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(p.payload))
	if err != nil {
		return nil, Statusf(http.StatusInternalServerError, "executor_error", "provider-hub: build upstream request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.upstreamKey)
	return req, nil
}

// pump forwards upstream SSE data lines to the host stream. For OpenAI
// chat/completions clients the host wraps chunks in "data: " itself (bare
// JSON frames); other client protocols go through a translator that expects
// framed SSE, so the prefix is kept.
func (s *Service) pump(p prepared, ctx context.Context, cancel context.CancelFunc, body io.ReadCloser, streamID string, ssePrefix bool) {
	defer cancel()
	closed := false
	finish := func(msg string) {
		if !closed {
			closed = true
			s.host.CloseOutput(streamID, msg)
		}
	}
	defer func() {
		body.Close()
		if r := recover(); r != nil {
			finish(fmt.Sprintf("provider-hub stream panic: %v", r))
		}
	}()

	emit := func(data string) bool {
		frame := data
		if ssePrefix {
			frame = "data: " + data
		}
		if err := s.host.EmitStream(streamID, []byte(frame)); err != nil {
			// Downstream is gone (client disconnected): stop upstream now.
			closed = true
			return false
		}
		return true
	}

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	var dataLines []string
	flush := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		data := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		return emit(data)
	}
	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if !flush() {
				return
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
		// event:/id:/retry: lines are ignored — the host side manages framing.
	}
	if len(dataLines) > 0 {
		if !flush() {
			return
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		finish(fmt.Sprintf("provider-hub: upstream stream error: %v", err))
		return
	}
	finish("")
}

// needsSSEPrefix reports whether the client is NOT an OpenAI chat/completions
// one (those get bare JSON frames; the host adds "data: " itself).
func needsSSEPrefix(req ExecRequest) bool {
	if path, ok := req.Metadata[requestPathMetadataKey].(string); ok && strings.TrimSpace(path) != "" {
		path = strings.TrimRight(strings.TrimSpace(path), "/")
		return !(strings.HasSuffix(path, "/chat/completions") || strings.HasSuffix(path, "/completions"))
	}
	return false
}

// upstreamStatusError maps an upstream HTTP failure onto the envelope error.
// The upstream key is never included in messages.
func upstreamStatusError(p prepared, status int, body []byte) *StatusError {
	snippet := sanitizeUpstreamError(body)
	msg := fmt.Sprintf("provider-hub: upstream %s returned %d for model %s", p.inst.BaseURL, status, p.inst.ID+"/"+p.upstreamModel)
	if snippet != "" {
		msg += ": " + snippet
	}
	code := "upstream_error"
	retryable := false
	switch {
	case status == http.StatusTooManyRequests:
		code, retryable = "quota_exceeded", true
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		code = "invalid_api_key"
	case status == http.StatusNotFound:
		code = "model_not_found"
	case status == http.StatusRequestTimeout || status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout:
		code, retryable = "upstream_unavailable", true
	case status >= 500:
		code, retryable = "upstream_error", true
	}
	return &StatusError{Code: code, Message: msg, HTTPStatus: status, Retryable: retryable}
}

func classifyTransportError(p prepared, err error) *StatusError {
	msg := fmt.Sprintf("provider-hub: upstream %s unreachable for model %s", p.inst.BaseURL, p.inst.ID+"/"+p.upstreamModel)
	return &StatusError{Code: "upstream_unavailable", Message: msg, HTTPStatus: http.StatusServiceUnavailable, Retryable: true}
}

// sanitizeUpstreamError extracts {"error": ...} (string or object.message)
// from an upstream error body; the raw key material is never present in
// upstream bodies, but we still never echo headers.
func sanitizeUpstreamError(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	body = body[:min(len(body), maxErrorBodyBytes)]
	var doc struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &doc) != nil || len(doc.Error) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(doc.Error, &text) == nil {
		return text
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(doc.Error, &obj) == nil {
		return obj.Message
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
