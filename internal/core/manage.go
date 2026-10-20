package core

import (
	"context"
	"net/url"
	"sort"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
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
		// Published set = the source's model list (dynamic discovery or
		// static config); config models is the include-list/fallback.
		published := s.catalog.Models(inst)
		models := make([]string, 0, len(published))
		for _, m := range published {
			models = append(models, inst.ID+"/"+m)
		}
		entry := map[string]any{
			"id":       inst.ID,
			"adapter":  inst.Adapter,
			"base_url": inst.BaseURL,
			"keys":     keys,
			"models":   models,
		}
		if len(inst.Models) > 0 {
			entry["include_models"] = inst.Models
		}
		if len(inst.Exclude) > 0 {
			entry["exclude_models"] = inst.Exclude
		}
		if dyn, ok := s.catalog.(interface {
			Status(instID string) catalog.Status
		}); ok {
			entry["catalog"] = dyn.Status(inst.ID)
		}
		// Quota surface: adapters implementing providers.Balancer report
		// per-key balances (masked key -> raw /api/balance document).
		// quota_provider RPC capability is intentionally not claimed —
		// see Task 3 deviation note in docs (capability lives in the
		// read-only ABI layer; this is the documented fallback).
		if q, ok := s.catalog.(interface {
			InstanceQuota(ctx context.Context, inst *config.Instance) map[string]catalog.QuotaEntry
		}); ok && len(inst.Keys) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			quota := q.InstanceQuota(ctx, inst)
			cancel()
			if len(quota) > 0 {
				masked := make(map[string]catalog.QuotaEntry, len(quota))
				for k, v := range quota {
					masked[auth.MaskKey(k)] = v
				}
				entry["quota"] = masked
			}
		}
		instances = append(instances, entry)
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
