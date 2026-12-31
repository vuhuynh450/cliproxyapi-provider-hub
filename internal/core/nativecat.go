package core

// nativecat.go — service-side wiring for the P03 host.model.catalog
// cache (docs/P03_DESIGN.md §2/§5).
//
// The cache itself lives in internal/core/catalog (NativeCatalog); this
// file owns the two service concerns around it:
//
//   - refreshNativeCatalog: the ONLY refresh driver. Called from the
//     sync worker (nativeTick timer + the tail of every full/push pass)
//     — never from request paths, never under mgmtMu.
//   - publish invalidation: when a refresh changes the EFFECTIVE
//     publish metadata of an enabled routing target, every enabled
//     instance gets a catalog push so smart/* aliases republish with
//     the new metadata (catalog_rev bump -> host re-runs
//     model.for_auth). P03-R M1 replaced the provider-grain check
//     (RefreshDue's changed list intersected with needed providers —
//     a tautology, since changed ⊆ NativeProviders(cfg) always) with
//     the effective-metadata signature: catalog.NativeMetaSignature
//     over the committed config. The signature is ALSO the publish
//     salt (catalogMetaSalt) mixed into every publish fingerprint, so
//     a metadata change republish-happens even when an invalidation
//     push is coalesced away by a covering full pass (P03-R H1).

import (
	"context"
	"sort"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// refreshNativeCatalog refreshes every native provider the committed
// config needs, then runs the publish-invalidation check. Runs on the
// sync worker goroutine (or a drained-test goroutine calling
// nativeTick); metaMu guards the signature/salt fields against the
// worker's native timer firing concurrently with a test-driven tick.
func (s *Service) refreshNativeCatalog(ctx context.Context) {
	if s.nativecat == nil || s.syncStopped.Load() {
		return
	}
	cfg := s.current().Config
	s.nativecat.RefreshDue(ctx, catalog.NativeProviders(cfg))

	// Effective-metadata signature over the committed config: covers
	// every enabled alias's enabled targets (native AND custom — a
	// discovery-metadata change is equally publish-relevant) plus the
	// alias aggregates. Computed AFTER the refresh so it sees the
	// freshest cache generation.
	sig := catalog.NativeMetaSignature(cfg, s.metaView(cfg))

	s.metaMu.Lock()
	first := !s.nativeMetaSigSet
	changed := !first && sig != s.nativeMetaSig
	s.nativeMetaSig = sig
	s.nativeMetaSigSet = true
	s.catalogMetaSalt = sig
	if !changed {
		s.metaMu.Unlock()
		return // baseline or unchanged metadata generation — nothing to republish
	}
	// A metadata change may alter what any enabled instance publishes:
	// schedule one push job covering the whole surface (alias
	// aggregates can shift from any single target's provider). The
	// salt bump ALSO makes the next full pass's fingerprint compare
	// fail, so even a coalesced-away push job cannot lose the
	// republish (P03-R H1).
	s.nativeRepublishes.Add(1)
	// One push job covers the whole republish: every enabled instance
	// gets its catalog push, and the job tail always runs
	// touchRoutingRecord — under routing.independent the record is the
	// smart/* owner and MUST restamp even when zero custom instances
	// exist (P02/P03: metadata freshness reaches the record through
	// catalog_rev, not through any instance file). The enqueue stays
	// inside metaMu so the salt commit and the invalidation signal are
	// atomic against a concurrent tick.
	s.enqueueCatalogPushAll(enabledInstanceIDs(cfg))
	s.metaMu.Unlock()
	// Test interleave point (P03-R H1): runs while the just-enqueued
	// push job is still pending — a job enqueued here is covered by it.
	// Deliberately OUTSIDE metaMu: the hook may drive service paths that
	// themselves need the lock (a Configure→waitSync from the test would
	// deadlock against the worker otherwise — P03-R2).
	if s.postInvalidationHook != nil {
		s.postInvalidationHook()
	}
}

// enabledInstanceIDs lists the non-disabled instance ids of cfg,
// sorted — the publish set for invalidation pushes.
func enabledInstanceIDs(cfg config.Config) []string {
	ids := make([]string, 0, len(cfg.Instances))
	for id, inst := range cfg.Instances {
		if inst != nil && !inst.Disabled {
			ids = append(ids, id)
		}
	}
	// sort.Strings keeps the push order deterministic (matches
	// pushAllEnabledCatalogs).
	sort.Strings(ids)
	return ids
}
