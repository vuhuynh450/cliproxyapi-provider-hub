package executor

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// upstreamStatusError maps an upstream HTTP failure onto the envelope
// error. The upstream key is never included in messages.
func upstreamStatusError(p Prepared, status int, body []byte) *StatusError {
	snippet := sanitizeUpstreamError(body)
	msg := fmt.Sprintf("provider-hub: upstream %s returned %d for model %s", p.Inst.BaseURL, status, p.Inst.ID+"/"+p.UpstreamModel)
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
	case status == http.StatusBadRequest:
		code = "invalid_request"
	}
	return &StatusError{Code: code, Message: msg, HTTPStatus: status, Retryable: retryable}
}

func classifyTransportError(p Prepared, err error) *StatusError {
	msg := fmt.Sprintf("provider-hub: upstream %s unreachable for model %s", p.Inst.BaseURL, p.Inst.ID+"/"+p.UpstreamModel)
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
