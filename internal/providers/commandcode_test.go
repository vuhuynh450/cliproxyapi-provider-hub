package providers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// --- fakes ---------------------------------------------------------------

// ccFakeUpstream records every DoStream request and serves streams from a
// per-call-index callback. Drive never issues non-stream calls.
type ccFakeUpstream struct {
	mu    sync.Mutex
	reqs  []upstream.Request
	serve func(n int, req upstream.Request) (upstream.Stream, error)
}

func (f *ccFakeUpstream) Do(context.Context, upstream.Request) (upstream.Response, error) {
	return upstream.Response{}, fmt.Errorf("cc test: non-stream Do unexpected")
}

func (f *ccFakeUpstream) DoStream(_ context.Context, req upstream.Request) (upstream.Stream, error) {
	f.mu.Lock()
	n := len(f.reqs)
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.serve == nil {
		return nil, fmt.Errorf("cc test: unexpected stream request")
	}
	return f.serve(n, req)
}

func (f *ccFakeUpstream) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *ccFakeUpstream) request(n int) upstream.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[n]
}

func (f *ccFakeUpstream) last() upstream.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

// ccFakeStream replays byte chunks then a terminal error (or EOF).
type ccFakeStream struct {
	status  int
	headers http.Header
	chunks  [][]byte
	err     error
	idx     int
	closed  chan struct{}
}

func (s *ccFakeStream) StatusCode() int { return s.status }

func (s *ccFakeStream) Headers() http.Header { return s.headers }

func (s *ccFakeStream) Read() ([]byte, error) {
	if s.idx < len(s.chunks) {
		c := s.chunks[s.idx]
		s.idx++
		return c, nil
	}
	if s.err != nil {
		err := s.err
		s.err = nil
		return nil, err
	}
	return nil, io.EOF
}

func (s *ccFakeStream) Close() error {
	if s.closed != nil {
		select {
		case <-s.closed:
		default:
			close(s.closed)
		}
	}
	return nil
}

// ccOK builds a 200 stream whose body is the given SSE events joined as
// "data: <event>" lines (blank-line separated, like a real SSE document).
func ccOK(events ...string) *ccFakeStream {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "data: %s\n\n", e)
	}
	return &ccFakeStream{status: 200, chunks: [][]byte{[]byte(b.String())}}
}

func ccStatus(status int, body string) *ccFakeStream {
	return &ccFakeStream{status: status, chunks: [][]byte{[]byte(body)}}
}

// ccSink collects emitted frames and the close message.
type ccSink struct {
	mu     sync.Mutex
	frames []string
	emitAt int // 1-based emit index that fails; 0 = never
	emitN  int
	closed chan string
}

func newCCSink() *ccSink { return &ccSink{closed: make(chan string, 1)} }

func (s *ccSink) Emit(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emitN++
	if s.emitAt != 0 && s.emitN >= s.emitAt {
		return errors.New("downstream gone")
	}
	s.frames = append(s.frames, string(b))
	return nil
}

func (s *ccSink) Close(m string) {
	select {
	case s.closed <- m:
	default:
	}
}

func (s *ccSink) waitClose(t *testing.T) string {
	t.Helper()
	select {
	case m := <-s.closed:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("sink never closed")
		return ""
	}
}

// --- input helpers ---------------------------------------------------------

func ccInst(plan string, zdr bool) *config.Instance {
	return &config.Instance{
		ID: "cc-1", Adapter: config.AdapterCommandCode,
		BaseURL: "http://up.test", Keys: []string{"user_testkey"},
		Plan: plan, ZDR: zdr,
	}
}

func ccInput(model string, inst *config.Instance, body string) DriverInput {
	if inst == nil {
		inst = ccInst("", false)
	}
	if body == "" {
		body = `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
	}
	return DriverInput{
		Inst: inst, Key: "user_testkey",
		UpstreamModel: model, PublicModel: "cc-1/" + model,
		Body: []byte(body),
	}
}

// fastAdapter returns a fresh adapter whose retry sleeps are no-ops (the
// ladder still walks, just without wall-clock waits).
func fastAdapter(t *testing.T) (*commandCode, *[]time.Duration) {
	t.Helper()
	a := newCommandCode()
	var waits []time.Duration
	a.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return a, &waits
}

// --- catalog ---------------------------------------------------------------

func TestCCCatalogShape(t *testing.T) {
	if len(commandCodeCatalog) != 96 {
		t.Fatalf("catalog rows = %d, want 96", len(commandCodeCatalog))
	}
	if len(ccImageModels) != 74 {
		t.Fatalf("image models = %d, want 74", len(ccImageModels))
	}
	if len(ccReasoningCapability) != 94 {
		t.Fatalf("reasoning rows = %d, want 94", len(ccReasoningCapability))
	}
	ids := map[string]bool{}
	for _, e := range commandCodeCatalog {
		if e.id == "" || e.name == "" {
			t.Fatalf("catalog row missing id/name: %+v", e)
		}
		if ids[e.id] {
			t.Fatalf("duplicate catalog id %q", e.id)
		}
		ids[e.id] = true
	}
	if ccCompatVersion != "1.86.3" {
		t.Fatalf("ccCompatVersion = %q, want 1.86.3 (catalog build)", ccCompatVersion)
	}
}

func TestCCDiscoverModels(t *testing.T) {
	models, err := newCommandCode().DiscoverModels(context.Background(), nil, ccInst("", false))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 96 {
		t.Fatalf("models = %d, want 96", len(models))
	}
	byID := map[string]Model{}
	for _, m := range models {
		byID[m.ID] = m
	}
	if !byID["deepseek/deepseek-v4-pro"].Capabilities.Tools {
		t.Fatal("tools capability missing")
	}
	if !byID["deepseek/deepseek-v4-pro"].Capabilities.Thinking {
		t.Fatal("thinking capability missing on reasoning model")
	}
	if byID["deepseek/deepseek-v4-pro"].Capabilities.Vision {
		t.Fatal("vision reported on a text-only model")
	}
	if !byID["moonshotai/Kimi-K2.7-Code"].Capabilities.Vision {
		t.Fatal("vision missing on image-capable model")
	}
	if len(byID["deepseek/deepseek-v4-pro"].ThinkingLevels) != 2 {
		t.Fatalf("efforts = %v", byID["deepseek/deepseek-v4-pro"].ThinkingLevels)
	}
}

// --- driver surface --------------------------------------------------------

func TestCCMissingKey(t *testing.T) {
	a, _ := fastAdapter(t)
	in := ccInput("deepseek/deepseek-v4-pro", nil, "")
	in.Key = " "
	if _, err := a.Drive(context.Background(), &ccFakeUpstream{}, in); err == nil {
		t.Fatal("missing key accepted")
	} else if ee, ok := err.(*ExecError); !ok || ee.Code != "invalid_api_key" || ee.HTTPStatus != 401 {
		t.Fatalf("err = %v", err)
	}
	in2 := ccInput("m", nil, "")
	in2.Key = ""
	if err := a.DriveStream(context.Background(), &ccFakeUpstream{}, in2, newCCSink()); err == nil {
		t.Fatal("missing key accepted (stream)")
	}
}
