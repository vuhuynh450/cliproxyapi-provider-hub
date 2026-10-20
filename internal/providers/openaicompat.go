package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// openAICompat discovers via GET <base>/v1/models (OpenAI list shape) and
// is the adapter for config-only OpenAI-compatible providers.
type openAICompat struct{}

type openAIModelList struct {
	Data []struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
	} `json:"data"`
}

// DiscoverModels implements Adapter.
func (openAICompat) DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error) {
	resp, err := get(ctx, up, inst, "/v1/models", discoveryTimeout)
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

// PrepareChatRequest implements RequestPreparer: generic OpenAI-compatible
// upstreams accept stream_options.include_usage (and silently ignore it
// when they don't). No field restrictions — generic providers vary.
func (openAICompat) PrepareChatRequest(body []byte, stream bool) ([]byte, []string) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return body, nil // non-JSON passthrough
	}
	ensureStreamUsage(doc, stream)
	out, err := json.Marshal(doc)
	if err != nil {
		return body, nil
	}
	return out, nil
}
