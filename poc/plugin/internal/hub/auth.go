package hub

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// authFile is the credential JSON document the plugin mints and parses.
// "type" is required: the host dispatches auth.parse to plugins by the file's
// metadata["type"] value. "kind" mirrors the contract document.
//
// "sig" is HMAC-SHA256(secret, instance|upstream_key) where secret is a
// per-process random key — it binds the credential to its claimed instance
// (defense in depth, contract §7.9). Files WITHOUT sig are still accepted
// (user-dropped runtime credentials, e.g. the T7 flow) as long as the key is
// trusted-by-config for the claimed instance or not bound to any other
// configured instance.
type authFile struct {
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
// pluginapi.AuthData; mapping to wire names happens in cmd/provider-hub.
type ParsedAuth struct {
	Provider    string
	FileName    string
	Label       string
	Disabled    bool
	StorageJSON []byte
	Metadata    map[string]any
	Attributes  map[string]string
}

// credentialTrust classifies a parsed credential document.
type credentialTrust int

const (
	trustSigned          credentialTrust = iota // sig present and valid
	trustConfigured                             // unsigned, key ∈ instance's config keys
	trustAdHoc                                  // unsigned, key not bound to any configured instance
	trustForeignKey                             // unsigned, key bound to a DIFFERENT configured instance
	trustBadSig                                 // sig present but invalid
	trustUnknownInstance                        // instance not in current config
)

func (t credentialTrust) accepted() bool {
	return t == trustSigned || t == trustConfigured || t == trustAdHoc
}

// classifyCredential evaluates a credential document against the secret and
// the current config snapshot.
func (s *Service) classifyCredential(instance, key, sig string) credentialTrust {
	snap := s.current()
	inst := snap.Config.Instances[instance]
	if inst == nil {
		return trustUnknownInstance
	}
	if sig != "" {
		s.ensureSecret() // only needed when a signature is actually compared
		if hmac.Equal([]byte(sig), []byte(s.credentialSig(instance, key))) {
			return trustSigned
		}
		return trustBadSig
	}
	if _, ok := inst.KeySet[key]; ok {
		return trustConfigured
	}
	// The key belongs to another configured instance -> the file is a tampered
	// or cross-bound credential (contract §7.9 defense-in-depth).
	for id, other := range snap.Config.Instances {
		if id == instance {
			continue
		}
		if _, ok := other.KeySet[key]; ok {
			return trustForeignKey
		}
	}
	return trustAdHoc
}

// credentialSig computes the credential binding signature.
func (s *Service) credentialSig(instance, key string) string {
	s.secMu.Lock()
	secret := s.secret
	s.secMu.Unlock()
	mac := hmac.New(sha256.New, secret[:])
	mac.Write([]byte(instance))
	mac.Write([]byte{0})
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// ParseAuth handles `auth.parse`. It returns (nil, false, nil) when the file
// is not a provider-hub credential, so the host can try other plugins — and
// also when a provider-hub file fails credential binding (unsigned key bound
// to another instance, or an invalid sig), so the file is never registered.
// StorageJSON carries the raw file (upstream_key + sig included) — the host
// echoes it into ExecutorRequest.StorageJSON via pluginTokenStorage.RawJSON.
func (s *Service) ParseAuth(provider, fileName string, raw []byte) (*ParsedAuth, bool, error) {
	if strings.TrimSpace(provider) != "" && provider != ProviderID {
		return nil, false, nil
	}
	var doc authFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, false, nil // not our file / not JSON we recognize
	}
	kind := doc.Type
	if kind == "" {
		kind = doc.Kind
	}
	if kind != ProviderID {
		return nil, false, nil
	}
	instance := strings.TrimSpace(doc.Instance)
	if instance == "" {
		return nil, true, Statusf(400, "invalid_auth", "provider-hub auth file %s: instance is required", fileName)
	}
	key := strings.TrimSpace(doc.UpstreamKey)
	if key == "" {
		return nil, true, Statusf(400, "invalid_auth", "provider-hub auth file %s: upstream_key is required", fileName)
	}
	if trust := s.classifyCredential(instance, key, strings.TrimSpace(doc.Sig)); !trust.accepted() {
		s.logf("warn", "provider-hub: rejected auth file %s (instance=%s, trust=%s)", fileName, instance, trust)
		return nil, false, nil
	}
	label := strings.TrimSpace(doc.Name)
	if label == "" {
		label = instance + "/" + maskKey(key)
	}
	return &ParsedAuth{
		Provider:    ProviderID,
		FileName:    fileName,
		Label:       label,
		Disabled:    doc.Disabled,
		StorageJSON: raw,
		Metadata: map[string]any{
			"instance":  instance,
			"key_label": maskKey(key),
		},
		Attributes: map[string]string{
			"instance":  instance,
			"key_label": maskKey(key),
		},
	}, true, nil
}

// trustRank orders accepted credentials for keeper selection: a valid signed
// file beats a config-trusted unsigned file, which beats an ad-hoc one.
func trustRank(t credentialTrust) int {
	switch t {
	case trustSigned:
		return 3
	case trustConfigured:
		return 2
	case trustAdHoc:
		return 1
	}
	return 0
}

func (t credentialTrust) String() string {
	switch t {
	case trustSigned:
		return "signed"
	case trustConfigured:
		return "configured"
	case trustAdHoc:
		return "adhoc"
	case trustForeignKey:
		return "foreign-key"
	case trustBadSig:
		return "bad-sig"
	case trustUnknownInstance:
		return "unknown-instance"
	}
	return "unknown"
}

// mintedAuthDoc renders the credential document for a configured key,
// signed with the CURRENT secret.
func (s *Service) mintedAuthDoc(inst *Instance, key string) json.RawMessage {
	doc, err := json.Marshal(authFile{
		Type:        ProviderID,
		Kind:        ProviderID,
		Instance:    inst.ID,
		UpstreamKey: key,
		Name:        inst.ID + "/" + maskKey(key),
		Sig:         s.credentialSig(inst.ID, key),
	})
	if err != nil {
		return nil // unreachable: marshalling a flat struct cannot fail
	}
	return doc
}

// keyShortID is a key fingerprint for file names — the raw key must never
// appear in file names, labels, or /status output (contract T8b).
func keyShortID(key string) string {
	sum := sha256.Sum256([]byte("provider-hub\x00" + key))
	return hex.EncodeToString(sum[:])[:10]
}

// authFileName builds provider-hub-<instance>-<shortid>.json where shortid is
// a key fingerprint; it contains NO substring of the real key.
func authFileName(instance, key string) string {
	return fmt.Sprintf("%s-%s-%s.json", ProviderID, sanitizeFilePart(instance), keyShortID(key))
}

var mintedNameRe = regexp.MustCompile(`^provider-hub-[A-Za-z0-9._-]+-[0-9a-f]{10}\.json$`)

// isMintedFileName reports whether name looks like a file this plugin mints.
// Only minted files are pruned on reconfigure; foreign files (seeds, drops)
// share the provider-hub- prefix and must be left alone.
func isMintedFileName(name string) bool {
	return mintedNameRe.MatchString(name)
}

func sanitizeFilePart(s string) string {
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

// maskKey renders oc-k***1 style labels; never emits more than 4 chars at
// each end of the key.
func maskKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return "***"
	}
	if len(key) <= 7 {
		return key[:1] + "***"
	}
	return key[:4] + "***" + key[len(key)-1:]
}

// reconcileAuths keeps exactly one auth file per configured key:
//   - files are discovered by CONTENT (not name): any provider-hub-*.json
//     already carrying an accepted credential for a config key becomes the
//     keeper for that key, and no new file is minted on top of it;
//   - every other provider-hub-*.json carrying a configured key (duplicates,
//     legacy minted names) or a foreign/rejected credential is removed;
//   - keys with no keeper are minted via host.auth.save (signed, hashed name).
//
// Foreign files for keys NOT in config (runtime drops like T7's oc-key-3)
// are left alone. All failures are recorded — reconcile never fails
// registration.
func (s *Service) reconcileAuths(cfg Config) {
	var problems []string
	s.ensureSecret() // persisted secret -> sigs from a previous boot stay valid

	// credFile is an on-disk provider-hub credential seen in auth-dir.
	type credFile struct {
		name, path, instance, key, sig string
		trust                          credentialTrust
	}
	var files []credFile
	if entries, err := s.host.AuthList(); err != nil {
		problems = append(problems, fmt.Sprintf("auth list: %v", err))
	} else {
		for _, e := range entries {
			if !strings.HasPrefix(e.Name, ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
				continue
			}
			raw, err := readFile(e.Path)
			if err != nil {
				continue
			}
			var doc authFile
			if json.Unmarshal(raw, &doc) != nil {
				continue
			}
			kind := doc.Type
			if kind == "" {
				kind = doc.Kind
			}
			if kind != ProviderID {
				continue
			}
			files = append(files, credFile{
				name: e.Name, path: e.Path,
				instance: strings.TrimSpace(doc.Instance),
				key:      strings.TrimSpace(doc.UpstreamKey),
				sig:      strings.TrimSpace(doc.Sig),
			})
		}
	}

	// Classify first, then decide: anything not passing the binding check
	// (bad sig, foreign-bound key, unknown instance) is removed outright —
	// a stale file signed by a previous boot can never win over a valid one.
	keeper := map[string]credFile{} // keeper[key] carries that configured key
	var prune []credFile
	for _, f := range files {
		f.trust = s.classifyCredential(f.instance, f.key, f.sig)
		if !f.trust.accepted() {
			if f.trust == trustUnknownInstance {
				continue // instance vanished from config — leave foreign files alone
			}
			prune = append(prune, f)
			continue
		}
		inst := cfg.Instances[f.instance]
		if inst == nil {
			continue
		}
		if _, ok := inst.KeySet[f.key]; !ok {
			continue // ad-hoc runtime key (T7 flow) — leave the file alone
		}
		if existing, ok := keeper[f.key]; ok {
			if trustRank(f.trust) > trustRank(existing.trust) ||
				trustRank(f.trust) == trustRank(existing.trust) && f.name < existing.name {
				prune = append(prune, existing)
				keeper[f.key] = f
			} else {
				prune = append(prune, f)
			}
			continue
		}
		keeper[f.key] = f
	}

	for _, f := range prune {
		if err := removeFile(f.path); err != nil {
			problems = append(problems, fmt.Sprintf("prune %s: %v", f.name, err))
		}
	}

	ids := make([]string, 0, len(cfg.Instances))
	for id := range cfg.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	type mintedRef struct{ inst, key, name string }
	var minted []mintedRef
	secretBefore := s.credentialSig("", "") // sentinel: detects any secret change during minting
	for _, id := range ids {
		inst := cfg.Instances[id]
		for _, key := range inst.Keys {
			if _, covered := keeper[key]; covered {
				continue
			}
			name := authFileName(inst.ID, key)
			savedPath, err := s.host.AuthSave(name, s.mintedAuthDoc(inst, key))
			if err != nil {
				problems = append(problems, fmt.Sprintf("save %s: %v", name, err))
				continue
			}
			minted = append(minted, mintedRef{inst.ID, key, name})
			s.noteAuthDir(savedPath) // first save reveals auth-dir
		}
	}
	// If ensureSecret adopted a persisted secret mid-mint, files signed with
	// the abandoned ephemeral secret are bad-sig — re-save them all once.
	if s.credentialSig("", "") != secretBefore {
		for _, m := range minted {
			inst := cfg.Instances[m.inst]
			if inst == nil {
				continue
			}
			if _, err := s.host.AuthSave(m.name, s.mintedAuthDoc(inst, m.key)); err != nil {
				problems = append(problems, fmt.Sprintf("re-sign %s: %v", m.name, err))
			}
		}
	}

	s.mu.Lock()
	snap := *s.snap.Load()
	snap.MintIssues = problems
	snap.MintedAt = timeNow()
	s.snap.Store(&snap)
	s.mu.Unlock()
}
