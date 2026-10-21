package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

func instFor(url string) *Instance {
	return &Instance{
		ID:      "inst",
		Adapter: config.AdapterOpenAICompat,
		BaseURL: url,
		Keys:    []string{"k1"},
	}
}

func TestOpenAICompatDiscover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer k1" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `{"object":"list","data":[
			{"id":"m2","object":"model"},
			{"id":"m1","object":"model"},
			{"id":"m1"},
			{"id":""}
		]}`)
	}))
	defer srv.Close()

	models, err := Lookup(config.AdapterOpenAICompat).DiscoverModels(
		context.Background(), upstream.NewDirect(nil), instFor(srv.URL))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 2 || models[0].ID != "m1" || models[1].ID != "m2" {
		t.Fatalf("models = %+v", models)
	}
}

func TestOllamaCloudDiscoverFiltersCapabilities(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			// Endpoint absent on this fixture -> /api/tags fallback.
			w.WriteHeader(http.StatusNotFound)
			return
		case "/api/tags":
		case "/api/show":
			// enrich is best-effort: 404 keeps the discovered model.
			w.WriteHeader(http.StatusNotFound)
			return
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			return
		}
		fmt.Fprint(w, `{"models":[
			{"name":"gemma4:31b","model":"gemma4:31b","digest":"abc",
			 "capabilities":["completion","thinking","tools","vision"]},
			{"name":"clef:27b","model":"clef:27b","capabilities":["decision","vision"]},
			{"name":"plain","model":"plain","capabilities":["completion"]},
			{"name":"vision-only","capabilities":["vision"]},
			{"name":"","model":"m-empty","capabilities":["completion"]},
			{"capabilities":["completion"]}
		]}`)
	}))
	defer srv.Close()

	models, err := Lookup(config.AdapterOllamaCloud).DiscoverModels(
		context.Background(), upstream.NewDirect(nil), instFor(srv.URL))
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	// clef (no completion), vision-only and the empty-named entries drop;
	// m-empty uses the model field when name is empty.
	if len(models) != 3 {
		t.Fatalf("models = %+v", models)
	}
	got := map[string]Model{}
	for _, m := range models {
		got[m.ID] = m
	}
	full, ok := got["gemma4:31b"]
	if !ok || !full.Capabilities.Tools || !full.Capabilities.Thinking || !full.Capabilities.Vision {
		t.Fatalf("gemma4 caps = %+v", full)
	}
	if p := got["plain"]; p.Capabilities.Tools || p.Capabilities.Thinking || p.Capabilities.Vision {
		t.Fatalf("plain caps = %+v", p)
	}
	if _, ok := got["clef:27b"]; ok {
		t.Fatal("decision-only model was not filtered")
	}
	if _, ok := got["m-empty"]; !ok {
		t.Fatal("model field fallback name missing")
	}
}

func TestDiscoverUpstreamErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	for _, adapter := range []string{config.AdapterOpenAICompat, config.AdapterOllamaCloud} {
		if _, err := Lookup(adapter).DiscoverModels(
			context.Background(), upstream.NewDirect(nil), instFor(srv.URL)); err == nil {
			t.Fatalf("%s: 500 not surfaced", adapter)
		}
	}
	if _, err := Lookup(config.AdapterOpenAICompat).DiscoverModels(
		context.Background(), nil, instFor("http://x")); err == nil {
		t.Fatal("nil transport accepted")
	}
	if got := Lookup("nope"); got != nil {
		t.Fatalf("unknown adapter lookup = %v", got)
	}
}

func TestAdaptersRegistered(t *testing.T) {
	got := Adapters()
	if len(got) != 3 {
		t.Fatalf("adapters = %v", got)
	}
	for _, name := range []string{config.AdapterOpenAICompat, config.AdapterOllamaCloud, config.AdapterCommandCode} {
		if Lookup(name) == nil {
			t.Fatalf("adapter %q not registered", name)
		}
	}
}
