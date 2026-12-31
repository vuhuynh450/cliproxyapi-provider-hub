package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// TestModelsForAuthDisabledOrDeleted pins the credential-retraction rule:
// model.for_auth must publish NOTHING for an instance that is disabled or
// gone — otherwise a credential file the host registered (a generic auth
// for an unhandled file, e.g. an unsigned drop whose instance was later
// deleted) would keep that instance's models reachable.
func TestModelsForAuthDisabledOrDeleted(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	storage := []byte(`{"type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-9"}`)

	if res := s.ModelsForAuth(nil, nil, "", storage); len(res.Models) == 0 {
		t.Fatal("enabled instance published no models (baseline broken)")
	}
	if _, err := s.SetInstanceDisabled("ollama-cloud", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if res := s.ModelsForAuth(nil, nil, "", storage); len(res.Models) != 0 {
		t.Fatalf("disabled instance still publishes %d models", len(res.Models))
	}
	if _, err := s.SetInstanceDisabled("ollama-cloud", false); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if res := s.ModelsForAuth(nil, nil, "", storage); len(res.Models) == 0 {
		t.Fatal("re-enabled instance did not resume publishing")
	}

	// Deleted instance: unsigned file claiming a removed instance stays on
	// disk (foreign file) but must publish zero models.
	del := []byte(`{"type":"provider-hub","instance":"ui-gone","upstream_key":"orphan"}`)
	if res := s.ModelsForAuth(nil, nil, "", del); len(res.Models) != 0 {
		t.Fatalf("deleted instance published %d models", len(res.Models))
	}
	// Same via attributes (generic auth carries metadata).
	res := s.ModelsForAuth(nil, map[string]string{"instance": "ui-gone"}, "", nil)
	if len(res.Models) != 0 {
		t.Fatalf("deleted instance via attributes published %d models", len(res.Models))
	}
}

// TestDeletedInstanceCredentialCannotServe covers the spec rule end to
// end at service level: a UI-managed instance is deleted; any credential
// claiming it afterwards — signed orphan or unsigned foreign file — must
// fail classification, publish no models and be rejected by the executor.
func TestDeletedInstanceCredentialCannotServe(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.CreateInstance(management.InstanceSpec{
		ID: "ui-del", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9909",
		Keys: []string{"ui-key-1"}, Models: []string{"m1"}, AllowPrivateUpstream: true,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	minted := authFilesFor(host, "ui-del")
	if len(minted) != 1 {
		t.Fatalf("minted files = %v", minted)
	}
	// Snapshot the minted (signed) doc before deleting the instance.
	signedDoc, _ := os.ReadFile(filepath.Join(host.authDir, minted[0]))

	if err := s.DeleteInstance("ui-del"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got := authFilesFor(host, "ui-del"); len(got) != 0 {
		t.Fatalf("auth files left after delete: %v", got)
	}

	// (a) A signed orphan surviving on disk is pruned by the next
	// reconcile (its sig still verifies — it was minted by us).
	orphan := filepath.Join(host.authDir, minted[0])
	if err := os.WriteFile(orphan, signedDoc, 0o600); err != nil {
		t.Fatal(err)
	}
	s.reconcileAuthsFor(s.current().Config)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("signed orphan of deleted instance survived reconcile")
	}

	// (b) An unsigned foreign file claiming the deleted instance is left
	// on disk but is rejected at parse, publishes nothing and cannot
	// execute.
	foreign := `{"type":"provider-hub","instance":"ui-del","upstream_key":"ui-key-1"}`
	if err := os.WriteFile(orphan, []byte(foreign), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, handled, err := s.ParseAuth("provider-hub", minted[0], []byte(foreign))
	if err != nil || handled || parsed != nil {
		t.Fatalf("orphan parse: handled=%v parsed=%v err=%v", handled, parsed, err)
	}
	if res := s.ModelsForAuth(nil, map[string]string{"instance": "ui-del"}, "", []byte(foreign)); len(res.Models) != 0 {
		t.Fatalf("orphan credential published %d models", len(res.Models))
	}
	_, err = s.Execute(t.Context(), ExecRequest{
		AuthID: "orphan", Model: "ui-del/m1",
		Payload:     []byte(`{"model":"ui-del/m1"}`),
		StorageJSON: []byte(foreign),
	})
	if err == nil {
		t.Fatal("orphan credential executed a request")
	}
	// The foreign file itself is NOT deleted by reconcile (not ours to
	// remove) — but it stays inert.
	s.reconcileAuthsFor(s.current().Config)
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal("foreign orphan file removed by reconcile (should be left alone)")
	}
}

// TestSharedKeyAcrossInstancesMintsEach: two instances may reuse the same
// upstream key material (e.g. one Ollama account feeding both a mock and a
// live instance). Regression: keeper used to index by raw key only, so a
// second instance sharing oc-key-1 was silently never minted — the
// instance existed, published models and served... nothing (live
// validation on v0.1.1 exposed this).
func TestSharedKeyAcrossInstancesMintsEach(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)

	// Create a second instance reusing a key already bound to another
	// instance (oc-key-1 is configured for ollama-cloud in testConfigYAML).
	if _, err := s.CreateInstance(management.InstanceSpec{
		ID: "dump", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9909",
		Keys: []string{"oc-key-1"}, AllowPrivateUpstream: true,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := authFilesFor(host, "dump"); len(got) != 1 {
		t.Fatalf("dump shared-key auth files = %v (want 1 minted)", got)
	}
	if got := authFilesFor(host, "ollama-cloud"); len(got) != 2 {
		t.Fatalf("ollama-cloud auth files disturbed: %v", got)
	}
	// And the minted dump credential must actually classify+execute.
	files := authFilesFor(host, "dump")
	raw, _ := os.ReadFile(filepath.Join(host.authDir, files[0]))
	parsed, handled, err := s.ParseAuth("provider-hub", files[0], raw)
	if err != nil || !handled || parsed == nil {
		t.Fatalf("shared-key cred parse: handled=%v parsed=%v err=%v", handled, parsed, err)
	}
}

// TestReconcilePrunesCorruptMinted: garbage sitting on a plugin-minted
// file name can never serve and can never become a keeper — reconcile
// removes it so a valid credential can be minted in its place.
// Non-minted names are foreign-owned: even unparseable, they are kept.
func TestReconcilePrunesCorruptMinted(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	before := host.fileNames()

	// Garbage bytes under a minted-shaped name for a real key.
	corruptName := auth.FileName("ollama-cloud", "oc-key-1")
	corruptPath := filepath.Join(host.authDir, corruptName)
	if err := os.WriteFile(corruptPath, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Broken-but-parseable doc (missing upstream_key) under another
	// minted-shaped name.
	brokenName := auth.FileName("ollama-cloud", "oc-key-2")
	brokenPath := filepath.Join(host.authDir, brokenName)
	if err := os.WriteFile(brokenPath, []byte(`{"type":"provider-hub","instance":"ollama-cloud"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Garbage under a NON-minted name is a foreign file — survives.
	foreignPath := filepath.Join(host.authDir, "provider-hub-scratch.json")
	if err := os.WriteFile(foreignPath, []byte(`{also not json`), 0o600); err != nil {
		t.Fatal(err)
	}

	s.reconcileAuthsFor(s.current().Config)
	for _, p := range []string{corruptPath, brokenPath} {
		// The corrupt file must be gone — either pruned outright or
		// replaced by a valid fresh mint; assert the content is valid.
		raw, err := os.ReadFile(p)
		if err != nil {
			continue // pruned; re-mint under the same name may follow
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil || doc["upstream_key"] == nil {
			t.Fatalf("corrupt minted file kept: %s -> %s", p, raw)
		}
	}
	if _, err := os.Stat(foreignPath); err != nil {
		t.Fatal("non-minted foreign garbage was pruned")
	}
	// Both configured keys have valid credentials now (re-minted or kept).
	found := map[string]bool{}
	for _, n := range host.fileNames() {
		raw, _ := os.ReadFile(filepath.Join(host.authDir, n))
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if k, _ := doc["upstream_key"].(string); k != "" {
				found[k] = true
			}
		}
	}
	for _, k := range []string{"oc-key-1", "oc-key-2", "pb-key-1"} {
		if !found[k] {
			t.Fatalf("configured key %s has no valid credential; files=%v was=%v", k, host.fileNames(), before)
		}
	}
}

// TestAuthFilePermissions: files the plugin writes itself stay 0600 —
// minted credentials (host.auth.save honors 0600 per host source), the
// secret ring and the overlay.
func TestAuthFilePermissions(t *testing.T) {
	host := newFakeHost(t)
	s := newManagedService(t, host)
	if _, err := s.CreateInstance(management.InstanceSpec{
		ID: "ui-1", Adapter: "openai-compat", BaseURL: "http://127.0.0.1:9909",
		Keys: []string{"ui-key-1"}, AllowPrivateUpstream: true,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	check := func(path string) {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s mode = %o, want 600", path, perm)
		}
	}
	entries, _ := os.ReadDir(host.authDir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" || e.Name() == auth.SecretFileName || e.Name() == overlayFileName {
			check(filepath.Join(host.authDir, e.Name()))
		}
	}
	if st, err := os.Stat(filepath.Join(host.authDir, overlayFileName)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("overlay missing or wrong mode: %v", err)
	}
}

// TestSecretRotateCorrectness: the persisted ring file always has the
// active secret on line 1 and keeps ≤8 verify-only entries; a ring
// reloaded from disk verifies signatures minted before AND after rotate.
func TestSecretRotateCorrectness(t *testing.T) {
	dir := t.TempDir()
	sec := auth.NewSecrets(func() (string, error) { return dir, nil })
	sec.Ensure()
	sigV1 := sec.SignActive("inst", "k")
	if _, err := sec.Rotate(); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	sigV2 := sec.SignActive("inst", "k")
	if sigV1 == sigV2 {
		t.Fatal("rotate produced identical signatures")
	}
	// Reloaded ring: line-1 = current active, both sigs verify.
	sec2 := auth.NewSecrets(func() (string, error) { return dir, nil })
	sec2.Ensure()
	for _, sig := range []string{sigV1, sigV2} {
		if !sec2.Verify("inst", "k", sig) {
			t.Fatalf("reloaded ring rejected sig %s", sig)
		}
	}
	if sec2.SignActive("inst", "k") != sigV2 {
		t.Fatal("reloaded ring signs with the wrong active secret")
	}
	// 0600 on the persisted ring.
	st, err := os.Stat(filepath.Join(dir, auth.SecretFileName))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode: %v", err)
	}
}

// TestRotateSecretMidRequestBurst: rotating the signing secret while
// executor requests are in flight must never invalidate already-minted
// credentials — the ring keeps prior secrets as verify-only entries, so
// concurrent Classify/Prepare calls keep accepting them, and credentials
// minted after rotation verify under the new active secret.
func TestRotateSecretMidRequestBurst(t *testing.T) {
	host := newFakeHost(t)
	s := newService(t, host, &fakeUpstream{}, false)
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	// Grab a minted file's binding (sig under the pre-rotation secret).
	var oldDoc []byte
	for _, n := range host.fileNames() {
		if auth.IsMintedFileName(n) {
			oldDoc, _ = os.ReadFile(filepath.Join(host.authDir, n))
			break
		}
	}
	if len(oldDoc) == 0 {
		t.Fatal("no minted credential found")
	}
	inst, key, sig := auth.InstanceOf(oldDoc), auth.KeyOf(oldDoc), auth.SigOf(oldDoc)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var classifyFails, execFails int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := ExecRequest{
				AuthID: "burst", Model: "ollama-cloud/m1",
				Payload:        []byte(`{"model":"ollama-cloud/m1"}`),
				StorageJSON:    oldDoc,
				AuthAttributes: map[string]string{"instance": inst},
			}
			for {
				select {
				case <-stop:
					return
				default:
				}
				if !s.Classify(inst, key, sig).Accepted() {
					atomic.AddInt32(&classifyFails, 1)
				}
				// Prepare re-verifies the same binding (executor path).
				if _, err := s.exec.Prepare(req, false); err != nil {
					atomic.AddInt32(&execFails, 1)
				}
			}
		}(i)
	}
	// Rotate several times under load.
	for i := 0; i < 4; i++ {
		if _, err := s.sec.Rotate(); err != nil {
			t.Fatalf("rotate %d: %v", i, err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	if classifyFails != 0 || execFails != 0 {
		t.Fatalf("rotation broke in-flight credentials: classify=%d exec=%d", classifyFails, execFails)
	}
	// New mints sign with the post-rotation active secret and verify.
	inst2 := s.Instance("ollama-cloud")
	doc2 := s.mintedAuthDoc(inst2, "oc-key-2")
	if s.Classify("ollama-cloud", "oc-key-2", auth.SigOf(doc2)) != auth.TrustSigned {
		t.Fatal("post-rotation mint not signed-trusted")
	}
	// And the persisted ring on disk still verifies the pre-rotation sig.
	if !s.sec.Verify(inst, key, sig) {
		t.Fatal("pre-rotation sig no longer verifies after rotation")
	}
}

// TestInstanceIDCharsetRejected covers BuildInstance-level id validation
// (public model ids are <instance>/<model>: separator chars must never
// reach it, and path-unsafe ids must not reach auth file naming).
func TestInstanceIDCharsetRejected(t *testing.T) {
	for _, id := range []string{"a/b", "a b", "a@b", "..", "._-", "a\\b", "a\x00b"} {
		if _, _, err := config.BuildInstance(config.Spec{
			ID: id, Adapter: "openai-compat", BaseURL: "https://8.8.8.8", Keys: []string{"k"},
		}, true); err == nil {
			t.Fatalf("instance id %q accepted", id)
		}
	}
	for _, id := range []string{"a.b_c-1", "ok", "A9.z"} {
		if _, _, err := config.BuildInstance(config.Spec{
			ID: id, Adapter: "openai-compat", BaseURL: "https://8.8.8.8", Keys: []string{"k"},
		}, true); err != nil {
			t.Fatalf("instance id %q rejected: %v", id, err)
		}
	}
}
