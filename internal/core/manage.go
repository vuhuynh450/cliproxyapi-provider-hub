package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/router"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/providers"
)

// ManagementRegistration implements `management.register`.
func (s *Service) ManagementRegistration() management.Registration {
	return management.Routes()
}

// HandleManagement implements `management.handle` for both route kinds.
func (s *Service) HandleManagement(ctx context.Context, method, path string, query url.Values, body []byte) management.Response {
	return management.Handle(ctx, method, path, query, body, s)
}

// ---------------------------------------------------------------------------
// Overlay: persistence for UI-managed instances
//
// config_yaml (host-supplied) is the base document. Management mutations
// are recorded in <auth-dir>/provider-hub.overlay (NOT *.json — the host
// watcher only ingests .json auth files) and merged on top of the base on
// every apply: restart re-Configure re-applies it, and a host reconfigure
// gets base+overlay as well.
//
// An overlay entry is either:
//   - managed (Spec != nil): an instance created/updated through the UI.
//     It fully replaces any same-id base entry — the UI is authoritative
//     for managed instances. Keys live here in cleartext: they are already
//     cleartext inside the minted auth files, and the spec is needed to
//     rebuild/refresh credentials and status after restart. The file is
//     written 0600 like the auth dir itself.
//   - disabled (Spec == nil): a tombstone flag on a config-owned instance.
//     The base entry stays authoritative for keys/models; only the
//     disabled bit is overridden.
//
// DELETE is refused on config-owned instances (the YAML author owns them);
// disable/enable and PUT work on both.
// ---------------------------------------------------------------------------

const overlayFileName = "provider-hub.overlay"

// overlay is the persisted management-side state.
type overlay struct {
	Instances map[string]*overlayEntry `json:"instances,omitempty"`
	// Routing, when present, replaces the config document's routing
	// section (UI-managed virtual models). Absent keeps the base
	// routing — the overlay only overrides what it declares.
	Routing *config.RoutingSpec `json:"routing,omitempty"`
}

// overlayEntry is one overlay record. Spec != nil marks a UI-managed
// instance (full replacement); Spec == nil is a disabled tombstone on a
// config-owned instance.
type overlayEntry struct {
	Spec     *config.Spec `json:"spec,omitempty"`
	Disabled bool         `json:"disabled,omitempty"`
}

// overlayPath returns the overlay file location, or "" when auth-dir is
// undiscoverable.
func (s *Service) overlayPath() string {
	dir := s.authDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, overlayFileName)
}

// loadOverlay reads the overlay file. A missing file yields the in-memory
// copy (s.ov) when loaded before, else an empty overlay; a corrupt file is
// reported and treated as empty (the in-memory copy is kept as fallback).
// Caller holds s.mgmtMu.
func (s *Service) loadOverlay() overlay {
	path := s.overlayPath()
	if path != "" {
		raw, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if s.ovLoaded {
				return s.ov
			}
		case err != nil:
			s.logf("warn", "provider-hub: overlay read %s: %v", path, err)
		case len(raw) > 0:
			var ov overlay
			if err := json.Unmarshal(raw, &ov); err != nil {
				s.logf("warn", "provider-hub: overlay %s corrupt (%v) — ignoring", path, err)
			} else {
				if ov.Instances == nil {
					ov.Instances = map[string]*overlayEntry{}
				}
				s.ov = ov
				s.ovLoaded = true
				return ov
			}
		}
	}
	if s.ovLoaded {
		return s.ov
	}
	ov := overlay{Instances: map[string]*overlayEntry{}}
	s.ov = ov
	s.ovLoaded = true
	return ov
}

// persistOverlay writes the overlay atomically (tmp+rename, 0600). It also
// updates the in-memory copy regardless, so a persistence failure degrades
// to in-memory instead of losing the mutation. Returns the write error (or
// nil); an undiscoverable auth-dir yields a descriptive error.
// Caller holds s.mgmtMu.
func (s *Service) persistOverlay(ov overlay) error {
	s.ov = ov
	s.ovLoaded = true
	path := s.overlayPath()
	if path == "" {
		return fmt.Errorf("auth-dir undiscoverable — overlay kept in memory only")
	}
	raw, err := json.MarshalIndent(ov, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write %s: %v", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s: %v", path, err)
	}
	return nil
}

// mergeOverlay applies the loaded overlay onto the parsed base config and
// returns the effective config plus non-fatal merge issues.
// Caller holds s.mgmtMu.
func (s *Service) mergeOverlay(base config.Config) (config.Config, []config.Issue) {
	ov := s.loadOverlay()
	var issues []config.Issue
	for id, entry := range ov.Instances {
		if entry == nil {
			continue
		}
		if entry.Spec != nil {
			inst, iss, err := config.BuildInstance(*entry.Spec, true)
			issues = append(issues, iss...)
			if err != nil {
				issues = append(issues, config.Issue{
					Field:   "overlay.instances." + id,
					Message: fmt.Sprintf("managed instance rejected (%v) — skipped", err),
				})
				continue
			}
			inst.Disabled = inst.Disabled || entry.Disabled
			base.Instances[inst.ID] = inst
			continue
		}
		if entry.Disabled {
			if inst := base.Instances[id]; inst != nil {
				clone := *inst
				clone.Disabled = true
				base.Instances[id] = &clone
			}
			// Tombstone for a nonexistent base instance is stale garbage;
			// keep it (harmless) — cleanup happens on next enable/delete.
		}
	}
	if ov.Routing != nil {
		rt, iss, err := config.BuildRouting(ov.Routing, &base)
		issues = append(issues, iss...)
		if err != nil {
			issues = append(issues, config.Issue{
				Field:   "overlay.routing",
				Message: fmt.Sprintf("managed routing rejected (%v) — keeping base routing", err),
			})
		} else {
			base.Routing = rt
		}
	}
	return base, issues
}

// baseYAML returns the last successfully applied base document.
func (s *Service) baseYAML() []byte { return s.current().ConfigYAML }

// reapplyFromOverlay recomputes the effective config (base YAML + current
// in-memory overlay) and applies it. Caller holds s.mgmtMu.
func (s *Service) reapplyFromOverlay() {
	cfg, issues, err := config.Parse(s.baseYAML())
	if err != nil {
		// The base was previously valid — a nil/empty parse yields an
		// empty base which is still a safe overlay target.
		cfg = config.Config{Instances: map[string]*config.Instance{}}
	}
	eff, mergeIssues := s.mergeOverlay(cfg)
	issues = append(issues, mergeIssues...)
	s.applyEffective(eff, nil, issues)
}

// ---------------------------------------------------------------------------
// management.Backend implementation
// ---------------------------------------------------------------------------

// StatusPayload renders GET /status (keys masked).
func (s *Service) StatusPayload() map[string]any {
	return s.statusPayload()
}

// ListInstances renders GET /instances.
func (s *Service) ListInstances() map[string]any {
	snap := s.current()
	ov := s.loadOverlayList()
	out := map[string]any{"instances": s.instanceViews(snap, ov)}
	return out
}

// loadOverlayList returns the overlay map for view purposes (read-only;
// tolerates being called outside mgmtMu since it only reads disk/memo).
func (s *Service) loadOverlayList() map[string]*overlayEntry {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	return s.loadOverlay().Instances
}

// CreateInstance implements management.Backend: validate (strict SSRF),
// persist into the overlay, apply, mint credentials.
func (s *Service) CreateInstance(spec management.InstanceSpec) (map[string]any, error) {
	cs := config.Spec{
		ID:                   spec.ID,
		Adapter:              spec.Adapter,
		BaseURL:              spec.BaseURL,
		Keys:                 spec.Keys,
		Models:               spec.Models,
		Exclude:              spec.Exclude,
		RefreshInterval:      spec.RefreshInterval,
		AllowPrivateUpstream: spec.AllowPrivateUpstream,
		Disabled:             spec.Disabled,
	}
	inst, _, err := config.BuildInstance(cs, true)
	if err != nil {
		return nil, management.Err(400, "invalid_instance", err.Error())
	}
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	if _, exists := s.current().Config.Instances[inst.ID]; exists {
		return nil, management.Err(409, "instance_exists", "instance "+inst.ID+" already exists")
	}
	ov := s.loadOverlay()
	ov.Instances[inst.ID] = &overlayEntry{Spec: instanceSpecOf(inst)}
	persistErr := s.persistOverlay(ov)
	s.reapplyFromOverlay()
	view := s.instanceViewWith(s.current(), ov.Instances, inst.ID)
	if view == nil {
		return nil, management.Err(500, "apply_failed", "instance applied but not visible")
	}
	if persistErr != nil {
		view["persisted"] = false
		view["persist_error"] = persistErr.Error()
	}
	return view, nil
}

// UpdateInstance implements management.Backend. Updating a config-owned
// instance converts it to a UI-managed entry seeded from its current
// effective spec (the overlay becomes authoritative for it afterwards).
// Adapter is immutable.
func (s *Service) UpdateInstance(id string, patch management.InstancePatch) (map[string]any, error) {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	cur := s.current().Config.Instances[id]
	if cur == nil {
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	spec := instanceSpecOf(cur)
	if v := patch.BaseURL; v != nil {
		spec.BaseURL = *v
	}
	if v := patch.Keys; v != nil {
		spec.Keys = *v
	}
	if v := patch.Models; v != nil {
		spec.Models = *v
	}
	if v := patch.Exclude; v != nil {
		spec.Exclude = *v
	}
	if v := patch.RefreshInterval; v != nil {
		spec.RefreshInterval = *v
	}
	if v := patch.AllowPrivateUpstream; v != nil {
		spec.AllowPrivateUpstream = *v
	}
	inst, _, err := config.BuildInstance(*spec, true)
	if err != nil {
		return nil, management.Err(400, "invalid_instance", err.Error())
	}
	inst.Disabled = cur.Disabled // disable state is managed by disable/enable
	spec.Disabled = inst.Disabled

	ov := s.loadOverlay()
	entry := ov.Instances[id]
	if entry == nil {
		entry = &overlayEntry{}
		ov.Instances[id] = entry
	}
	entry.Spec = spec
	entry.Disabled = inst.Disabled
	return s.persistSpecAndView(id, ov)
}

// AddInstanceKeys implements management.Backend: appends keys to an
// existing instance. Entries are trimmed, empties dropped, duplicates
// (within the request and against the current keyset) skipped while
// preserving existing order. A request carrying only duplicates/empties
// is a no-op that still returns the current view — callers cannot tell
// masked labels apart, so treating it as an error would be confusing.
func (s *Service) AddInstanceKeys(id string, keys []string) (map[string]any, error) {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	cur := s.current().Config.Instances[id]
	if cur == nil {
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	seen := make(map[string]struct{}, len(cur.Keys))
	for _, k := range cur.Keys {
		seen[k] = struct{}{}
	}
	var fresh []string
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		fresh = append(fresh, k)
	}
	if len(fresh) == 0 {
		// Nothing to change — but an all-empty request is meaningless,
		// not a no-op.
		if strings.TrimSpace(strings.Join(keys, "")) == "" {
			return nil, management.Err(400, "empty_keys", "keys: no non-empty entries")
		}
		snap := s.current()
		view := s.instanceViewWith(snap, s.loadOverlay().Instances, id)
		if view == nil {
			return nil, management.Err(500, "apply_failed", "instance vanished before view render")
		}
		return view, nil
	}
	spec := instanceSpecOf(cur)
	spec.Keys = append(spec.Keys, fresh...)
	inst, _, err := config.BuildInstance(*spec, true)
	if err != nil {
		return nil, management.Err(400, "invalid_instance", err.Error())
	}
	spec.Disabled = inst.Disabled
	ov := s.loadOverlay()
	entry := ov.Instances[id]
	if entry == nil {
		entry = &overlayEntry{}
		ov.Instances[id] = entry
	}
	entry.Spec = spec
	entry.Disabled = inst.Disabled
	return s.persistSpecAndView(id, ov)
}

// RemoveInstanceKey implements management.Backend: drops the key at
// keys[index] (view ordering). Removing the last key is refused — a
// keyless instance cannot authenticate anywhere.
func (s *Service) RemoveInstanceKey(id string, index int) (map[string]any, error) {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	cur := s.current().Config.Instances[id]
	if cur == nil {
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	if index < 0 || index >= len(cur.Keys) {
		return nil, management.Err(400, "bad_index", fmt.Sprintf("index %d out of range (0..%d)", index, len(cur.Keys)-1))
	}
	if len(cur.Keys) == 1 {
		return nil, management.Err(409, "last_key", "cannot remove the last key — a keyless instance cannot authenticate")
	}
	spec := instanceSpecOf(cur)
	spec.Keys = append(spec.Keys[:index], spec.Keys[index+1:]...)
	inst, _, err := config.BuildInstance(*spec, true)
	if err != nil {
		return nil, management.Err(400, "invalid_instance", err.Error())
	}
	spec.Disabled = inst.Disabled
	ov := s.loadOverlay()
	entry := ov.Instances[id]
	if entry == nil {
		entry = &overlayEntry{}
		ov.Instances[id] = entry
	}
	entry.Spec = spec
	entry.Disabled = inst.Disabled
	return s.persistSpecAndView(id, ov)
}

// persistSpecAndView is the shared tail of spec mutations (update, key
// add/remove): persist the overlay, re-apply base+overlay, and render the
// post-change view with the same degrade-to-in-memory behavior as
// UpdateInstance. Caller holds s.mgmtMu.
func (s *Service) persistSpecAndView(id string, ov overlay) (map[string]any, error) {
	persistErr := s.persistOverlay(ov)
	s.reapplyFromOverlay()
	view := s.instanceViewWith(s.current(), ov.Instances, id)
	if view == nil {
		return nil, management.Err(500, "apply_failed", "instance applied but not visible")
	}
	if persistErr != nil {
		view["persisted"] = false
		view["persist_error"] = persistErr.Error()
	}
	return view, nil
}

// DeleteInstance implements management.Backend. Only UI-managed instances
// can be deleted through the API — config-owned ones belong to the YAML
// author (use disable, or edit the YAML).
func (s *Service) DeleteInstance(id string) error {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	ov := s.loadOverlay()
	entry, managed := ov.Instances[id]
	_, inConfig := s.current().Config.Instances[id]
	if inConfig && (entry == nil || entry.Spec == nil) {
		return management.Err(409, "config_owned", "instance "+id+" is config-owned; use disable or edit config_yaml")
	}
	if !managed && !inConfig {
		return management.Err(404, "not_found", "instance "+id+" not found")
	}
	delete(ov.Instances, id)
	persistErr := s.persistOverlay(ov)
	s.removeAuthsForInstance(id) // files go first: models retract via watcher
	s.reapplyFromOverlay()
	if persistErr != nil {
		return management.Err(500, "persist_failed", "removed but overlay persistence failed: "+persistErr.Error())
	}
	return nil
}

// SetInstanceDisabled implements management.Backend.
func (s *Service) SetInstanceDisabled(id string, disabled bool) (map[string]any, error) {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	if s.current().Config.Instances[id] == nil {
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	ov := s.loadOverlay()
	entry := ov.Instances[id]
	if entry == nil {
		entry = &overlayEntry{}
		ov.Instances[id] = entry
	}
	entry.Disabled = disabled
	if entry.Spec != nil {
		entry.Spec.Disabled = disabled
	}
	if !disabled && entry.Spec == nil {
		// A bare enable tombstone carries no information — drop it.
		delete(ov.Instances, id)
	}
	persistErr := s.persistOverlay(ov)
	s.reapplyFromOverlay()
	if !disabled {
		s.enableInstanceFiles(id) // clear disabled flags (apply already ran)
	}
	view := s.instanceViewWith(s.current(), ov.Instances, id)
	if view == nil {
		return nil, management.Err(500, "apply_failed", "instance applied but not visible")
	}
	if persistErr != nil {
		view["persisted"] = false
		view["persist_error"] = persistErr.Error()
	}
	return view, nil
}

// RefreshInstance implements management.Backend.
func (s *Service) RefreshInstance(ctx context.Context, id string) error {
	inst := s.current().Config.Instances[id]
	if inst == nil {
		return management.Err(404, "not_found", "instance "+id+" not found")
	}
	if inst.Disabled {
		return management.Err(409, "instance_disabled", "instance "+id+" is disabled")
	}
	if dyn, ok := s.catalog.(interface {
		Refresh(ctx context.Context, instID string)
	}); ok {
		dyn.Refresh(ctx, id)
		return nil
	}
	return management.Err(501, "not_supported", "catalog source does not support refresh")
}

// RefreshInstanceQuota implements management.Backend: drop the adapter's
// cached balance entries for the instance, then return the full
// (redacted) instance view whose quota map is computed live. Unlike
// discovery refresh this also works for disabled instances — a disabled
// credential still owns an upstream balance.
func (s *Service) RefreshInstanceQuota(ctx context.Context, id string) (map[string]any, error) {
	// One snapshot read: the instance that drives invalidation/disabled
	// checks and the instance rendered into the view must be the same.
	snap := s.current()
	inst := snap.Config.Instances[id]
	if inst == nil {
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	if dyn, ok := s.catalog.(interface {
		InvalidateInstanceQuota(inst *config.Instance)
	}); ok {
		dyn.InvalidateInstanceQuota(inst)
	}
	view := s.instanceViewWith(snap, s.loadOverlayList(), id)
	if view == nil {
		return nil, management.Err(500, "apply_failed", "instance vanished before view render")
	}
	// Disabled instances carry no quota in the normal view (they publish
	// nothing), but a force-refresh still answers with live balances —
	// the credential's account exists upstream.
	if _, has := view["quota"]; !has && inst.Disabled {
		if quota := s.instanceQuota(ctx, inst); len(quota) > 0 {
			view["quota"] = quota
		}
	}
	return view, nil
}

// RefreshInstancePlan implements management.Backend: force a live plan
// re-resolve for one commandcode instance. The service-side plan cache
// AND the adapter's caches (balance composite + whoami org scope, via
// BalanceInvalidator) are dropped first so the re-read cannot serve a
// cached failure, then the fresh account view is re-rendered and
// returned — same {account: ...} envelope the UI merges after ccCheck.
// Idempotent: a second call while a lookup is in flight simply rides
// the single-flight entry. ctx bounds only the caller's wait (a canceled
// plan-refresh answers the last-known-good view early); the live fetch
// itself stays detached and completes for the cache — see ccPlanFor.
func (s *Service) RefreshInstancePlan(ctx context.Context, id string) (map[string]any, error) {
	inst := s.current().Config.Instances[id]
	if inst == nil {
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	// Same adapter gate as the other account operations: only the
	// commandcode adapter owns the plan/account surface.
	if inst.Adapter != config.AdapterCommandCode {
		return nil, management.Err(400, "unsupported_adapter",
			fmt.Sprintf("plan refresh is only supported for the %s adapter", config.AdapterCommandCode))
	}
	s.ccDropPlanCache(inst.ID)
	if inv, ok := providers.Lookup(inst.Adapter).(providers.BalanceInvalidator); ok {
		inv.InvalidateBalance(inst)
	}
	return map[string]any{"account": s.ccAccountView(ctx, inst)}, nil
}

// ---------------------------------------------------------------------------
// smart routing management (routing.virtual-models via overlay.Routing)
//
// overlay.Routing, once written, replaces the base document's routing
// section wholesale (mergeOverlay): every mutation is therefore built as
// "declarative spec of the CURRENT effective routing + the patch", then
// validated through config.BuildRouting, persisted and re-applied — the
// same authority model UpdateInstance uses for config-owned instances
// (management.go:648).
// ---------------------------------------------------------------------------

// RoutingPayload renders GET /routing: the enabled flag, per-alias views
// (targets merged with live cooldown state, public ids, recent events)
// and the stream_read counter.
func (s *Service) RoutingPayload() map[string]any {
	snap := s.current()
	out := map[string]any{
		"enabled":        snap.Config.Routing.Enabled,
		"virtual_models": s.routingModelViews(snap),
		"stream_reads":   s.router.StreamReads(),
		"recent":         s.router.Recent(32),
	}
	return out
}

// routingModelViews renders the per-alias list shared by /routing and the
// create/update responses: router.Status (config + live cooldown state)
// augmented with the published ids — the canonical "smart/<alias>"
// identity (canonical_id); public_ids is the callable id set clients may
// use (the canonical id only) — plus the alias's recent route events and
// the reasoning-intersection report.
func (s *Service) routingModelViews(snap *snapshot) []map[string]any {
	rt := snap.Config.Routing
	recent := s.router.Recent(64)
	eventsByAlias := map[string][]router.RouteEvent{}
	for _, ev := range recent {
		if ev.Alias != "" {
			eventsByAlias[ev.Alias] = append(eventsByAlias[ev.Alias], ev)
		}
	}
	views := router.Status(rt, s.router)
	enrichRoutingViews(views, rt, s.catalog)
	for _, v := range views {
		alias, _ := v["alias"].(string)
		vmEnabled, _ := v["enabled"].(bool)
		canonical := ""
		public := []string{}
		if rt.Enabled && vmEnabled {
			canonical = config.VirtualModelCanonicalID(alias)
			public = []string{canonical}
		}
		v["canonical_id"] = canonical
		v["public_ids"] = public
		evs := eventsByAlias[alias]
		if evs == nil {
			evs = []router.RouteEvent{}
		}
		v["recent_events"] = evs
	}
	return views
}

// routingAliasView returns the single-alias view of routingModelViews.
func (s *Service) routingAliasView(alias string) map[string]any {
	for _, v := range s.routingModelViews(s.current()) {
		if a, _ := v["alias"].(string); a == alias {
			return v
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// reasoning intersection reporting (SMART_ROUTING_REASONING_PROMPT.md §3/§5)
//
// router.Status renders config + cooldown state but lives outside this
// lane's write scope, so the reasoning fields are merged onto its views
// here. Labels are the target's public model id (t.Model) plus the
// provider pin — never instance internals, paths or credentials.
// ---------------------------------------------------------------------------

// enrichRoutingViews merges the reasoning report into each alias view:
// per-target reasoning_levels/reasoning_levels_source/reasoning_state and
// per-alias reasoning_mode(+configured)/fixed_effort/reasoning{state,
// levels,reason,targets}. Cooldown and health never reach this data —
// the intersection is a pure function of config + metadata.
func enrichRoutingViews(views []map[string]any, rt config.Routing, src catalog.Source) {
	for _, v := range views {
		alias, _ := v["alias"].(string)
		vm := rt.VirtualModels[alias]
		if vm == nil {
			continue
		}
		v["reasoning_mode"] = config.EffectiveReasoningMode(vm)
		v["reasoning_mode_configured"] = vm.ReasoningMode
		if config.EffectiveReasoningMode(vm) == config.ReasoningModeFixed {
			v["fixed_effort"] = vm.FixedEffort
		}
		report := reasoningReport(vm, src)
		v["reasoning"] = report
		// Per-target rows mirror the alias's enabled-target inputs.
		if targets, ok := v["targets"].([]map[string]any); ok {
			enrichTargetReasoning(targets, vm, src)
		}
		if warns := aliasReasoningWarnings(vm, report); len(warns) > 0 {
			v["reasoning_warnings"] = warns
		}
	}
}

// enrichTargetReasoning adds the resolved reasoning-level fields to each
// target row of an alias view. Disabled targets report the same metadata
// (they are simply excluded from the intersection).
func enrichTargetReasoning(rows []map[string]any, vm *config.VirtualModel, src catalog.Source) {
	metas := make(map[string]modelmeta.Meta, len(vm.Targets))
	for _, t := range vm.Targets {
		metas[t.Model+"\x00"+t.Provider] = catalog.TargetMeta(t, src)
	}
	for _, row := range rows {
		model, _ := row["model"].(string)
		provider, _ := row["provider"].(string)
		meta, ok := metas[model+"\x00"+provider]
		if !ok {
			continue
		}
		row["reasoning_levels_source"] = meta.LevelsSource.String()
		if meta.LevelsSource != modelmeta.SourceUnknown {
			row["reasoning_levels"] = modelmeta.NormalizeLevels(meta.Levels)
		}
		row["reasoning_state"] = targetLevelState(meta)
	}
}

// targetLevelState classifies one target's resolved level metadata into
// the per-target state vocabulary (ok/missing_data/unsupported) — the
// same classes IntersectLevels applies per input.
func targetLevelState(m modelmeta.Meta) string {
	switch {
	case m.LevelsSource == modelmeta.SourceUnknown:
		return modelmeta.LevelTargetMissing
	case len(m.Levels) == 0:
		return modelmeta.LevelTargetUnsupported
	case len(modelmeta.NormalizeLevels(m.Levels)) == 0:
		return modelmeta.LevelTargetMissing
	default:
		return modelmeta.LevelTargetOK
	}
}

// reasoningReport renders the alias's intersection verdict for the admin
// API: state, publishable levels, the human reason and per-target detail
// labelled by public model id (+ provider pin). Internal instance ids,
// paths and credentials never appear.
func reasoningReport(vm *config.VirtualModel, src catalog.Source) map[string]any {
	res := catalog.ReasoningIntersection(vm, src)
	// CONTRACT: IntersectLevels preserves input order in res.Targets —
	// index i corresponds to the i-th ENABLED entry of vm.Targets (the
	// same order ReasoningIntersection feeds LevelTargetInput). The
	// provider pin is recovered positionally from that parallel list;
	// a length mismatch means the contract broke upstream, so provider
	// is simply omitted rather than mis-attributed.
	enabled := make([]config.RouteTarget, 0, len(vm.Targets))
	for _, t := range vm.Targets {
		if t.Enabled {
			enabled = append(enabled, t)
		}
	}
	zipped := len(res.Targets) == len(enabled)
	targets := make([]map[string]any, 0, len(res.Targets))
	for i, t := range res.Targets {
		entry := map[string]any{"model": t.Label, "state": t.State}
		if zipped && enabled[i].Provider != "" {
			entry["provider"] = enabled[i].Provider
		}
		if len(t.Levels) > 0 {
			entry["levels"] = t.Levels
		}
		targets = append(targets, entry)
	}
	out := map[string]any{
		"state":   string(res.State),
		"targets": targets,
	}
	if len(res.Levels) > 0 {
		out["levels"] = res.Levels
	}
	if res.Reason != "" {
		out["reason"] = res.Reason
	}
	return out
}

// aliasReasoningWarnings surfaces the conflicts the spec requires
// admins to resolve deliberately (SMART_ROUTING_REASONING_PROMPT.md
// §4): legacy aliases with per-target overrides cannot honor
// client-selected levels; auto/fixed aliases keep inert overrides that
// silently do nothing at runtime; and a fixed alias whose effort cannot
// currently be proven is blocked — saves reject it and requests get a
// 409 — but the stored value is kept so the admin can repair it once
// metadata verifies again; the view warning explains why.
func aliasReasoningWarnings(vm *config.VirtualModel, report map[string]any) []string {
	var warns []string
	mode := config.EffectiveReasoningMode(vm)
	for _, t := range vm.Targets {
		r := strings.TrimSpace(t.Reasoning)
		if r == "" {
			continue
		}
		switch mode {
		case config.ReasoningModeLegacy:
			warns = append(warns, fmt.Sprintf("per-target reasoning override %q on target %q is active; client-selected levels are not controllable", r, t.Model))
		default:
			warns = append(warns, fmt.Sprintf("per-target reasoning override %q on target %q is inert under reasoning_mode %q", r, t.Model, mode))
		}
	}
	if mode == config.ReasoningModeFixed {
		state, _ := report["state"].(string)
		if state != string(modelmeta.LevelStateOK) {
			warns = append(warns, fmt.Sprintf(
				"fixed_effort %q cannot be verified: reasoning state %s (%s)",
				vm.FixedEffort, state, report["reason"]))
		}
	}
	return warns
}

// SetRoutingEnabled implements management.Backend: toggles the whole
// routing section. The overlay spec inherits the CURRENT effective alias
// set verbatim, so toggling cannot silently rewrite config-owned entries.
func (s *Service) SetRoutingEnabled(enabled bool) (map[string]any, error) {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	spec := config.SpecOf(s.current().Config.Routing)
	if spec == nil {
		spec = &config.RoutingSpec{}
	}
	spec.Enabled = &enabled
	if err := s.persistRoutingSpec(spec); err != nil {
		return nil, err
	}
	return s.RoutingPayload(), nil
}

// CreateVirtualModel implements management.Backend: validate against the
// effective instances, persist the alias in overlay.Routing, re-apply and
// push the catalog so the canonical "smart/<alias>" model publishes.
func (s *Service) CreateVirtualModel(req management.RoutingAliasRequest) (map[string]any, error) {
	alias := strings.TrimSpace(req.Alias)
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	cur := s.current().Config
	if _, exists := cur.Routing.VirtualModels[alias]; exists {
		return nil, management.Err(409, "alias_exists", "alias "+alias+" already exists")
	}
	spec := config.SpecOf(cur.Routing)
	if spec == nil {
		// No routing section yet: preserve the current enabled state so a
		// create on a routing-less config does not silently turn the
		// feature on.
		enabled := cur.Routing.Enabled
		spec = &config.RoutingSpec{Enabled: &enabled}
	}
	if spec.VirtualModels == nil {
		spec.VirtualModels = map[string]config.VirtualModelSpec{}
	}
	spec.VirtualModels[alias] = virtualModelSpecOf(req)
	if err := s.persistRoutingSpecChecked(spec, cur, alias); err != nil {
		return nil, err
	}
	view := s.routingAliasView(alias)
	if view == nil {
		return nil, management.Err(500, "apply_failed", "alias applied but not visible")
	}
	return view, nil
}

// UpdateVirtualModel implements management.Backend: partial update of an
// existing alias — absent fields keep their current value; a non-nil
// targets list replaces the whole list. Config-owned aliases update the
// same way UI-managed ones do (the overlay spec supersedes the base
// routing section wholesale).
func (s *Service) UpdateVirtualModel(alias string, patch management.RoutingAliasPatch) (map[string]any, error) {
	alias = strings.TrimSpace(alias)
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	cur := s.current().Config
	spec := config.SpecOf(cur.Routing)
	vm, exists := specAlias(spec, alias)
	if !exists {
		return nil, management.Err(404, "alias_not_found", "alias "+alias+" not found")
	}
	vm = applyAliasPatch(vm, patch)
	spec.VirtualModels[alias] = vm
	if err := s.persistRoutingSpecChecked(spec, cur, alias); err != nil {
		return nil, err
	}
	view := s.routingAliasView(alias)
	if view == nil {
		return nil, management.Err(500, "apply_failed", "alias applied but not visible")
	}
	return view, nil
}

// DeleteVirtualModel implements management.Backend. The overlay routing
// spec replaces the base section wholesale, so removing the alias from
// the spec deletes it regardless of where it was declared — the same
// "config-owned ids are managed through the same routes" semantics the
// instance routes use for non-destructive operations.
func (s *Service) DeleteVirtualModel(alias string) error {
	alias = strings.TrimSpace(alias)
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	spec := config.SpecOf(s.current().Config.Routing)
	if _, exists := specAlias(spec, alias); !exists {
		return management.Err(404, "alias_not_found", "alias "+alias+" not found")
	}
	delete(spec.VirtualModels, alias)
	return s.persistRoutingSpec(spec)
}

// PreviewVirtualModel implements management.Backend: a dry-run of an
// alias declaration against the CURRENT effective routing + metadata.
// Nothing is persisted; cooldown/health/runtime state never participates
// (the reasoning report is config+metadata only). aliasSet=true means
// the caller addressed an existing alias via ?alias= (update-shaped);
// false means a create-shaped body whose alias must not exist yet.
func (s *Service) PreviewVirtualModel(alias string, aliasSet bool, req management.RoutingAliasRequest) (map[string]any, error) {
	alias = strings.TrimSpace(alias)
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	cur := s.current().Config

	out := map[string]any{
		"alias":  alias,
		"valid":  false,
		"errors": []map[string]string{},
	}
	errs := out["errors"].([]map[string]string)
	addErr := func(field, msg string) {
		errs = append(errs, map[string]string{"field": field, "message": msg})
		out["errors"] = errs
	}

	// Existence rules mirror create/update: a ?alias= reference must
	// resolve to a configured alias. A create-shaped body previews a
	// declaration whose alias may still be a placeholder while the user
	// types — name collisions are a SAVE-time concern (POST returns
	// alias_exists), not a preview verdict, so they are not checked here.
	_, exists := cur.Routing.VirtualModels[alias]
	if aliasSet && !exists {
		addErr("alias", "alias "+alias+" not found")
	}

	// Build the candidate spec: the current effective routing with the
	// previewed alias merged in. Update-shaped bodies (?alias=) fold onto
	// the stored entry — a key ABSENT from the body keeps the stored
	// value while a PRESENT empty key clears it, exactly what the save
	// PATCH would do (key presence rides on the request from the preview
	// endpoint; without it the legacy empty-means-keep fold applies). A
	// create-shaped body is a whole declaration via virtualModelSpecOf.
	spec := config.SpecOf(cur.Routing)
	if spec == nil {
		spec = &config.RoutingSpec{}
	}
	if spec.VirtualModels == nil {
		spec.VirtualModels = map[string]config.VirtualModelSpec{}
	}
	var candidate config.VirtualModelSpec
	if aliasSet && exists {
		stored := spec.VirtualModels[alias]
		patch := management.RoutingAliasPatch{
			DisplayName:   nonEmptyPtr(req.DisplayName),
			ContextPolicy: nonEmptyPtr(req.ContextPolicy),
			Enabled:       req.Enabled,
			ReasoningMode: previewStringPtr(req.ReasoningMode, req.ReasoningModeSet),
			FixedEffort:   previewStringPtr(req.FixedEffort, req.FixedEffortSet),
		}
		// context_window/output_budget are int64 on the request — 0 means
		// "not provided" here (the stored value wins), since the preview
		// body mirrors a form, not a surgical patch.
		if req.ContextWindow > 0 {
			patch.ContextWindow = &req.ContextWindow
		}
		if req.OutputBudget > 0 {
			patch.OutputBudget = &req.OutputBudget
		}
		if len(req.Targets) > 0 {
			patch.Targets = &req.Targets
		}
		candidate = applyAliasPatch(stored, patch)
	} else {
		candidate = virtualModelSpecOf(req)
	}
	spec.VirtualModels[alias] = candidate

	// Validate through the same authority as save: BuildRouting over the
	// merged spec (the previewed alias included) against the effective
	// instances.
	rt, issues, err := config.BuildRouting(spec, &cur)
	if err != nil {
		addErr("routing", err.Error())
	}
	warnings := make([]map[string]string, 0, len(issues))
	for _, iss := range issues {
		warnings = append(warnings, map[string]string{
			"field": iss.Field, "message": iss.Message})
	}
	out["warnings"] = warnings

	if err == nil {
		vm := rt.VirtualModels[alias]
		report := reasoningReport(vm, s.catalog)
		report["mode"] = config.EffectiveReasoningMode(vm)
		report["mode_configured"] = vm.ReasoningMode
		out["reasoning"] = report
		// fixed_effort verdict mirrors the save gate: provable only when
		// the intersection is ok AND contains the effort. An ENABLED
		// alias in any other state (or with a non-member effort) would be
		// rejected 400 on save, so the preview reports valid=false +
		// fixed_effort_valid=false + the reason. A DISABLED draft is the
		// documented exemption — save allows it, so preview stays valid
		// while still reporting the effort as unproven.
		if config.EffectiveReasoningMode(vm) == config.ReasoningModeFixed {
			res := catalog.ReasoningIntersection(vm, s.catalog)
			member := res.State == modelmeta.LevelStateOK &&
				modelmeta.HasLevel(res.Levels, vm.FixedEffort)
			out["fixed_effort_valid"] = member
			if !member {
				out["fixed_effort_error"] = fmt.Sprintf(
					"fixed_effort %q cannot be verified against the shared reasoning levels (state %s: %s)",
					vm.FixedEffort, res.State, res.Reason)
				if vm.Enabled {
					addErr("fixed_effort", out["fixed_effort_error"].(string))
					out["valid"] = false
				}
			}
		}
	}
	// valid reflects hard errors only: warnings (inert overrides,
	// duplicate targets) do not invalidate a declaration.
	out["valid"] = len(errs) == 0
	return out, nil
}

// nonEmptyPtr returns nil for an empty string so patch fields can keep
// their stored value; the preview treats omitted request fields as
// "keep" on update-shaped bodies.
func nonEmptyPtr(v string) *string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return &v
}

// previewStringPtr mirrors save PATCH semantics for the preview: when the
// raw body carried the key (keySet) the value applies verbatim — a
// present empty string CLEARS, matching pointer-to-"" on the real PATCH.
// Without key presence information (older callers) the empty-means-keep
// fold stays.
func previewStringPtr(v string, keySet bool) *string {
	if keySet {
		out := strings.TrimSpace(v)
		return &out
	}
	return nonEmptyPtr(v)
}

// specAlias looks up an alias inside a (possibly nil) routing spec.
func specAlias(spec *config.RoutingSpec, alias string) (config.VirtualModelSpec, bool) {
	if spec == nil {
		return config.VirtualModelSpec{}, false
	}
	vm, ok := spec.VirtualModels[alias]
	return vm, ok
}

// applyAliasPatch folds a partial update into an existing alias spec.
// Absent fields keep their value; the reasoning contract follows the
// BuildRouting invariants: fixed_effort is only valid under
// reasoning_mode=fixed, so clearing the mode (or switching away from
// fixed) drops the stored effort — leaving it would make the next
// BuildRouting reject the whole routing section.
func applyAliasPatch(vm config.VirtualModelSpec, patch management.RoutingAliasPatch) config.VirtualModelSpec {
	if patch.DisplayName != nil {
		vm.DisplayName = strings.TrimSpace(*patch.DisplayName)
	}
	if patch.ContextPolicy != nil {
		vm.ContextPolicy = strings.TrimSpace(*patch.ContextPolicy)
	}
	if patch.ContextWindow != nil {
		vm.ContextWindow = *patch.ContextWindow
	}
	if patch.OutputBudget != nil {
		vm.OutputBudget = *patch.OutputBudget
	}
	if patch.Enabled != nil {
		vm.Disabled = !*patch.Enabled
	}
	if patch.Targets != nil {
		vm.Targets = routeTargetSpecs(*patch.Targets)
	}
	modeTouched := false
	if patch.ReasoningMode != nil {
		vm.ReasoningMode = strings.TrimSpace(*patch.ReasoningMode)
		modeTouched = true
	}
	if patch.FixedEffort != nil {
		vm.FixedEffort = strings.TrimSpace(*patch.FixedEffort)
	}
	if modeTouched && vm.ReasoningMode != config.ReasoningModeFixed {
		vm.FixedEffort = ""
	}
	return vm
}

// persistRoutingSpec validates spec against the effective instances,
// writes it into the overlay, re-applies and pushes the catalog.
// Caller holds s.mgmtMu.
func (s *Service) persistRoutingSpecChecked(spec *config.RoutingSpec, cfg config.Config, mutated ...string) error {
	rt, _, err := config.BuildRouting(spec, &cfg)
	if err != nil {
		return routingValidationErr(err)
	}
	// Fixed-effort membership is enforced only on the aliases this
	// mutation touched (mutated): a fixed effort outside the provable
	// intersection — or ANY reasoning state other than ok — can never be
	// honored, so THAT save is rejected with invalid_fixed_effort. The
	// stored config is left untouched; the alias recovers on its own
	// once metadata verifies the level again. Scoping matters — an
	// unrelated alias's pre-existing drift (e.g. metadata refreshed
	// since it was saved) must not block an edit to a different alias;
	// the drifted alias surfaces through the runtime 409 + view
	// warnings instead. The single exemption is a DISABLED draft: it
	// cannot serve requests, so it may be saved in any state —
	// re-enabling it runs this same check and rejects invalid configs.
	for _, alias := range mutated {
		vm := rt.VirtualModels[alias]
		if vm == nil || !vm.Enabled ||
			config.EffectiveReasoningMode(vm) != config.ReasoningModeFixed {
			continue
		}
		res := catalog.ReasoningIntersection(vm, s.catalog)
		if res.State != modelmeta.LevelStateOK {
			return management.Err(400, "invalid_fixed_effort", fmt.Sprintf(
				"alias %q: fixed_effort %q cannot be verified (reasoning state %s: %s)",
				alias, vm.FixedEffort, res.State, res.Reason))
		}
		if !modelmeta.HasLevel(res.Levels, vm.FixedEffort) {
			return management.Err(400, "invalid_fixed_effort", fmt.Sprintf(
				"alias %q: fixed_effort %q is not in the shared reasoning levels %v",
				alias, vm.FixedEffort, res.Levels))
		}
	}
	return s.persistRoutingSpec(spec)
}

// persistRoutingSpec writes spec into the overlay, re-applies the
// effective config and pushes the catalog on every enabled instance so
// added/removed/renamed aliases (and changed Thinking declarations)
// publish through model.for_auth. Caller holds s.mgmtMu.
func (s *Service) persistRoutingSpec(spec *config.RoutingSpec) error {
	ov := s.loadOverlay()
	ov.Routing = spec
	persistErr := s.persistOverlay(ov)
	s.reapplyFromOverlay()
	s.pushRoutingModels()
	if persistErr != nil {
		return management.Err(500, "persist_failed", "applied but overlay persistence failed: "+persistErr.Error())
	}
	return nil
}

// pushRoutingModels re-saves every enabled instance's auth files with a
// bumped catalog_rev: virtual aliases publish on EVERY instance, so a
// routing change must re-run model.for_auth for all of them.
// Caller holds s.mgmtMu (consistent with reconcileAuths under applyEffective).
func (s *Service) pushRoutingModels() {
	ids := make([]string, 0, len(s.current().Config.Instances))
	for id, inst := range s.current().Config.Instances {
		if inst != nil && !inst.Disabled {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		s.pushCatalogModels(id)
	}
}

// virtualModelSpecOf renders the overlay spec for one management
// create request (enabled defaults to true when absent).
func virtualModelSpecOf(req management.RoutingAliasRequest) config.VirtualModelSpec {
	return config.VirtualModelSpec{
		DisplayName:   strings.TrimSpace(req.DisplayName),
		ContextPolicy: strings.TrimSpace(req.ContextPolicy),
		ContextWindow: req.ContextWindow,
		OutputBudget:  req.OutputBudget,
		ReasoningMode: strings.TrimSpace(req.ReasoningMode),
		FixedEffort:   strings.TrimSpace(req.FixedEffort),
		Disabled:      req.Enabled != nil && !*req.Enabled,
		Targets:       routeTargetSpecs(req.Targets),
	}
}

// routeTargetSpecs converts the API target list into overlay spec form
// (enabled -> disabled inversion, trimming left to BuildRouting).
func routeTargetSpecs(list []management.RoutingTargetRequest) []config.RouteTargetSpec {
	out := make([]config.RouteTargetSpec, 0, len(list))
	for _, t := range list {
		out = append(out, config.RouteTargetSpec{
			Model:         t.Model,
			Provider:      t.Provider,
			Reasoning:     t.Reasoning,
			ContextWindow: t.ContextWindow,
			MaxOutput:     t.MaxOutput,
			Disabled:      t.Enabled != nil && !*t.Enabled,
		})
	}
	return out
}

// routingValidationErr maps a BuildRouting failure onto the management
// error codes: target-list problems report invalid_target, everything
// else (alias charset/collision, structural issues) invalid_routing.
func routingValidationErr(err error) error {
	code := "invalid_routing"
	if strings.Contains(err.Error(), ".targets") {
		code = "invalid_target"
	}
	return management.Err(400, code, err.Error())
}

// ---------------------------------------------------------------------------
// routing candidate models (GET /routing/models via host.auth.models)
// ---------------------------------------------------------------------------

// routingCandidatesTTL bounds how stale the cached host model view may
// get: the registry changes on credential/catalog events outside this
// plugin's control, so a short TTL trades freshness for not re-calling
// host.auth.models on every management render.
const routingCandidatesTTL = 20 * time.Second

// hostAuthModelsResponse mirrors the result payload of host.auth.models
// (pluginapi.HostAuthModelsResponse): one entry per credential known to
// the host, with the model ids that credential registered globally.
type hostAuthModelsResponse struct {
	Credentials []struct {
		ID       string   `json:"id"`
		Provider string   `json:"provider"`
		Models   []string `json:"models"`
	} `json:"credentials"`
}

// RoutingCandidateModels implements management.Backend: the union of
// model ids every credential on the host serves (native providers and
// plugin-published credentials alike), each entry tagged with the
// distinct provider keys offering it. Virtual alias ids
// ("smart/<alias>") are dropped — a nested alias can never be a
// routing target.
//
// A nil host channel (out-of-host builds, smoke tests) yields an empty
// list; a failed host call maps to 502 host_models_unavailable. Results
// cache for routingCandidatesTTL and reset on every applyEffective
// (reconfigure rewrites the registry); candMu never wraps the host call.
func (s *Service) RoutingCandidateModels() ([]management.RoutingModel, error) {
	caller := s.host.ModelCaller()
	if caller == nil {
		return []management.RoutingModel{}, nil
	}
	s.candMu.Lock()
	if !s.candAt.IsZero() && time.Since(s.candAt) < routingCandidatesTTL {
		cached := s.candCache
		s.candMu.Unlock()
		return cached, nil
	}
	s.candMu.Unlock()

	raw, err := caller(upstream.MethodHostAuthModels, struct{}{})
	if err != nil {
		return nil, management.Err(502, "host_models_unavailable",
			"host.auth.models failed: "+err.Error())
	}
	var resp hostAuthModelsResponse
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, management.Err(502, "host_models_unavailable",
				"decode host.auth.models: "+err.Error())
		}
	}
	models := mergeRoutingCandidates(resp)

	s.candMu.Lock()
	s.candCache = models
	s.candAt = time.Now()
	s.candMu.Unlock()
	return models, nil
}

// dropRoutingCandidates clears the cached host model view; called from
// applyEffective on every accepted config.
func (s *Service) dropRoutingCandidates() {
	s.candMu.Lock()
	s.candCache = nil
	s.candAt = time.Time{}
	s.candMu.Unlock()
}

// mergeRoutingCandidates flattens the per-credential host view into one
// entry per model id: distinct serving provider keys, virtual aliases
// ("smart/<alias>") excluded, ids sorted.
func mergeRoutingCandidates(resp hostAuthModelsResponse) []management.RoutingModel {
	byModel := map[string]map[string]struct{}{}
	for _, cred := range resp.Credentials {
		provider := strings.TrimSpace(cred.Provider)
		for _, m := range cred.Models {
			id := strings.TrimSpace(m)
			if id == "" || isVirtualModelID(id) {
				continue
			}
			set := byModel[id]
			if set == nil {
				set = map[string]struct{}{}
				byModel[id] = set
			}
			set[provider] = struct{}{}
		}
	}
	ids := make([]string, 0, len(byModel))
	for id := range byModel {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]management.RoutingModel, 0, len(ids))
	for _, id := range ids {
		provs := make([]string, 0, len(byModel[id]))
		for p := range byModel[id] {
			provs = append(provs, p)
		}
		sort.Strings(provs)
		out = append(out, management.RoutingModel{ID: id, Providers: provs})
	}
	return out
}

// isVirtualModelID reports whether a registered model id is a routing
// virtual alias. Only the canonical "smart/<x>" shape is virtual;
// "<inst>/smart/<x>" is an ordinary (qualified) model id and stays a
// routing candidate.
func isVirtualModelID(id string) bool {
	return strings.HasPrefix(id, config.SmartModelPrefix)
}

// instanceQuota renders the masked per-key quota map of an instance, or
// nil when the catalog source does not expose quota / the instance has
// no keys. Command Code connect credentials (ad-hoc, unsigned files for
// keys outside the config keyset) count as key presence: the instance is
// cloned with those keys appended so the Balancer path sees them.
// Upstream calls are bounded by a 10s timeout.
func (s *Service) instanceQuota(ctx context.Context, inst *config.Instance) map[string]catalog.QuotaEntry {
	q, ok := s.catalog.(interface {
		InstanceQuota(ctx context.Context, inst *config.Instance) map[string]catalog.QuotaEntry
	})
	if !ok {
		return nil
	}
	eff := inst
	if inst.Adapter == config.AdapterCommandCode {
		if adhoc := s.ccAdHocKeys(inst); len(adhoc) > 0 {
			clone := *inst
			clone.Keys = append(append([]string{}, inst.Keys...), adhoc...)
			eff = &clone
		}
	}
	if len(eff.Keys) == 0 {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	quota := q.InstanceQuota(callCtx, eff)
	cancel()
	if len(quota) == 0 {
		return nil
	}
	masked := make(map[string]catalog.QuotaEntry, len(quota))
	for k, v := range quota {
		masked[auth.MaskKey(k)] = v
	}
	return masked
}

// InstanceModels implements management.Backend.
func (s *Service) InstanceModels(id string) (map[string]any, error) {
	snap := s.current()
	inst := snap.Config.Instances[id]
	if inst == nil {
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	published := s.catalog.Models(inst)
	models := make([]string, 0, len(published))
	for _, m := range published {
		models = append(models, inst.ID+"/"+m)
	}
	sort.Strings(models)
	out := map[string]any{
		"id":       inst.ID,
		"models":   models,
		"disabled": inst.Disabled,
		"include":  inst.Models,
		"exclude":  inst.Exclude,
	}
	if dyn, ok := s.catalog.(interface {
		Status(instID string) catalog.Status
	}); ok {
		out["catalog"] = dyn.Status(inst.ID)
	}
	return out, nil
}

// instanceSpecOf converts an Instance back to its declarative spec (for
// overlay persistence and patch seeding).
func instanceSpecOf(inst *config.Instance) *config.Spec {
	return &config.Spec{
		ID:                   inst.ID,
		Adapter:              inst.Adapter,
		BaseURL:              inst.BaseURL,
		Keys:                 append([]string{}, inst.Keys...),
		Models:               append([]string{}, inst.Models...),
		Exclude:              append([]string{}, inst.Exclude...),
		RefreshInterval:      inst.RefreshInterval.String(),
		AllowPrivateUpstream: inst.AllowPrivateUpstream,
		Disabled:             inst.Disabled,
	}
}

// ---------------------------------------------------------------------------
// views
// ---------------------------------------------------------------------------

// instanceViews renders the redacted per-instance list shared by /status
// and /instances.
func (s *Service) instanceViews(snap *snapshot, ov map[string]*overlayEntry) []map[string]any {
	ids := make([]string, 0, len(snap.Config.Instances))
	for id := range snap.Config.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.instanceViewWith(snap, ov, id))
	}
	return out
}

// instanceViewWith renders one instance; the view NEVER contains raw keys.
func (s *Service) instanceViewWith(snap *snapshot, ov map[string]*overlayEntry, id string) map[string]any {
	inst := snap.Config.Instances[id]
	if inst == nil {
		return nil
	}
	keys := make([]map[string]any, 0, len(inst.Keys))
	for i, k := range inst.Keys {
		keys = append(keys, map[string]any{
			"index":     i,
			"label":     auth.MaskKey(k),
			"auth_file": auth.FileName(inst.ID, k),
		})
	}
	entry := map[string]any{
		"id":               inst.ID,
		"adapter":          inst.Adapter,
		"base_url":         inst.BaseURL,
		"disabled":         inst.Disabled,
		"keys":             keys,
		"models":           s.publishedIDs(inst),
		"refresh_interval": inst.RefreshInterval.String(),
		// Server clock at render time — the UI computes reset countdowns
		// against this instead of the client's clock.
		"served_at": time.Now().UTC().Format(time.RFC3339),
	}
	if inst.AllowPrivateUpstream {
		entry["allow_private_upstream"] = true
	}
	if ov != nil {
		if e, managed := ov[id]; managed && e != nil && e.Spec != nil {
			entry["managed"] = true
		}
	}
	if len(inst.Models) > 0 {
		entry["include_models"] = inst.Models
	}
	if len(inst.Exclude) > 0 {
		entry["exclude_models"] = inst.Exclude
	}
	if inst.Adapter == config.AdapterCommandCode {
		// Command Code account surface: connected/identity/plan derived
		// from the ad-hoc connect credential on disk (CC-2).
		entry["account"] = s.ccAccountView(nil, inst)
		// The config plan pin is instance-owned state the UI renders as
		// "Gói cấu hình" next to the live-verified account plan.
		if inst.Plan != "" {
			entry["plan"] = inst.Plan
		}
	}
	if !inst.Disabled {
		if dyn, ok := s.catalog.(interface {
			Status(instID string) catalog.Status
		}); ok {
			entry["catalog"] = dyn.Status(inst.ID)
		}
		// Quota surface: adapters implementing providers.Balancer report
		// per-key balances (masked key -> raw /api/balance document).
		// The quota_provider RPC capability is also claimed (normalized
		// metrics for the management /quota/fetch route); this raw surface
		// stays for adapters whose document shape is richer than metrics.
		if quota := s.instanceQuota(context.Background(), inst); len(quota) > 0 {
			entry["quota"] = quota
		}
	}
	return entry
}

// publishedIDs renders the public model IDs an instance publishes (empty
// for disabled instances — they publish nothing). Virtual smart aliases
// publish their canonical "smart/<alias>" id on every enabled instance
// (they resolve targets globally).
func (s *Service) publishedIDs(inst *config.Instance) []string {
	if inst.Disabled {
		return []string{}
	}
	published := s.catalog.Models(inst)
	out := make([]string, 0, len(published))
	for _, m := range published {
		out = append(out, inst.ID+"/"+m)
	}
	rt := s.current().Config.Routing
	if rt.Enabled {
		// One canonical id per alias — the same identity is registered
		// by every instance's auth, but a per-instance view lists it once.
		canonical := make([]string, 0, len(rt.VirtualModels))
		for alias, vm := range rt.VirtualModels {
			if vm != nil && vm.Enabled {
				canonical = append(canonical, config.VirtualModelCanonicalID(alias))
			}
		}
		sort.Strings(canonical)
		out = append(out, canonical...)
	}
	return out
}

// statusPayload renders the /status body. Keys are always masked.
func (s *Service) statusPayload() map[string]any {
	snap := s.current()
	out := map[string]any{
		"plugin":        auth.ProviderID,
		"version":       s.version,
		"enabled":       snap.Config.Enabled,
		"priority":      snap.Config.Priority,
		"configured_at": snap.ConfiguredAt,
		"instances":     s.instanceViews(snap, s.loadOverlayList()),
		"issues":        snap.Issues,
		"adapters":      providers.Adapters(),
	}
	if rt := snap.Config.Routing; rt.Enabled || len(rt.VirtualModels) > 0 {
		models := router.Status(rt, s.router)
		enrichRoutingViews(models, rt, s.catalog)
		out["routing"] = map[string]any{
			"enabled":      rt.Enabled,
			"models":       models,
			"stream_reads": s.router.StreamReads(),
			"recent":       s.router.Recent(32),
		}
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
