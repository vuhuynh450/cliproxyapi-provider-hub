package auth

// routing.go — the P02 plugin-owned routing record
// (docs/P02_ARCHITECTURE.md §2).
//
// When `routing.independent` is on, the plugin mints ONE auth document —
// provider-hub.routing.json, kind="routing" — that carries no credential
// material at all: no instance, no upstream_key, no URL, no token. It is
// only an identity anchor so the host registers a provider-hub auth that
// model.for_auth / executor.execute can attach the smart/* alias surface
// to (the zero-custom-instance case P00 proved impossible otherwise).
//
// Ownership proof is a signature over the IMMUTABLE fields only
// (type/kind/version/owner/purpose/published) using the same persisted
// secret ring as credential sigs (Secrets, .provider-hub-secret). Fields
// outside the signature — disabled, catalog_rev, spec_fp, sig itself —
// are plugin-managed volatile state the host may legitimately rewrite
// (host.auth.save preserves unknown fields but owns disabled/catalog_rev
// semantics); they are re-evaluated from live config at read time and
// never trusted as ownership evidence. meta_salt joins spec_fp in that
// volatile set (P03-R2): it is the effective publish-metadata signature
// (catalog.NativeMetaSignature) stamped alongside spec_fp so a metadata
// change restamps the record — catalog_rev bump, host re-runs
// model.for_auth — even when the routing spec fingerprint is unchanged.
//
// Every verification path fails CLOSED: an unparsable, unsigned,
// mis-signed or schema-violating routing-shaped document is "ours but
// invalid" — never a credential, never a fallback.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	// RoutingFileName is the fixed auth-dir file name of the routing
	// record. It deliberately does NOT match IsMintedFileName
	// (provider-hub-*-<10hex>.json) and has no "provider-hub-" prefix, so
	// every credential reconcile/push sweep ignores it by name; the
	// explicit IsRoutingDoc guards cover content-level safety.
	RoutingFileName = "provider-hub.routing.json"

	// routingDocKind is the discriminator IsRoutingDoc matches. It is
	// checked tolerantly (kind alone) so a corrupt routing-shaped doc is
	// still claimed as ours and rejected — the host must never fall back
	// to a generic credential parse for it.
	routingDocKind = "routing"
	// routingDocVersion is the only schema version this build reads and
	// writes.
	routingDocVersion = 1
	// routingDocOwner/Purpose pin the document's claimed ownership; any
	// other value is a foreign or corrupted file.
	routingDocOwner   = ProviderID
	routingDocPurpose = "smart-routing-anchor"
)

// routingForbiddenFields may never appear in a routing record: the
// document is not a credential and must not carry anything that looks
// like upstream access material. Host writeback fields (role,
// key_label, ...) are NOT forbidden — they are tolerated and ignored per
// the architecture's "untrusted writeback" classification.
var routingForbiddenFields = []string{
	"instance", "upstream_key", "keys",
	"base_url", "base-url", "url",
	"token", "access_token", "api_key", "secret", "password",
	"models",
}

// RoutingRecord is a parsed AND signature-verified routing document.
// Published is normalized (trimmed, deduped, sorted); it is bookkeeping
// for worker-side idempotence only — consumers always re-derive the
// servable alias set from the live config snapshot, never from this
// field. SpecFP is the routing-spec fingerprint the worker stamped at
// mint time (volatile, unsigned): it forces a record re-save when alias
// metadata changes even though the published name set is unchanged, so
// the host re-runs model.for_auth and picks up fresh metadata.
// MetaSalt is the effective publish-metadata signature (P03-R2 H1):
// spec_fp alone cannot see native/discovery metadata, so a metadata
// change that leaves the routing spec byte-identical would never
// restamp the record — the host would keep serving stale smart/*
// metadata. Comparing MetaSalt against the live signature makes that
// drift a write trigger of its own (restamp), independent of content
// drift.
type RoutingRecord struct {
	Disabled   bool
	Published  []string
	CatalogRev uint64
	SpecFP     string
	MetaSalt   string
	Sig        string
}

// routingWire is the on-disk JSON shape (field order = marshal order).
type routingWire struct {
	Type       string   `json:"type"`
	Kind       string   `json:"kind"`
	Version    int      `json:"version"`
	Owner      string   `json:"owner"`
	Purpose    string   `json:"purpose"`
	Disabled   bool     `json:"disabled"`
	CatalogRev uint64   `json:"catalog_rev"`
	Published  []string `json:"published"`
	SpecFP     string   `json:"spec_fp"`
	MetaSalt   string   `json:"meta_salt,omitempty"`
	Sig        string   `json:"sig"`
}

// IsRoutingDoc reports whether raw is a JSON object carrying
// kind=="routing". It is deliberately tolerant: any parseable object
// with that kind is claimed as ours so invalid routing docs are handled
// (disabled) instead of falling through to credential parsing.
func IsRoutingDoc(raw []byte) bool {
	var probe struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	return probe.Kind == routingDocKind
}

// canonicalPublished normalizes an alias list for signing and compare:
// trimmed, emptied dropped, deduped, sorted. Always returns a non-nil
// slice so canonical JSON renders [] rather than null.
func canonicalPublished(published []string) []string {
	seen := make(map[string]struct{}, len(published))
	out := make([]string, 0, len(published))
	for _, p := range published {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// canonicalRoutingContent renders the immutable (signature-covered)
// fields as deterministic JSON: struct field order is fixed and
// published is sorted+deduped, so mint and verify share one encoding —
// the single canonicalization required by the architecture (§2.3:
// "một hàm duy nhất dùng chung mint+verify").
func canonicalRoutingContent(published []string) []byte {
	doc := struct {
		Type      string   `json:"type"`
		Kind      string   `json:"kind"`
		Version   int      `json:"version"`
		Owner     string   `json:"owner"`
		Purpose   string   `json:"purpose"`
		Published []string `json:"published"`
	}{
		Type:      ProviderID,
		Kind:      routingDocKind,
		Version:   routingDocVersion,
		Owner:     routingDocOwner,
		Purpose:   routingDocPurpose,
		Published: canonicalPublished(published),
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		// Flat struct of strings/slices cannot fail to marshal.
		return nil
	}
	return raw
}

// routingSigPrefix is the domain separator for record signatures —
// distinct from the credential (instance|key) construction so a record
// sig can never be replayed as a credential sig or vice versa.
const routingSigPrefix = "provider-hub\x00routing\x00v1\x00"

// SignRouting computes sig = HMAC-SHA256(secret, prefix + canonical)
// over the canonical immutable content, hex-encoded (64 chars).
func SignRouting(secret [32]byte, canonical []byte) string {
	mac := hmac.New(sha256.New, secret[:])
	mac.Write([]byte(routingSigPrefix))
	mac.Write(canonical)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyRoutingSig reports whether sig verifies under ANY ring entry
// (active first, then legacy verify-only) — rotation does not strip a
// record minted before it.
func VerifyRoutingSig(secrets [][32]byte, canonical, sig []byte) bool {
	if len(sig) == 0 {
		return false
	}
	for _, sec := range secrets {
		if hmac.Equal(sig, []byte(SignRouting(sec, canonical))) {
			return true
		}
	}
	return false
}

// MintRoutingDoc renders the on-disk routing record document signed with
// the given (active) secret. published is normalized inside; the caller
// passes the desired enabled-alias set (sorted or not — canonicalization
// sorts it). catalogRev is the shared service counter value; specFP is
// the routing-spec fingerprint and metaSalt the effective publish-
// metadata signature (both volatile/unsigned, may be "").
func MintRoutingDoc(disabled bool, published []string, catalogRev uint64, specFP, metaSalt string, secret [32]byte) json.RawMessage {
	pub := canonicalPublished(published)
	doc := routingWire{
		Type:       ProviderID,
		Kind:       routingDocKind,
		Version:    routingDocVersion,
		Owner:      routingDocOwner,
		Purpose:    routingDocPurpose,
		Disabled:   disabled,
		CatalogRev: catalogRev,
		Published:  pub,
		SpecFP:     specFP,
		MetaSalt:   metaSalt,
		Sig:        SignRouting(secret, canonicalRoutingContent(pub)),
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil // unreachable: flat struct marshal cannot fail
	}
	return raw
}

// ParseRoutingRecord decodes and verifies a routing document against the
// given secret ring. It is fail-closed: ANY schema violation, forbidden
// field, missing/invalid signature or non-JSON input returns an error —
// callers must treat err != nil as "claimed but invalid", never as "not
// ours" (IsRoutingDoc already established ownership intent).
func ParseRoutingRecord(raw []byte, secrets [][32]byte) (*RoutingRecord, error) {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("routing record is not a JSON object: %v", err)
	}
	for _, k := range routingForbiddenFields {
		if _, ok := fields[k]; ok {
			return nil, fmt.Errorf("routing record carries forbidden field %q", k)
		}
	}
	var doc routingWire
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("routing record decode: %v", err)
	}
	if doc.Type != ProviderID {
		return nil, fmt.Errorf("routing record type %q is not %q", doc.Type, ProviderID)
	}
	if doc.Kind != routingDocKind {
		return nil, fmt.Errorf("routing record kind %q is not %q", doc.Kind, routingDocKind)
	}
	if doc.Version != routingDocVersion {
		return nil, fmt.Errorf("routing record version %d unsupported (want %d)", doc.Version, routingDocVersion)
	}
	if doc.Owner != routingDocOwner {
		return nil, fmt.Errorf("routing record owner %q is not %q", doc.Owner, routingDocOwner)
	}
	if doc.Purpose != routingDocPurpose {
		return nil, fmt.Errorf("routing record purpose %q is not %q", doc.Purpose, routingDocPurpose)
	}
	if strings.TrimSpace(doc.Sig) == "" {
		return nil, errors.New("routing record has no sig")
	}
	published := canonicalPublished(doc.Published)
	canonical := canonicalRoutingContent(published)
	if canonical == nil {
		return nil, errors.New("routing record canonical content failed")
	}
	if !VerifyRoutingSig(secrets, canonical, []byte(strings.TrimSpace(doc.Sig))) {
		return nil, errors.New("routing record sig verification failed")
	}
	return &RoutingRecord{
		Disabled:   doc.Disabled,
		Published:  published,
		CatalogRev: doc.CatalogRev,
		SpecFP:     strings.TrimSpace(doc.SpecFP),
		// MetaSalt is compared byte-exact against the live signature —
		// NativeMetaSignature legitimately ends in '\n', so trimming
		// here would make every parsed record look stale and restamp
		// forever (P03-R2 loop-safety). Unlike SpecFP it is NOT a
		// fingerprint: preserve it verbatim.
		MetaSalt: doc.MetaSalt,
		Sig:      strings.TrimSpace(doc.Sig),
	}, nil
}

// RoutingRecordForAuth classifies a credential presentation (the fields
// auth.parse stamped plus the raw storage document) as a routing record.
// Returns (rec, isRouting, err):
//
//   - isRouting=false: nothing about this credential claims the routing
//     record — the caller proceeds with the ordinary credential path.
//   - isRouting=true, err=nil: a signature-verified record.
//   - isRouting=true, err!=nil or rec==nil: routing-shaped but INVALID —
//     fail closed; the caller must never fall back to treating it as a
//     normal credential or an enabled record.
//
// Storage is ALWAYS re-parsed and re-verified here — the role="routing"
// attribute/metadata marker stamped by ParseAuth is never trusted alone
// (contract §2). A credential document whose attributes claim routing is
// reported invalid (masquerade), and a routing document presented under a
// different file name keeps its content-based trust (the name is never
// consulted).
func RoutingRecordForAuth(attributes map[string]string, metadata map[string]any, storageJSON []byte, secrets [][32]byte) (*RoutingRecord, bool, error) {
	claimsRouting := func() bool {
		if strings.EqualFold(strings.TrimSpace(attributes["role"]), "routing") {
			return true
		}
		if v, ok := metadata["role"].(string); ok && strings.EqualFold(strings.TrimSpace(v), "routing") {
			return true
		}
		return false
	}
	raw := bytes.TrimSpace(storageJSON)
	if len(raw) == 0 {
		if claimsRouting() {
			return nil, true, errors.New("routing record storage is empty")
		}
		return nil, false, nil
	}
	if IsRoutingDoc(raw) {
		rec, err := ParseRoutingRecord(raw, secrets)
		if err != nil {
			return nil, true, err
		}
		return rec, true, nil
	}
	if claimsRouting() {
		return nil, true, errors.New("routing record storage is not a routing document")
	}
	return nil, false, nil
}
