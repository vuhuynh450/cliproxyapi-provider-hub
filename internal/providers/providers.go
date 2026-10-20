// Package providers holds the upstream adapter registry. Each adapter
// knows how to discover the model list of one instance through the
// upstream.Upstream transport (production: host.http.* callbacks).
package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// Instance is one configured upstream (alias of the config type so adapter
// signatures stay short).
type Instance = config.Instance

// Capabilities describes what a discovered model can do, mapped from
// upstream-specific capability names.
type Capabilities struct {
	Tools    bool
	Thinking bool
	Vision   bool
}

// Model is one discovered upstream model (upstream name, not the public
// <instance>/<name> ID).
type Model struct {
	ID           string
	DisplayName  string
	Capabilities Capabilities
	// Raw carries the adapter-specific discovery record for callers that
	// want extra metadata (digest, sizes, owner...). Optional.
	Raw json.RawMessage
}

// Adapter discovers upstream models for one adapter family.
type Adapter interface {
	// DiscoverModels lists the models the instance currently serves.
	// Upstream errors are returned so the caller can keep last-known-good.
	DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error)
}

// discoveryTimeout bounds one catalog fetch; discovery is a background
// poll, never on the request path.
const discoveryTimeout = 30 * time.Second

// registry maps canonical adapter IDs to implementations. Registration is
// package-static (adapters ship inside the .so; config-only providers use
// openai-compat).
var registry = map[string]Adapter{
	config.AdapterOpenAICompat: openAICompat{},
	config.AdapterOllamaCloud:  ollamaCloud{},
}

// Lookup returns the adapter for a canonical adapter ID (see
// config.NormalizeAdapter).
func Lookup(adapter string) Adapter {
	return registry[adapter]
}

// Adapters lists the canonical registered adapter IDs (sorted, for status
// output/tests).
func Adapters() []string {
	out := make([]string, 0, len(registry))
	for id := range registry {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// get performs one discovery GET through the transport, with optional
// Bearer auth taken from the instance's first configured key (upstream
// discovery endpoints accept or require it).
func get(ctx context.Context, up upstream.Upstream, inst *Instance, path string) (upstream.Response, error) {
	if up == nil {
		return upstream.Response{}, fmt.Errorf("no upstream transport configured")
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(callCtx, discoveryTimeout)
	defer cancel()
	req := upstream.Request{Method: http.MethodGet, URL: inst.BaseURL + path}
	if len(inst.Keys) > 0 && inst.Keys[0] != "" {
		req.Headers = map[string][]string{"Authorization": {"Bearer " + inst.Keys[0]}}
	}
	resp, err := up.Do(callCtx, req)
	if err != nil {
		return upstream.Response{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return upstream.Response{}, fmt.Errorf("discovery GET %s: status %d", path, resp.StatusCode)
	}
	return resp, nil
}

func trimName(s string) string { return strings.TrimSpace(s) }

// --- openai-compat ---------------------------------------------------------

// openAICompat discovers via GET <base>/v1/models (OpenAI list shape).
type openAICompat struct{}

type openAIModelList struct {
	Data []struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
	} `json:"data"`
}

// DiscoverModels implements Adapter.
func (openAICompat) DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error) {
	resp, err := get(ctx, up, inst, "/v1/models")
	if err != nil {
		return nil, err
	}
	var list openAIModelList
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		return nil, fmt.Errorf("decode /v1/models: %w", err)
	}
	out := make([]Model, 0, len(list.Data))
	seen := map[string]struct{}{}
	for _, m := range list.Data {
		id := trimName(m.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, Model{ID: id})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// --- ollamacloud -----------------------------------------------------------

// ollamaCloud discovers via GET <base>/api/tags and keeps models whose
// capabilities include "completion" (cloud lists "decision"/"vision"-only
// entries that cannot serve chat).
type ollamaCloud struct{}

type ollamaTagsResponse struct {
	Models []ollamaTagEntry `json:"models"`
}

type ollamaTagEntry struct {
	Name         string   `json:"name"`
	Model        string   `json:"model"`
	Digest       string   `json:"digest"`
	Capabilities []string `json:"capabilities"`
}

// DiscoverModels implements Adapter.
func (ollamaCloud) DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error) {
	resp, err := get(ctx, up, inst, "/api/tags")
	if err != nil {
		return nil, err
	}
	var tags ollamaTagsResponse
	if err := json.Unmarshal(resp.Body, &tags); err != nil {
		return nil, fmt.Errorf("decode /api/tags: %w", err)
	}
	out := make([]Model, 0, len(tags.Models))
	seen := map[string]struct{}{}
	for _, e := range tags.Models {
		caps := map[string]bool{}
		for _, c := range e.Capabilities {
			caps[strings.ToLower(strings.TrimSpace(c))] = true
		}
		// Only chat-capable models are published; decision-only entries
		// (e.g. clef) cannot serve /v1/chat/completions.
		if !caps["completion"] {
			continue
		}
		name := trimName(e.Name)
		if name == "" {
			name = trimName(e.Model)
		}
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		raw, _ := json.Marshal(e)
		out = append(out, Model{
			ID: name,
			Capabilities: Capabilities{
				Tools:    caps["tools"],
				Thinking: caps["thinking"],
				Vision:   caps["vision"],
			},
			Raw: raw,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
