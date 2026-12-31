package core

// routing_record.go — P02 sync worker step + /status surface for the
// plugin-owned routing record (docs/P02_ARCHITECTURE.md §3, §6.3, §7).
//
// syncRoutingRecord runs on the sync worker inside every full pass,
// AFTER reconcileAuthsFor (secret ring bound, auth-dir memo fed by the
// AuthList) — never on the synchronous mutation path. It converges the
// single provider-hub.routing.json file to the desired state derived
// from the pass's committed config:
//
//   - routing.independent OFF: never mint and never delete — but a
//     verified record left enabled is converged to disabled:true so the
//     host re-runs for_auth and drops the stale smart/* registration
//     (P02-D2R F1). Foreign/unverifiable files are left untouched; with
//     no record on disk the pass costs one AuthList and zero writes.
//   - ON: mint when missing (only with trustworthy auth-dir + bound
//     secret), rewrite when the publishable content drifted, leave a
//     foreign/unverifiable file alone and report conflict.
//
// P05.1 F1 (phương án B): "absent from AuthList" is NOT proof the file
// is gone — the host may drop the entry while bytes remain on disk.
// syncRoutingRecord therefore CLASSIFIES the canonical path
// (<auth-dir>/provider-hub.routing.json) directly on every pass:
// os.Lstat (never follows symlinks — a dangling link is still a link),
// regular-file check, then signature re-verification against the
// current secret ring. Outcomes:
//
//   - absent       -> genuinely missing: mint when the usual
//                     preconditions hold (independent ON, alias
//                     publishable, auth-dir + durable secret bound).
//   - verified-ours-> re-sync idempotently through the same
//                     needs-write compare (a host-dropped entry gets
//                     re-published so the host re-learns the file).
//   - foreign      -> regular file whose content fails ownership
//                     verification — empty/broken JSON, bad sig, wrong
//                     schema, foreign document: conflict/foreign_file,
//                     bytes preserved, never adopted/renamed/deleted.
//   - unverifiable -> exists but cannot be proven either way (symlink,
//                     directory or other non-regular file, non-canonical
//                     listed path, I/O error incl. unreadable, unknown
//                     auth-dir): pending/record_unverified — NEVER
//                     written, retried only by the normal sync cadence
//                     (no periodic retry — L2).
//
// Check-write constraint: the SDK exposes no conditional/atomic write,
// so before every AuthSave the probe re-verifies the file is unchanged
// since classification (Lstat identity + byte compare). A mid-pass
// change aborts THIS write (pending/record_changed); the next sync
// pass re-classifies. This is best-effort TOCTOU mitigation — it does
// NOT claim atomicity beyond what is proven.
//
// Change detection compares DESIRED vs ON-DISK content every pass —
// never a cached "already wrote" flag — because the host may rewrite
// volatile fields (disabled, catalog_rev) between passes. The compare
// covers {disabled, published-set, spec_fp}: spec_fp carries
// routingFingerprint(cfg.Routing) so alias-metadata changes re-save the
// record (catalog_rev bump → host re-runs model.for_auth) even when the
// published name set is unchanged. catalog_rev itself is never read as
// an ordering/validity signal.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// recordSyncState is the worker-published routing-record status snapshot
// consumed by statusPayload (atomic.Value — worker writes, readers load
// without locks).
type recordSyncState struct {
	// State is one of "synced", "pending", "conflict", "disabled".
	State string
	// Reason qualifies pending/conflict ("" otherwise):
	// auth_dir_unknown | secret_unbound | foreign_file |
	// record_unverified | record_changed | save_failed |
	// independent_off | not_synced.
	Reason string
	// Published is the desired enabled-alias set at last sync (sorted).
	Published []string
	// HostDropped records whether the last pass saw NO usable host
	// entry for the canonical record name (P05.1 F1). Worker-internal
	// bookkeeping for the re-publish check below — not surfaced in
	// /status.
	HostDropped bool
	// FileSeen latches on the first pass that finds ANY file at the
	// canonical path — the plugin has observed record bytes on disk.
	// Together with HostDropped it bounds the re-publish check to
	// genuine drop episodes (a never-minted path owes nothing).
	FileSeen bool
	// RepublishOwed marks an unfinished host-drop episode: record
	// bytes exist on disk (FileSeen), the host lists no usable entry,
	// and one re-publish through AuthSave is still owed so the host
	// re-learns the file. Armed by noteHostObservation while a seen
	// file stays dropped AND RepublishDone is clear; consumed by the
	// recordOwn branch (which additionally requires the record
	// enabled — a disabled record serves nothing).
	RepublishOwed bool
	// RepublishDone latches once the drop episode's re-publish write
	// has been DELIVERED (noteRecordSaved with republish intent — M2:
	// only a hostDropped recordOwn-branch write counts; a touch stamp
	// or drift save with nothing owed never latches it). It is what
	// makes the re-sync idempotent: after our AuthSave lands, Done
	// latches so a host that persistently drops the entry never
	// triggers another write; a FAILED write leaves it clear so the
	// next pass retries. Cleared only when the host entry reappears
	// (new episode on the next drop).
	RepublishDone bool
}

// enabledAliasNames returns the sorted enabled alias names — the
// record's `published` bookkeeping set.
func enabledAliasNames(rt config.Routing) []string {
	aliases := make([]string, 0, len(rt.VirtualModels))
	for alias, vm := range rt.VirtualModels {
		if vm != nil && vm.Enabled {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	return aliases
}

// recordContentDrift reports whether the on-disk record's CONTENT
// differs from desired: disabled flag, published set, or the unsalted
// routing-spec fingerprint. This is the verdict touchRoutingRecord
// needs — a push job exists to restamp, so salt drift must NOT skip it
// (P03-R2: meta_salt drift is precisely the signal the restamp exists
// to propagate; treating it as drift would make touch skip exactly when
// it is needed). syncRoutingRecord uses the wider recordNeedsWrite,
// which adds the salt leg on top of this content check.
func recordContentDrift(rec *auth.RoutingRecord, published []string, disabled bool, specFP string) bool {
	if rec.Disabled != disabled {
		return true
	}
	if rec.SpecFP != specFP {
		return true
	}
	if len(rec.Published) != len(published) {
		return true
	}
	for i := range rec.Published {
		if rec.Published[i] != published[i] {
			return true
		}
	}
	return false
}

// recordNeedsWrite reports whether the on-disk record differs from the
// desired publishable state. It folds TWO independent verdicts (P03-R2
// H1):
//
//   - CONTENT drift — disabled flag, published set, or the UNSALTED
//     routing-spec fingerprint (spec_fp). This is the "does the record
//     describe different routing semantics" check; it must stay unsalted
//     because a salted compare would make every metadata refresh look
//     like content drift and defeat the touch-path's skip (a push-job
//     touch exists precisely to restamp WITHOUT content change).
//   - RESTAMP drift — meta_salt, the effective publish-metadata
//     signature (catalog.NativeMetaSignature). spec_fp cannot see
//     native/discovery metadata, so without this leg a metadata change
//     under an unchanged routing spec would never rewrite the record:
//     catalog_rev stays flat, the host never re-runs model.for_auth,
//     and smart/* serves stale metadata forever — including when the
//     invalidation push was coalesced away by a covering full pass.
//
// catalog_rev and sig are excluded by construction (rev is a write
// stamp, sig is derived from the immutable fields covered by
// `published`). A salt mismatch with identical content is a pure
// restamp: same published/spec_fp, fresh catalog_rev + meta_salt.
func recordNeedsWrite(rec *auth.RoutingRecord, published []string, disabled bool, specFP, metaSalt string) bool {
	if rec.MetaSalt != metaSalt {
		return true
	}
	return recordContentDrift(rec, published, disabled, specFP)
}

// setRecordStatus publishes the worker's latest record-sync outcome for
// /status. Worker goroutine only. HostDropped/FileSeen/
// RepublishOwed/RepublishDone carry over from the previous state —
// they are episode bookkeeping owned by
// noteHostObservation/noteRecordSaved, not by the status reason.
func (s *Service) setRecordStatus(state, reason string, published []string) {
	st := recordSyncState{
		State:     state,
		Reason:    reason,
		Published: append([]string(nil), published...),
	}
	if v := s.recordState.Load(); v != nil {
		old := v.(recordSyncState)
		st.HostDropped = old.HostDropped
		st.FileSeen = old.FileSeen
		st.RepublishOwed = old.RepublishOwed
		st.RepublishDone = old.RepublishDone
	}
	s.recordState.Store(st)
}

// noteHostObservation records the raw host-drop observation for this
// pass (P05.1 F1): whether the canonical entry is absent/empty
// (dropped) and whether ANY file exists at the canonical path
// (fileSeen — any non-absent classification). FileSeen latches for
// the service boot: once record bytes have been observed on disk, a
// later absent entry is a genuine drop episode, not a first mint.
// The episode flags are maintained here: RepublishOwed arms while a
// seen file stays dropped and no re-publish has been delivered yet
// (RepublishDone clear — a FAILED write keeps it armed for the next
// pass); both clear when the entry reappears, so a later drop starts
// a fresh episode. The recordOwn branch consumes Owed only for
// verified enabled records — foreign/unverifiable bytes never reach
// it. RepublishDone itself is latched by noteRecordSaved ONLY on a
// write carrying republish intent (M2) — see writeRoutingRecord.
// Called once per pass right after classification. Worker
// goroutine only; status fields are untouched — the pass's own
// setRecordStatus/writeRoutingRecord call publishes them.
func (s *Service) noteHostObservation(fileSeen, dropped bool) {
	st := recordSyncState{}
	if v := s.recordState.Load(); v != nil {
		st = v.(recordSyncState)
	}
	if fileSeen {
		st.FileSeen = true
	}
	st.HostDropped = dropped
	if dropped {
		if st.FileSeen && !st.RepublishDone {
			st.RepublishOwed = true
		}
	} else {
		// Entry (re)appeared: the drop episode is over.
		st.RepublishOwed = false
		st.RepublishDone = false
	}
	s.recordState.Store(st)
}

// noteRecordSaved publishes the synced outcome after a successful
// record AuthSave: State=synced; RepublishDone latches ONLY when the
// write carried real republish intent (republish=true — a hostDropped
// pass whose write was the owed re-publish). A stamp with nothing owed
// — the first mint while the host has not listed yet, a content-drift
// save on a listed entry, or a touchRoutingRecord refresh stamp — must
// NOT consume the episode: if RepublishOwed is armed by an in-flight
// drop episode, latching Done here would wedge smart/* until the next
// config change (M2). HostDropped/FileSeen carry over: the host may
// not have re-listed the entry yet, and the bytes are still on disk.
// Worker goroutine only.
func (s *Service) noteRecordSaved(published []string, republish bool) {
	st := recordSyncState{
		State:     "synced",
		Published: append([]string(nil), published...),
	}
	if v := s.recordState.Load(); v != nil {
		old := v.(recordSyncState)
		st.HostDropped = old.HostDropped
		st.FileSeen = old.FileSeen
		if republish {
			st.RepublishDone = true
		} else {
			st.RepublishDone = old.RepublishDone
		}
	}
	s.recordState.Store(st)
}

// routingRecordPendingReason returns the F2-A wait reason: minting is
// only allowed once auth-dir is discovered AND the secret ring is bound
// to the persisted file — an ephemeral-secret signature would die on
// the next boot.
func (s *Service) routingRecordPendingReason() string {
	if s.authDir() == "" {
		return "auth_dir_unknown"
	}
	if !s.sec.Bound() {
		return "secret_unbound"
	}
	return ""
}

// syncRoutingRecord converges provider-hub.routing.json to the desired
// state for cfg (the pass's committed config). Returns a RETRYABLE error
// only for host.auth.list/read/save failures — logic outcomes (foreign
// file, pending preconditions, disabled desired) are recorded in
// recordState and never fail the pass.
func (s *Service) syncRoutingRecord(cfg config.Config) error {
	// skipMint gates every auth-file mutation (tests opt out of
	// host.auth.*); a nil host has nothing to converge. independent OFF
	// is NOT an early return anymore: a record minted while ON must be
	// converged to disabled:true or the host keeps its stale smart/*
	// registration forever (P02-D2R F1).
	if s.skipMint || s.host == nil {
		return nil
	}
	s.sec.Ensure() // reconcile already ran it; cheap no-op when bound

	published := enabledAliasNames(cfg.Routing)
	disabled := !(cfg.Routing.Enabled && len(published) > 0)
	specFP := routingFingerprint(cfg.Routing)
	// metaSalt is the restamp leg of the two-verdict compare (P03-R2
	// H1): the effective publish-metadata signature. Read once per pass
	// — metaSalt() is metaMu-guarded and cheap.
	metaSalt := s.metaSalt()

	entries, err := s.host.AuthList()
	if err != nil {
		s.setRecordStatus("pending", "save_failed", published)
		return fmt.Errorf("routing record: auth list: %w", err)
	}
	// Feed auth-dir into the secret ring AND the service memo: on a
	// zero-instance config no credential mint ever reveals it via
	// AuthSave, so without this the ring stays unbound and the record
	// can never be signed durably (P02 F2-A). The memo feed mirrors
	// reconcileAuthsFor — every auth-list observation resolves the
	// overlay path without another host call.
	if dir := authDirFromEntries(entries); dir != "" {
		s.authDirMemo.Store(dir)
		s.sec.NoteDir(dir)
	}
	var entry *auth.FileEntry
	for i := range entries {
		if entries[i].Name == auth.RoutingFileName {
			entry = &entries[i]
			break
		}
	}

	// hostDropped: the host's auth list has no usable entry for the
	// canonical name (absent or empty path). noteHostObservation (called
	// below, right after classification) maintains the drop-episode
	// state: ONE re-publish is owed per episode when a verified-ours
	// ENABLED record sits on disk — enough for the host to re-learn
	// the file, bounded so a host that persistently drops the entry
	// never triggers a write loop. An absent path is NOT a drop
	// episode (nothing to re-publish).
	hostDropped := entry == nil || entry.Path == ""

	// P05.1 F1: classify the canonical record path BEFORE any write
	// decision. "Absent from AuthList" is not proof of absence — the
	// host may drop the entry while bytes remain on disk, and a listed
	// Path outside the canonical file is not trusted either. Only a
	// signature-verified plugin document may be re-synced; anything
	// else is preserved untouched and reported.
	var probe *routingRecordProbe
	if entry != nil && entry.Path != "" {
		canonical := filepath.Join(s.authDir(), auth.RoutingFileName)
		if filepath.Clean(entry.Path) != filepath.Clean(canonical) {
			// Host lists the record name at a non-canonical path: the
			// entry cannot be trusted as the plugin's file. Report
			// unverifiable — never write, never adopt.
			s.logf("warn", "provider-hub: routing record entry path is not canonical — leaving file untouched")
			s.setRecordStatus("conflict", "foreign_file", published)
			return nil
		}
	}
	probe = s.classifyCanonicalRecord()

	// Track the host-drop observation for EVERY outcome — including
	// recordAbsent: "file seen before, entry now gone" is the drop
	// signal. fileSeen = any file exists at the canonical path;
	// dropped = no usable host entry. The re-publish itself is armed
	// AFTER the ownership verdict below — only recordOwn can satisfy
	// it.
	s.noteHostObservation(probe.state != recordAbsent, hostDropped)

	switch probe.state {
	case recordForeign:
		// Parseable JSON that fails ownership verification: claimed but
		// not provably ours — preserve bytes, report the conflict. The
		// host's auth.parse registers such files disabled, so they
		// cannot serve.
		s.logf("warn", "provider-hub: routing record at canonical path failed verification (%v) — leaving file untouched", probe.err)
		s.setRecordStatus("conflict", "foreign_file", published)
		return nil
	case recordUnverified:
		// Exists (or cannot be proven absent) but ownership cannot be
		// established: symlink, directory, empty/broken content, bad
		// signature, foreign document, unreadable file. NEVER write —
		// not even the OFF-disable converge, which requires proof the
		// file is ours. Retried by the normal sync cadence only.
		s.logf("warn", "provider-hub: routing record at canonical path is unverifiable (%v) — leaving file untouched", probe.err)
		s.setRecordStatus("pending", "record_unverified", published)
		return nil
	}

	if probe.state == recordAbsent {
		// Genuinely no file at the canonical path (Lstat IsNotExist).
		if disabled {
			// Desired-disabled with no file: do NOT create an empty auth
			// entry — the host has nothing to serve anyway. OFF reports
			// its own reason; ON-desired-disabled stays reason-less.
			reason := ""
			if !cfg.Routing.Independent {
				reason = "independent_off"
			}
			s.setRecordStatus("disabled", reason, published)
			return nil
		}
		if !cfg.Routing.Independent {
			// OFF + desired-enabled + no file: nothing to converge —
			// OFF never mints. (Unreachable today because desired-enabled
			// implies aliases exist, but keep the guard explicit.)
			s.setRecordStatus("disabled", "independent_off", published)
			return nil
		}
		if reason := s.routingRecordPendingReason(); reason != "" {
			s.setRecordStatus("pending", reason, published)
			return nil
		}
		return s.writeRoutingRecord(published, disabled, specFP, metaSalt, probe, false)
	}

	// recordOwn: signature-verified plugin document at the canonical
	// path — whether the host listed it or not. Re-sync idempotently
	// through the existing needs-write compare.
	rec := probe.rec
	wantWrite := false
	republish := false // true only for the owed host-drop re-publish write
	if cfg.Routing.Independent {
		// Host-drop re-publish (P05.1 F1): the entry is gone but
		// verified ENABLED bytes sit on disk, so one AuthSave
		// (catalog_rev bump) is the signal that makes the host
		// re-learn the file. RepublishOwed was armed by
		// noteHostObservation while the file stayed dropped; a
		// successful save carrying this intent latches RepublishDone
		// (noteRecordSaved), so a persistently-dropping host sees at
		// most one write — never a loop — while a FAILED write keeps
		// it armed for the next pass. An already-disabled record
		// serves nothing: nothing to re-learn. republish also marks
		// this write as the episode's re-publish for noteRecordSaved —
		// a drift write in the same pass counts too (it IS the
		// re-publish).
		republishOwed := false
		if v := s.recordState.Load(); v != nil {
			republishOwed = v.(recordSyncState).RepublishOwed
		}
		republish = hostDropped && !rec.Disabled && republishOwed
		wantWrite = republish ||
			recordNeedsWrite(rec, published, disabled, specFP, metaSalt)
	} else {
		// OFF convergence (P02-D2R F1): the record is verified ours —
		// rewrite it disabled:true so the host re-runs for_auth and
		// unregisters the stale smart/* claimants before custom
		// credentials resume publishing them. Already-disabled is a
		// no-op: published/spec_fp drift on an inert file is not worth
		// a write (the next ON pass converges content anyway). Never
		// mint here — a verified file exists by construction.
		wantWrite = !rec.Disabled
	}
	if !wantWrite {
		if !cfg.Routing.Independent {
			s.setRecordStatus("disabled", "independent_off", published)
		} else {
			s.setRecordStatus("synced", "", published)
		}
		return nil
	}
	if reason := s.routingRecordPendingReason(); reason != "" {
		// Cannot sign durably (ephemeral secret would invalidate the
		// file next boot) — leave the verified file as-is.
		s.setRecordStatus("pending", reason, published)
		return nil
	}
	return s.writeRoutingRecord(published, disabled || !cfg.Routing.Independent, specFP, metaSalt, probe, republish)
}

// ---------------------------------------------------------------------------
// canonical-path classification (P05.1 F1)
// ---------------------------------------------------------------------------

// recordProbeState classifies what sits at the canonical routing-record
// path (<auth-dir>/provider-hub.routing.json).
type recordProbeState int

const (
	// recordAbsent: Lstat returned IsNotExist — the file is genuinely
	// missing and minting is allowed (subject to the usual gates).
	recordAbsent recordProbeState = iota
	// recordOwn: a regular file whose content parses AND verifies
	// against the current secret ring — provably the plugin's record.
	recordOwn
	// recordForeign: a regular file whose content fails ownership
	// verification — unparseable/empty JSON, bad signature, wrong
	// schema, or a foreign document. Claimed-but-invalid: preserved,
	// reported as conflict (spec: conflict/foreign_file).
	recordForeign
	// recordUnverified: something exists at the path but ownership can
	// be proven neither way — symlink (incl. dangling), directory or
	// other non-regular file, empty/broken content, unreadable file,
	// unknown auth-dir, or a listed entry.Path that is not canonical.
	// NEVER written; retried by the normal sync cadence.
	recordUnverified
)

// routingRecordProbe is the classification snapshot taken before any
// write decision. raw+info carry the on-disk evidence so probeStill
// can prove the file did not change between classification and the
// pre-save re-check (best-effort TOCTOU mitigation — the SDK has no
// conditional write).
type routingRecordProbe struct {
	state recordProbeState
	rec   *auth.RoutingRecord // recordOwn only
	raw   []byte              // recordOwn/recordForeign: exact bytes read
	info  os.FileInfo         // Lstat result (never follows symlinks)
	err   error               // foreign parse error / unverified cause
}

// classifyCanonicalRecord inspects <authDir>/provider-hub.routing.json
// directly — independent of what host.auth.list reported. It NEVER
// follows symlinks (os.Lstat, not Stat) and NEVER reads non-regular
// files (a FIFO would block a reader forever).
//
//   - Lstat IsNotExist            -> recordAbsent (genuinely missing)
//   - Lstat other error           -> recordUnverified (cannot prove
//     absence — permission/IO errors are not "file missing")
//   - symlink / non-regular file  -> recordUnverified
//   - read error                  -> recordUnverified
//   - ParseRoutingRecord success  -> recordOwn
//   - ParseRoutingRecord failure  -> recordForeign
func (s *Service) classifyCanonicalRecord() *routingRecordProbe {
	dir := s.authDir()
	if dir == "" {
		// No trustworthy auth-dir: the canonical path cannot even be
		// named — unverifiable, never writable.
		return &routingRecordProbe{state: recordUnverified,
			err: errors.New("auth-dir unknown")}
	}
	path := filepath.Join(dir, auth.RoutingFileName)
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &routingRecordProbe{state: recordAbsent}
		}
		return &routingRecordProbe{state: recordUnverified, err: err}
	}
	probe := &routingRecordProbe{info: fi}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		// A symlink — even dangling — or a directory/FIFO/socket is
		// never the plugin's file and is never read (a FIFO read could
		// block forever).
		probe.state = recordUnverified
		probe.err = fmt.Errorf("not a regular file (mode %v)", fi.Mode())
		return probe
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		probe.state = recordUnverified
		probe.err = err
		return probe
	}
	probe.raw = raw
	rec, err := auth.ParseRoutingRecord(raw, s.sec.All())
	if err != nil {
		probe.state = recordForeign
		probe.err = err
		return probe
	}
	probe.state = recordOwn
	probe.rec = rec
	return probe
}

// probeStill reports whether the canonical record file is STILL in the
// state the probe observed — same Lstat identity (type/mode/size/mtime)
// AND byte-identical content. Called immediately before AuthSave: any
// drift (concurrent write, delete, replace, chmod) aborts THIS write;
// the next sync pass re-classifies. This is the check-write mitigation
// the contract requires — best-effort, NOT atomic: the SDK exposes no
// conditional write, so a change landing after this check and inside
// the host's own write path is only caught by writeRoutingRecord's
// post-save landed-verification on the error path.
func (p *routingRecordProbe) still(dir string) bool {
	if p == nil {
		return false
	}
	path := filepath.Join(dir, auth.RoutingFileName)
	fi, err := os.Lstat(path)
	if p.state == recordAbsent {
		// Still absent = safe to mint. Anything else (file appeared,
		// or an error we cannot classify) blocks the write.
		return os.IsNotExist(err)
	}
	if err != nil || fi == nil {
		return false // vanished or unreadable since classification
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return false
	}
	if p.info == nil || fi.Size() != p.info.Size() ||
		!fi.ModTime().Equal(p.info.ModTime()) || fi.Mode() != p.info.Mode() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return bytes.Equal(raw, p.raw)
}

// writeRoutingRecord mints/saves the record document with a fresh
// catalog_rev and reports the outcome. On AuthSave error it RE-READS
// the file first (host v8.1.40 writes disk before upsert — a
// write-then-error may have landed): matching on-disk content counts as
// success; divergence returns a retryable error so runWithRetry's next
// attempt reconciles against the fresh AuthList.
//
// probe is the classification snapshot from this pass (nil only for
// callers that never classified — touchRoutingRecord). When present,
// the canonical file is re-verified UNCHANGED immediately before
// AuthSave: a mid-pass modification aborts this write with
// pending/record_changed instead of clobbering bytes nobody proved
// stable. republish marks the write as the current drop episode's
// owed re-publish (P05.1 F1 + M2): only such a write may latch
// RepublishDone — every other caller passes false so a stamp can
// never consume an armed episode. worker goroutine only — never
// under mgmtMu.
func (s *Service) writeRoutingRecord(published []string, disabled bool, specFP, metaSalt string, probe *routingRecordProbe, republish bool) error {
	if probe != nil && !probe.still(s.authDir()) {
		// The file changed (or appeared/disappeared) between
		// classification and now — do NOT write this pass. The next
		// sync pass re-classifies and converges; reporting pending
		// keeps /status honest without a hot retry loop.
		s.setRecordStatus("pending", "record_changed", published)
		return nil
	}
	rev := s.catalogRev.Add(1)
	doc := auth.MintRoutingDoc(disabled, published, rev, specFP, metaSalt, s.sec.Active())
	if len(doc) == 0 {
		return errors.New("routing record: marshal failed")
	}
	savedPath, err := s.host.AuthSave(auth.RoutingFileName, doc)
	if err != nil {
		if s.routingRecordLanded(published, disabled, specFP, metaSalt) {
			s.logf("warn", "provider-hub: routing record save reported error but content landed: %v", err)
			s.noteAuthPath(savedPath)
			s.noteRecordSaved(published, republish)
			return nil
		}
		s.setRecordStatus("pending", "save_failed", published)
		return fmt.Errorf("routing record save: %w", err)
	}
	s.noteAuthPath(savedPath) // first save may reveal auth-dir
	s.noteRecordSaved(published, republish)
	return nil
}

// routingRecordLanded re-lists and re-reads the canonical record file,
// reporting whether the on-disk content now matches the desired state
// (signature-valid AND publishable-content equal). Used only after an
// AuthSave error to distinguish write-then-error from real failure.
func (s *Service) routingRecordLanded(published []string, disabled bool, specFP, metaSalt string) bool {
	entries, err := s.host.AuthList()
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name != auth.RoutingFileName || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			return false
		}
		rec, err := auth.ParseRoutingRecord(raw, s.sec.All())
		if err != nil {
			return false
		}
		return !recordNeedsWrite(rec, published, disabled, specFP, metaSalt)
	}
	return false
}

// routingRecordStatus renders the /status routing.record object (P02
// §6.3). It is shown only when independent mode is on OR the worker has
// previously reported a record state (a record existed) — OFF with no
// record history stays silent. All inputs are local (config snapshot +
// worker-published state + memo/secret flags): no host calls.
func (s *Service) routingRecordStatus(rt config.Routing) map[string]any {
	published := enabledAliasNames(rt)
	out := map[string]any{
		"state":     "pending",
		"reason":    "",
		"published": published,
		"file":      auth.RoutingFileName,
	}
	if !rt.Independent {
		// OFF: the record is fully inert — config gates neutralize it at
		// for_auth/execute and the worker does not touch the file. Shown
		// only when a record state was previously published (the file
		// may still sit on disk).
		if v := s.recordState.Load(); v == nil {
			return nil
		}
		out["state"] = "disabled"
		out["reason"] = "independent_off"
		return out
	}
	if v := s.recordState.Load(); v != nil {
		st := v.(recordSyncState)
		out["state"] = st.State
		out["reason"] = st.Reason
		return out
	}
	// Worker has not reported yet (pass pending or skipMint): derive the
	// wait state from local preconditions.
	if reason := s.routingRecordPendingReason(); reason != "" {
		out["reason"] = reason
		return out
	}
	out["reason"] = "not_synced"
	return out
}

// touchRoutingRecord is the push-job counterpart of syncRoutingRecord
// (P02-D2R F2): catalog push jobs (discovery OnChange, connect re-save,
// disconnect) re-save every instance credential with a bumped
// catalog_rev so the host re-runs model.for_auth — but they never touch
// the routing record, whose for_auth output carries discovery metadata
// (context window, thinking levels) the spec fingerprint cannot see.
// While independent is ON and the desired record is enabled, an existing
// verified record is therefore re-saved unconditionally: the catalog_rev
// bump IS the payload that makes the host re-run for_auth for the
// record auth. Content-identical re-saves are harmless (the desired
// state is already converged — this is a refresh stamp, not a change).
//
// Never mints (no record on disk → nil), never touches foreign/
// unverifiable files, and skips entirely when independent is OFF, the
// desired record is disabled, or the on-disk record already diverges
// from desired (the next full pass converges that — a stamp would be
// wasted work and could mask the drift from recordNeedsWrite).
func (s *Service) touchRoutingRecord(cfg config.Config) error {
	if s.skipMint || s.host == nil || !cfg.Routing.Independent {
		return nil
	}
	published := enabledAliasNames(cfg.Routing)
	disabled := !(cfg.Routing.Enabled && len(published) > 0)
	if disabled {
		return nil // desired-disabled: full pass owns the disable write
	}
	s.sec.Ensure()
	entries, err := s.host.AuthList()
	if err != nil {
		return fmt.Errorf("routing record touch: auth list: %w", err)
	}
	var entry *auth.FileEntry
	for i := range entries {
		if entries[i].Name == auth.RoutingFileName && entries[i].Path != "" {
			entry = &entries[i]
			break
		}
	}
	if entry == nil {
		return nil // never mint from a push job
	}
	raw, err := readFile(entry.Path)
	if err != nil {
		return fmt.Errorf("routing record touch: read %s: %w", entry.Name, err)
	}
	rec, err := auth.ParseRoutingRecord(raw, s.sec.All())
	if err != nil {
		return nil // foreign/unverifiable: never touch (full pass reports conflict)
	}
	if rec.Disabled {
		return nil // disabled record serves nothing — nothing to refresh
	}
	specFP := routingFingerprint(cfg.Routing)
	// Content drift only — NOT recordNeedsWrite: a meta_salt mismatch is
	// the restamp signal itself, not a reason to skip (P03-R2). The
	// write below stamps the current salt, converging it.
	if recordContentDrift(rec, published, disabled, specFP) {
		return nil // content drift: the next full pass converges it
	}
	if reason := s.routingRecordPendingReason(); reason != "" {
		return nil // cannot sign durably — skip the stamp this pass
	}
	// probe=nil, republish=false: a push-job touch is a refresh stamp on
	// a record that was verified moments ago in this same function; the
	// residual check-write window is documented on writeRoutingRecord.
	// It is NEVER the drop episode's re-publish — latching
	// RepublishDone here would wedge a re-drop until the next config
	// change (M2).
	return s.writeRoutingRecord(published, disabled, specFP, s.metaSalt(), nil, false)
}
