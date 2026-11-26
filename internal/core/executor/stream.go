package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// StreamSink receives downstream output for one async executor stream.
// Implemented by the host stream bridge (internal/cliproxy) and by test
// fakes.
type StreamSink interface {
	// Emit delivers one output chunk; an error means downstream is gone.
	Emit(streamID string, payload []byte) error
	// Close finishes the stream; message is an optional error.
	Close(streamID, message string)
}

// driverSink adapts the executor's StreamSink (stream_id addressed) to the
// providers.ChunkSink an ExecutionDriver consumes.
type driverSink struct {
	streamID string
	sink     StreamSink
}

func (s *driverSink) Emit(payload []byte) error {
	return s.sink.Emit(s.streamID, payload)
}

func (s *driverSink) Close(message string) {
	s.sink.Close(s.streamID, message)
}

// ExecuteStream opens the upstream SSE stream synchronously (errors map to
// http_status), then pumps chunks to the sink on the request's stream_id
// and finishes with sink.Close.
func (e *Executor) ExecuteStream(ctx context.Context, req ExecRequest, streamID string, sink StreamSink) (http.Header, error) {
	if strings.TrimSpace(streamID) == "" {
		return nil, statusf(http.StatusInternalServerError, "executor_error", "provider-hub: stream_id is required for execute_stream")
	}
	p, err := e.Prepare(req, true)
	if err != nil {
		return nil, err
	}

	// The upstream stream outlives this RPC: host.http.do_stream keeps its
	// operation alive until stream_close, and the host cancels it when the
	// client callback context closes. Emit failures close the upstream
	// stream directly.
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx = upstream.WithAllowPrivate(callCtx, p.Inst.AllowPrivateUpstream)
	// Adapter-owned request path: the driver opens, decodes and pumps the
	// stream itself (retries, transport flips, continuations included).
	if d := p.driverFor(); d != nil {
		sinkAdapter := &driverSink{streamID: streamID, sink: sink}
		if err := d.DriveStream(callCtx, e.Upstream, p.driverInput(req, NeedsSSEPrefix(req)), sinkAdapter); err != nil {
			return nil, p.classifyDriverError(err)
		}
		return http.Header{"Content-Type": []string{"text/event-stream"}}, nil
	}
	stream, err := e.Upstream.DoStream(callCtx, p.upstreamRequest(req.HostCallbackID))
	if err != nil {
		return nil, classifyTransportError(p, err)
	}
	if stream.StatusCode() < 200 || stream.StatusCode() > 299 {
		defer stream.Close()
		body := drainBody(stream, maxErrorBodyBytes)
		return nil, upstreamStatusError(p, stream.StatusCode(), stream.Headers(), body)
	}

	go pump(stream, streamID, sink, NeedsSSEPrefix(req), req.Model, e.warnf)
	return http.Header{"Content-Type": []string{"text/event-stream"}}, nil
}

// RewriteChunkModel is the exported form of rewriteChunkModel, shared by
// the smart router's host-model stream pump (same payload semantics).
func RewriteChunkModel(data, public string, warnf func(string, ...any)) []byte {
	return rewriteChunkModel(data, public, warnf)
}

// rewriteChunkModel stamps the public "<instance>/<model>" id onto one SSE
// data payload so clients never see the upstream model name. Rules:
//   - "[DONE]" and data that does not parse as a JSON object pass through
//     untouched (a warning is logged for invalid JSON);
//   - error documents (top-level "error") keep their payload verbatim;
//   - objects carrying "model" or "choices" get model=<public>; other JSON
//     payloads pass through unmodified.
func rewriteChunkModel(data, public string, warnf func(string, ...any)) []byte {
	if strings.TrimSpace(data) == "[DONE]" {
		return []byte(data)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(data), &doc); err != nil {
		if warnf != nil {
			warnf("provider-hub: non-JSON stream chunk passed through: %v", err)
		}
		return []byte(data)
	}
	if _, isErr := doc["error"]; isErr {
		return []byte(data) // keep upstream error documents verbatim
	}
	if _, hasModel := doc["model"]; !hasModel {
		if _, hasChoices := doc["choices"]; !hasChoices {
			return []byte(data)
		}
	}
	doc["model"] = public
	out, err := json.Marshal(doc)
	if err != nil {
		return []byte(data)
	}
	return out
}

// upstreamErrorDoc extracts a human-readable message from an upstream
// {"error": ...} chunk (OpenAI object form or plain string).
func upstreamErrorDoc(data string) (msg string, isErr bool) {
	var doc map[string]any
	if json.Unmarshal([]byte(data), &doc) != nil {
		return "", false
	}
	raw, ok := doc["error"]
	if !ok {
		return "", false
	}
	switch e := raw.(type) {
	case string:
		return e, true
	default:
		b, _ := json.Marshal(e)
		return string(b), true
	}
}

// drainBody reads a bounded error body out of a failed stream open.
func drainBody(s upstream.Stream, limit int) []byte {
	var out bytes.Buffer
	for out.Len() < limit {
		chunk, err := s.Read()
		if len(chunk) > 0 {
			out.Write(chunk)
		}
		if err != nil {
			break
		}
	}
	return out.Bytes()
}

// reader adapts upstream.Stream (chunk-oriented) to io.Reader for the SSE
// scanner, preserving a payload that arrives together with a terminal
// error.
type reader struct {
	s   upstream.Stream
	buf bytes.Buffer
	err error
}

func (r *reader) Read(p []byte) (int, error) {
	for r.buf.Len() == 0 && r.err == nil {
		data, err := r.s.Read()
		if len(data) > 0 {
			r.buf.Write(data)
		}
		if err != nil {
			r.err = err
		}
	}
	if r.buf.Len() > 0 {
		return r.buf.Read(p)
	}
	if r.err != nil {
		return 0, r.err
	}
	return 0, io.EOF
}

// pump forwards upstream SSE data lines to the host stream. For OpenAI
// chat/completions clients the host wraps chunks in "data: " itself (bare
// JSON frames); other client protocols go through a translator that
// expects framed SSE, so the prefix is kept.
//
// Every emitted JSON chunk gets its "model" field rewritten to the public
// "<instance>/<model>" id (upstream chunks carry the bare upstream name).
// An upstream error document ({"error": ...}) is forwarded verbatim as the
// final chunk and the stream is then closed WITH an error — never
// silently closed as a success. A mid-stream transport failure
// synthesizes one {"error": ...} chunk for the same reason: SSE clients
// only see what arrives as data frames.
func pump(stream upstream.Stream, streamID string, sink StreamSink, ssePrefix bool, publicModel string, warnf func(string, ...any)) {
	closed := false
	finish := func(msg string) {
		if !closed {
			closed = true
			sink.Close(streamID, msg)
		}
	}
	defer func() {
		_ = stream.Close()
		if r := recover(); r != nil {
			finish(fmt.Sprintf("provider-hub stream panic: %v", r))
		}
	}()

	emit := func(data string) bool {
		frame := data
		if ssePrefix {
			frame = "data: " + data
		}
		if err := sink.Emit(streamID, []byte(frame)); err != nil {
			// Downstream is gone (client disconnected): stop upstream now.
			closed = true
			return false
		}
		return true
	}
	// emitErrorDoc makes a terminal upstream failure visible to the client
	// before the stream closes with an error.
	emitErrorDoc := func(msg string) {
		doc, _ := json.Marshal(map[string]any{"error": map[string]any{
			"message": msg,
			"type":    "upstream_error",
		}})
		emit(string(doc))
	}

	r := &reader{s: stream}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	var dataLines []string
	flush := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		data := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if strings.TrimSpace(data) == "" {
			return true // whitespace-only event: nothing to emit
		}
		// An upstream error document is terminal: forward it verbatim,
		// then close the stream with the error.
		if msg, isErr := upstreamErrorDoc(data); isErr {
			emit(data)
			finish(fmt.Sprintf("provider-hub: upstream stream error: %s", msg))
			return false
		}
		// A data frame that is not [DONE] and does not parse as a JSON
		// object is a malformed upstream frame: forward it verbatim for
		// observability, then surface the error — never a silent success
		// close.
		if strings.TrimSpace(data) != "[DONE]" && !json.Valid([]byte(data)) {
			msg := "provider-hub: upstream stream sent a malformed data frame"
			emit(data)
			emitErrorDoc(msg)
			finish(msg)
			return false
		}
		return emit(string(rewriteChunkModel(data, publicModel, warnf)))
	}
	for scanner.Scan() {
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
		// event:/id:/retry: lines are ignored — the host side manages
		// framing.
	}
	// Terminal transport error: flush any buffered fragment first so the
	// client sees all received data, then the synthesized error doc.
	if err := scanner.Err(); err != nil && err != io.EOF {
		msg := fmt.Sprintf("provider-hub: upstream stream error: %v", err)
		for len(dataLines) > 0 {
			emit(strings.Join(dataLines, "\n"))
			dataLines = dataLines[:0]
		}
		emitErrorDoc(msg)
		finish(msg)
		return
	}
	// Clean EOF: a leftover fragment is a data frame the upstream
	// truncated (no blank-line terminator). A parseable payload
	// (incl. [DONE]) is delivered verbatim as a completed frame; an
	// unparseable one marks the stream as truncated — error close.
	if len(dataLines) > 0 {
		data := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if strings.TrimSpace(data) != "" {
			emit(data)
			if strings.TrimSpace(data) != "[DONE]" && !json.Valid([]byte(data)) {
				msg := "provider-hub: upstream stream truncated mid-frame"
				emitErrorDoc(msg)
				finish(msg)
				return
			}
		}
	}
	finish("")
}
