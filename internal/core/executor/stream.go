package executor

import (
	"bufio"
	"bytes"
	"context"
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
	stream, err := e.Upstream.DoStream(callCtx, p.upstreamRequest(req.HostCallbackID))
	if err != nil {
		return nil, classifyTransportError(p, err)
	}
	if stream.StatusCode() < 200 || stream.StatusCode() > 299 {
		defer stream.Close()
		body := drainBody(stream, maxErrorBodyBytes)
		// upstream.Stream exposes no response headers (host stream
		// bridge drops them), so Retry-After on a failed stream open is
		// unavailable — documented gap, same as the non-stream path's
		// envelope limitation.
		return nil, upstreamStatusError(p, stream.StatusCode(), nil, body)
	}

	go pump(stream, streamID, sink, NeedsSSEPrefix(req))
	return http.Header{"Content-Type": []string{"text/event-stream"}}, nil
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
func pump(stream upstream.Stream, streamID string, sink StreamSink, ssePrefix bool) {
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
		return emit(data)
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
	if len(dataLines) > 0 {
		if !flush() {
			return
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		finish(fmt.Sprintf("provider-hub: upstream stream error: %v", err))
		return
	}
	finish("")
}
