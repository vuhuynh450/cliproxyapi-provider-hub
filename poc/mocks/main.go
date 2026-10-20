// Command mock-upstream is a deterministic OpenAI-compatible upstream used by
// the provider-hub POC test harness. One binary serves both mock providers via
// flags (-name/-port/-keys/-models).
//
// Contract reference: poc/CONTRACT.md §5.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// chatRequest mirrors the subset of an OpenAI chat.completions request the POC
// exercises. Raw is kept so trigger fields unknown to this struct still work.
type chatRequest struct {
	Model         string          `json:"model"`
	Stream        bool            `json:"stream"`
	StreamOptions json.RawMessage `json:"stream_options"`
	Force429      bool            `json:"force429"`
	// Force429Key triggers a one-shot 429 only for the named raw key. Other
	// keys are unaffected — used by the cooldown acceptance test to prove
	// per-credential failover.
	Force429Key string `json:"force429_key"`
	KeyPrefix   string `json:"key_prefix"`
	// Tools/ToolChoice/Messages support the tool-calling pass-through
	// fixtures (Task 3 T11b/c).
	Tools      json.RawMessage `json:"tools"`
	ToolChoice json.RawMessage `json:"tool_choice"`
	Messages   []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// toolCallsFixture is the canned assistant tool-call the mock emits when a
// request carries a non-empty "tools" array (OpenAI-compat shape).
var toolCallsFixture = []map[string]any{{
	"id":   "call_mock_1",
	"type": "function",
	"function": map[string]any{
		"name":      "get_weather",
		"arguments": `{"location":"mockville"}`,
	},
}}

// debugEntry is one recorded upstream request. The masked credential is
// emitted twice: "auth_header_masked" (task spec) and "auth" (contract §5
// shorthand), both with the same value.
type debugEntry struct {
	TS     string `json:"ts"`
	Path   string `json:"path"`
	Auth   string `json:"auth_header_masked"`
	AuthV2 string `json:"auth"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type server struct {
	name   string
	keys   map[string]string // raw key -> masked label
	models map[string]bool   // allowed models (chat accepts these)
	// hidden lists models that are servable but NOT advertised by
	// /v1/models and /api/tags — used to give runtime-dropped credentials
	// a model the catalog does not publish (POC T7).
	hidden map[string]bool
	// caps holds per-model capability lists for /api/tags (defaults to
	// ["completion","tools"]); set via /__debug/add_model.
	caps    map[string][]string
	mu      sync.Mutex
	fired   map[string]bool // key -> 429 already consumed
	reqs    []debugEntry
	started time.Time
	// openStreams counts SSE handlers currently inside stream(); the
	// /__debug/open_streams endpoint reports it so tests can verify a
	// client disconnect actually closed the upstream connection.
	openStreams atomic.Int64
}

// listed returns the advertised model names (sorted for determinism).
func (s *server) listed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.models))
	for m := range s.models {
		if !s.hidden[m] {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// maskKey renders a credential as "<first 4 chars>***<last char>", e.g.
// "oc-key-1" -> "oc-k***1", "pb-key-1" -> "pb-k***1". Keys of 5 chars or
// fewer collapse to "***".
func maskKey(k string) string {
	if len(k) <= 5 {
		return "***"
	}
	return k[:4] + "***" + k[len(k)-1:]
}

func (s *server) record(path, authHeader string, status int, body []byte) {
	key := strings.TrimPrefix(strings.TrimSpace(authHeader), "Bearer ")
	masked := maskKey(key)
	s.mu.Lock()
	s.reqs = append(s.reqs, debugEntry{
		TS:     time.Now().UTC().Format(time.RFC3339Nano),
		Path:   path,
		Auth:   masked,
		AuthV2: masked,
		Status: status,
		Body:   string(body),
	})
	s.mu.Unlock()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) logf(format string, args ...any) {
	log.Printf("[%s] "+format, append([]any{s.name}, args...)...)
}

func (s *server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": s.name})
}

func (s *server) handleModels(w http.ResponseWriter, r *http.Request) {
	listed := s.listed()
	data := make([]map[string]any, 0, len(listed))
	for _, m := range listed {
		data = append(data, map[string]any{
			"id":       m,
			"object":   "model",
			"created":  s.started.Unix(),
			"owned_by": s.name,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// handleTags serves the Ollama-flavoured model list (contract §5).
func (s *server) handleTags(w http.ResponseWriter, r *http.Request) {
	listed := s.listed()
	s.mu.Lock()
	models := make([]map[string]any, 0, len(listed))
	for _, m := range listed {
		caps := s.caps[m]
		if caps == nil {
			caps = []string{"completion", "tools"}
		}
		models = append(models, map[string]any{
			"name":         m,
			"model":        m,
			"modified_at":  s.started.UTC().Format(time.RFC3339),
			"size":         0,
			"digest":       "abc-" + m,
			"details":      map[string]any{},
			"capabilities": caps,
		})
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// handleShow serves Ollama POST /api/show {"model":name}: model_info with
// a deterministic context_length plus thinking values and capabilities.
// Used by the ollamacloud adapter's enrich pass (T11e).
func (s *server) handleShow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	name := strings.TrimSpace(req.Model)
	s.mu.Lock()
	_, known := s.models[name]
	s.mu.Unlock()
	if name == "" || !known {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "model not found: " + name})
		return
	}
	ctxLen := 32768
	if name == "m5" {
		ctxLen = 131072 // distinct value so T11e can tell enrich ran
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"modelfile":    "# mock",
		"parameters":   "",
		"template":     "",
		"details":      map[string]any{},
		"capabilities": []string{"completion", "tools", "thinking", "vision"},
		"model_info": map[string]any{
			"mock.context_length":   ctxLen,
			"mock.embedding_length": 768,
		},
		"thinking": map[string]any{"values": []string{"low", "high"}, "default": "low"},
	})
}

// handleBalance serves Ollama GET /api/balance: a static credit snapshot
// for the T11f /status quota surface. The requesting key is required.
func (s *server) handleBalance(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	key := strings.TrimPrefix(strings.TrimSpace(auth), "Bearer ")
	if _, ok := s.keys[key]; !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid api key"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"included": map[string]any{
			"balance_usd":   9.75,
			"allowance_usd": 10.0,
			"period":        map[string]any{"from": "2026-10-01T00:00:00Z", "until": "2026-11-01T00:00:00Z"},
		},
		"purchased": map[string]any{"balance_usd": 0.0},
		"key":       maskKey(key),
	})
}

// debugKeyRequest is the /__debug/add_key payload: keys added at runtime
// so an instance can mint credentials the launcher did not pre-seed
// (run_poc.sh is immutable; T11's on-key-1 rides this endpoint).
type debugKeyRequest struct {
	Key string `json:"key"`
}

func (s *server) handleDebugAddKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req debugKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key required"})
		return
	}
	s.mu.Lock()
	s.keys[key] = maskKey(key)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"added": maskKey(key)})
}

// debugModelRequest is the /__debug/{add,remove}_model payload. add_model
// accepts optional upstream capabilities (defaults to completion+tools so
// discovery keeps the model chat-capable); hidden models are servable but
// not advertised.
type debugModelRequest struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Hidden       bool     `json:"hidden"`
}

func (s *server) handleDebugAddModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req debugModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
		return
	}
	s.mu.Lock()
	s.models[name] = true
	s.hidden[name] = req.Hidden
	if len(req.Capabilities) > 0 {
		s.caps[name] = req.Capabilities
	} else {
		delete(s.caps, name)
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"added": name, "hidden": req.Hidden})
}

func (s *server) handleDebugRemoveModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req debugModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
		return
	}
	s.mu.Lock()
	delete(s.models, name)
	delete(s.hidden, name)
	delete(s.caps, name)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"removed": name})
}

func (s *server) handleDebugRequests(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := make([]debugEntry, len(s.reqs))
	copy(out, s.reqs)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleDebugOpenStreams(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"open_streams": s.openStreams.Load()})
}

func (s *server) handleDebugReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	s.reqs = nil
	s.fired = map[string]bool{}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"reset": true})
}

// should429 fires at most once per key per reset (per-key counter, contract
// §5): the first triggering request from a key gets 429, later ones succeed.
func (s *server) should429(key string, trigger bool) bool {
	if !trigger {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fired[key] {
		return false
	}
	s.fired[key] = true
	return true
}

// wantsTools reports whether the request advertises a non-empty tools array.
func (req chatRequest) wantsTools() bool {
	var tools []any
	return json.Unmarshal(req.Tools, &tools) == nil && len(tools) > 0
}

// hasToolResult reports whether a role:"tool" message is present.
func (req chatRequest) hasToolResult() bool {
	for _, m := range req.Messages {
		if m.Role == "tool" {
			return true
		}
	}
	return false
}

// sendChunk writes one SSE data frame carrying a chat.completion.chunk.
func sendChunk(w http.ResponseWriter, flusher http.Flusher, model string, delta map[string]any) {
	chunk := map[string]any{
		"id":      "chatcmpl-x",
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index": 0,
			"delta": delta,
		}},
	}
	b, _ := json.Marshal(chunk)
	fmt.Fprintf(w, "data: %s\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
}

func (s *server) stream(w http.ResponseWriter, r *http.Request, req chatRequest, keyLabel string) {
	s.openStreams.Add(1)
	defer s.openStreams.Add(-1)
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	// Streaming failure fixtures (model-name triggers, like "m-429"):
	//   m-stream-err  -> one normal chunk, then data: {"error": ...}, close
	//   m-stream-hang -> headers + one chunk, then hold until disconnect
	//   m-stream-slow -> 20 chunks at 500ms each (client-abort fixture)
	switch req.Model {
	case "m-stream-err":
		sendChunk(w, flusher, req.Model, deltaFor(0, "PARTIAL_OK"))
		fmt.Fprint(w, `data: {"error":{"message":"upstream boom","type":"server_error"}}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-stream-hang":
		sendChunk(w, flusher, req.Model, deltaFor(0, "PARTIAL_OK"))
		<-r.Context().Done()
		return
	case "m-stream-slow":
		for i := 0; i < 20; i++ {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			sendChunk(w, flusher, req.Model, deltaFor(i, fmt.Sprintf("SLOW_%d", i)))
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	}

	parts := []string{
		"UPSTREAM=" + s.name + " ",
		"KEY=" + keyLabel + " ",
		"MARKER_OK",
	}
	if req.hasToolResult() {
		parts = append(parts, " TOOL_RESULT_SEEN")
	}
	for i, p := range parts {
		sendChunk(w, flusher, req.Model, deltaFor(i, p))
	}
	// Tool-calling fixture: a request carrying tools gets a tool_calls
	// delta chunk (OpenAI streaming shape).
	if req.wantsTools() {
		chunk := map[string]any{
			"id":      "chatcmpl-x",
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"tool_calls": toolCallsFixture},
				"finish_reason": "tool_calls",
			}},
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	if streamWantsUsage(req.StreamOptions) {
		usageChunk := map[string]any{
			"id":      "chatcmpl-x",
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []any{},
			"usage": map[string]any{
				"prompt_tokens":     3,
				"completion_tokens": len(parts),
				"total_tokens":      3 + len(parts),
			},
		}
		b, _ := json.Marshal(usageChunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func deltaFor(i int, content string) map[string]any {
	d := map[string]any{"content": content}
	if i == 0 {
		d["role"] = "assistant"
	}
	return d
}

func streamWantsUsage(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var opts struct {
		IncludeUsage bool `json:"include_usage"`
	}
	return json.Unmarshal(raw, &opts) == nil && opts.IncludeUsage
}

func (s *server) handleChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		// decode twice: once typed, once recorded raw
		chatRequest
	}
	raw := make([]byte, 0, 64<<10)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if err != nil {
			break
		}
	}
	_ = json.Unmarshal(raw, &body.chatRequest)

	auth := r.Header.Get("Authorization")
	key := strings.TrimPrefix(strings.TrimSpace(auth), "Bearer ")

	status := http.StatusOK
	defer func() { s.record(r.URL.Path, auth, status, raw) }()

	if _, ok := s.keys[key]; !ok {
		status = http.StatusUnauthorized
		writeJSON(w, status, map[string]string{"error": "invalid api key"})
		return
	}
	label := s.keys[key]

	// Special probe models are allowed implicitly even though they are not
	// in the configured models list: m-429 throttles the request, the
	// m-stream-* models drive the streaming failure fixtures.
	if !s.models[body.Model] && body.Model != "m-429" && !strings.HasPrefix(body.Model, "m-stream-") {
		status = http.StatusNotFound
		writeJSON(w, status, map[string]string{"error": "model not found: " + body.Model})
		return
	}

	// Trigger detection. Custom top-level fields may be stripped when the
	// caller translates the payload, so the reliable probe channels are the
	// model name and message-content markers, which always pass through:
	//   "__force429__"            -> throttle the key on this request
	//   "__force429_key__:<key>"  -> throttle only when <key> made the request
	trigger := body.Force429 ||
		strings.HasPrefix(body.KeyPrefix, "fail429") ||
		body.Model == "m-429" ||
		strings.Contains(string(raw), "__force429__") ||
		(body.Force429Key != "" && body.Force429Key == key) ||
		strings.Contains(string(raw), "__force429_key__:"+key)
	if s.should429(key, trigger) {
		status = http.StatusTooManyRequests
		w.Header().Set("Retry-After", "1")
		writeJSON(w, status, map[string]string{"error": "rate limited"})
		return
	}

	s.logf("chat model=%s key=%s stream=%v", body.Model, label, body.Stream)
	if body.Stream {
		s.stream(w, r, body.chatRequest, label)
		return
	}

	content := "UPSTREAM=" + s.name + " KEY=" + label + " MARKER_OK"
	finish := "stop"
	var messageToolCalls any
	if body.hasToolResult() {
		content += " TOOL_RESULT_SEEN"
	}
	if body.wantsTools() {
		// Tool-calling fixture: assistant responds with tool_calls.
		messageToolCalls = toolCallsFixture
		finish = "tool_calls"
	}
	message := map[string]any{
		"role":    "assistant",
		"content": content,
	}
	if messageToolCalls != nil {
		message["tool_calls"] = messageToolCalls
	}
	writeJSON(w, status, map[string]any{
		"id":      "chatcmpl-x",
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   body.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       message,
			"finish_reason": finish,
		}},
		"usage": map[string]any{
			"prompt_tokens":     3,
			"completion_tokens": 3,
			"total_tokens":      6,
		},
	})
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func main() {
	var (
		name      = flag.String("name", "mock-upstream", "instance name used in response markers")
		addr      = flag.String("addr", "", "listen address (overrides -port)")
		port      = flag.Int("port", 9901, "listen port when -addr is empty")
		keysCSV   = flag.String("keys", "oc-key-1", "comma-separated valid API keys")
		modelsCSV = flag.String("models", "m1", "comma-separated model IDs")
		hiddenCSV = flag.String("hidden-models", "", "comma-separated servable models NOT advertised by /v1/models + /api/tags")
	)
	flag.Parse()

	listen := *addr
	if listen == "" {
		listen = fmt.Sprintf("127.0.0.1:%d", *port)
	}

	s := &server{
		name:    *name,
		keys:    map[string]string{},
		models:  map[string]bool{},
		hidden:  map[string]bool{},
		caps:    map[string][]string{},
		fired:   map[string]bool{},
		started: time.Now(),
	}
	for _, k := range splitCSV(*keysCSV) {
		s.keys[k] = maskKey(k)
	}
	for _, m := range splitCSV(*modelsCSV) {
		s.models[m] = true
	}
	for _, m := range splitCSV(*hiddenCSV) {
		s.models[m] = true
		s.hidden[m] = true
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/v1/chat/completions", s.handleChat)
	mux.HandleFunc("/v1/models", s.handleModels)
	mux.HandleFunc("/api/tags", s.handleTags)
	mux.HandleFunc("/api/show", s.handleShow)
	mux.HandleFunc("/api/balance", s.handleBalance)
	mux.HandleFunc("/__debug/requests", s.handleDebugRequests)
	mux.HandleFunc("/__debug/reset", s.handleDebugReset)
	mux.HandleFunc("/__debug/add_model", s.handleDebugAddModel)
	mux.HandleFunc("/__debug/remove_model", s.handleDebugRemoveModel)
	mux.HandleFunc("/__debug/add_key", s.handleDebugAddKey)
	mux.HandleFunc("/__debug/open_streams", s.handleDebugOpenStreams)

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.Fatalf("[%s] listen %s: %v", *name, listen, err)
	}
	s.logf("listening on %s keys=%d models=%v", listen, len(s.keys), s.models)
	if err := http.Serve(ln, mux); err != nil {
		log.Fatalf("[%s] serve: %v", *name, err)
	}
}
