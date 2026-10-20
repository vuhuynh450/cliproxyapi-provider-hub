package executor

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// upstreamStatusError maps an upstream HTTP failure onto the envelope
// error. The upstream key is never included in messages.
//
// NOTE (verified against pluginabi): the RPC error envelope has no
// retry-after field, so an upstream Retry-After header cannot be
// forwarded structurally — it is appended to the message instead, and
// the host's native cooldown still applies on 429/5xx.
func upstreamStatusError(p Prepared, status int, headers http.Header, body []byte) *StatusError {
	snippet := sanitizeUpstreamError(body)
	msg := fmt.Sprintf("provider-hub: upstream %s returned %d for model %s", p.Inst.BaseURL, status, p.Inst.ID+"/"+p.UpstreamModel)
	if snippet != "" {
		msg += ": " + snippet
	}
	if ra := retryAfterValue(headers); ra != "" {
		msg += " (retry-after: " + ra + ")"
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

// retryAfterValue extracts a Retry-After header (seconds or HTTP-date);
// returns "" when absent/unparseable.
func retryAfterValue(headers http.Header) string {
	if headers == nil {
		return ""
	}
	v := strings.TrimSpace(headers.Get("Retry-After"))
	if v == "" {
		return ""
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return fmt.Sprintf("%ds", secs)
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d.Round(time.Second).String()
		}
	}
	return ""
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
