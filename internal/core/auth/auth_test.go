package auth

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const testKey = "oc-key-1-super-secret-value-0123456789"

func TestFileNameDoesNotLeakKey(t *testing.T) {
	name := FileName("ollama-cloud", testKey)
	if !regexp.MustCompile(`^provider-hub-ollama-cloud-[0-9a-f]{10}\.json$`).MatchString(name) {
		t.Fatalf("unexpected minted name %q", name)
	}
	if strings.Contains(name, testKey) {
		t.Fatalf("file name leaks key: %s", name)
	}
	// No substring of the key longer than 4 chars may appear.
	for l := 5; l <= len(testKey); l++ {
		for i := 0; i+l <= len(testKey); i++ {
			if strings.Contains(name, testKey[i:i+l]) {
				t.Fatalf("file name leaks %d-char substring %q", l, testKey[i:i+l])
			}
		}
	}
	if !IsMintedFileName(name) {
		t.Fatal("IsMintedFileName rejected minted name")
	}
	if IsMintedFileName("provider-hub-ollama-cloud-key-3.json") {
		t.Fatal("IsMintedFileName accepted a non-hashed name")
	}
}

func TestSignVerify(t *testing.T) {
	var sec [32]byte
	copy(sec[:], []byte("0123456789abcdef0123456789abcdef"))
	sig := Sign(sec, "inst", "k1")
	if len(sig) != 32 {
		t.Fatalf("sig len = %d", len(sig))
	}
	if !VerifySig([][32]byte{sec}, "inst", "k1", sig) {
		t.Fatal("verify failed for correct secret")
	}
	if VerifySig([][32]byte{sec}, "inst", "k2", sig) {
		t.Fatal("verified wrong key")
	}
	if VerifySig([][32]byte{sec}, "other", "k1", sig) {
		t.Fatal("verified wrong instance")
	}
	var other [32]byte
	other[0] = 9
	if VerifySig([][32]byte{other}, "inst", "k1", sig) {
		t.Fatal("verified under wrong secret")
	}
	// Multi-secret ring: any entry verifies.
	if !VerifySig([][32]byte{other, sec}, "inst", "k1", sig) {
		t.Fatal("legacy secret not honored")
	}
}

func TestMaskKey(t *testing.T) {
	cases := map[string]string{
		"":            "***",
		"a":           "a***",
		"1234567":     "1***",
		"oc-key-1":    "oc-k***1",
		testKey:       "oc-k***9",
		"  oc-key-1 ": "oc-k***1",
	}
	for in, want := range cases {
		if got := MaskKey(in); got != want {
			t.Fatalf("MaskKey(%q) = %q, want %q", in, got, want)
		}
	}
	// A masked key never contains a >4 char substring of the source.
	if len(testKey) > 9 {
		masked := MaskKey(testKey)
		for l := 5; l <= len(testKey); l++ {
			for i := 0; i+l <= len(testKey); i++ {
				if strings.Contains(masked, testKey[i:i+l]) {
					t.Fatalf("masked key leaks %d chars: %q", l, testKey[i:i+l])
				}
			}
		}
	}
}

func TestParseFile(t *testing.T) {
	raw := []byte(`{"type":"provider-hub","instance":"a","upstream_key":"k","models":["m3"],"sig":"abc"}`)
	doc, err := ParseFile(raw)
	if err != nil || doc == nil {
		t.Fatalf("ParseFile: %v doc=%v", err, doc)
	}
	if doc.Instance != "a" || doc.UpstreamKey != "k" || doc.Sig != "abc" {
		t.Fatalf("doc = %+v", doc)
	}
	if got := ExtraModels(raw); len(got) != 1 || got[0] != "m3" {
		t.Fatalf("ExtraModels = %v", got)
	}
	// kind fallback (files written without "type").
	raw2 := []byte(`{"kind":"provider-hub","instance":"a","upstream_key":"k"}`)
	if doc, err = ParseFile(raw2); err != nil || doc == nil {
		t.Fatalf("ParseFile(kind): %v", err)
	}
	// Not ours -> (nil, nil), caller passes to other plugins.
	for _, alien := range []string{
		`{"type":"other-plugin","instance":"a","upstream_key":"k"}`,
		`{"unrelated":true}`,
		`not json`,
		`{"type":"provider-hub","kind":"provider-hub","instance":"a","upstream_key":""}`,
	} {
		doc, err := ParseFile([]byte(alien))
		if doc != nil {
			t.Fatalf("alien file %q parsed as ours: %+v", alien, doc)
		}
		_ = err // structural errors are reported, not our concern here
	}
	// Missing instance -> error.
	if _, err := ParseFile([]byte(`{"type":"provider-hub","upstream_key":"k"}`)); err == nil {
		t.Fatal("missing instance accepted")
	}
	if _, err := ParseFile([]byte(`{"type":"provider-hub","instance":"a"}`)); err == nil {
		t.Fatal("missing upstream_key accepted")
	}
}

func TestSecretFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	sec := NewSecrets(func() (string, error) { return dir, nil })
	sec.Ensure()
	if !sec.Bound() {
		t.Fatal("secret not bound after Ensure")
	}
	path := filepath.Join(dir, SecretFileName)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("secret file missing: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret file perm = %o, want 600", perm)
	}
	active := sec.Active()

	// New ring over the same dir must load the persisted secret.
	sec2 := NewSecrets(func() (string, error) { return dir, nil })
	sec2.Ensure()
	if sec2.Active() != active {
		t.Fatal("persisted secret not loaded on second boot")
	}
}

func TestSecretRotation(t *testing.T) {
	dir := t.TempDir()
	sec := NewSecrets(func() (string, error) { return dir, nil })
	sec.Ensure()
	old := sec.Active()
	oldSig := Sign(old, "inst", "k")

	if _, err := sec.Rotate(); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if sec.Active() == old {
		t.Fatal("rotate did not change active secret")
	}
	// Old signatures still verify via the legacy ring entry.
	if !sec.Verify("inst", "k", oldSig) {
		t.Fatal("old sig rejected after rotation")
	}
	// File now has two lines, first = active.
	raw, err := os.ReadFile(filepath.Join(dir, SecretFileName))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("secret file lines = %d, want 2", len(lines))
	}
	// A fresh ring loads active = rotated secret and still verifies legacy.
	sec2 := NewSecrets(func() (string, error) { return dir, nil })
	sec2.Ensure()
	if sec2.Active() != sec.Active() {
		t.Fatal("rotated ring not persisted")
	}
	if !sec2.Verify("inst", "k", oldSig) {
		t.Fatal("loaded ring lost legacy verification")
	}

	// Ring truncates at maxSecrets.
	for i := 0; i < 10; i++ {
		if _, err := sec.Rotate(); err != nil {
			t.Fatalf("Rotate %d: %v", i, err)
		}
	}
	if n := len(sec.All()); n != maxSecrets {
		t.Fatalf("ring size = %d, want %d", n, maxSecrets)
	}
}

func TestSecretFileBackwardCompat(t *testing.T) {
	dir := t.TempDir()
	var legacy [32]byte
	copy(legacy[:], []byte("legacy-legacy-legacy-legacy-legacy32"))
	// Original POC format: a single hex line.
	path := filepath.Join(dir, SecretFileName)
	if err := os.WriteFile(path, []byte(fmt.Sprintf("%x\n", legacy)), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets, ok := LoadFile(path)
	if !ok || len(secrets) != 1 || secrets[0] != legacy {
		t.Fatalf("legacy single-line file not loaded: %v", secrets)
	}
	// Raw 32-byte binary (defensive compat).
	path2 := filepath.Join(dir, "raw")
	if err := os.WriteFile(path2, legacy[:], 0o600); err != nil {
		t.Fatal(err)
	}
	secrets, ok = LoadFile(path2)
	if !ok || len(secrets) != 1 || secrets[0] != legacy {
		t.Fatalf("raw 32-byte file not loaded")
	}
	// Garbage is rejected.
	path3 := filepath.Join(dir, "bad")
	if err := os.WriteFile(path3, []byte("not a secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadFile(path3); ok {
		t.Fatal("garbage secret file accepted")
	}
}

func TestCredentialHelpers(t *testing.T) {
	doc := Credential{Type: ProviderID, Kind: ProviderID, Instance: "a", UpstreamKey: "k", Sig: "s", Models: []string{"x"}}
	raw, _ := json.Marshal(doc)
	if InstanceOf(raw) != "a" || KeyOf(raw) != "k" || SigOf(raw) != "s" {
		t.Fatal("credential helpers broken")
	}
	if IsOurs(raw) != true || IsOurs([]byte(`{"type":"x"}`)) {
		t.Fatal("IsOurs broken")
	}
}
