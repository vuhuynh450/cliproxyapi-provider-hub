package core

// P01.2 — credential preservation while an overlay commit's durability
// is UNCONFIRMED (post-rename dirsync failure).
//
// The gap this closes: confirmOverlayCommit reports committed=true +
// persist_unconfirmed when the rename landed but the directory fsync
// failed (verify MATCH or verify UNREADABLE). The mutation is adopted
// in RAM and re-applied, so the sync worker's ordinary reconcile sees
// the "removed" instance/key as gone and prunes its credential files —
// but the overlay dirent was never fsynced. A power loss can then
// resurrect the OLD overlay (instance back) while its credentials are
// already deleted: "instance sống credential chết".
//
// The fix separates REVOCATION from PHYSICAL DELETION:
//
//   - Revocation stays immediate: reapplyFromOverlay already drops the
//     deleted instance / dropped key / disabled flag from the effective
//     config, so ModelsForAuth and ParseAuth stop serving it at once —
//     and Classify reports TrustKeyDropped for a signed credential
//     whose key left the effective keyset, so CheckBinding rejects
//     execution even while the file is still held on disk (P01.2-R F3:
//     revocation must not wait for physical deletion in EITHER
//     direction — held or clean commit).
//   - Physical deletion is HELD: every worker path that could remove or
//     overwrite the affected credentials (reconcile signed-prune,
//     pruneRemovedInstances, disabled-flag rewrite, catalog push
//     re-save) skips them until the commit is re-confirmed durable.
//   - Re-confirmation is bounded and event-driven: a clean commit
//     (rename + dirsync verified) confirms EVERY earlier pending
//     mutation — one directory fsync covers all prior dirents; the
//     worker's probe tick and every completed pass also retry
//     reconfirmUnconfirmed, which re-reads the file and re-runs the
//     directory fsync. On success the holds clear and a dedicated
//     CLEANUP pass runs the real prune/flag-rewrite (the original
//     mutation's pass already ran with the holds in place, and the
//     releasing commit's own pass carries its own prevCfg/pruneIDs —
//     P01.2-R F1/F2); on divergence overlayRefresh adopts disk truth
//     and stale holds self-invalidate.
//
// Holds are generation-safe: they are validated against the COMMITTED
// overlay (s.ov), not just the instance id — a re-created instance, a
// re-added key or a reverted flag makes the hold stale and it is
// dropped, so an old delete can never apply to a new same-id instance.
//
// All hold state is guarded by mgmtMu. The sync worker consults the
// hold* helpers which take mgmtMu briefly — never held across host
// calls (P01a lock rules preserved).

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// credHoldKind classifies which credential effect an unconfirmed
// commit must hold.
type credHoldKind int

const (
	// holdDelete: the instance was deleted — hold EVERY provider-hub
	// file claiming it (signed minted, signed ad-hoc, unsigned ad-hoc):
	// reconcile's unknown-instance prune, pruneRemovedInstances and the
	// catalog-push re-save (which would signal the host to retract).
	holdDelete credHoldKind = iota
	// holdKeyDrop: a key was removed from an instance's keyset — hold
	// the SIGNED credential files for that (instance,key) pair only
	// (reconcile's dropped-key prune). Unsigned ad-hoc files of a
	// removed key are never pruned by reconcile anyway.
	holdKeyDrop
	// holdDisable: the disabled flag changed — hold the disabled-flag
	// rewrite AND the catalog push for the instance until confirmed,
	// so an unconfirmed disable cannot leave a file marked disabled
	// for a commit that may be lost (and vice versa for enable).
	holdDisable
)

// credHold is one pending credential-preservation obligation.
type credHold struct {
	kind     credHoldKind
	id       string // instance id (all kinds)
	key      string // holdKeyDrop only: the dropped upstream key
	disabled bool   // holdDisable only: the committed flag value
	seq      uint64 // unique commit sequence (diagnostics)
}

// holdStillValid reports whether the hold still reflects the committed
// EFFECTIVE state (s.current() — the post-commit snapshot every
// reapply maintains). A hold is stale — and dropped — as soon as a
// later committed mutation changed the reality it protects:
//
//	holdDelete:  the instance is absent from the effective config —
//	             re-created (managed or config-owned, even disabled)
//	             makes it stale.
//	holdKeyDrop: the key is absent from the instance's current Keys —
//	             a re-added key, or the instance itself gone, stales it.
//	holdDisable: the instance's current Disabled flag still equals
//	             h.disabled (the effective value recorded at commit).
//
// Caller holds mgmtMu.
func (s *Service) holdStillValid(h credHold) bool {
	inst := s.current().Config.Instances[h.id]
	switch h.kind {
	case holdDelete:
		return inst == nil
	case holdKeyDrop:
		if inst == nil {
			return false
		}
		for _, k := range inst.Keys {
			if k == h.key {
				return false // key re-added — hold stale
			}
		}
		return true
	case holdDisable:
		return inst != nil && inst.Disabled == h.disabled
	}
	return false
}

// pruneStaleHolds drops holds whose committed state moved on. Caller
// holds mgmtMu.
func (s *Service) pruneStaleHolds() {
	for k, h := range s.pendingHolds {
		if !s.holdStillValid(h) {
			delete(s.pendingHolds, k)
		}
	}
}

// recordUnconfirmedHolds diffs the PRE-commit committed overlay against
// the candidate that was just renamed into place and registers a hold
// for every credential-affecting difference. Called from overlayCommit
// ONLY on the committed+uncertain outcome; `before` is the committed
// overlay captured BEFORE the commit attempt (s.ov may already have
// been adopted by confirmOverlayCommit, so the caller passes the
// pre-commit clone).
//
// The diff runs against EFFECTIVE state, not just overlay entries:
//
//   - "gone after" = no managed spec in `after` AND the id absent from
//     the base YAML — only then is the instance really deleted (a
//     config-owned instance survives overlay-entry removal; a managed
//     spec always keeps it live even when disabled).
//   - before-keys/before-disabled come from the pre-mutation effective
//     snapshot (s.current() — overlayCommit runs BEFORE the mutation's
//     reapply, so it still holds pre-mutation state). This covers the
//     config-owned→managed conversion where dropped CONFIG keys must
//     be held exactly like dropped spec keys.
//
// Caller holds mgmtMu.
func (s *Service) recordUnconfirmedHolds(before, after overlay) {
	if s.pendingHolds == nil {
		s.pendingHolds = map[string]credHold{}
	}
	// First hold of a pending window captures the pre-mutation effective
	// config: overlayCommit runs BEFORE the mutation's reapply, so
	// s.current() is still the pre-mutation snapshot. The reconfirm
	// cleanup pass uses it as prevCfg so flag transitions inside the
	// held window are detected correctly.
	if len(s.pendingHolds) == 0 {
		s.holdBaseCfg = s.current().Config
	}
	// Base membership decides whether an overlay-less id is really
	// gone: the overlay can add/override/disable base instances but
	// never delete them.
	baseCfg, _, _ := config.Parse(s.baseYAML())
	baseHas := func(id string) bool { return baseCfg.Instances[id] != nil }
	beforeSnap := s.current()

	s.holdSeq++
	seq := s.holdSeq
	add := func(h credHold) {
		h.seq = seq
		s.pendingHolds[fmt.Sprintf("%d:%d:%s:%s", seq, h.kind, h.id, h.key)] = h
	}

	ids := make(map[string]struct{}, len(before.Instances)+len(after.Instances))
	for id := range before.Instances {
		ids[id] = struct{}{}
	}
	for id := range after.Instances {
		ids[id] = struct{}{}
	}
	for id := range ids {
		afterE := after.Instances[id]
		managedAfter := afterE != nil && afterE.Spec != nil
		if !managedAfter && !baseHas(id) {
			// No managed spec and no base entry → the instance is gone
			// from the effective config. Hold the delete only if it was
			// live before (a before/after pair both absent is a no-op).
			beforeE := before.Instances[id]
			managedBefore := beforeE != nil && beforeE.Spec != nil
			if managedBefore || beforeSnap.Config.Instances[id] != nil {
				add(credHold{kind: holdDelete, id: id})
			}
			continue
		}
		// Live after: disabled-flag transition → disable hold. The
		// before/after values are EFFECTIVE disabled states — for a
		// managed spec that's spec.Disabled || entry.Disabled (the base
		// instance is fully replaced); for a tombstone/no entry it's
		// base.Disabled || entry.Disabled.
		beforeInst := beforeSnap.Config.Instances[id]
		beforeDisabled := beforeInst != nil && beforeInst.Disabled
		var afterDisabled bool
		if managedAfter && afterE.Spec != nil {
			afterDisabled = afterE.Disabled || afterE.Spec.Disabled
		} else {
			if bi := baseCfg.Instances[id]; bi != nil {
				afterDisabled = bi.Disabled
			}
			if afterE != nil {
				afterDisabled = afterDisabled || afterE.Disabled
			}
		}
		if beforeDisabled != afterDisabled {
			add(credHold{kind: holdDisable, id: id, disabled: afterDisabled})
		}
		// Key-set shrink → per-key drop holds. The comparison runs on
		// EFFECTIVE keys in BOTH directions (P01.2-R F6):
		//   - managed spec after → effective keys = spec.Keys;
		//   - otherwise → effective keys = base keys (a removed managed
		//     entry RESTORES base keys — an expansion, never a drop).
		// before-keys mirror the same rule against the PRE-commit
		// overlay: a managed before-spec's keys, else base keys. This
		// covers RemoveInstanceKey/UpdateInstance shrink AND the
		// config-owned→managed conversion where dropped CONFIG keys
		// must be held exactly like dropped spec keys.
		var afterKeys []string
		if managedAfter && afterE.Spec != nil {
			afterKeys = afterE.Spec.Keys
		} else if bi := baseCfg.Instances[id]; bi != nil {
			afterKeys = bi.Keys
		}
		var beforeKeys []string
		if beforeE := before.Instances[id]; beforeE != nil && beforeE.Spec != nil {
			beforeKeys = beforeE.Spec.Keys
		} else if beforeInst != nil {
			beforeKeys = beforeInst.Keys
		}
		if len(beforeKeys) > 0 {
			afterSet := make(map[string]bool, len(afterKeys))
			for _, k := range afterKeys {
				afterSet[k] = true
			}
			for _, k := range beforeKeys {
				if !afterSet[k] {
					add(credHold{kind: holdKeyDrop, id: id, key: k})
				}
			}
		}
	}
}

// holdRelease is what a hold-releasing event (clean commit or
// re-confirmation) must hand to the sync worker: the instance IDs whose
// deletes were held (→ pruneRemovedInstances) and the effective config
// captured BEFORE the first held mutation (→ prevCfg, so disabled→
// enabled transitions inside the held window still fire needClear).
// P01.2-R F1/F2: releasing holds WITHOUT this cleanup leaks held
// ad-hoc files forever and strands disabled:true flags.
type holdRelease struct {
	deletes []string
	baseCfg config.Config
}

// clearHoldsForCleanCommit drops every pending hold and returns the
// cleanup the release owes the worker: a fully clean commit (rename +
// dirsync verified) fsyncs the directory, which makes EVERY earlier
// dirent durable too — all pending mutations are confirmed at once.
// The held deletes and flag/key transitions still need a REAL pass —
// the original mutation's pass already ran with the holds in place,
// and the releasing commit's own pass carries ITS prevCfg/pruneIDs,
// not the held ones (P01.2-R F1/F2). Caller holds mgmtMu.
func (s *Service) clearHoldsForCleanCommit() *holdRelease {
	if len(s.pendingHolds) == 0 {
		return nil
	}
	rel := &holdRelease{baseCfg: s.holdBaseCfg}
	for _, h := range s.pendingHolds {
		if h.kind == holdDelete {
			rel.deletes = append(rel.deletes, h.id)
		}
	}
	// Dedup: repeated delete/re-create/delete cycles can leave several
	// holds for the same id.
	rel.deletes = mergeIDs(rel.deletes, nil)
	s.pendingHolds = map[string]credHold{}
	s.holdBaseCfg = config.Config{}
	return rel
}

// holdInstanceDelete reports whether an instance-delete hold is
// pending — the worker must not touch ANY of its credential files.
// Stale holds are pruned first so a re-created instance is never
// blocked by a dead hold. Caller must NOT hold mgmtMu.
func (s *Service) holdInstanceDelete(id string) bool {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	s.pruneStaleHolds()
	for _, h := range s.pendingHolds {
		if h.kind == holdDelete && h.id == id {
			return true
		}
	}
	return false
}

// holdBlocksInstanceFiles reports whether the worker must skip ALL
// file mutations (flag rewrite + catalog push) for the instance:
// a pending delete, or a pending disable-flag change. Caller must NOT
// hold mgmtMu.
func (s *Service) holdBlocksInstanceFiles(id string) bool {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	s.pruneStaleHolds()
	for _, h := range s.pendingHolds {
		if h.id != id {
			continue
		}
		if h.kind == holdDelete || h.kind == holdDisable {
			return true
		}
	}
	return false
}

// holdKeyDrop reports whether the (instance,key) pair's SIGNED
// credential files are held — reconcile must not prune them.
// Caller must NOT hold mgmtMu.
func (s *Service) holdKeyDrop(instance, key string) bool {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	s.pruneStaleHolds()
	for _, h := range s.pendingHolds {
		if h.kind == holdKeyDrop && h.id == instance && h.key == key {
			return true
		}
	}
	return false
}

// hasPendingHolds reports whether any credential hold is outstanding —
// drives the worker's reconfirm retry and the /status surface.
// Caller must NOT hold mgmtMu.
func (s *Service) hasPendingHolds() bool {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	return len(s.pendingHolds) > 0
}

// pendingHoldViews renders the /status surface: one entry per live
// hold. Stale holds are pruned first so the surface never reports a
// hold whose committed state already moved on (P01.2-R F7). Caller
// holds mgmtMu (via overlayStatus).
func (s *Service) pendingHoldViews() []map[string]any {
	s.pruneStaleHolds()
	if len(s.pendingHolds) == 0 {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(s.pendingHolds))
	for _, h := range s.pendingHolds {
		kind := ""
		switch h.kind {
		case holdDelete:
			kind = "delete"
		case holdKeyDrop:
			kind = "key_drop"
		case holdDisable:
			kind = "disable"
		}
		m := map[string]any{
			"kind":     kind,
			"instance": h.id,
			"seq":      h.seq,
		}
		if h.kind == holdKeyDrop {
			m["key"] = auth.MaskKey(h.key)
		}
		if h.kind == holdDisable {
			m["disabled"] = h.disabled
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		ai, _ := out[i]["seq"].(uint64)
		aj, _ := out[j]["seq"].(uint64)
		return ai < aj
	})
	return out
}

// reconfirmUnconfirmed is the bounded re-confirmation driver (P01.2):
// while credential holds are pending it re-reads the overlay file and,
// when the on-disk bytes still equal the last committed content,
// re-runs the directory fsync. Success means the dirent is durable →
// holds clear and the next worker pass prunes for real. Divergence
// (external writer, vanished file) is adopted via overlayRefresh —
// disk is truth and stale holds self-invalidate on the next pass.
//
// Called from the sync worker (probe tick + after every completed
// pass) and directly by tests. It NEVER waits on a sync pass itself —
// the reapply it may trigger enqueues one for the next loop iteration.
// No host calls: local-file I/O only (P01b).
func (s *Service) reconfirmUnconfirmed() {
	if s.syncStopped.Load() {
		return
	}
	s.mgmtMu.Lock()
	if len(s.pendingHolds) == 0 {
		s.mgmtMu.Unlock()
		return
	}
	s.pruneStaleHolds()
	if len(s.pendingHolds) == 0 {
		s.mgmtMu.Unlock()
		return
	}
	dir := s.authDir()
	if dir == "" {
		s.mgmtMu.Unlock()
		return // auth-dir unknown — nothing durable to confirm yet
	}
	path := filepath.Join(dir, overlayFileName)
	cur, rerr := s.readOverlayFile(path)
	switch {
	case rerr == nil && bytes.Equal(cur, s.ovDisk):
		// Content verified present on disk — for the UNREADABLE-verify
		// case this re-read IS the verification the commit could not
		// perform. The only missing piece is dir durability: re-run the
		// fsync; success confirms EVERY pending dirent (one directory
		// fsync covers all of them). The confirmed deletes then need a
		// REAL prune pass — the original mutation's pass already ran
		// (with the holds in place), so enqueue a cleanup pass carrying
		// the held delete IDs and the pre-hold baseline config.
		if err := s.fsyncOverlayDir(dir); err == nil {
			n := len(s.pendingHolds)
			rel := s.clearHoldsForCleanCommit()
			s.ovUnconfirmed = false
			s.ovLastErr = ""
			s.logf("info", "provider-hub: overlay durability re-confirmed — %d credential hold(s) released", n)
			if rel != nil {
				// F4: enqueue INSIDE mgmtMu — the lock order
				// mgmtMu → worker.mu is consistent everywhere, and
				// enqueueing before unlock closes the window where a
				// concurrent re-create could enqueue ahead of the
				// cleanup and get its fresh files pruned by stale
				// pruneIDs.
				prev := rel.baseCfg
				if prev.Instances == nil {
					prev = s.current().Config
				}
				s.enqueueFullSync(s.current().Config, prev, rel.deletes...)
			}
		}
		s.mgmtMu.Unlock()
		return
	case rerr == nil || errors.Is(rerr, fs.ErrNotExist):
		// Diverged or vanished — disk is truth. Adopt it; holds that no
		// longer match the committed state self-invalidate. The
		// unconfirmed flag resets too: the last commit's outcome is now
		// moot — disk content is what runs (P01.2-R F7).
		before := cloneOverlay(s.ov)
		s.overlayRefresh()
		s.ovUnconfirmed = false
		if !overlayEqual(before, s.ov) {
			s.reapplyFromOverlay() // waiter dropped — worker-side caller
		}
		s.mgmtMu.Unlock()
		return
	default:
		// Unreadable — cannot verify; holds stay, retry next tick.
		s.mgmtMu.Unlock()
		return
	}
}
