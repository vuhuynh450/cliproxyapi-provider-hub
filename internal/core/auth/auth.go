// Package auth implements the provider-hub credential document: the JSON
// file minted into auth-dir (one per upstream key), its binding signature
// and the persisted signing secret.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ProviderID is the auth provider key and executor identifier claimed by
// this plugin. The plugin ID (file name) is also provider-hub.
const ProviderID = "provider-hub"

// Credential is the credential JSON document the plugin mints and parses.
// "type" is required: the host dispatches auth.parse to plugins by the
// file's metadata["type"] value. "kind" mirrors the contract document.
//
// "sig" is HMAC-SHA256(secret, instance|upstream_key) where secret is a
// persisted per-node key — it binds the credential to its claimed instance
// (defense in depth, contract §7.9). Files WITHOUT sig are still accepted
// (user-dropped runtime credentials, e.g. the T7 flow) as long as the key
// is trusted-by-config for the claimed instance or not bound to any other
// configured instance.
type Credential struct {
	Type        string   `json:"type"`
	Kind        string   `json:"kind"`
	Instance    string   `json:"instance"`
	UpstreamKey string   `json:"upstream_key"`
	Name        string   `json:"name,omitempty"`
	Disabled    bool     `json:"disabled,omitempty"`
	Models      []string `json:"models,omitempty"` // extra models beyond config (runtime-added keys)
	Sig         string   `json:"sig,omitempty"`
}

// ParsedAuth is the auth record handed back to the host. Field names follow
// pluginapi.AuthData; mapping to wire names happens in internal/cliproxy.
type ParsedAuth struct {
	Provider    string
	FileName    string
	Label       string
	Disabled    bool
	StorageJSON []byte
	Metadata    map[string]any
	Attributes  map[string]string
}

// FileEntry is the subset of host.auth.list entries the plugin needs.
type FileEntry struct {
	Name     string
	Path     string
	Provider string
	// Disabled/Unavailable carry the credential's serving state; the
	// smart-routing quota gate keeps a target cooled while every
	// credential that could serve it is still down.
	Disabled    bool
	Unavailable bool
	// NextRetryAfter is the host's earliest retry hint for an
	// unavailable credential (zero when absent or elapsed).
	NextRetryAfter time.Time
}

// ParseFile decodes a credential document. It returns (nil, nil) when the
// file is not a provider-hub credential so the host can try other plugins.
// Structural problems (missing instance/key) return an error; callers treat
// that as "handled but invalid".
func ParseFile(raw []byte) (*Credential, error) {
	var doc Credential
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil // not our file / not JSON we recognize
	}
	kind := doc.Type
	if kind == "" {
		kind = doc.Kind
	}
	if kind != ProviderID {
		return nil, nil
	}
	c := doc
	c.Instance = strings.TrimSpace(doc.Instance)
	c.UpstreamKey = strings.TrimSpace(doc.UpstreamKey)
	c.Sig = strings.TrimSpace(doc.Sig)
	if c.Instance == "" {
		return nil, fmt.Errorf("instance is required")
	}
	if c.UpstreamKey == "" {
		return nil, fmt.Errorf("upstream_key is required")
	}
	return &c, nil
}

// IsOurs reports whether raw looks like a provider-hub credential document
// at all (kind/type marker present). Used by reconcile to decide which
// auth-dir files it may prune.
func IsOurs(raw []byte) bool {
	var doc Credential
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	kind := doc.Type
	if kind == "" {
		kind = doc.Kind
	}
	return kind == ProviderID
}

// Trust classifies a parsed credential document against the secret ring and
// the current config.
type Trust int

const (
	TrustSigned          Trust = iota // sig present and valid, key still in the instance keyset
	TrustKeyDropped                   // sig present and valid, but the key left the effective keyset — revoked, never serves (P01.2-R F3)
	TrustConfigured                   // unsigned, key ∈ instance's config keys
	TrustAdHoc                        // unsigned, key not bound to any configured instance
	TrustForeignKey                   // unsigned, key bound to a DIFFERENT configured instance
	TrustBadSig                       // sig present but invalid
	TrustUnknownInstance              // instance not in current config
)

// Accepted reports whether the credential may serve requests.
func (t Trust) Accepted() bool {
	return t == TrustSigned || t == TrustConfigured || t == TrustAdHoc
}

func (t Trust) String() string {
	switch t {
	case TrustSigned:
		return "signed"
	case TrustKeyDropped:
		return "key-dropped"
	case TrustConfigured:
		return "configured"
	case TrustAdHoc:
		return "adhoc"
	case TrustForeignKey:
		return "foreign-key"
	case TrustBadSig:
		return "bad-sig"
	case TrustUnknownInstance:
		return "unknown-instance"
	}
	return "unknown"
}

// Rank orders accepted credentials for keeper selection during reconcile:
// a valid signed file beats a config-trusted unsigned file, which beats an
// ad-hoc one. TrustKeyDropped is never Accepted so it never reaches the
// keeper comparison — rank 0 like the other rejected classes.
func (t Trust) Rank() int {
	switch t {
	case TrustSigned:
		return 3
	case TrustConfigured:
		return 2
	case TrustAdHoc:
		return 1
	}
	return 0
}

// Sign computes the credential binding signature for (instance, key) with
// the given secret.
func Sign(secret [32]byte, instance, key string) string {
	mac := hmac.New(sha256.New, secret[:])
	mac.Write([]byte(instance))
	mac.Write([]byte{0})
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// VerifySig reports whether sig matches (instance, key) under ANY of the
// given secrets (active first, then legacy verify-only entries).
func VerifySig(secrets [][32]byte, instance, key, sig string) bool {
	if sig == "" {
		return false
	}
	for _, sec := range secrets {
		if hmac.Equal([]byte(sig), []byte(Sign(sec, instance, key))) {
			return true
		}
	}
	return false
}

// KeyShortID is a key fingerprint for file names — the raw key must never
// appear in file names, labels, or /status output (contract T8b).
func KeyShortID(key string) string {
	sum := sha256.Sum256([]byte("provider-hub\x00" + key))
	return hex.EncodeToString(sum[:])[:10]
}

// FileName builds provider-hub-<instance>-<shortid>.json where shortid is a
// key fingerprint; it contains NO substring of the real key.
func FileName(instance, key string) string {
	return fmt.Sprintf("%s-%s-%s.json", ProviderID, SanitizeFilePart(instance), KeyShortID(key))
}

var mintedNameRe = regexp.MustCompile(`^provider-hub-[A-Za-z0-9._-]+-[0-9a-f]{10}\.json$`)

// IsMintedFileName reports whether name looks like a file this plugin
// mints. Only minted files are pruned on reconfigure; foreign files (seeds,
// drops) share the provider-hub- prefix and must be left alone.
func IsMintedFileName(name string) bool {
	return mintedNameRe.MatchString(name)
}

// SanitizeFilePart keeps only filename-safe characters.
func SanitizeFilePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// MaskKey renders oc-k***1 style labels; never emits more than 4 chars at
// each end of the key.
func MaskKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return "***"
	}
	if len(key) <= 7 {
		return key[:1] + "***"
	}
	return key[:4] + "***" + key[len(key)-1:]
}

// ExtraModels returns the runtime-added model list from a credential
// storage document (the models[] field of a dropped auth file).
func ExtraModels(storageJSON []byte) []string {
	var doc Credential
	if len(storageJSON) == 0 || json.Unmarshal(storageJSON, &doc) != nil {
		return nil
	}
	out := make([]string, 0, len(doc.Models))
	for _, m := range doc.Models {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// InstanceOf extracts the claimed instance from a credential storage doc.
func InstanceOf(storageJSON []byte) string {
	var doc Credential
	if len(storageJSON) == 0 || json.Unmarshal(storageJSON, &doc) != nil {
		return ""
	}
	return strings.TrimSpace(doc.Instance)
}

// KeyOf extracts the upstream key from a credential storage doc.
func KeyOf(storageJSON []byte) string {
	var doc Credential
	if len(storageJSON) == 0 || json.Unmarshal(storageJSON, &doc) != nil {
		return ""
	}
	return strings.TrimSpace(doc.UpstreamKey)
}

// SigOf extracts the binding signature from a credential storage doc.
func SigOf(storageJSON []byte) string {
	var doc Credential
	if len(storageJSON) == 0 || json.Unmarshal(storageJSON, &doc) != nil {
		return ""
	}
	return strings.TrimSpace(doc.Sig)
}
