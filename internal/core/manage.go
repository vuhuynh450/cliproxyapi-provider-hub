package core

import (
	"context"
	"net/url"
	"sort"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// ManagementRegistration implements `management.register`.
func (s *Service) ManagementRegistration() management.Registration {
	return management.Routes()
}

// HandleManagement implements `management.handle` for both route kinds.
func (s *Service) HandleManagement(ctx context.Context, method, path string, _ url.Values, _ []byte) management.Response {
	return management.Handle(ctx, method, path, s.statusPayload)
}

// statusPayload renders the /status body. Keys are always masked.
func (s *Service) statusPayload() map[string]any {
	snap := s.current()
	instances := make([]map[string]any, 0, len(snap.Config.Instances))
	ids := make([]string, 0, len(snap.Config.Instances))
	for id := range snap.Config.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		inst := snap.Config.Instances[id]
		keys := make([]map[string]any, 0, len(inst.Keys))
		for i, k := range inst.Keys {
			keys = append(keys, map[string]any{
				"index":     i,
				"label":     auth.MaskKey(k),
				"auth_file": auth.FileName(inst.ID, k),
			})
		}
		models := make([]string, 0, len(inst.Models))
		for _, m := range inst.Models {
			models = append(models, inst.ID+"/"+m)
		}
		instances = append(instances, map[string]any{
			"id":       inst.ID,
			"adapter":  inst.Adapter,
			"base_url": inst.BaseURL,
			"keys":     keys,
			"models":   models,
		})
	}
	out := map[string]any{
		"plugin":        auth.ProviderID,
		"version":       s.version,
		"enabled":       snap.Config.Enabled,
		"priority":      snap.Config.Priority,
		"configured_at": snap.ConfiguredAt,
		"instances":     instances,
		"issues":        snap.Issues,
	}
	if snap.ConfigError != "" {
		out["config_error"] = snap.ConfigError
	}
	if len(snap.MintIssues) > 0 {
		out["mint_issues"] = snap.MintIssues
	}
	if !snap.MintedAt.IsZero() {
		out["minted_at"] = snap.MintedAt
	}
	return out
}
