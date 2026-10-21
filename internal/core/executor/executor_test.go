package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// fakeDeps implements Deps over a static config.
type fakeDeps struct {
	cfg       config.Config
	cfgErr    string
	signed    map[string]bool // "inst\x00key" -> sig accepted
	badSigFor map[string]bool
}

func (d *fakeDeps) Instance(id string) *config.Instance { return d.cfg.Instances[id] }
func (d *fakeDeps) ConfigError() string                 { return d.cfgErr }
func (d *fakeDeps) Classify(instance, key, sig string) auth.Trust {
	inst := d.cfg.Instances[instance]
	if inst == nil {
		return auth.TrustUnknownInstance
	}
	k := instance + "\x00" + key
	if sig != "" {
		if d.signed[k] {
			return auth.TrustSigned
		}
		return auth.TrustBadSig
	}
	if _, ok := inst.KeySet[key]; ok {
		return auth.TrustConfigured
	}
	for id, other := range d.cfg.Instances {
		if id == instance {
			continue
		}
		if _, ok := other.KeySet[key]; ok {
			return auth.TrustForeignKey
		}
	}
	return auth.TrustAdHoc
}

func mkInstance(id, base string, keys, models []string) *config.Instance {
	inst := &config.Instance{ID: id, Adapter: config.AdapterOpenAIChat, BaseURL: base, Keys: keys, Models: models, KeySet: map[string]struct{}{}}
	for _, k := range keys {
		inst.KeySet[k] = struct{}{}
	}
	return inst
}

func mkInstanceAdapter(id, adapter, base string, keys, models []string) *config.Instance {
	inst := mkInstance(id, base, keys, models)
	inst.Adapter = adapter
	return inst
}

func depsFor(base string) *fakeDeps {
	cfg := config.Config{Instances: map[string]*config.Instance{
		"ollama-cloud": mkInstance("ollama-cloud", base, []string{"oc-key-1", "oc-key-2"}, []string{"m1", "m2"}),
		"provider-b":   mkInstance("provider-b", base, []string{"pb-key-1"}, []string{"m1"}),
	}}
	return &fakeDeps{cfg: cfg, signed: map[string]bool{}}
}

func execReq(model, storage string) ExecRequest {
	return ExecRequest{
		AuthID:         "a1",
		Model:          model,
		Payload:        []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, model)),
		StorageJSON:    []byte(storage),
		AuthAttributes: map[string]string{"instance": "ollama-cloud"},
	}
}

func ocStorage(key string) string {
	return fmt.Sprintf(`{"type":"provider-hub","kind":"provider-hub","instance":"ollama-cloud","upstream_key":%q}`, key)
}

// fakeUpstream returns canned responses and records requests.
type fakeUpstream struct {
	mu       sync.Mutex
	requests []upstream.Request
	resp     upstream.Response
	err      error
	stream   *fakeStream
	// per-call funcs
	onDo func(req upstream.Request) (upstream.Response, error)
}

func (f *fakeUpstream) Do(_ context.Context, req upstream.Request) (upstream.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	if f.onDo != nil {
		return f.onDo(req)
	}
	return f.resp, f.err
}

func (f *fakeUpstream) DoStream(_ context.Context, req upstream.Request) (upstream.Stream, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	if f.stream != nil {
		return f.stream, nil
	}
	if f.onDo != nil {
		resp, err := f.onDo(req)
		if err != nil {
			return nil, err
		}
		return &fakeStream{status: resp.StatusCode, headers: http.Header(resp.Headers), chunks: [][]byte{resp.Body}, done: true}, nil
	}
	return &fakeStream{status: 200}, nil
}

func (f *fakeUpstream) last() upstream.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1]
}

type fakeStream struct {
	status  int
	headers http.Header
	chunks  [][]byte
	err     error
	idx     int
	done    bool
	closed  chan struct{}
	closeN  int
}

func (s *fakeStream) StatusCode() int { return s.status }

func (s *fakeStream) Headers() http.Header { return s.headers }

func (s *fakeStream) Read() ([]byte, error) {
	if s.idx >= len(s.chunks) {
		if s.err != nil {
			err := s.err
			s.err = nil
			return nil, err
		}
		return nil, io.EOF
	}
	c := s.chunks[s.idx]
	s.idx++
	return c, nil
}

func (s *fakeStream) Close() error {
	if s.closed == nil {
		return nil
	}
	s.closeN++
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	return nil
}

func newExecutor(d *fakeDeps, up upstream.Upstream) *Executor {
	return &Executor{Deps: d, Upstream: up}
}

// --- Prepare / routing ---------------------------------------------------

func TestPrepareStripsPrefixAndRewritesModel(t *testing.T) {
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{})
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	p, err := ex.Prepare(req, false)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if p.UpstreamModel != "m1" {
		t.Fatalf("UpstreamModel = %q", p.UpstreamModel)
	}
	if p.UpstreamKey != "oc-key-1" {
		t.Fatalf("UpstreamKey = %q", p.UpstreamKey)
	}
	var doc map[string]any
	if err := json.Unmarshal(p.Payload, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "m1" || doc["stream"] != true && doc["stream"] != false {
		t.Fatalf("payload = %v", doc)
	}
	if doc["stream"] != false {
		t.Fatalf("stream flag = %v", doc["stream"])
	}
}

func TestPrepareInstanceResolvedFromCredential(t *testing.T) {
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{})
	// attributes empty -> falls back to storage document.
	req := ExecRequest{
		AuthID: "a1", Model: "provider-b/m1",
		StorageJSON: []byte(`{"type":"provider-hub","instance":"provider-b","upstream_key":"pb-key-1"}`),
	}
	p, err := ex.Prepare(req, false)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if p.Inst.ID != "provider-b" || p.UpstreamModel != "m1" {
		t.Fatalf("resolved %+v", p)
	}
}

func TestPrepareModelInstanceMismatch(t *testing.T) {
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{})
	// credential bound to ollama-cloud, model claims provider-b.
	req := execReq("provider-b/m1", ocStorage("oc-key-1"))
	_, err := ex.Prepare(req, false)
	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("expected StatusError, got %v", err)
	}
	if se.Code != "model_instance_mismatch" || se.HTTPStatus != 400 {
		t.Fatalf("error = %+v", se)
	}
}

func TestPrepareRejects(t *testing.T) {
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{})
	cases := map[string]struct {
		req      ExecRequest
		wantCode string
	}{
		"no instance binding": {
			req:      ExecRequest{AuthID: "a", Model: "x/m", Payload: []byte(`{}`), StorageJSON: []byte(`{}`)},
			wantCode: "invalid_credential",
		},
		"unknown instance": {
			req: ExecRequest{AuthID: "a", Model: "x/m", Payload: []byte(`{}`),
				AuthAttributes: map[string]string{"instance": "ghost"},
				StorageJSON:    []byte(`{"type":"provider-hub","instance":"ghost","upstream_key":"k"}`)},
			wantCode: "unknown_instance",
		},
		"foreign key": {
			req: ExecRequest{AuthID: "a", Model: "ollama-cloud/m1", Payload: []byte(`{}`),
				StorageJSON:    []byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"pb-key-1"}`),
				AuthAttributes: map[string]string{"instance": "ollama-cloud"}},
			wantCode: "invalid_credential",
		},
	}
	for name, tc := range cases {
		_, err := ex.Prepare(tc.req, false)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != tc.wantCode {
			t.Fatalf("%s: got %v, want code %s", name, err, tc.wantCode)
		}
	}
}

func TestPrepareConfigRejected(t *testing.T) {
	d := depsFor("http://x")
	d.cfgErr = "invalid config YAML"
	ex := newExecutor(d, &fakeUpstream{})
	_, err := ex.Prepare(execReq("ollama-cloud/m1", ocStorage("oc-key-1")), false)
	var se *StatusError
	if !errors.As(err, &se) || se.HTTPStatus != 503 || se.Code != "upstream_unavailable" {
		t.Fatalf("got %v", err)
	}
}

// --- Execute + error mapping ---------------------------------------------

func TestExecuteSuccessRewritesModelBack(t *testing.T) {
	up := &fakeUpstream{resp: upstream.Response{
		StatusCode: 200,
		Body:       []byte(`{"model":"m1","choices":[{"message":{"content":"hi"}}]}`),
	}}
	ex := newExecutor(depsFor("http://x"), up)
	resp, err := ex.Execute(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Payload, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "ollama-cloud/m1" {
		t.Fatalf("model echoed as %v", doc["model"])
	}
	// Upstream saw the rewritten bare model + bearer key.
	sent := up.last()
	var sentDoc map[string]any
	_ = json.Unmarshal(sent.Body, &sentDoc)
	if sentDoc["model"] != "m1" {
		t.Fatalf("upstream model = %v", sentDoc["model"])
	}
	if auth := sent.Headers["Authorization"]; len(auth) != 1 || auth[0] != "Bearer oc-key-1" {
		t.Fatalf("auth header = %v", auth)
	}
	if sent.URL != "http://x/v1/chat/completions" {
		t.Fatalf("url = %s", sent.URL)
	}
	if resp.Headers.Get("Content-Type") != "application/json" {
		t.Fatalf("response content-type = %v", resp.Headers)
	}
}

func TestExecuteErrorMapping(t *testing.T) {
	cases := map[int]struct {
		code      string
		retryable bool
	}{
		400: {"invalid_request", false},
		401: {"invalid_api_key", false},
		403: {"invalid_api_key", false},
		404: {"model_not_found", false},
		429: {"quota_exceeded", true},
		500: {"upstream_error", true},
		503: {"upstream_unavailable", true},
	}
	for status, want := range cases {
		up := &fakeUpstream{resp: upstream.Response{
			StatusCode: status,
			Body:       []byte(`{"error":"bad things happened"}`),
		}}
		ex := newExecutor(depsFor("http://x"), up)
		_, err := ex.Execute(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")))
		var se *StatusError
		if !errors.As(err, &se) {
			t.Fatalf("%d: expected StatusError, got %v", status, err)
		}
		if se.Code != want.code || se.Retryable != want.retryable || se.HTTPStatus != status {
			t.Fatalf("%d: %+v, want code=%s retryable=%v", status, se, want.code, want.retryable)
		}
		if !strings.Contains(se.Message, "bad things happened") {
			t.Fatalf("%d: upstream error text not surfaced: %q", status, se.Message)
		}
	}
}

func TestExecuteErrorDoesNotLeakKey(t *testing.T) {
	key := "oc-key-1"
	up := &fakeUpstream{resp: upstream.Response{StatusCode: 500, Body: []byte(`{"error":{"message":"boom"}}`)}}
	ex := newExecutor(depsFor("http://x"), up)
	_, err := ex.Execute(context.Background(), execReq("ollama-cloud/m1", ocStorage(key)))
	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(se.Message, key) || strings.Contains(se.Code, key) {
		t.Fatalf("error leaks key: %+v", se)
	}
	if se.Message != "" && !strings.Contains(se.Message, "boom") {
		t.Fatalf("error object message not extracted: %q", se.Message)
	}
	// Transport error too: unreachable upstream must not leak the key.
	up2 := &fakeUpstream{err: errors.New("dial " + key)}
	ex2 := newExecutor(depsFor("http://x"), up2)
	_, err = ex2.Execute(context.Background(), execReq("ollama-cloud/m1", ocStorage(key)))
	var se2 *StatusError
	if !errors.As(err, &se2) || se2.Code != "upstream_unavailable" {
		t.Fatalf("transport error = %v", err)
	}
	if strings.Contains(se2.Message, key) {
		t.Fatalf("transport error leaks key: %q", se2.Message)
	}
}

func TestExecuteRetryAfterForwardedToMessage(t *testing.T) {
	up := &fakeUpstream{resp: upstream.Response{
		StatusCode: 429,
		Headers:    map[string][]string{"Retry-After": {"30"}},
		Body:       []byte(`{"error":"rate limited"}`),
	}}
	ex := newExecutor(depsFor("http://x"), up)
	_, err := ex.Execute(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")))
	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("expected StatusError, got %v", err)
	}
	if se.Code != "quota_exceeded" || !se.Retryable {
		t.Fatalf("err = %+v", se)
	}
	if !strings.Contains(se.Message, "retry-after: 30s") {
		t.Fatalf("Retry-After not surfaced in message: %q", se.Message)
	}
}

// --- Adapter request preparation (Task 3) ---------------------------------

func TestPrepareStripsUnsupportedForOllamaCloud(t *testing.T) {
	d := depsFor("http://x")
	d.cfg.Instances["ollama-native"] = mkInstanceAdapter("ollama-native", config.AdapterOllamaCloud, "http://x", []string{"on-key-1"}, []string{"m1"})
	ex := newExecutor(d, &fakeUpstream{})
	var warns []string
	ex.Warnf = func(_ string, format string, args ...any) { warns = append(warns, fmt.Sprintf(format, args...)) }

	req := ExecRequest{
		AuthID: "a1", Model: "ollama-native/m1",
		Payload:        []byte(`{"model":"ollama-native/m1","messages":[{"role":"user","content":"hi"}],"tool_choice":"auto","n":3}`),
		AuthAttributes: map[string]string{"instance": "ollama-native"},
		StorageJSON:    []byte(`{"type":"provider-hub","instance":"ollama-native","upstream_key":"on-key-1"}`),
	}
	p, err := ex.Prepare(req, false)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(p.Payload, &doc); err != nil {
		t.Fatal(err)
	}
	if _, has := doc["tool_choice"]; has {
		t.Fatal("tool_choice not stripped for ollamacloud")
	}
	if _, has := doc["n"]; has {
		t.Fatal("n not stripped for ollamacloud")
	}
	if len(p.Warnings) == 0 || len(warns) == 0 {
		t.Fatalf("warnings missing: prepared=%v logged=%v", p.Warnings, warns)
	}
}

func TestPrepareInjectsStreamUsage(t *testing.T) {
	// openai-compat adapter (depsFor uses AdapterOpenAIChat -> canonical
	// openai-compat via the registry? No: Lookup keys on the canonical
	// ID only — set it explicitly).
	d := depsFor("http://x")
	d.cfg.Instances["ollama-cloud"].Adapter = config.AdapterOpenAICompat
	ex := newExecutor(d, &fakeUpstream{})
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	p, err := ex.Prepare(req, true)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(p.Payload, &doc); err != nil {
		t.Fatal(err)
	}
	opts, _ := doc["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("stream_options.include_usage not injected: %v", doc)
	}
}

func TestPrepareToolCallsPassThrough(t *testing.T) {
	d := depsFor("http://x")
	d.cfg.Instances["ollama-native"] = mkInstanceAdapter("ollama-native", config.AdapterOllamaCloud, "http://x", []string{"on-key-1"}, []string{"m1"})
	ex := newExecutor(d, &fakeUpstream{})
	payload := `{"model":"ollama-native/m1","messages":[{"role":"tool","tool_call_id":"c1","content":"x"}],"tools":[{"type":"function","function":{"name":"f"}}]}`
	req := ExecRequest{
		AuthID: "a1", Model: "ollama-native/m1",
		Payload:        []byte(payload),
		AuthAttributes: map[string]string{"instance": "ollama-native"},
		StorageJSON:    []byte(`{"type":"provider-hub","instance":"ollama-native","upstream_key":"on-key-1"}`),
	}
	p, err := ex.Prepare(req, false)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(p.Payload, &doc); err != nil {
		t.Fatal(err)
	}
	if _, has := doc["tools"]; !has {
		t.Fatal("tools dropped")
	}
	msgs, _ := doc["messages"].([]any)
	tool, _ := msgs[0].(map[string]any)
	if tool["role"] != "tool" || tool["tool_call_id"] != "c1" {
		t.Fatalf("tool message mangled: %v", msgs[0])
	}
}

// --- Streaming ------------------------------------------------------------

type captureSink struct {
	mu       sync.Mutex
	emitted  []string
	closed   chan string
	emitErr  error
	emitCall int
	failAt   int // emit call index (1-based) that fails; 0 = never
}

func newCaptureSink() *captureSink {
	return &captureSink{closed: make(chan string, 1)}
}

func (s *captureSink) Emit(_ string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emitCall++
	if s.failAt != 0 && s.emitCall >= s.failAt {
		return errors.New("downstream gone")
	}
	s.emitted = append(s.emitted, string(payload))
	return nil
}

func (s *captureSink) Close(_, message string) {
	select {
	case s.closed <- message:
	default:
	}
}

func (s *captureSink) waitClose(t *testing.T) string {
	t.Helper()
	select {
	case msg := <-s.closed:
		return msg
	case <-time.After(3 * time.Second):
		t.Fatal("stream never closed")
		return ""
	}
}

func sseBody(chunks ...string) []byte {
	var b strings.Builder
	for _, c := range chunks {
		fmt.Fprintf(&b, "data: %s\n\n", c)
	}
	b.WriteString("data: [DONE]\n\n")
	return []byte(b.String())
}

func TestStreamBareJSONForChatCompletions(t *testing.T) {
	st := &fakeStream{status: 200, chunks: [][]byte{sseBody(`{"a":1}`, `{"b":2}`)}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	req.Metadata = map[string]any{RequestPathMetadataKey: "/v1/chat/completions"}
	h, err := ex.ExecuteStream(context.Background(), req, "s1", sink)
	if err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	if h.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("headers = %v", h)
	}
	sink.waitClose(t)
	got := sink.emitted
	// Bare JSON frames — host adds "data: " for the openai path.
	for _, g := range got {
		if strings.HasPrefix(g, "data:") {
			t.Fatalf("openai path emitted prefixed frame: %q", g)
		}
	}
	if len(got) != 3 || got[0] != `{"a":1}` || got[2] != `[DONE]` {
		t.Fatalf("emitted = %v", got)
	}
}

func TestStreamSSEPrefixForOtherPaths(t *testing.T) {
	// Non-openai client paths go through translators expecting framed SSE;
	// a missing request_path keeps the POC default (bare JSON, openai path).
	for _, path := range []string{"/v1/messages", "/v1/responses"} {
		st := &fakeStream{status: 200, chunks: [][]byte{sseBody(`{"a":1}`)}}
		ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
		sink := newCaptureSink()
		req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
		if path != "" {
			req.Metadata = map[string]any{RequestPathMetadataKey: path}
		}
		if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		sink.waitClose(t)
		if len(sink.emitted) == 0 || !strings.HasPrefix(sink.emitted[0], "data: ") {
			t.Fatalf("%s: expected data: prefix, got %v", path, sink.emitted)
		}
	}
	// Missing request_path -> bare JSON (openai default).
	st := &fakeStream{status: 200, chunks: [][]byte{sseBody(`{"a":1}`)}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	if _, err := ex.ExecuteStream(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")), "s1", sink); err != nil {
		t.Fatalf("no-path: %v", err)
	}
	sink.waitClose(t)
	if len(sink.emitted) == 0 || strings.HasPrefix(sink.emitted[0], "data:") {
		t.Fatalf("no request_path: expected bare JSON, got %v", sink.emitted)
	}
}

func TestStreamEmitFailureClosesUpstream(t *testing.T) {
	st := &fakeStream{status: 200, closed: make(chan struct{}), chunks: [][]byte{
		sseBody(`{"a":1}`),
		sseBody(`{"b":2}`),
		sseBody(`{"c":3}`),
	}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	sink.failAt = 1 // first emit fails -> upstream must be closed
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	select {
	case <-st.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream stream not closed after emit failure")
	}
}

func TestStreamNon2xxMapsError(t *testing.T) {
	st := &fakeStream{status: 429, chunks: [][]byte{[]byte(`{"error":"slow down"}`)}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	_, err := ex.ExecuteStream(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")), "s1", sink)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != "quota_exceeded" || se.HTTPStatus != 429 {
		t.Fatalf("got %v", err)
	}
}

// TestStreamRetryAfterForwardedToMessage: a failed stream open now carries
// its response headers — the Retry-After the upstream named must reach the
// surfaced error exactly like the non-stream path.
func TestStreamRetryAfterForwardedToMessage(t *testing.T) {
	st := &fakeStream{status: 429,
		headers: http.Header{"Retry-After": {"30"}},
		chunks:  [][]byte{[]byte(`{"error":"rate limited"}`)}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	_, err := ex.ExecuteStream(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")), "s1", sink)
	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("expected StatusError, got %v", err)
	}
	if se.Code != "quota_exceeded" || !se.Retryable {
		t.Fatalf("err = %+v", se)
	}
	if !strings.Contains(se.Message, "retry-after: 30s") {
		t.Fatalf("stream Retry-After not surfaced in message: %q", se.Message)
	}
}

func TestStreamRequiresStreamID(t *testing.T) {
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{})
	_, err := ex.ExecuteStream(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")), "  ", newCaptureSink())
	if err == nil {
		t.Fatal("empty stream_id accepted")
	}
}

func TestStreamChunkModelRewrite(t *testing.T) {
	// Upstream chunks carry the bare upstream model ("m1"); clients must
	// see the public id ("ollama-cloud/m1") on every JSON frame.
	st := &fakeStream{status: 200, chunks: [][]byte{sseBody(
		`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{"content":"a"}}]}`,
		`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{}}],"usage":{"total_tokens":3}}`,
	)}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	req.Metadata = map[string]any{RequestPathMetadataKey: "/v1/chat/completions"}
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	if msg := sink.waitClose(t); msg != "" {
		t.Fatalf("stream closed with error %q", msg)
	}
	if len(sink.emitted) != 3 {
		t.Fatalf("emitted = %v", sink.emitted)
	}
	for i, want := range []string{`"model":"ollama-cloud/m1"`, `"model":"ollama-cloud/m1"`, `[DONE]`} {
		if !strings.Contains(sink.emitted[i], want) {
			t.Fatalf("chunk %d = %q, want %q", i, sink.emitted[i], want)
		}
	}
	if strings.Contains(sink.emitted[0], `"model":"m1"`) {
		t.Fatalf("upstream model id leaked: %q", sink.emitted[0])
	}
}

func TestRewriteChunkModelTable(t *testing.T) {
	var warns []string
	warnf := func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }
	cases := []struct{ name, in, public, wantSub string }{
		{"done passthrough", `[DONE]`, "inst/m", `[DONE]`},
		{"choices rewritten", `{"model":"m","choices":[{}]}`, "inst/m", `"model":"inst/m"`},
		{"usage-only rewritten", `{"choices":[],"usage":{"t":1}}`, "inst/m", `"model":"inst/m"`},
		{"error verbatim", `{"error":{"message":"boom"}}`, "inst/m", `"error"`},
		{"plain json passthrough", `{"foo":1}`, "inst/m", `"foo":1`},
		{"invalid passthrough", `not json`, "inst/m", `not json`},
	}
	for _, c := range cases {
		got := string(rewriteChunkModel(c.in, c.public, warnf))
		if !strings.Contains(got, c.wantSub) {
			t.Errorf("%s: got %q want substring %q", c.name, got, c.wantSub)
		}
	}
	if len(warns) != 1 {
		t.Errorf("warnf calls = %d, want 1 (invalid JSON only)", len(warns))
	}
	if got := string(rewriteChunkModel(`{"model":"m","choices":[{}]}`, "inst/m", warnf)); strings.Contains(got, `"model":"m"`) {
		t.Errorf("upstream model leaked: %s", got)
	}
}

func TestStreamUpstreamErrorDocument(t *testing.T) {
	// Mid-stream upstream error: N good chunks then {"error":...} then EOF.
	// The client must receive the error document verbatim and the stream
	// must close with an error — never a silent success close.
	body := []byte("data: {\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n" +
		"data: {\"error\":{\"message\":\"upstream boom\",\"type\":\"server_error\"}}\n\n")
	st := &fakeStream{status: 200, chunks: [][]byte{body}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	msg := sink.waitClose(t)
	if msg == "" || !strings.Contains(msg, "upstream boom") {
		t.Fatalf("close message = %q, want upstream error", msg)
	}
	if len(sink.emitted) != 2 {
		t.Fatalf("emitted = %v", sink.emitted)
	}
	if !strings.Contains(sink.emitted[1], `"error"`) || !strings.Contains(sink.emitted[1], "upstream boom") {
		t.Fatalf("error doc not forwarded verbatim: %q", sink.emitted[1])
	}
}

func TestStreamTransportErrorEmitsChunk(t *testing.T) {
	// The upstream stream dies mid-body (transport error, not an error
	// document): the client gets a synthesized error chunk plus an error
	// close, not a bare silent close.
	st := &fakeStream{status: 200, chunks: [][]byte{
		[]byte("data: {\"model\":\"m1\",\"choices\":[{}]}\n\n"),
	}, err: errors.New("connection reset")}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	msg := sink.waitClose(t)
	if msg == "" {
		t.Fatal("transport error closed silently")
	}
	last := sink.emitted[len(sink.emitted)-1]
	if !strings.Contains(last, `"error"`) || !strings.Contains(last, "connection reset") {
		t.Fatalf("no synthesized error chunk: %v", sink.emitted)
	}
}

func TestStreamTruncatedEOFIsError(t *testing.T) {
	// Upstream dies mid-frame at EOF: the unterminated fragment is
	// delivered verbatim, then a synthesized error doc, and the close is
	// an error — never a clean [DONE]-less success.
	st := &fakeStream{status: 200, chunks: [][]byte{
		[]byte("data: {\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n"),
		[]byte("data: {\"cho"),
	}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	msg := sink.waitClose(t)
	if msg == "" {
		t.Fatal("truncated stream closed cleanly")
	}
	if len(sink.emitted) < 3 {
		t.Fatalf("emitted = %v", sink.emitted)
	}
	if got := sink.emitted[1]; got != `{"cho` {
		t.Fatalf("fragment not delivered verbatim: %q", got)
	}
	last := sink.emitted[len(sink.emitted)-1]
	if !strings.Contains(last, `"error"`) {
		t.Fatalf("no error frame after truncation: %v", sink.emitted)
	}
}

func TestStreamUnterminatedDoneStillClean(t *testing.T) {
	// Some upstreams end the stream exactly at "data: [DONE]" without the
	// blank-line terminator: that is a complete frame, not truncation.
	st := &fakeStream{status: 200, chunks: [][]byte{
		[]byte("data: {\"model\":\"m1\",\"choices\":[{}]}\n\ndata: [DONE]"),
	}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	if msg := sink.waitClose(t); msg != "" {
		t.Fatalf("unterminated [DONE] closed with error %q", msg)
	}
	if len(sink.emitted) != 2 || sink.emitted[1] != "[DONE]" {
		t.Fatalf("emitted = %v", sink.emitted)
	}
}

func TestStreamMalformedFrameIsError(t *testing.T) {
	// A data frame that is neither [DONE] nor parseable JSON: verbatim
	// delivery, then error frame + error close (not a silent close).
	st := &fakeStream{status: 200, chunks: [][]byte{
		[]byte("data: {\"model\":\"m1\",\"choices\":[{}]}\n\ndata: {broken json\n\ndata: [DONE]\n\n"),
	}}
	ex := newExecutor(depsFor("http://x"), &fakeUpstream{stream: st})
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	msg := sink.waitClose(t)
	if msg == "" {
		t.Fatal("malformed frame closed cleanly")
	}
	found := 0
	for _, e := range sink.emitted {
		if strings.Contains(e, "broken json") {
			found++
		}
	}
	if found == 0 {
		t.Fatalf("malformed frame not delivered: %v", sink.emitted)
	}
	last := sink.emitted[len(sink.emitted)-1]
	if !strings.Contains(last, `"error"`) || strings.Contains(last, "[DONE]") {
		t.Fatalf("no terminal error frame: %v", sink.emitted)
	}
}

func TestExecuteEmptyUpstreamBody(t *testing.T) {
	// A 2xx with an empty body must not reach the client as a fake
	// success — it is a contract violation on the upstream.
	up := &fakeUpstream{resp: upstream.Response{StatusCode: 200, Body: []byte("  \n ")}}
	ex := newExecutor(depsFor("http://x"), up)
	_, err := ex.Execute(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")))
	var se *StatusError
	if !errors.As(err, &se) || se.HTTPStatus != http.StatusBadGateway || se.Code != "upstream_error" {
		t.Fatalf("err = %v, want 502 upstream_error", err)
	}
}

func TestNeedsSSEPrefixTable(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/v1/chat/completions", false},
		{"/v1/chat/completions/", false},
		{"/v1/completions", false},
		{"/v1/responses", true},
		{"/v1/responses/compact", true},
		{"/v1/messages", true},
		{"", false}, // absent metadata -> openai default (bare JSON)
	}
	for _, c := range cases {
		req := ExecRequest{}
		if c.path != "" {
			req.Metadata = map[string]any{RequestPathMetadataKey: c.path}
		}
		if got := NeedsSSEPrefix(req); got != c.want {
			t.Errorf("path %q: got %v want %v", c.path, got, c.want)
		}
	}
}

// --- Direct transport smoke (httptest) ------------------------------------

func TestDirectUpstreamEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer oc-key-1" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		var doc map[string]any
		_ = json.Unmarshal(body, &doc)
		if doc["model"] != "m1" {
			t.Errorf("model = %v", doc["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"model":"m1","choices":[{"message":{"content":"UPSTREAM=x"}}]}`)
	}))
	defer srv.Close()

	ex := newExecutor(depsFor(srv.URL), upstream.NewDirect(nil))
	resp, err := ex.Execute(context.Background(), execReq("ollama-cloud/m1", ocStorage("oc-key-1")))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(string(resp.Payload), "UPSTREAM=x") {
		t.Fatalf("payload = %s", resp.Payload)
	}
}

func TestDirectUpstreamStreamEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, c := range []string{`{"a":1}`, `{"b":2}`} {
			fmt.Fprintf(w, "data: %s\n\n", c)
			if fl != nil {
				fl.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	ex := newExecutor(depsFor(srv.URL), upstream.NewDirect(nil))
	sink := newCaptureSink()
	req := execReq("ollama-cloud/m1", ocStorage("oc-key-1"))
	req.Metadata = map[string]any{RequestPathMetadataKey: "/v1/chat/completions"}
	if _, err := ex.ExecuteStream(context.Background(), req, "s1", sink); err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	sink.waitClose(t)
	if len(sink.emitted) != 3 {
		t.Fatalf("emitted = %v", sink.emitted)
	}
}

// --- HostHTTP over a scripted caller (wire shape) --------------------------

func TestHostHTTPWireShapes(t *testing.T) {
	var calls []struct {
		method  string
		payload map[string]any
	}
	caller := func(method string, payload any) (json.RawMessage, error) {
		raw, _ := json.Marshal(payload)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		calls = append(calls, struct {
			method  string
			payload map[string]any
		}{method, m})
		switch method {
		case "host.http.operation_open":
			return json.RawMessage(`{"operation_id":"7"}`), nil
		case "host.http.do":
			return json.RawMessage(`{"StatusCode":200,"Headers":{"X":["y"]},"Body":"aGk="}`), nil
		case "host.http.do_stream":
			return json.RawMessage(`{"status_code":200,"stream_id":"s9"}`), nil
		case "host.http.stream_read":
			return json.RawMessage(`{"payload":"Y2h1bms=","done":false}`), nil
		case "host.http.stream_close", "host.http.cancel":
			return json.RawMessage(`{}`), nil
		}
		return nil, fmt.Errorf("unexpected %s", method)
	}
	h := upstream.NewHostHTTP(caller)
	req := upstream.Request{Method: "POST", URL: "http://x", Headers: map[string][]string{"A": {"b"}}, Body: []byte("body"), HostCallbackID: "cb1"}

	// A cancellable ctx enables the operation_open/cancel path.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := h.Do(ctx, req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.StatusCode != 200 || string(resp.Body) != "hi" || resp.Headers["X"][0] != "y" {
		t.Fatalf("resp = %+v", resp)
	}
	// operation_open carried host_callback_id; do carried operation_id.
	if calls[0].method != "host.http.operation_open" || calls[0].payload["host_callback_id"] != "cb1" {
		t.Fatalf("first call = %+v", calls[0])
	}
	var doCall map[string]any
	for _, c := range calls {
		if c.method == "host.http.do" {
			doCall = c.payload
		}
	}
	if doCall == nil || doCall["operation_id"] != "7" || doCall["host_callback_id"] != "cb1" || doCall["method"] != "POST" || doCall["url"] != "http://x" {
		t.Fatalf("do payload = %v", doCall)
	}

	// A non-cancellable ctx (Background) skips operation_open entirely.
	calls = nil
	if _, err := h.Do(context.Background(), req); err != nil {
		t.Fatalf("Do bg: %v", err)
	}
	if len(calls) != 1 || calls[0].method != "host.http.do" {
		t.Fatalf("background ctx should call do directly: %+v", calls)
	}

	// Streaming path.
	calls = nil
	stream, err := h.DoStream(context.Background(), req)
	if err != nil {
		t.Fatalf("DoStream: %v", err)
	}
	if stream.StatusCode() != 200 {
		t.Fatalf("stream status = %d", stream.StatusCode())
	}
	data, err := stream.Read()
	if err != nil || string(data) != "chunk" {
		t.Fatalf("read = %q, %v", data, err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	methods := map[string]bool{}
	var readReq, closeReq map[string]any
	for _, c := range calls {
		methods[c.method] = true
		if c.method == "host.http.stream_read" {
			readReq = c.payload
		}
		if c.method == "host.http.stream_close" {
			closeReq = c.payload
		}
	}
	for _, m := range []string{"host.http.do_stream", "host.http.stream_read", "host.http.stream_close"} {
		if !methods[m] {
			t.Fatalf("missing call %s in %v", m, methods)
		}
	}
	if readReq["stream_id"] != "s9" || closeReq["stream_id"] != "s9" {
		t.Fatalf("stream ids: %v %v", readReq, closeReq)
	}
}
