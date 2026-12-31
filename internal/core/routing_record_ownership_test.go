package core

// P02.1 F3 — canonical ownership for the routing record
// (docs/INDEPENDENT_SMART_ROUTING_P02_1.md §1–§2).
//
// The host passes FileName (auth.parse) and AuthID (model.for_auth /
// executor.*) as the credential's RELATIVE PATH inside auth-dir, stable
// across cold-start, watcher, host.auth.save and management. A byte-
// identical copy of provider-hub.routing.json under ANY other name
// verifies its signature but must NEVER gain record rights: parse
// registers it handled+disabled with stripped storage, and every
// consumer path (ModelsForAuth, Execute, ExecuteStream) rejects a
// routing-record credential whose host identity is not exactly the
// canonical file name — including empty AuthID (fail closed).
//
// These tests exercise the host-facing surface directly: ParseAuth is
// called with the FileName the host would pass, and ModelsForAuth /
// ExecRequest carry the AuthID the host would resolve from auth.ID.
// fakeHost.AuthList only enumerates top-level files, so subdir copies
// are driven through ParseAuth/consumer calls exactly as the host's
// recursive scan would present them.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
)

// rrtCopyName is the exploit name from the P02.1 host evidence: a
// byte-identical copy with a VALID signature under a different file.
const rrtCopyName = "provider-hub.routing-copy.json"

// rrtSeedNative drops a foreign credential into auth-dir so auth-dir +
// the persisted secret ring bind before the routing pass needs them.
func rrtSeedNative(t *testing.T, host *fakeHost) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(host.authDir, "devin-native.json"),
		[]byte(`{"type":"devin","access_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// rrtWriteCopy byte-copies srcName to dstName inside authDir (the
// exploit's `cp` — same bytes, same valid sig, different name) and
// returns the copied bytes.
func rrtWriteCopy(t *testing.T, host *fakeHost, srcName, dstName string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(host.authDir, srcName))
	if err != nil {
		t.Fatalf("read %s: %v", srcName, err)
	}
	if err := os.WriteFile(filepath.Join(host.authDir, dstName), raw, 0o600); err != nil {
		t.Fatalf("write copy %s: %v", dstName, err)
	}
	return raw
}

// rrtRecordRequestFor builds an ExecRequest carrying record storage under
// an arbitrary host identity (AuthID = the FileName the host resolved).
func rrtRecordRequestFor(authID, model string, storage []byte) ExecRequest {
	return ExecRequest{
		AuthID:         authID,
		AuthProvider:   auth.ProviderID,
		Model:          model,
		Payload:        []byte(`{"model":"` + model + `","messages":[]}`),
		StorageJSON:    storage,
		AuthAttributes: map[string]string{"role": "routing"},
		AuthMetadata:   map[string]any{"role": "routing"},
		HostCallbackID: "cb-own",
	}
}

// rrtAssertCopyInert verifies the three consumer surfaces for a routing
// record presented under a non-canonical host identity: parse disabled,
// for_auth publishes nothing, execute/stream reject with zero host
// model calls.
func rrtAssertCopyInert(t *testing.T, s *Service, host *fakeHost, calls *int,
	authID string, storage []byte) {
	t.Helper()

	// (a) parse: handled + disabled, storage stripped.
	parsed, handled, err := s.ParseAuth(auth.ProviderID, authID, storage)
	if err != nil {
		t.Fatalf("ParseAuth(%q): %v", authID, err)
	}
	if !handled {
		t.Fatalf("%s fell through (handled=false)", authID)
	}
	if parsed == nil || !parsed.Disabled {
		t.Fatalf("%s parsed enabled: %+v", authID, parsed)
	}
	if len(parsed.StorageJSON) != 0 {
		t.Fatalf("%s returned routing storage to the host (%d bytes)", authID, len(parsed.StorageJSON))
	}

	// (b) for_auth with the copy's AuthID publishes nothing.
	res := s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		authID, storage)
	if ids := rrtModelIDs(res); len(ids) != 0 {
		t.Fatalf("%s published models under its own AuthID: %v", authID, ids)
	}
	// …and an EMPTY AuthID (direct-route / no identity) is equally
	// fail-closed for routing storage.
	res = s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		"", storage)
	if ids := rrtModelIDs(res); len(ids) != 0 {
		t.Fatalf("%s published models under empty AuthID: %v", authID, ids)
	}

	// (c) execute + stream reject before any host.model.* call.
	before := *calls
	if _, err := s.Execute(context.Background(),
		rrtRecordRequestFor(authID, "smart/coding-auto", storage)); err == nil {
		t.Fatalf("%s credential executed smart/*", authID)
	}
	if _, err := s.ExecuteStream(context.Background(),
		rrtRecordRequestFor(authID, "smart/coding-auto", storage), "out-copy"); err == nil {
		t.Fatalf("%s credential opened a stream for smart/*", authID)
	}
	if *calls != before {
		t.Fatalf("%s requests reached host.model.* %d time(s)", authID, *calls-before)
	}
}

// ---------------------------------------------------------------------------
// layer 1: parse-time rejection
// ---------------------------------------------------------------------------

// TestRRTOwnershipCopyRejectedAtParse: a byte-identical copy of the
// canonical record under another name must parse handled+DISABLED —
// never enabled — and must NOT hand the routing storage back to the
// host (stripped), so no other plugin branch can mistake it for the
// record. The canonical file itself still parses enabled.
func TestRRTOwnershipCopyRejectedAtParse(t *testing.T) {
	host := rrtNewHost(t)
	rrtSeedNative(t, host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the first signature commit enqueued —
	// rrtWriteCopy/rrtRecordStorage read the record bytes and a pending
	// touchRoutingRecord re-save could tear them (P05-A1).
	swregDrainSync(t, s)
	copyRaw := rrtWriteCopy(t, host, rrtRecordFileName, rrtCopyName)

	// The copy: handled (claimed as ours), disabled, storage stripped.
	parsed, handled, err := s.ParseAuth(auth.ProviderID, rrtCopyName, copyRaw)
	if err != nil {
		t.Fatalf("ParseAuth copy: %v", err)
	}
	if !handled {
		t.Fatal("copy fell through (handled=false) — host could try other plugins")
	}
	if parsed == nil || !parsed.Disabled {
		t.Fatalf("copy parsed enabled: %+v", parsed)
	}
	if len(parsed.StorageJSON) != 0 {
		t.Fatalf("copy returned routing storage to the host (%d bytes)", len(parsed.StorageJSON))
	}

	// The canonical file is unaffected.
	canonRaw := rrtRecordStorage(t, host)
	parsed, handled, err = s.ParseAuth(auth.ProviderID, rrtRecordFileName, canonRaw)
	if err != nil || !handled || parsed == nil || parsed.Disabled {
		t.Fatalf("canonical ParseAuth regressed: handled=%v disabled=%v err=%v",
			handled, parsed != nil && parsed.Disabled, err)
	}
}

// ---------------------------------------------------------------------------
// layer 1+2: canonical + copy coexisting
// ---------------------------------------------------------------------------

// TestRRTOwnershipCopyGainsNoRights: a byte-identical copy of the
// canonical record under another name must be inert on every surface
// while the canonical credential keeps serving in the same service.
func TestRRTOwnershipCopyGainsNoRights(t *testing.T) {
	host := rrtNewHost(t)
	rrtSeedNative(t, host)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the first signature commit enqueued
	// before rrtWriteCopy/rrtRecordStorage read the record bytes
	// (P05-A1 torn-read flake).
	swregDrainSync(t, s)
	copyRaw := rrtWriteCopy(t, host, rrtRecordFileName, rrtCopyName)

	rrtAssertCopyInert(t, s, host, calls, rrtCopyName, copyRaw)

	// Sanity: the canonical credential still publishes and executes —
	// the ownership check must not break the real record.
	canonRaw := rrtRecordStorage(t, host)
	res := s.ModelsForAuth(nil, map[string]string{"role": "routing"},
		rrtRecordFileName, canonRaw)
	if ids := rrtModelIDs(res); len(ids) != 1 || ids[0] != "smart/coding-auto" {
		t.Fatalf("canonical record stopped publishing: %v", ids)
	}
	if _, err := s.Execute(context.Background(),
		rrtRecordRequestFor(rrtRecordFileName, "smart/coding-auto", canonRaw)); err != nil {
		t.Fatalf("canonical record execute regressed: %v", err)
	}
}

// TestRRTOwnershipCopyInertAlone: when the canonical file is gone and
// only the copy remains, the copy must NOT inherit record rights —
// smart/* is published nowhere. The canonical file is removed AFTER
// Configure so the sync worker (which only converges the canonical
// name) never runs again and cannot re-mint it mid-test.
func TestRRTOwnershipCopyInertAlone(t *testing.T) {
	host := rrtNewHost(t)
	rrtSeedNative(t, host)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the first signature commit enqueued —
	// rrtWriteCopy reads the record bytes and a pending push re-save
	// could tear the read (P05-A1).
	swregDrainSync(t, s)
	copyRaw := rrtWriteCopy(t, host, rrtRecordFileName, rrtCopyName)
	// Canonical lost (operator deleted it / never synced back): remove
	// it directly — the host's auth-dir delete path does the same. No
	// further Configure means no sync pass re-mints it.
	if err := os.Remove(filepath.Join(host.authDir, rrtRecordFileName)); err != nil {
		t.Fatal(err)
	}

	rrtAssertCopyInert(t, s, host, calls, rrtCopyName, copyRaw)
}

// TestRRTOwnershipCopyInSubdirRejected: the host scans auth-dir
// RECURSIVELY — a copy at sub/provider-hub.routing.json parses with
// FileName/AuthID "sub/provider-hub.routing.json". The prefix makes it
// non-canonical: handled+disabled at parse, zero rights at consumers.
func TestRRTOwnershipCopyInSubdirRejected(t *testing.T) {
	host := rrtNewHost(t)
	rrtSeedNative(t, host)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the first signature commit enqueued —
	// the os.ReadFile below copies the canonical record and a pending
	// touchRoutingRecord re-save could tear it (P05-A1).
	swregDrainSync(t, s)
	subName := "sub/" + rrtRecordFileName
	subDir := filepath.Join(host.authDir, "sub")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(host.authDir, rrtRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, rrtRecordFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	rrtAssertCopyInert(t, s, host, calls, subName, raw)
}

// ---------------------------------------------------------------------------
// canonical unaffected: restart-equivalent + OFF mode
// ---------------------------------------------------------------------------

// TestRRTOwnershipCanonicalSurvivesRestart: a fresh service over the
// same auth-dir (cold restart) must still serve the canonical record —
// the FileName/AuthID check is name-based, not state-based.
func TestRRTOwnershipCanonicalSurvivesRestart(t *testing.T) {
	host := rrtNewHost(t)
	rrtSeedNative(t, host)
	calls := rrtModelCaller(host)
	s1 := rrtService(t, host, &fakeUpstream{}, false)
	if err := s1.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	s1.Stop(2 * time.Second) // simulate host restart: service torn down

	// Second service on the same auth-dir = cold restart.
	s2 := rrtService(t, host, &fakeUpstream{}, false)
	if err := s2.Configure([]byte(rrtZeroInstanceYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push s2's first signature commit enqueued —
	// rrtRecordStorage reads the record bytes and a pending
	// touchRoutingRecord re-save could tear the read (P05-A1).
	swregDrainSync(t, s2)
	res := s2.ModelsForAuth(nil, map[string]string{"role": "routing"},
		rrtRecordFileName, rrtRecordStorage(t, host))
	if ids := rrtModelIDs(res); len(ids) != 1 || ids[0] != "smart/coding-auto" {
		t.Fatalf("canonical record did not survive restart: %v", ids)
	}
	if _, err := s2.Execute(context.Background(),
		rrtRecordRequestFor(rrtRecordFileName, "smart/coding-auto",
			rrtRecordStorage(t, host))); err != nil {
		t.Fatalf("canonical execute after restart: %v", err)
	}
	_ = calls
}

// TestRRTOwnershipCopyInertIndependentOff: with routing.independent OFF
// the copy stays inert — the config gate already neutralizes every
// routing record; the ownership check must not change that.
func TestRRTOwnershipCopyInertIndependentOff(t *testing.T) {
	host := rrtNewHost(t)
	rrtSeedNative(t, host)
	calls := rrtModelCaller(host)
	s := rrtService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(rrtMixedYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain the invalidation push the first signature commit enqueued —
	// rrtWriteCopy below reads the canonical record bytes and a pending
	// touchRoutingRecord re-save could tear the read (P05-A1).
	swregDrainSync(t, s)
	copyRaw := rrtWriteCopy(t, host, rrtRecordFileName, rrtCopyName)
	offYAML := strings.Replace(rrtMixedYAML, "  independent: true\n", "", 1)
	if err := s.Configure([]byte(offYAML), false); err != nil {
		t.Fatal(err)
	}
	// Drain any invalidation push the ON->OFF signature change enqueued
	// before reading record bytes (P05-A1 torn-read guard; the push's
	// touchRoutingRecord is a no-op under OFF but the drain is cheap).
	swregDrainSync(t, s)

	// Copy: still handled+disabled at parse (independent of config).
	parsed, handled, err := s.ParseAuth(auth.ProviderID, rrtCopyName, copyRaw)
	if err != nil || !handled || parsed == nil || !parsed.Disabled {
		t.Fatalf("OFF copy parse: handled=%v disabled=%v err=%v",
			handled, parsed != nil && parsed.Disabled, err)
	}
	// for_auth: nothing for copy OR canonical while OFF.
	for _, id := range []string{rrtCopyName, rrtRecordFileName} {
		storage := copyRaw
		if id == rrtRecordFileName {
			storage = rrtRecordStorage(t, host)
		}
		res := s.ModelsForAuth(nil, map[string]string{"role": "routing"}, id, storage)
		if ids := rrtModelIDs(res); len(ids) != 0 {
			t.Fatalf("OFF: %s published %v", id, ids)
		}
	}
	// execute: both rejected, zero host calls.
	before := *calls
	for _, tc := range []struct {
		authID  string
		storage []byte
	}{
		{rrtCopyName, copyRaw},
		{rrtRecordFileName, rrtRecordStorage(t, host)},
	} {
		if _, err := s.Execute(context.Background(),
			rrtRecordRequestFor(tc.authID, "smart/coding-auto", tc.storage)); err == nil {
			t.Fatalf("OFF: %s executed", tc.authID)
		}
	}
	if *calls != before {
		t.Fatalf("OFF requests reached host.model.* %d time(s)", *calls-before)
	}
}
