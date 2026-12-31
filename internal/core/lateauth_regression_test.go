package core

// lateauth_regression_test.go — Lane B3 regression tests for the P01b
// late-auth recovery gap found by real-host integration test S3
// (docs/INDEPENDENT_SMART_ROUTING_P01.md §P01b): when auth-dir contains
// only provider-hub.overlay (+ the secret file) and NO .json
// credentials, the plugin never learns auth-dir (overlay.state =
// no_auth_dir) and — before this lane — never recovered when credentials
// appeared later, because nothing called host.auth.list again.
//
// The fix under test: a bounded periodic auth-dir probe living on the
// sync worker (syncworker.go probeTimer → probeTick → probeAuthDir)
// plus recoverLateAuth — the full recovery path that loads the overlay
// from disk and re-applies the effective config so overlay-managed
// instances/aliases appear and their credentials mint. (P01.1 STRICT
// ATOMIC removed the deferred-mutation flush this comment used to
// describe: rejected mutations are never stored, so recovery only
// adopts disk truth.)
//
// Helpers are prefixed lareg to avoid collisions with other lanes.

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
)

// ---------------------------------------------------------------------------
// lareg hosts
// ---------------------------------------------------------------------------

// laregLateHost wraps fakeHost so AuthList returns ONLY *.json entries
// while authReady is false — the production host.auth.list contract
// (auth credentials only; the overlay and .provider-hub-secret are not
// .json and must not resolve auth-dir). Flipping authReady simulates
// "credentials appear later" (e.g. the user runs `auth login`) without
// sleeps: the next probe sees the files.
//
// allCalls counts EVERY AuthList invocation; probeCalls counts only the
// ones made while authReady == false (the discovery-probe window).
// NOTE: allCalls also counts non-probe consumers (reconcile keeper
// scans, catalog pushes, the router quota gate) — flat-window
// assertions must use Service.discoverLists instead, which only counts
// the auth-dir discovery path.
type laregLateHost struct {
	*fakeHost
	authReady  atomic.Bool
	allCalls   atomic.Int32
	probeCalls atomic.Int32
}

func newLaregLateHost(t *testing.T) *laregLateHost {
	t.Helper()
	return &laregLateHost{fakeHost: newFakeHost(t)}
}

// reveal flips the host to "credentials exist": AuthList now returns
// every directory entry (minted .json files included).
func (h *laregLateHost) reveal() { h.authReady.Store(true) }

func (h *laregLateHost) AuthList() ([]auth.FileEntry, error) {
	h.allCalls.Add(1)
	if !h.authReady.Load() {
		h.probeCalls.Add(1)
		entries, err := h.fakeHost.AuthList()
		if err != nil {
			return nil, err
		}
		out := make([]auth.FileEntry, 0, len(entries))
		for _, e := range entries {
			if strings.HasSuffix(e.Name, ".json") {
				out = append(out, e)
			}
		}
		return out, nil
	}
	return h.fakeHost.AuthList()
}

// laregGateHost wraps laregLateHost: once armed, AuthList blocks on a
// gate channel — simulates a probe in flight during Stop.
type laregGateHost struct {
	*laregLateHost
	armed    atomic.Bool
	gate     chan struct{}
	gateOnce sync.Once
	entered  chan struct{}
	entOnce  sync.Once
}

func newLaregGateHost(t *testing.T) *laregGateHost {
	t.Helper()
	return &laregGateHost{
		laregLateHost: newLaregLateHost(t),
		gate:          make(chan struct{}),
		entered:       make(chan struct{}),
	}
}

func (h *laregGateHost) arm() { h.armed.Store(true) }

func (h *laregGateHost) release() { h.gateOnce.Do(func() { close(h.gate) }) }

func (h *laregGateHost) AuthList() ([]auth.FileEntry, error) {
	if h.armed.Load() {
		h.entOnce.Do(func() { close(h.entered) })
		<-h.gate
	}
	return h.laregLateHost.AuthList()
}

// laregFastProbe shrinks the worker probe's initial backoff for the
// duration of one test and restores it on cleanup. Must run BEFORE New()
// — the worker snapshots the delay inside newSyncWorker.
func laregFastProbe(t *testing.T) {
	t.Helper()
	lateAuthProbeInitDelay.Store(int64(time.Millisecond))
	t.Cleanup(func() { lateAuthProbeInitDelay.Store(int64(2 * time.Second)) })
}

// ---------------------------------------------------------------------------
// 1. Late-auth recovery: the S3 gap.
// ---------------------------------------------------------------------------

// TestLateAuthRecovery_overlayLoadsAndMints_fixed reproduces the S3
// production shape: auth-dir holds ONLY provider-hub.overlay (+ secret)
// at boot — zero .json credentials — so auth-dir stays unknown
// (overlay.state=no_auth_dir) and the overlay is never loaded. The
// worker's periodic probe keeps calling host.auth.list; when the first
// credential appears (reveal), the probe discovers auth-dir, runs
// recoverLateAuth — the on-disk overlay loads into RAM, the effective
// config gains its managed instance + routing alias, and the enqueued
// full pass mints credentials.
//
// FIXED assertions:
//   - before reveal: state=no_auth_dir, overlay instances absent,
//     zero auth files, and the probe demonstrably ran (probeCalls ≥ 2);
//   - after reveal: ui-late + smart/late-alias appear in the effective
//     config, the alias publishes via model.for_auth, credentials are
//     minted, and /status.overlay reports ok;
//   - afterwards the probe disengages (needsAuthProbe false → flat
//     AuthList count).
func TestLateAuthRecovery_overlayLoadsAndMints_fixed(t *testing.T) {
	laregFastProbe(t)
	host := newLaregLateHost(t)

	// A valid overlay already sits on disk — written by a previous boot
	// whose credentials were later cleaned (the S3 shape). It carries a
	// managed instance AND a routing alias.
	ovregSeedOverlay(t, host.fakeHost, `{
  "instances": {
    "ui-late": {"spec": {
      "ID": "ui-late", "Adapter": "openai-chat",
      "BaseURL": "http://127.0.0.1:9901",
      "Keys": ["late-key-1"],
      "AllowPrivateUpstream": true
    }}
  },
  "routing": {
    "virtual_models": {
      "late-alias": {"targets": [{"model": "ui-late/m1"}]}
    }
  }
}`)
	if ovregJSONFileCount(t, host.fakeHost) != 0 {
		t.Fatal("setup: auth-dir must start with zero .json files")
	}

	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })

	// Base config with zero instances: mergeOverlay runs while
	// auth-dir is unknown → state=no_auth_dir, RAM empty.
	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if st := ovregOverlayState(t, s)["state"]; st != "no_auth_dir" {
		t.Fatalf("overlay state = %v, want no_auth_dir", st)
	}
	if s.current().Config.Instances["ui-late"] != nil {
		t.Fatal("ui-late applied before auth-dir was known")
	}
	if s.current().Config.Routing.VirtualModels["late-alias"] != nil {
		t.Fatal("late-alias applied before auth-dir was known")
	}

	// Wait until the periodic probe has actually fired at least twice —
	// proof the gap is covered by a real timer, not a one-shot.
	swregWaitFor(t, func() bool { return host.probeCalls.Load() >= 2 },
		"periodic auth-dir probe to fire repeatedly")

	// Credentials appear (the user ran `auth login` / a file drop).
	host.reveal()

	// The next probe tick discovers auth-dir → recoverLateAuth loads
	// the overlay → re-apply enqueues a full pass → mint.
	swregWaitFor(t, func() bool {
		return s.current().Config.Instances["ui-late"] != nil
	}, "overlay-managed instance to appear after auth-dir discovery")

	// The routing alias from the overlay is effective AND publishes.
	vm := s.current().Config.Routing.VirtualModels["late-alias"]
	if vm == nil {
		t.Fatal("late-alias missing from effective routing after recovery")
	}
	swregWaitFor(t, func() bool {
		return forAuthHas(s, "ui-late", "smart/late-alias")
	}, "late-alias to publish via model.for_auth")

	// Credentials for the recovered instance were minted.
	swregWaitFor(t, func() bool {
		return len(authFilesFor(host.fakeHost, "ui-late")) > 0
	}, "ui-late credentials to be minted")

	// /status.overlay reports a healthy committed state.
	if st := ovregOverlayState(t, s)["state"]; st != "ok" {
		t.Fatalf("overlay state after recovery = %v, want ok", st)
	}

	// Idempotency: once auth-dir is known and the overlay clean,
	// needsAuthProbe goes false — the worker timer keeps firing but
	// never calls the host again. Assert on discoverLists (the
	// discovery-path counter): ModelsForAuth's quota gate and reconcile
	// scans call AuthList through other paths and must not count.
	swregWaitFor(t, func() bool { return !s.needsAuthProbe() },
		"probe gate to disengage after recovery")
	time.Sleep(50 * time.Millisecond)
	calls := s.discoverLists.Load()
	time.Sleep(150 * time.Millisecond)
	if got := s.discoverLists.Load(); got != calls {
		t.Fatalf("auth-dir discovery calls continued after recovery stabilized: %d -> %d", calls, got)
	}
}

// TestLateAuthRecovery_rejectedMutationsStayRejected_fixed covers the
// P01.1 strict-atomic counterpart of the old deferred-flush case: while
// auth-dir is unknown a management mutation is REJECTED (persist_failed)
// even though a pre-existing overlay sits on disk. On auth-dir
// discovery recoverLateAuth loads the disk content — but the rejected
// routing toggle is NOT replayed: disk and RAM keep only what was
// actually committed.
//
// P01.1 CHANGE (was deferred flush): previously the RAM-degraded
// mutation (ovDirty) merged with disk content and flushed on the auth
// signal. STRICT ATOMIC has no deferred state — the rejected mutation
// left nothing behind, so recovery adopts disk truth only.
func TestLateAuthRecovery_rejectedMutationsStayRejected_fixed(t *testing.T) {
	laregFastProbe(t)
	host := newLaregLateHost(t)

	// Disk overlay carries ghost-ui (never loaded while auth-dir
	// unknown).
	ovregSeedOverlay(t, host.fakeHost, `{
  "instances": {
    "ghost-ui": {"spec": {
      "ID": "ghost-ui", "Adapter": "openai-chat",
      "BaseURL": "http://127.0.0.1:9901",
      "Keys": ["ghost-key-1"],
      "AllowPrivateUpstream": true
    }}
  }
}`)

	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })

	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if st := ovregOverlayState(t, s)["state"]; st != "no_auth_dir" {
		t.Fatalf("overlay state = %v, want no_auth_dir", st)
	}

	// Mutation while auth-dir is unknown: REJECTED — real error, RAM
	// unchanged, disk untouched.
	if _, err := s.SetRoutingEnabled(true); mgmtErrCode(err) != "persist_failed" {
		t.Fatalf("SetRoutingEnabled err = %v, want persist_failed", err)
	}
	if s.current().Config.Routing.Enabled {
		t.Fatal("RAM routing enabled — rejected mutation was applied")
	}
	raw := ovregOverlayBytesRaw(t, host.fakeHost)
	if !strings.Contains(string(raw), "ghost-ui") || strings.Contains(string(raw), `"enabled": true`) {
		t.Fatalf("on-disk overlay changed by rejected mutation: %s", raw)
	}

	// First credential appears → probe discovers auth-dir → recovery
	// loads the disk overlay. ghost-ui becomes effective; the rejected
	// routing toggle does NOT.
	host.reveal()

	swregWaitFor(t, func() bool {
		return s.current().Config.Instances["ghost-ui"] != nil
	}, "disk overlay content to load via late-auth recovery")
	if s.current().Config.Routing.Enabled {
		t.Fatal("rejected routing toggle applied after auth discovery")
	}

	// The on-disk overlay is byte-identical — recovery performed no
	// write (nothing was dirty to flush).
	raw = ovregOverlayBytesRaw(t, host.fakeHost)
	var disk overlay
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("post-recovery overlay unparseable: %v (%s)", err, raw)
	}
	if disk.Instances["ghost-ui"] == nil {
		t.Fatal("ghost-ui missing from overlay after recovery")
	}
	if disk.Routing != nil && disk.Routing.Enabled != nil && *disk.Routing.Enabled {
		t.Fatal("routing flag appeared on disk — rejected mutation was persisted")
	}
	// ghost-ui's credentials minted by the recovery pass.
	swregWaitFor(t, func() bool {
		return len(authFilesFor(host.fakeHost, "ghost-ui")) > 0
	}, "ghost-ui credentials to be minted")
}

// ---------------------------------------------------------------------------
// 1b. Post-lifetime auth: event-driven recovery still covers it.
// ---------------------------------------------------------------------------

// TestLateAuthRecovery_afterProbeLifetime_fixed verifies the P01.1
// contract for auth appearing AFTER the probe's 30-minute lifetime cap:
// the periodic timer parks at probeLifetime (one last probe fires, then
// the delay becomes 30 minutes), but recovery must still work — the
// event-driven paths (AuthSave → noteAuthPath, mutation-entry probes,
// sync-pass probes) do not depend on the timer. Backdating probeStart
// simulates "minute 31" without waiting.
func TestLateAuthRecovery_afterProbeLifetime_fixed(t *testing.T) {
	laregFastProbe(t)
	host := newLaregLateHost(t)

	ovregSeedOverlay(t, host.fakeHost, `{
  "instances": {
    "ghost-late": {"spec": {
      "ID": "ghost-late", "Adapter": "openai-chat",
      "BaseURL": "http://127.0.0.1:9901",
      "Keys": ["late-key-1"],
      "AllowPrivateUpstream": true
    }}
  }
}`)

	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })

	// Simulate "minute 31": probeStart backdated beyond probeLifetime,
	// delay tiny so the next tick fires immediately and parks.
	s.syncw.mu.Lock()
	s.syncw.probeStart = time.Now().Add(-2 * probeLifetime)
	s.syncw.probeDelay = time.Millisecond
	s.syncw.mu.Unlock()

	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	// The lifetime-capped tick still ran ONE probe before parking.
	swregWaitFor(t, func() bool { return host.probeCalls.Load() >= 1 },
		"post-lifetime probe tick to fire once")

	// Auth appears at "minute 31": the timer is parked 30min out, so
	// recovery must come from the event path — a YAML-configured
	// instance mints the first credential → noteAuthPath →
	// recoverLateAuth.
	host.reveal()
	if err := s.Configure([]byte(`enabled: true
instances:
  boot-inst:
    adapter: openai-chat
    base-url: "http://127.0.0.1:9901"
    allow-private-upstream: true
    keys: ["boot-key-1"]
    models: ["m1"]
`), false); err != nil {
		t.Fatalf("re-Configure with instance: %v", err)
	}
	swregWaitFor(t, func() bool {
		return s.current().Config.Instances["ghost-late"] != nil
	}, "ghost-late to load via event-driven recovery after probe lifetime")
	swregWaitFor(t, func() bool {
		return len(authFilesFor(host.fakeHost, "ghost-late")) > 0
	}, "ghost-late credentials to be minted after recovery")
}

// ---------------------------------------------------------------------------
// 2. Probe lifecycle: stops when stable, dies with Stop.
// ---------------------------------------------------------------------------

// TestLateAuthProbe_stopsWhenStable_fixed verifies the probe fully
// disengages once auth-dir is known and the overlay is clean: after a
// normal Configure mints credentials (noteAuthPath binds auth-dir),
// needsAuthProbe is false and AuthList call count stays flat — no
// periodic host calls.
func TestLateAuthProbe_stopsWhenStable_fixed(t *testing.T) {
	host := newLaregLateHost(t)
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })

	// Reveal up-front: credentials "already exist" — AuthList returns
	// them once the first mint lands.
	host.reveal()
	if err := s.Configure([]byte(swregConfigA), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if s.authDir() == "" {
		t.Fatal("setup: auth-dir not discovered after mint")
	}
	if s.needsAuthProbe() {
		t.Fatal("needsAuthProbe still true after auth-dir known + clean overlay")
	}

	// Let the worker timer fire several times: the gate keeps it inert
	// — the discovery-path call count must stay flat (reconcile/push
	// passes are done; ModelsForAuth's quota gate uses a different
	// path and is not asserted here).
	time.Sleep(150 * time.Millisecond)
	calls := s.discoverLists.Load()
	time.Sleep(200 * time.Millisecond)
	if got := s.discoverLists.Load(); got != calls {
		t.Fatalf("auth-dir discovery calls continued while probe disengaged: %d -> %d", calls, got)
	}
}

// TestLateAuthProbe_stopMidProbe_fixed verifies Stop kills the probe:
// while a probe is blocked inside host.auth.list, Stop returns within
// its bound (the in-flight call may outlive it — documented), and after
// release + settle NO further AuthList calls happen — the worker is
// gone, no goroutine leak, no host calls after bridge close.
func TestLateAuthProbe_stopMidProbe_fixed(t *testing.T) {
	laregFastProbe(t)
	host := newLaregGateHost(t)
	s := New(host, "test", Options{Upstream: &fakeUpstream{}, Catalog: testStaticCatalog{}})
	t.Cleanup(func() { s.Stop(2 * time.Second) })

	if err := s.Configure([]byte("enabled: true\n"), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	// Arm the gate and wait for a probe to be inside AuthList.
	host.arm()
	select {
	case <-host.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("gated AuthList never reached — probe did not fire")
	}

	// Stop while the probe is in flight: bounded return.
	stopDone := make(chan struct{})
	go func() { s.Stop(2 * time.Second); close(stopDone) }()
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop blocked >5s while probe in flight")
	}

	// Release the in-flight call; the worker exits at the next ctx
	// check — no further probes. Assert on discoverLists: the blocked
	// call already counted, and nothing may follow it.
	host.release()
	time.Sleep(100 * time.Millisecond)

	callsAfterStop := s.discoverLists.Load()
	time.Sleep(150 * time.Millisecond)
	if got := s.discoverLists.Load(); got != callsAfterStop {
		t.Fatalf("auth-dir discovery calls continued after Stop: %d -> %d", callsAfterStop, got)
	}
}
