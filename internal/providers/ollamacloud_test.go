package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

func cloudInst(url string) *Instance {
	return &Instance{
		ID:      "ollama-native",
		Adapter: config.AdapterOllamaCloud,
		BaseURL: url,
		Keys:    []string{"on-key-1"},
	}
}

// resetOllamaCloud clears the shared adapter's caches so tests that count
// upstream calls stay valid under `go test -count=N` (the enrich cache is
// keyed by model digest, not by base URL, so it would otherwise survive
// repetitions).
func resetOllamaCloud(t *testing.T) {
	t.Helper()
	a, ok := Lookup(config.AdapterOllamaCloud).(*ollamaCloud)
	if !ok {
		t.Fatalf("ollamacloud adapter type = %T", Lookup(config.AdapterOllamaCloud))
	}
	a.mu.Lock()
	a.showCache = map[string]showInfo{}
	a.showCalls = 0
	a.balance = map[string]balanceEntry{}
	a.mu.Unlock()
}

func TestOllamaCloudDefaultBaseURL(t *testing.T) {
	inst := &Instance{ID: "x", Adapter: config.AdapterOllamaCloud}
	if got := BaseURL(inst); got != "https://ollama.com" {
		t.Fatalf("BaseURL = %q", got)
	}
	inst.BaseURL = "http://127.0.0.1:9901"
	if got := BaseURL(inst); got != inst.BaseURL {
		t.Fatalf("BaseURL override = %q", got)
	}
}

func TestOllamaCloudEnrichFromShow(t *testing.T) {
	resetOllamaCloud(t)
	var showCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprint(w, `{"models":[
				{"name":"deep","model":"deep","digest":"d1","capabilities":["completion"]},
				{"name":"plain","model":"plain","digest":"d2","capabilities":["completion","tools"]}
			]}`)
		case "/api/show":
			atomic.AddInt32(&showCalls, 1)
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Model == "deep" {
				fmt.Fprint(w, `{"model_info":{"arch.context_length":131072,"arch.embedding_length":8},
					"capabilities":["completion","thinking"],"thinking":{"values":["low","medium","high"],"default":"medium"}}`)
				return
			}
			fmt.Fprint(w, `{"model_info":{"arch.context_length":32768}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	adapter := Lookup(config.AdapterOllamaCloud)
	models, err := adapter.DiscoverModels(context.Background(), upstream.NewDirect(nil), cloudInst(srv.URL))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	got := map[string]Model{}
	for _, m := range models {
		got[m.ID] = m
	}
	deep := got["deep"]
	if deep.ContextLength != 131072 {
		t.Fatalf("deep ContextLength = %d", deep.ContextLength)
	}
	if len(deep.ThinkingLevels) != 3 || deep.ThinkingLevels[1] != "medium" {
		t.Fatalf("deep ThinkingLevels = %v", deep.ThinkingLevels)
	}
	if !deep.Capabilities.Thinking {
		t.Fatal("deep thinking capability not merged from /api/show")
	}
	if got["plain"].ContextLength != 32768 || got["plain"].Capabilities.Thinking {
		t.Fatalf("plain = %+v", got["plain"])
	}
	if showCalls != 2 {
		t.Fatalf("show calls = %d", showCalls)
	}

	// Second pass: cache hit — no new /api/show calls for same digest.
	if _, err := adapter.DiscoverModels(context.Background(), upstream.NewDirect(nil), cloudInst(srv.URL)); err != nil {
		t.Fatalf("DiscoverModels #2: %v", err)
	}
	if showCalls != 2 {
		t.Fatalf("enrich not cached: show calls = %d", showCalls)
	}
}

func TestOllamaCloudEnrichFailureKeepsModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"models":[{"name":"m","model":"m","digest":"d","capabilities":["completion","vision"]}]}`)
	}))
	defer srv.Close()
	models, err := Lookup(config.AdapterOllamaCloud).DiscoverModels(
		context.Background(), upstream.NewDirect(nil), cloudInst(srv.URL))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 1 || models[0].ID != "m" || models[0].ContextLength != 0 {
		t.Fatalf("models = %+v", models)
	}
}

func TestPrepareChatRequestOllamaStrips(t *testing.T) {
	adapter, ok := Lookup(config.AdapterOllamaCloud).(RequestPreparer)
	if !ok {
		t.Fatal("ollamacloud does not implement RequestPreparer")
	}
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],
		"tool_choice":"auto","n":2,"logit_bias":{"1":0.5},"user":"u1","logprobs":true,"stream":false}`)
	out, warnings := adapter.PrepareChatRequest(body, false)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("out JSON: %v", err)
	}
	for _, f := range []string{"tool_choice", "n", "logit_bias", "user", "logprobs"} {
		if _, has := doc[f]; has {
			t.Fatalf("field %s not stripped (warnings=%v)", f, warnings)
		}
	}
	if len(warnings) != 5 {
		t.Fatalf("warnings = %v", warnings)
	}
	if _, has := doc["stream_options"]; has {
		t.Fatal("stream_options injected on non-stream request")
	}
}

func TestPrepareChatRequestImageURLWarn(t *testing.T) {
	adapter := Lookup(config.AdapterOllamaCloud).(RequestPreparer)
	body := []byte(`{"model":"m","messages":[{"role":"user","content":[
		{"type":"text","text":"look"},
		{"type":"image_url","image_url":{"url":"https://example.com/x.png"}}
	]}]}`)
	out, warnings := adapter.PrepareChatRequest(body, false)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if len(warnings) == 0 {
		t.Fatal("remote image URL produced no warning")
	}
	// base64 data URIs must NOT warn.
	body64 := []byte(`{"model":"m","messages":[{"role":"user","content":[
		{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}
	]}]}`)
	_, warnings = adapter.PrepareChatRequest(body64, false)
	if len(warnings) != 0 {
		t.Fatalf("base64 image warned: %v", warnings)
	}
}

func TestPrepareChatRequestStreamUsageInjection(t *testing.T) {
	for _, name := range []string{config.AdapterOllamaCloud, config.AdapterOpenAICompat} {
		adapter, ok := Lookup(name).(RequestPreparer)
		if !ok {
			t.Fatalf("%s: not a RequestPreparer", name)
		}
		// stream + no stream_options -> injected.
		out, _ := adapter.PrepareChatRequest([]byte(`{"model":"m","stream":true}`), true)
		doc := map[string]any{}
		_ = json.Unmarshal(out, &doc)
		opts, _ := doc["stream_options"].(map[string]any)
		if opts["include_usage"] != true {
			t.Fatalf("%s: include_usage not injected: %v", name, doc)
		}
		// existing stream_options untouched (respect client value).
		out, _ = adapter.PrepareChatRequest([]byte(`{"model":"m","stream":true,"stream_options":{"include_usage":false}}`), true)
		doc = map[string]any{}
		_ = json.Unmarshal(out, &doc)
		if doc["stream_options"].(map[string]any)["include_usage"] != false {
			t.Fatalf("%s: client stream_options overridden: %v", name, doc)
		}
		// non-stream -> nothing.
		out, _ = adapter.PrepareChatRequest([]byte(`{"model":"m"}`), false)
		doc = map[string]any{}
		_ = json.Unmarshal(out, &doc)
		if _, has := doc["stream_options"]; has {
			t.Fatalf("%s: stream_options on non-stream", name)
		}
	}
}

func TestOllamaCloudBalance(t *testing.T) {
	resetOllamaCloud(t)
	var balanceCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/balance":
			atomic.AddInt32(&balanceCalls, 1)
			if r.Header.Get("Authorization") != "Bearer on-key-1" {
				t.Errorf("balance auth = %q", r.Header.Get("Authorization"))
			}
			fmt.Fprint(w, `{"included":{"balance_usd":9.75,"allowance_usd":10,"period":{"from":"a","until":"b"}},"purchased":{"balance_usd":0}}`)
		case "/api/tags":
			fmt.Fprint(w, `{"models":[]}`)
		default:
			t.Errorf("path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	bal, ok := Lookup(config.AdapterOllamaCloud).(Balancer)
	if !ok {
		t.Fatal("ollamacloud does not implement Balancer")
	}
	inst := cloudInst(srv.URL)
	raw, err := bal.Balance(context.Background(), upstream.NewDirect(nil), inst, "on-key-1")
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["included"].(map[string]any)["balance_usd"] != 9.75 {
		t.Fatalf("balance = %v", doc)
	}
	// TTL cache: second call must not hit upstream.
	if _, err := bal.Balance(context.Background(), upstream.NewDirect(nil), inst, "on-key-1"); err != nil {
		t.Fatalf("Balance #2: %v", err)
	}
	if balanceCalls != 1 {
		t.Fatalf("balance calls = %d (cache miss)", balanceCalls)
	}
	// openai-compat must NOT implement Balancer.
	if _, ok := Lookup(config.AdapterOpenAICompat).(Balancer); ok {
		t.Fatal("openai-compat unexpectedly implements Balancer")
	}
}
