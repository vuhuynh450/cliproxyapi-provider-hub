package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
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
	// routing.independent is the exception: it is deployment-level
	// (base YAML only), never persisted here and always restored from
	// base during mergeOverlay (P05-FIX2).
	Routing *config.RoutingSpec `json:"routing,omitempty"`
}

// overlayEntry is one overlay record. Spec != nil marks a UI-managed
// instance (full replacement); Spec == nil is a disabled tombstone on a
// config-owned instance.
type overlayEntry struct {
	Spec     *config.Spec `json:"spec,omitempty"`
	Disabled bool         `json:"disabled,omitempty"`
}

// overlayDiskState classifies the last disk observation of the overlay
// file (P01b). It is reported via /status so operators can distinguish
// "never existed" from "vanished", "corrupt" and "unreadable" instead of
// every case degrading to a silent empty overlay.
type overlayDiskState int

const (
	// ovStateUnknown: no disk observation yet (fresh service, auth-dir
	// never resolved).
	ovStateUnknown overlayDiskState = iota
	// ovStateNoDir: auth-dir undiscoverable — the overlay cannot be
	// read OR written; durable mutations are refused.
	ovStateNoDir
	// ovStateNoFile: auth-dir known, no overlay file — legitimate
	// first-create state.
	ovStateNoFile
	// ovStateEmpty: file exists but is empty/whitespace — treated as an
	// empty overlay (NOT corrupt; nothing to preserve).
	ovStateEmpty
	// ovStateOK: a valid overlay file is on disk and matches RAM.
	ovStateOK
	// ovStateMissing: the file vanished AFTER being known — RAM keeps
	// serving the last content and the next commit recreates it.
	ovStateMissing
	// ovStateCorrupt: the file exists but does not parse AND could not
	// be quarantined — writes are refused to protect the evidence.
	ovStateCorrupt
	// ovStateReadError: the file exists but cannot be read (permissions,
	// I/O) — RAM keeps serving; writes will fail naturally.
	ovStateReadError
)

// readOverlayFile reads the overlay file, honoring the test-only
// ovReadHook injection point. Production path is a plain os.ReadFile.
func (s *Service) readOverlayFile(path string) ([]byte, error) {
	if s.ovReadHook != nil {
		return s.ovReadHook(path)
	}
	return os.ReadFile(path)
}

// overlayPath returns the overlay file location, or "" when auth-dir is
// undiscoverable. authDir() is a pure memo read — this never calls the
// host, so it is safe under mgmtMu (P01b).
func (s *Service) overlayPath() string {
	dir := s.authDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, overlayFileName)
}

// cloneOverlay deep-copies an overlay so callers can mutate the copy
// without touching the committed in-memory state (P01b: no in-place
// mutation of live overlay maps/slices).
func cloneOverlay(ov overlay) overlay {
	out := overlay{Instances: make(map[string]*overlayEntry, len(ov.Instances))}
	for id, e := range ov.Instances {
		if e == nil {
			out.Instances[id] = nil
			continue
		}
		c := &overlayEntry{Disabled: e.Disabled}
		if e.Spec != nil {
			sp := *e.Spec
			sp.Keys = append([]string(nil), e.Spec.Keys...)
			sp.Models = append([]string(nil), e.Spec.Models...)
			sp.Exclude = append([]string(nil), e.Spec.Exclude...)
			c.Spec = &sp
		}
		out.Instances[id] = c
	}
	if ov.Routing != nil {
		rt := *ov.Routing
		if ov.Routing.Enabled != nil {
			b := *ov.Routing.Enabled
			rt.Enabled = &b
		}
		if ov.Routing.Independent != nil {
			b := *ov.Routing.Independent
			rt.Independent = &b
		}
		if ov.Routing.VirtualModels != nil {
			rt.VirtualModels = make(map[string]config.VirtualModelSpec, len(ov.Routing.VirtualModels))
			for alias, vm := range ov.Routing.VirtualModels {
				vm.Targets = append([]config.RouteTargetSpec(nil), vm.Targets...)
				rt.VirtualModels[alias] = vm
			}
		}
		out.Routing = &rt
	}
	return out
}

// overlayRefresh reconciles the in-memory overlay state with the disk
// file. It is the ONLY place disk content enters RAM outside a commit:
//
//   - auth-dir unknown: state=NoDir, RAM untouched.
//   - file missing: first observation → NoFile + empty RAM; missing
//     AFTER being known → Missing + RAM kept (mid-run delete safety) +
//     one warning.
//   - file unreadable: ReadError + RAM kept + warning.
//   - file empty/whitespace: Empty + empty RAM (not corrupt).
//   - file corrupt: quarantined once to <name>.corrupt-<unix-nano>[-n]
//     (evidence preserved, original bytes untouched, sub-second unique
//     so same-second corruptions cannot overwrite each other); treated
//     as NoFile afterwards. If the quarantine rename itself fails the
//     state stays Corrupt and writes are refused.
//   - file valid: adopted into RAM + ovDisk tracks the exact bytes.
//     Under STRICT ATOMIC (P01.1) RAM only ever holds durably-committed
//     or disk-observed content, so adoption is unconditional — there is
//     no uncommitted RAM state a re-read could clobber.
//
// Caller holds s.mgmtMu. Disk I/O here is local-file only — no host
// calls (P01b).
func (s *Service) overlayRefresh() {
	dir := s.authDir()
	if dir == "" {
		// auth-dir unknown — the caller already probed before taking
		// mgmtMu (mutation entry points) or a sync pass will feed the
		// memo; never call the host from here (P01b).
		if s.ovState != ovStateNoDir {
			s.ovState = ovStateNoDir
		}
		return
	}
	path := filepath.Join(dir, overlayFileName)
	raw, err := s.readOverlayFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		switch s.ovState {
		case ovStateUnknown, ovStateNoDir, ovStateNoFile:
			// First observation with no file — or still no file after a
			// first-create observation: legitimate first-create. NoFile
			// must NOT degrade to Missing: "missing" means the file
			// vanished AFTER being known (content was loaded), which a
			// never-existing file can never satisfy.
			if s.ovState == ovStateUnknown {
				s.ov = overlay{Instances: map[string]*overlayEntry{}}
			}
			s.ovDisk = nil
			s.ovState = ovStateNoFile
		default:
			// The file vanished after being known: keep the in-memory
			// copy (it may hold the last good content), mark Missing
			// and warn once per transition.
			if s.ovState != ovStateMissing {
				s.logf("warn", "provider-hub: overlay %s vanished — serving in-memory copy", path)
			}
			s.ovDisk = nil
			s.ovState = ovStateMissing
		}
		return
	case err != nil:
		if s.ovState != ovStateReadError {
			s.logf("warn", "provider-hub: overlay read %s: %v — serving in-memory copy", path, err)
		}
		s.ovState = ovStateReadError
		return
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		// Empty file: no data to preserve — an empty overlay, NOT
		// corrupt. First observation also resets RAM.
		if s.ovState == ovStateUnknown || s.ovState == ovStateNoDir {
			s.ov = overlay{Instances: map[string]*overlayEntry{}}
		}
		s.ovDisk = append([]byte(nil), raw...)
		s.ovState = ovStateEmpty
		return
	}
	var disk overlay
	if err := json.Unmarshal(raw, &disk); err != nil {
		s.quarantineCorruptOverlay(path, err)
		return
	}
	if disk.Instances == nil {
		disk.Instances = map[string]*overlayEntry{}
	}
	// STRICT ATOMIC (P01.1): RAM holds only committed/disk-observed
	// content, so the valid file is always adopted — there is no
	// uncommitted mutation a re-read could destroy.
	s.ov = disk
	s.ovDisk = append([]byte(nil), raw...)
	s.ovState = ovStateOK
}

// quarantineCorruptOverlay moves an unparseable overlay file aside as
// <name>.corrupt-<unix-nano>[-n] so the evidence survives while the
// service treats the overlay as absent (first-create). The corrupt bytes
// are NEVER overwritten in place — and the destination name carries
// sub-second uniqueness plus an existence probe so two corrupt
// observations landing in the same nanosecond window can never
// overwrite each other's evidence (P01.1). If the rename fails the
// state stays Corrupt and mutations are refused (overlayCommit checks).
// Caller holds s.mgmtMu.
func (s *Service) quarantineCorruptOverlay(path string, cause error) {
	base := fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano())
	q := base
	for i := 1; ; i++ {
		if _, err := os.Stat(q); os.IsNotExist(err) {
			break
		}
		q = fmt.Sprintf("%s-%d", base, i)
	}
	// The quarantine rename goes through the same test-only hook as the
	// commit rename (P01.1-R): a fault here leaves ovState=Corrupt and
	// mutations refused — the corrupt-refusal path needs a deterministic
	// way to pin that state.
	var rerr error
	if s.ovRenameHook != nil {
		rerr = s.ovRenameHook(path, q)
	} else {
		rerr = os.Rename(path, q)
	}
	if rerr != nil {
		if s.ovState != ovStateCorrupt {
			s.logf("warn", "provider-hub: overlay %s corrupt (%v) and quarantine failed (%v) — writes refused", path, cause, rerr)
		}
		s.ovState = ovStateCorrupt
		return
	}
	s.logf("warn", "provider-hub: overlay %s corrupt (%v) — quarantined to %s", path, cause, q)
	// The file is gone now: first-create semantics. RAM keeps whatever
	// it held (empty on a fresh boot — the corrupt content was never
	// readable anyway).
	s.ovDisk = nil
	s.ovState = ovStateNoFile
}

// overlayEqual reports whether two overlays carry identical content
// (used by late-auth recovery to detect whether a disk refresh changed
// the committed state).
func overlayEqual(a, b overlay) bool {
	return reflect.DeepEqual(a.Instances, b.Instances) &&
		reflect.DeepEqual(a.Routing, b.Routing)
}

// overlayContent refreshes against disk and returns a deep copy of the
// committed in-memory overlay for read-modify-write cycles. Caller
// holds s.mgmtMu.
func (s *Service) overlayContent() overlay {
	s.overlayRefresh()
	return cloneOverlay(s.ov)
}

// overlayCommit errors (sentinel causes; mapped to management codes by
// overlayMgmtErr).
var (
	// errOverlayNoDir: auth-dir undiscoverable — durable writes refused.
	errOverlayNoDir = errors.New("auth-dir undiscoverable")
	// errOverlayConflict: the file changed on disk between refresh and
	// commit (external writer) — the mutation lost; disk was reloaded.
	errOverlayConflict = errors.New("overlay changed on disk")
	// errOverlayCorrupt: the file is corrupt and could not be
	// quarantined — writes refused to protect the evidence.
	errOverlayCorrupt = errors.New("overlay corrupt")
)

// overlayUncertainError marks a post-rename failure: the rename already
// happened so the file very likely carries the new content, but the
// directory fsync failed — durability is unconfirmed. RAM adopts the
// new state (it matches what was renamed into place); never a blind
// rollback (P01b).
type overlayUncertainError struct{ err error }

func (e *overlayUncertainError) Error() string { return e.err.Error() }
func (e *overlayUncertainError) Unwrap() error { return e.err }

// overlayCommit writes ov as the new overlay file transactionally and,
// only when the write is CONFIRMED, adopts it as the in-memory state.
// STRICT ATOMIC (P01.1): there is no degraded/adopted-but-unpersisted
// outcome — every failure before the rename returns a real error and
// leaves s.ov (the committed state) untouched, so callers can reject
// the mutation outright with zero side effects.
//
//  1. precondition — the file must still hold ovDisk (the bytes last
//     read/written); a mismatch means an external writer intervened:
//     disk is reloaded into RAM and errOverlayConflict returned.
//  2. tmp file in the same directory, 0600, write+fsync+close.
//  3. atomic rename onto the overlay path.
//  4. directory fsync where supported; on failure the commit is
//     VERIFIED by re-reading the file (confirmOverlayCommit):
//     content match → adopted + persist_unconfirmed; divergent or
//     vanished → disk wins via overlayRefresh + conflict error;
//     unreadable → adopted + persist_unconfirmed (the rename already
//     succeeded — verification is impossible, never a blind rollback).
//
// Failure semantics:
//   - BEFORE the rename (corrupt-refusal, no-dir, marshal, precondition,
//     tmp create/write/sync/close, rename): s.ov is NOT touched — the
//     caller's candidate is discarded entirely. No deferred flush
//     exists: a rejected mutation is simply gone (P01.1).
//   - overlay_conflict / overlay_corrupt: RAM is NOT touched with the
//     caller's overlay (conflict already reloaded disk; corrupt refuses
//     to protect evidence) — the mutation is rejected outright.
//   - AFTER the rename (dir fsync + verify): committed=true +
//     *overlayUncertainError — the content is on disk (verified or
//     presumed via the successful rename); RAM adopts the state.
//
// Caller holds s.mgmtMu; the disk I/O is local-file only (no host calls
// — P01b).
func (s *Service) overlayCommit(ov overlay) (committed bool, err error) {
	// A fresh commit supersedes any unconsumed hold release: the
	// releasing commit's own reapply (or a later one) consumes it, and
	// a rejected/conflicted commit must never trigger stale cleanup.
	s.holdRelease = nil
	// Capture the pre-commit committed state: on the uncertain path
	// confirmOverlayCommit adopts the candidate into s.ov, so the
	// credential-hold diff (P01.2) needs the BEFORE snapshot.
	before := cloneOverlay(s.ov)
	committed, err = s.overlayCommitInner(ov)
	// Surface the last persist outcome on /status.overlay:
	// last_persist_error carries the most recent commit failure until
	// the next clean commit; unconfirmed marks a post-rename commit
	// whose durability was never verified — sticky until a fully
	// clean commit clears it (a rejected commit does not).
	if err != nil {
		s.ovLastErr = err.Error()
	} else {
		s.ovLastErr = ""
	}
	// unconfirmed is STICKY: once a post-rename commit went unverified
	// the flag stays until a commit reaches a fully clean outcome
	// (err == nil — rename + dirsync verified). A later REJECTED commit
	// does not clear it — the unverified file is still on disk.
	var uncertain *overlayUncertainError
	if err == nil {
		s.ovUnconfirmed = false
		// A fully clean commit fsyncs the directory — every earlier
		// unconfirmed dirent is durable too, so all credential holds
		// release at once (P01.2). The release owes the worker a real
		// cleanup pass (held deletes → pruneRemovedInstances, held flag
		// transitions → rewriteDisabledFlags with the pre-hold baseline
		// as prevCfg): the original mutation's pass already ran with
		// the holds in place and this commit's own pass carries ITS
		// prevCfg/pruneIDs — neither can perform the held cleanup
		// (P01.2-R F1/F2). reapplyFromOverlay enqueues it right after
		// this mutation's pass.
		s.holdRelease = s.clearHoldsForCleanCommit()
	} else if committed && errors.As(err, &uncertain) {
		s.ovUnconfirmed = true
		// Post-rename uncertainty: the mutation is live on disk but
		// its dirent durability is unverified — hold every credential
		// file the diff touches until re-confirmation (P01.2).
		s.recordUnconfirmedHolds(before, ov)
	}
	return committed, err
}

func (s *Service) overlayCommitInner(ov overlay) (committed bool, err error) {
	if ov.Instances == nil {
		ov.Instances = map[string]*overlayEntry{}
	}
	if s.ovState == ovStateCorrupt {
		return false, errOverlayCorrupt
	}
	raw, err := json.MarshalIndent(ov, "", "  ")
	if err != nil {
		return false, fmt.Errorf("marshal overlay: %v", err)
	}
	dir := s.authDir()
	if dir == "" {
		return false, errOverlayNoDir
	}
	path := filepath.Join(dir, overlayFileName)
	// Precondition: disk must still hold the bytes we last observed.
	// bytes.Equal treats nil and empty identically — both mean "no
	// meaningful content", which is the correct comparison here.
	cur, rerr := s.readOverlayFile(path)
	switch {
	case rerr == nil && !bytes.Equal(cur, s.ovDisk):
		// External modification — reload disk into RAM and refuse.
		s.overlayRefresh()
		return false, errOverlayConflict
	case errors.Is(rerr, fs.ErrNotExist) && s.ovDisk != nil:
		// We believed a file existed; it is gone now.
		s.overlayRefresh()
		return false, errOverlayConflict
	case rerr != nil && !errors.Is(rerr, fs.ErrNotExist):
		// Cannot verify the precondition — refuse rather than risk
		// clobbering unseen content. RAM is untouched (P01.1).
		return false, fmt.Errorf("overlay precondition read %s: %v", path, rerr)
	}
	preErr, postErr := s.writeOverlayFile(path, raw)
	if preErr != nil {
		// Every pre-rename failure is a clean rejection: the target
		// file is untouched and s.ov keeps the committed state.
		return false, preErr
	}
	if postErr != nil {
		// The rename already landed but dir durability is unconfirmed:
		// verify by re-reading before deciding what the mutation's
		// fate is (P01.1 contract item 3).
		return s.confirmOverlayCommit(path, raw, ov, postErr)
	}
	// Clean commit: adopt the new state.
	s.ov = cloneOverlay(ov)
	s.ovDisk = raw
	s.ovState = ovStateOK
	return true, nil
}

// confirmOverlayCommit resolves a post-rename dirsync failure by
// re-reading the overlay file and comparing it with the candidate that
// was renamed into place. Three outcomes (P01.1):
//
//   - MATCH (bytes equal): the mutation is verified live on disk —
//     adopt it and report persist_unconfirmed (dir durability is still
//     unverified, but the content is provably there).
//   - DIVERGED or VANISHED: disk no longer holds the candidate — an
//     external writer intervened or the entry is gone. Disk is truth:
//     overlayRefresh adopts whatever is actually there and the
//     mutation is REJECTED (conflict) — callers must not apply or
//     prune for it.
//   - UNREADABLE (any other read error): verification is impossible.
//     The rename itself succeeded, so the candidate is presumed live;
//     adopt it and report persist_unconfirmed — never a blind
//     rollback, and never a silent success.
//
// Caller holds s.mgmtMu.
func (s *Service) confirmOverlayCommit(path string, raw []byte, ov overlay, dirsyncErr error) (bool, error) {
	cur, rerr := s.readOverlayFile(path)
	switch {
	case rerr == nil && bytes.Equal(cur, raw):
		s.ov = cloneOverlay(ov)
		s.ovDisk = raw
		s.ovState = ovStateOK
		return true, &overlayUncertainError{err: fmt.Errorf(
			"dirsync %s: %v (content verified on disk)", path, dirsyncErr)}
	case rerr == nil || errors.Is(rerr, fs.ErrNotExist):
		// Content differs or the file vanished after our rename —
		// disk wins. overlayRefresh classifies the new reality
		// (adopt/empty/missing/read_error) and s.ov follows it.
		s.overlayRefresh()
		return false, fmt.Errorf("%w: post-rename verify found %s (%v)",
			errOverlayConflict, describeVerifyMiss(rerr, cur, raw), dirsyncErr)
	default:
		// Cannot verify — the rename succeeded so the candidate is
		// presumed in place; adopt and report unconfirmed.
		s.ov = cloneOverlay(ov)
		s.ovDisk = raw
		s.ovState = ovStateOK
		return true, &overlayUncertainError{err: fmt.Errorf(
			"dirsync %s: %v (verify read failed: %v)", path, dirsyncErr, rerr)}
	}
}

// describeVerifyMiss summarizes a post-rename verification miss for the
// conflict error message.
func describeVerifyMiss(rerr error, cur, raw []byte) string {
	if errors.Is(rerr, fs.ErrNotExist) {
		return "the file vanished"
	}
	return fmt.Sprintf("divergent content (%d vs %d bytes)", len(cur), len(raw))
}

// writeOverlayFile performs the durable write: tmp+fsync+close in the
// same directory (0600), atomic rename, then directory fsync where the
// platform supports it. preErr is any failure before the rename (the
// target file is untouched); postErr is a post-rename failure (the new
// content is already in place). The tmp file is removed on every
// pre-rename failure — no litter.
func (s *Service) writeOverlayFile(path string, raw []byte) (preErr, postErr error) {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %v", tmp, err), nil
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %v", tmp, err), nil
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync %s: %v", tmp, err), nil
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close %s: %v", tmp, err), nil
	}
	if s.ovRenameHook != nil {
		if err := s.ovRenameHook(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("rename %s: %v", path, err), nil
		}
	} else if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %v", path, err), nil
	}
	if err := s.fsyncOverlayDir(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("dirsync %s: %v", path, err)
	}
	return nil, nil
}

// fsyncOverlayDir fsyncs a directory so the rename's directory entry is
// durable. Platforms/filesystems that do not support directory fsync
// (EINVAL/ENOTSUP) are treated as supported-noop; other errors are
// reported so the caller can mark the commit unconfirmed.
func (s *Service) fsyncOverlayDir(dir string) error {
	if s.ovDirSyncHook != nil {
		return s.ovDirSyncHook(dir)
	}
	return fsyncDir(dir)
}

// fsyncDir is the platform primitive behind fsyncOverlayDir.
func fsyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) ||
			errors.Is(err, syscall.EOPNOTSUPP) {
			return nil // directory fsync unsupported — nothing more to do
		}
		return err
	}
	return nil
}

// overlayMgmtErr maps an overlayCommit failure onto the management
// error surface. committed=true + uncertain reports persist_unconfirmed
// (the mutation DID land but durability is unverified); committed=false
// reports the mutation was rejected before any side effect.
func overlayMgmtErr(committed bool, err error) error {
	if err == nil {
		return nil
	}
	var uncertain *overlayUncertainError
	if committed && errors.As(err, &uncertain) {
		return management.Err(500, "persist_unconfirmed",
			"overlay rename succeeded but durability is unconfirmed: "+err.Error())
	}
	switch {
	case errors.Is(err, errOverlayNoDir):
		return management.Err(500, "persist_failed",
			"auth-dir undiscoverable — mutation not applied")
	case errors.Is(err, errOverlayConflict):
		return management.Err(409, "overlay_conflict",
			"overlay changed on disk — mutation not applied; retry")
	case errors.Is(err, errOverlayCorrupt):
		return management.Err(500, "overlay_corrupt",
			"overlay file is corrupt and could not be quarantined — mutation refused")
	default:
		return management.Err(500, "persist_failed",
			"overlay write failed — mutation not applied: "+err.Error())
	}
}

// overlayStatus renders the /status overlay surface: the disk-state
// classification, whether auth-dir is currently known, and the persist
// diagnostics — unconfirmed (the last commit's rename landed but
// durability was never verified) plus last_persist_error (most recent
// commit failure). There is no "dirty" state anymore: STRICT ATOMIC
// (P01.1) never holds uncommitted mutations in RAM.
func (s *Service) overlayStatus() map[string]any {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	state := "unknown"
	switch s.ovState {
	case ovStateNoDir:
		state = "no_auth_dir"
	case ovStateNoFile:
		state = "no_file"
	case ovStateEmpty:
		state = "empty"
	case ovStateOK:
		state = "ok"
	case ovStateMissing:
		state = "missing"
	case ovStateCorrupt:
		state = "corrupt"
	case ovStateReadError:
		state = "read_error"
	}
	out := map[string]any{
		"state":          state,
		"auth_dir_known": s.authDir() != "",
		// unconfirmed marks an UNVERIFIED post-rename commit
		// (persist_unconfirmed): the content is on disk but dir
		// durability was never confirmed — sticky until a fully clean
		// commit. last_persist_error carries the most recent commit
		// failure until a clean commit clears it. P01.1 removed
		// "dirty": no uncommitted RAM state exists to report.
		"unconfirmed":        s.ovUnconfirmed,
		"last_persist_error": s.ovLastErr,
		// pending_holds (P01.2): credential files being preserved
		// while their owning commit's durability is unconfirmed —
		// each entry names the instance and the held effect
		// (delete / key_drop / disable). Empty when nothing is held.
		"pending_holds": s.pendingHoldViews(),
	}
	return out
}

// mergeOverlay applies the committed in-memory overlay onto the parsed
// base config and returns the effective config plus non-fatal merge
// issues. It refreshes against disk first so external edits and
// quarantines are picked up on every apply. Caller holds s.mgmtMu.
func (s *Service) mergeOverlay(base config.Config) (config.Config, []config.Issue) {
	ov := s.overlayContent()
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
			// P05-FIX2: routing.independent is deployment-level — the base
			// YAML is its ONLY authority. The overlay spec replaces the
			// routing section wholesale for everything the UI manages
			// (virtual-models, enabled), but a stale or hand-edited
			// "independent" key in the overlay must never pin the flag:
			// restore the base value unconditionally. The key is also
			// stripped at the persist boundary (persistRoutingSpec), so
			// new overlay documents never carry it.
			rt.Independent = base.Routing.Independent
			base.Routing = rt
		}
	}
	return base, issues
}

// baseYAML returns the last successfully applied base document.
func (s *Service) baseYAML() []byte { return s.current().ConfigYAML }

// reapplyFromOverlay recomputes the effective config (base YAML + current
// in-memory overlay) and applies it. pruneIDs names instances explicitly
// deleted by this mutation — their every provider-hub file is removed by
// the worker pass (DeleteInstance). Caller holds s.mgmtMu; the returned
// waiter must be awaited AFTER mgmtMu is released.
func (s *Service) reapplyFromOverlay(pruneIDs ...string) *syncWaiter {
	cfg, issues, err := config.Parse(s.baseYAML())
	if err != nil {
		// The base was previously valid — a nil/empty parse yields an
		// empty base which is still a safe overlay target.
		cfg = config.Config{Instances: map[string]*config.Instance{}}
	}
	eff, mergeIssues := s.mergeOverlay(cfg)
	issues = append(issues, mergeIssues...)
	w := s.applyEffective(eff, nil, issues, pruneIDs...)
	// P01.2-R F1/F2: a clean commit that just released credential holds
	// left real cleanup work (held deletes, held flag transitions)
	// that neither the original mutation's pass (holds were in place)
	// nor this pass (its prevCfg/pruneIDs belong to the releasing
	// mutation) can perform. Enqueue the cleanup AFTER this mutation's
	// pass so the worker FIFO runs it last; prevCfg is the pre-hold
	// baseline so disabled→enabled clears inside the held window fire.
	// Runs inside mgmtMu — enqueue only takes worker.mu (consistent
	// lock order, same as reconfirmUnconfirmed's in-lock enqueue).
	if rel := s.holdRelease; rel != nil {
		s.holdRelease = nil
		// Carry THIS mutation's own pruneIDs too: if the cleanup pass
		// coalesces-subsumes the mutation's pass before either runs,
		// the delete's ad-hoc sweep must not be lost with it.
		rel.deletes = mergeIDs(rel.deletes, pruneIDs)
		prev := rel.baseCfg
		if prev.Instances == nil {
			prev = s.current().Config
		}
		s.enqueueFullSync(s.current().Config, prev, rel.deletes...)
	}
	return w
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

// loadOverlayList returns the committed overlay map for view purposes
// (read-only; refreshes against disk like every overlay read).
func (s *Service) loadOverlayList() map[string]*overlayEntry {
	s.mgmtMu.Lock()
	defer s.mgmtMu.Unlock()
	return s.overlayContent().Instances
}

// CreateInstance implements management.Backend: validate (strict SSRF),
// persist into the overlay, apply, mint credentials. The overlay commit
// is STRICT ATOMIC (P01.1): on ANY commit failure NOTHING is applied —
// no RAM change, no reapply, no enqueue, no credential mint. The only
// exception is a verified post-rename commit (persist_unconfirmed):
// the mutation IS on disk, so it is applied and reported unconfirmed.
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
	// Bounded auth-dir probe BEFORE the management lock (P01b): the
	// overlay commit refuses durable writes while auth-dir is unknown,
	// and the host call must never run inside mgmtMu.
	s.probeAuthDir()
	s.mgmtMu.Lock()
	if _, exists := s.current().Config.Instances[inst.ID]; exists {
		s.mgmtMu.Unlock()
		return nil, management.Err(409, "instance_exists", "instance "+inst.ID+" already exists")
	}
	ov := s.overlayContent()
	ov.Instances[inst.ID] = &overlayEntry{Spec: instanceSpecOf(inst)}
	committed, commitErr := s.overlayCommit(ov)
	if commitErr != nil && !committed {
		// Rejected mutation: s.ov holds committed state (pre-rename
		// failure) or freshly-reloaded disk state (conflict). For a
		// conflict the refresh may have changed RAM — converge the
		// effective config so runtime follows disk; nothing else is
		// enqueued for the rejected candidate itself.
		var w *syncWaiter
		if errors.Is(commitErr, errOverlayConflict) {
			w = s.reapplyFromOverlay()
		}
		s.mgmtMu.Unlock()
		s.waitSync(w)
		return nil, overlayMgmtErr(committed, commitErr)
	}
	w := s.reapplyFromOverlay()
	// Capture the view inputs under the lock; the render itself runs
	// AFTER mgmtMu is released — instanceViewWith performs host.AuthList
	// and upstream quota/plan RPCs that must never hold the management
	// lock (P01.1-R F3).
	input := &instanceViewInput{snap: s.current(), ov: cloneOverlay(s.ov).Instances}
	s.mgmtMu.Unlock()
	var view map[string]any
	if commitErr == nil {
		view = s.instanceViewWith(input.snap, input.ov, inst.ID)
	}
	// The mint/reconcile runs on the sync worker — wait for it only
	// after mgmtMu is released so a slow host never blocks management.
	s.waitSync(w)
	if commitErr != nil {
		// committed + uncertain: the mutation is live on disk (verified
		// or presumed via the successful rename) but durability is
		// unconfirmed — report persist_unconfirmed.
		return nil, overlayMgmtErr(committed, commitErr)
	}
	if view == nil {
		return nil, management.Err(500, "apply_failed", "instance applied but not visible")
	}
	return view, nil
}

// UpdateInstance implements management.Backend. Updating a config-owned
// instance converts it to a UI-managed entry seeded from its current
// effective spec (the overlay becomes authoritative for it afterwards).
// Adapter is immutable.
func (s *Service) UpdateInstance(id string, patch management.InstancePatch) (map[string]any, error) {
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	cur := s.current().Config.Instances[id]
	if cur == nil {
		s.mgmtMu.Unlock()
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
		s.mgmtMu.Unlock()
		return nil, management.Err(400, "invalid_instance", err.Error())
	}
	inst.Disabled = cur.Disabled // disable state is managed by disable/enable
	spec.Disabled = inst.Disabled

	ov := s.overlayContent()
	entry := ov.Instances[id]
	if entry == nil {
		entry = &overlayEntry{}
		ov.Instances[id] = entry
	}
	entry.Spec = spec
	entry.Disabled = inst.Disabled
	input, w, err := s.persistSpecAndView(ov)
	s.mgmtMu.Unlock()
	var view map[string]any
	if err == nil {
		// Render AFTER the lock is released: the view performs
		// host.AuthList and upstream quota/plan RPCs that must never
		// hold mgmtMu (P01.1-R F3).
		view, err = s.renderInstanceView(input, id)
	}
	s.waitSync(w)
	return view, err
}

// AddInstanceKeys implements management.Backend: appends keys to an
// existing instance. Entries are trimmed, empties dropped, duplicates
// (within the request and against the current keyset) skipped while
// preserving existing order. A request carrying only duplicates/empties
// is a no-op that still returns the current view — callers cannot tell
// masked labels apart, so treating it as an error would be confusing.
func (s *Service) AddInstanceKeys(id string, keys []string) (map[string]any, error) {
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	cur := s.current().Config.Instances[id]
	if cur == nil {
		s.mgmtMu.Unlock()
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
			s.mgmtMu.Unlock()
			return nil, management.Err(400, "empty_keys", "keys: no non-empty entries")
		}
		snap := s.current()
		ovMap := s.overlayContent().Instances
		s.mgmtMu.Unlock()
		// Render after the lock: host.AuthList + upstream RPCs (F3).
		view := s.instanceViewWith(snap, ovMap, id)
		if view == nil {
			return nil, management.Err(500, "apply_failed", "instance vanished before view render")
		}
		return view, nil
	}
	spec := instanceSpecOf(cur)
	spec.Keys = append(spec.Keys, fresh...)
	inst, _, err := config.BuildInstance(*spec, true)
	if err != nil {
		s.mgmtMu.Unlock()
		return nil, management.Err(400, "invalid_instance", err.Error())
	}
	spec.Disabled = inst.Disabled
	ov := s.overlayContent()
	entry := ov.Instances[id]
	if entry == nil {
		entry = &overlayEntry{}
		ov.Instances[id] = entry
	}
	entry.Spec = spec
	entry.Disabled = inst.Disabled
	input, w, err := s.persistSpecAndView(ov)
	s.mgmtMu.Unlock()
	var view map[string]any
	if err == nil {
		// Render AFTER the lock is released (P01.1-R F3).
		view, err = s.renderInstanceView(input, id)
	}
	s.waitSync(w)
	return view, err
}

// RemoveInstanceKey implements management.Backend: drops the key at
// keys[index] (view ordering). Removing the last key is refused — a
// keyless instance cannot authenticate anywhere.
func (s *Service) RemoveInstanceKey(id string, index int) (map[string]any, error) {
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	cur := s.current().Config.Instances[id]
	if cur == nil {
		s.mgmtMu.Unlock()
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	if index < 0 || index >= len(cur.Keys) {
		s.mgmtMu.Unlock()
		return nil, management.Err(400, "bad_index", fmt.Sprintf("index %d out of range (0..%d)", index, len(cur.Keys)-1))
	}
	if len(cur.Keys) == 1 {
		s.mgmtMu.Unlock()
		return nil, management.Err(409, "last_key", "cannot remove the last key — a keyless instance cannot authenticate")
	}
	spec := instanceSpecOf(cur)
	spec.Keys = append(spec.Keys[:index], spec.Keys[index+1:]...)
	inst, _, err := config.BuildInstance(*spec, true)
	if err != nil {
		s.mgmtMu.Unlock()
		return nil, management.Err(400, "invalid_instance", err.Error())
	}
	spec.Disabled = inst.Disabled
	ov := s.overlayContent()
	entry := ov.Instances[id]
	if entry == nil {
		entry = &overlayEntry{}
		ov.Instances[id] = entry
	}
	entry.Spec = spec
	entry.Disabled = inst.Disabled
	input, w, err := s.persistSpecAndView(ov)
	s.mgmtMu.Unlock()
	var view map[string]any
	if err == nil {
		// Render AFTER the lock is released (P01.1-R F3).
		view, err = s.renderInstanceView(input, id)
	}
	s.waitSync(w)
	return view, err
}

// instanceViewInput carries the mgmtMu-guarded inputs instanceViewWith
// needs, captured at commit time so the mutation can release the lock
// BEFORE rendering: the view performs host.AuthList (ccAccountView for
// the commandcode adapter), upstream quota RPCs (instanceQuota, 10s
// budget) and plan lookups (ccPlanFor) — none of which may run inside
// the management lock (P01.1-R F3).
type instanceViewInput struct {
	snap *snapshot
	ov   map[string]*overlayEntry
}

// renderInstanceView renders the captured post-mutation view. Callers
// MUST invoke it AFTER releasing mgmtMu (F3) and BEFORE waitSync — the
// view reflects the state right after re-apply, before the sync pass
// mints credentials (same timing as the old under-lock render).
func (s *Service) renderInstanceView(input *instanceViewInput, id string) (map[string]any, error) {
	if input == nil {
		return nil, management.Err(500, "apply_failed", "instance applied but not visible")
	}
	view := s.instanceViewWith(input.snap, input.ov, id)
	if view == nil {
		return nil, management.Err(500, "apply_failed", "instance applied but not visible")
	}
	return view, nil
}

// persistSpecAndView is the shared tail of spec mutations (update, key
// add/remove): commit the overlay transactionally (STRICT ATOMIC,
// P01.1), re-apply base+overlay and CAPTURE the post-change view inputs
// under the lock. The caller renders the view AFTER releasing mgmtMu
// via renderInstanceView — instanceViewWith's host calls and upstream
// RPCs must never hold the management lock. Commit outcomes:
//
//   - durable success: view inputs captured for post-unlock render.
//   - rejected (ANY pre-rename failure — no-dir, precondition, marshal,
//     tmp I/O, rename, conflict, corrupt): the mutation is REJECTED —
//     s.ov holds committed state (conflict reloads disk into RAM, which
//     is re-applied so runtime follows disk). No view, hard error.
//   - uncertain (post-rename, verified or presumed): the mutation IS on
//     disk and applied — persist_unconfirmed error, no view.
//
// Caller holds s.mgmtMu; the returned waiter must be awaited AFTER
// mgmtMu is released (nil when nothing was enqueued).
func (s *Service) persistSpecAndView(ov overlay) (*instanceViewInput, *syncWaiter, error) {
	committed, commitErr := s.overlayCommit(ov)
	if commitErr != nil && !committed {
		// Rejected: no candidate survives. Only a conflict reload may
		// have changed RAM — converge then; pre-rename failures leave
		// RAM identical so no reapply/enqueue happens at all.
		var w *syncWaiter
		if errors.Is(commitErr, errOverlayConflict) {
			w = s.reapplyFromOverlay()
		}
		return nil, w, overlayMgmtErr(committed, commitErr)
	}
	w := s.reapplyFromOverlay()
	if commitErr != nil {
		// committed + uncertain: applied but durability unconfirmed.
		return nil, w, overlayMgmtErr(committed, commitErr)
	}
	// Capture under the lock: the post-reapply snapshot plus a private
	// copy of the committed overlay entries (the view's managed flag).
	return &instanceViewInput{snap: s.current(), ov: cloneOverlay(s.ov).Instances}, w, nil
}

// DeleteInstance implements management.Backend. Only UI-managed instances
// can be deleted through the API — config-owned ones belong to the YAML
// author (use disable, or edit the YAML). The overlay commit is STRICT
// ATOMIC (P01.1): the deletion is persisted FIRST; only a confirmed (or
// verified-unconfirmed) commit re-applies and lets the worker prune
// credentials. A rejected commit returns the error BEFORE any reapply —
// no prune, no mint, no enqueue — so credentials of a still-live
// instance are never retracted for a mutation that never landed.
//
// Delete ordering (P01.1 design decision): the overlay file carries the
// deletion, so the commit IS the authorization revocation point.
//   - clean commit: durable → reapply + prune. Correct order.
//   - verified-unconfirmed (rename landed, content matches): the
//     deletion is provably live on disk → apply + prune, and report
//     persist_unconfirmed. If a crash later loses the unconfirmed
//     dirent, the instance resurrects from the old overlay and the
//     worker re-mints its credentials — convergent, never a revoked
//     instance left serving with dead credentials.
//   - diverged/vanished verify or any pre-rename failure: rejected —
//     credentials are NEVER touched. The instance keeps working; the
//     caller retries the delete.
func (s *Service) DeleteInstance(id string) error {
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	ov := s.overlayContent()
	entry, managed := ov.Instances[id]
	_, inConfig := s.current().Config.Instances[id]
	if inConfig && (entry == nil || entry.Spec == nil) {
		s.mgmtMu.Unlock()
		return management.Err(409, "config_owned", "instance "+id+" is config-owned; use disable or edit config_yaml")
	}
	if !managed && !inConfig {
		s.mgmtMu.Unlock()
		return management.Err(404, "not_found", "instance "+id+" not found")
	}
	delete(ov.Instances, id)
	committed, commitErr := s.overlayCommit(ov)
	if commitErr != nil && !committed {
		// Rejected: NOTHING is applied — no reapply, no pruneIDs, no
		// enqueue. The instance and its credentials stay fully live.
		// A conflict reload may have changed RAM (external writer) —
		// converge the effective config with disk in that case only.
		var w *syncWaiter
		if errors.Is(commitErr, errOverlayConflict) {
			w = s.reapplyFromOverlay()
		}
		s.mgmtMu.Unlock()
		s.waitSync(w)
		return overlayMgmtErr(committed, commitErr)
	}
	// No synchronous file removal here (P01a): the worker's full pass
	// removes every provider-hub file of the deleted instance — signed
	// minted credentials via reconcile, ad-hoc/unsigned via
	// pruneRemovedInstances — serialized with all other auth mutations.
	// Under STRICT ATOMIC this runs strictly AFTER the overlay commit
	// is confirmed on disk (P01.1): credentials are pruned only for a
	// deletion that actually landed.
	w := s.reapplyFromOverlay(id)
	s.mgmtMu.Unlock()
	s.waitSync(w)
	if commitErr != nil {
		// committed + uncertain: deletion verified/presumed on disk —
		// applied and pruned; report persist_unconfirmed.
		return overlayMgmtErr(committed, commitErr)
	}
	return nil
}

// SetInstanceDisabled implements management.Backend. The overlay commit
// is STRICT ATOMIC (P01.1): on a confirmed commit the flag change is
// persisted before the worker rewrites auth files; on ANY pre-rename
// failure the mutation is rejected outright — no RAM change, no
// reapply, no enqueue, real error through the API. A verified
// post-rename commit applies the change and reports
// persist_unconfirmed.
func (s *Service) SetInstanceDisabled(id string, disabled bool) (map[string]any, error) {
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	if s.current().Config.Instances[id] == nil {
		s.mgmtMu.Unlock()
		return nil, management.Err(404, "not_found", "instance "+id+" not found")
	}
	ov := s.overlayContent()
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
	committed, commitErr := s.overlayCommit(ov)
	if commitErr != nil && !committed {
		var w *syncWaiter
		if errors.Is(commitErr, errOverlayConflict) {
			w = s.reapplyFromOverlay()
		}
		s.mgmtMu.Unlock()
		s.waitSync(w)
		return nil, overlayMgmtErr(committed, commitErr)
	}
	w := s.reapplyFromOverlay()
	// Capture the view inputs under the lock; render AFTER mgmtMu is
	// released — instanceViewWith performs host.AuthList and upstream
	// quota/plan RPCs that must never hold the management lock
	// (P01.1-R F3).
	input := &instanceViewInput{snap: s.current(), ov: cloneOverlay(s.ov).Instances}
	s.mgmtMu.Unlock()
	var view map[string]any
	if commitErr == nil {
		view = s.instanceViewWith(input.snap, input.ov, id)
	}
	// The worker's full pass rewrites the disabled flag on the
	// instance's auth files (set on disable, cleared on enable) — the
	// old synchronous enableInstanceFiles path is gone (P01a), and on a
	// durable commit it runs strictly after the overlay write.
	s.waitSync(w)
	if commitErr != nil {
		// committed + uncertain: applied but durability unconfirmed.
		return nil, overlayMgmtErr(committed, commitErr)
	}
	if view == nil {
		return nil, management.Err(500, "apply_failed", "instance applied but not visible")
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
// section wholesale (mergeOverlay) — except routing.independent, which
// is deployment-level: the base YAML is its only authority and the
// overlay spec never carries the key (P05-FIX2). Every mutation is
// therefore built as "declarative spec of the CURRENT effective routing
// + the patch", then validated through config.BuildRouting, persisted
// and re-applied — the same authority model UpdateInstance uses for
// config-owned instances (management.go:648).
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
	// One metaView for the whole render (P03-R L1): router.Status rows
	// and enrichRoutingViews resolve against the same catalog generation
	// instead of each target re-reading the live snapshot via MetaFor.
	view := s.metaView(snap.Config)
	metaFor := func(t config.RouteTarget) modelmeta.Meta {
		return catalog.TargetMeta(t, view)
	}
	views := router.StatusWithMeta(rt, s.router, metaFor)
	enrichRoutingViews(views, rt, view)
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
// STRICT ATOMIC (P01.1): a failed commit rejects the toggle outright.
func (s *Service) SetRoutingEnabled(enabled bool) (map[string]any, error) {
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	spec := config.SpecOf(s.current().Config.Routing)
	if spec == nil {
		spec = &config.RoutingSpec{}
	}
	spec.Enabled = &enabled
	w, err := s.persistRoutingSpec(spec)
	if err != nil {
		s.mgmtMu.Unlock()
		// Wait even on persist error: a conflict reload or a verified
		// post-rename commit may have enqueued a pass — the caller must
		// not return before its side effects ran.
		s.waitSync(w)
		return nil, err
	}
	out := s.RoutingPayload()
	s.mgmtMu.Unlock()
	s.waitSync(w)
	return out, nil
}

// CreateVirtualModel implements management.Backend: validate against the
// effective instances, persist the alias in overlay.Routing, re-apply and
// push the catalog so the canonical "smart/<alias>" model publishes.
func (s *Service) CreateVirtualModel(req management.RoutingAliasRequest) (map[string]any, error) {
	alias := strings.TrimSpace(req.Alias)
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	cur := s.current().Config
	if _, exists := cur.Routing.VirtualModels[alias]; exists {
		s.mgmtMu.Unlock()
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
	w, err := s.persistRoutingSpecChecked(spec, cur, alias)
	if err != nil {
		s.mgmtMu.Unlock()
		// Wait even on persist error: a conflict reload or a verified
		// post-rename commit may have enqueued a pass.
		s.waitSync(w)
		return nil, err
	}
	view := s.routingAliasView(alias)
	s.mgmtMu.Unlock()
	s.waitSync(w)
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
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	cur := s.current().Config
	spec := config.SpecOf(cur.Routing)
	vm, exists := specAlias(spec, alias)
	if !exists {
		s.mgmtMu.Unlock()
		return nil, management.Err(404, "alias_not_found", "alias "+alias+" not found")
	}
	vm = applyAliasPatch(vm, patch)
	spec.VirtualModels[alias] = vm
	w, err := s.persistRoutingSpecChecked(spec, cur, alias)
	if err != nil {
		s.mgmtMu.Unlock()
		s.waitSync(w)
		return nil, err
	}
	view := s.routingAliasView(alias)
	s.mgmtMu.Unlock()
	s.waitSync(w)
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
	s.probeAuthDir() // P01b: pre-lock bounded auth-dir probe
	s.mgmtMu.Lock()
	spec := config.SpecOf(s.current().Config.Routing)
	if _, exists := specAlias(spec, alias); !exists {
		s.mgmtMu.Unlock()
		return management.Err(404, "alias_not_found", "alias "+alias+" not found")
	}
	delete(spec.VirtualModels, alias)
	w, err := s.persistRoutingSpec(spec)
	s.mgmtMu.Unlock()
	s.waitSync(w)
	return err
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
		report := reasoningReport(vm, s.metaView(cur))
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
			res := catalog.ReasoningIntersection(vm, s.metaView(cur))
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
// writes it into the overlay, re-applies — the sync worker's full pass
// then pushes the catalog. Caller holds s.mgmtMu; the returned waiter
// must be awaited AFTER mgmtMu is released.
func (s *Service) persistRoutingSpecChecked(spec *config.RoutingSpec, cfg config.Config, mutated ...string) (*syncWaiter, error) {
	rt, _, err := config.BuildRouting(spec, &cfg)
	if err != nil {
		return nil, routingValidationErr(err)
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
		res := catalog.ReasoningIntersection(vm, s.metaView(cfg))
		if res.State != modelmeta.LevelStateOK {
			return nil, management.Err(400, "invalid_fixed_effort", fmt.Sprintf(
				"alias %q: fixed_effort %q cannot be verified (reasoning state %s: %s)",
				alias, vm.FixedEffort, res.State, res.Reason))
		}
		if !modelmeta.HasLevel(res.Levels, vm.FixedEffort) {
			return nil, management.Err(400, "invalid_fixed_effort", fmt.Sprintf(
				"alias %q: fixed_effort %q is not in the shared reasoning levels %v",
				alias, vm.FixedEffort, res.Levels))
		}
	}
	return s.persistRoutingSpec(spec)
}

// persistRoutingSpec writes spec into the overlay transactionally
// (STRICT ATOMIC, P01.1), re-applies the effective config — the sync
// worker's full pass then pushes the catalog on every enabled instance
// so added/removed/renamed aliases (and changed Thinking declarations)
// publish through model.for_auth. Caller holds s.mgmtMu; the returned
// waiter must be awaited AFTER mgmtMu is released (nil when the commit
// was rejected before any state change).
//
// The error return is ALWAYS a hard management error: pre-rename
// failures reject the mutation outright (no RAM change, no reapply);
// post-rename uncertainty reports persist_unconfirmed with the change
// applied. There is no degraded/persisted=false outcome anymore.
func (s *Service) persistRoutingSpec(spec *config.RoutingSpec) (*syncWaiter, error) {
	if spec != nil && spec.Independent != nil {
		// P05-FIX2: routing.independent is deployment-level (base YAML
		// only) — the overlay spec must never persist it. SpecOf still
		// emits the flag because syncworker.routingFingerprint hashes
		// SpecOf output and an independent toggle MUST change the
		// fingerprint (otherwise pushAllEnabledCatalogs skips the
		// republish that hands smart/* back to custom credentials).
		// Strip it here, at the persistence boundary, on a copy so the
		// caller's spec is untouched.
		cp := *spec
		cp.Independent = nil
		spec = &cp
	}
	ov := s.overlayContent()
	ov.Routing = spec
	committed, commitErr := s.overlayCommit(ov)
	if commitErr != nil && !committed {
		// Rejected: nothing applied. A conflict reload may have changed
		// RAM — converge then; other pre-rename failures enqueue nothing.
		var w *syncWaiter
		if errors.Is(commitErr, errOverlayConflict) {
			w = s.reapplyFromOverlay()
		}
		return w, overlayMgmtErr(committed, commitErr)
	}
	w := s.reapplyFromOverlay()
	if commitErr != nil {
		return w, overlayMgmtErr(committed, commitErr)
	}
	return w, nil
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
		"models":           s.publishedIDs(snap, inst),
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
// (they resolve targets globally). snap supplies the routing section so
// the view stays consistent with the snapshot it was captured from —
// callers rendering after mgmtMu is released (P01.1-R F3) must not
// re-read s.current() mid-render.
func (s *Service) publishedIDs(snap *snapshot, inst *config.Instance) []string {
	if inst.Disabled {
		return []string{}
	}
	published := s.catalog.Models(inst)
	out := make([]string, 0, len(published))
	for _, m := range published {
		out = append(out, inst.ID+"/"+m)
	}
	rt := snap.Config.Routing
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

// routingStatusView builds the routing branch shared by /status and the
// slim /routing/status endpoint: enabled flag, per-alias views with live
// cooldown state, stream_reads, recent events and the routing.record
// sync state. It performs NO host/upstream calls — every input is the
// committed snapshot plus in-memory router/catalog state. Returns nil
// when routing has nothing configured to report (same gate as /status).
func (s *Service) routingStatusView(snap *snapshot) map[string]any {
	rt := snap.Config.Routing
	if !(rt.Enabled || len(rt.VirtualModels) > 0 || rt.Independent) {
		return nil
	}
	// One metaView for the whole render (P03-R L1): Status rows and
	// the reasoning enrichment share a single catalog generation.
	view := s.metaView(snap.Config)
	metaFor := func(t config.RouteTarget) modelmeta.Meta {
		return catalog.TargetMeta(t, view)
	}
	models := router.StatusWithMeta(rt, s.router, metaFor)
	enrichRoutingViews(models, rt, view)
	routingView := map[string]any{
		"enabled":      rt.Enabled,
		"models":       models,
		"stream_reads": s.router.StreamReads(),
		"recent":       s.router.Recent(32),
	}
	// P02: surface the routing-record sync state (synced/pending/
	// conflict/disabled + reason) — nil hides the object entirely
	// when independent mode is off and no record was ever seen.
	if rec := s.routingRecordStatus(rt); rec != nil {
		routingView["record"] = rec
	}
	return routingView
}

// RoutingStatusPayload renders GET /routing/status — the slim routing-sync
// surface the routing tab polls every 5s. It returns exactly the branches
// the routing view consumes (routing incl. record, sync, overlay,
// catalog_native) plus bare instance ids for native/custom target
// classification — and NOTHING else: no per-instance views, so no
// host.auth.list scans and no per-key upstream quota RPCs ride the poll
// (P04-R M1). /status keeps its full shape for the other tabs.
func (s *Service) RoutingStatusPayload() map[string]any {
	snap := s.current()
	out := map[string]any{}
	if rt := s.routingStatusView(snap); rt != nil {
		out["routing"] = rt
	}
	out["sync"] = s.syncw.status()
	if s.nativecat != nil {
		if sts := s.nativecat.Statuses(); len(sts) > 0 {
			out["catalog_native"] = sts
		}
	}
	out["overlay"] = s.overlayStatus()
	// Bare instance ids only — enough for the UI to tell native providers
	// from instance-scoped targets without paying for instance views.
	ids := make([]string, 0, len(snap.Config.Instances))
	for id := range snap.Config.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out["instances"] = ids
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
	if rt := s.routingStatusView(snap); rt != nil {
		out["routing"] = rt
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
	// Sync-worker surface (P01a): last completed generation, pending
	// flag and last pass-level error — lets operators see a stuck or
	// failing auth-file reconcile without log access.
	out["sync"] = s.syncw.status()
	// P03 native-catalog surface: per-provider host.model.catalog state
	// (ok/empty-no-credential/error-*/unsupported-callback/fetching)
	// with model counts and last-fetch timestamps — the provenance
	// behind native target metadata.
	if s.nativecat != nil {
		if sts := s.nativecat.Statuses(); len(sts) > 0 {
			out["catalog_native"] = sts
		}
	}
	// Overlay durability surface (P01b/P01.1): disk-state classification —
	// no_auth_dir/no_file/empty/ok/missing/corrupt/read_error plus
	// unconfirmed/last_persist_error — so a persist failure is visible
	// instead of silently serving base YAML.
	out["overlay"] = s.overlayStatus()
	return out
}
