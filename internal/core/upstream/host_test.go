package upstream

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

// scriptedCaller records host callbacks and answers from a method->result
// table.
type scriptedCaller struct {
	mu    sync.Mutex
	calls []string
	res   map[string]any
}

func (c *scriptedCaller) call(method string, _ any) (json.RawMessage, error) {
	c.mu.Lock()
	c.calls = append(c.calls, method)
	c.mu.Unlock()
	if v, ok := c.res[method]; ok {
		return json.Marshal(v)
	}
	return json.Marshal(map[string]any{})
}

func (c *scriptedCaller) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func TestHostStreamCloseCancelsOperation(t *testing.T) {
	// A stream opened under a host HTTP operation must cancel that
	// operation on Close (early pump exit) in addition to stream_close.
	sc := &scriptedCaller{res: map[string]any{
		"host.http.operation_open": map[string]any{"operation_id": "op-9"},
		"host.http.do_stream":      map[string]any{"status_code": 200, "stream_id": "st-1"},
	}}
	h := NewHostHTTP(sc.call)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := h.DoStream(ctx, Request{Method: "POST", URL: "http://x", HostCallbackID: "cb-1"})
	if err != nil {
		t.Fatalf("DoStream: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	var sawClose, sawCancel bool
	for _, m := range sc.seen() {
		switch m {
		case "host.http.stream_close":
			sawClose = true
		case "host.http.cancel":
			sawCancel = true
		}
	}
	if !sawClose || !sawCancel {
		t.Fatalf("Close() calls = %v, want stream_close + cancel", sc.seen())
	}
}

func TestHostStreamCloseWithoutOperation(t *testing.T) {
	// A non-cancellable ctx opens no operation: Close only stream_close.
	sc := &scriptedCaller{res: map[string]any{
		"host.http.do_stream": map[string]any{"status_code": 200, "stream_id": "st-1"},
	}}
	h := NewHostHTTP(sc.call)
	s, err := h.DoStream(context.Background(), Request{Method: "POST", URL: "http://x"})
	if err != nil {
		t.Fatalf("DoStream: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, m := range sc.seen() {
		if m == "host.http.cancel" {
			t.Fatalf("cancel issued with no operation: %v", sc.seen())
		}
	}
}
