package core

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
)

// ParseAuth handles `auth.parse`. It returns (nil, false, nil) when the
// file is not a provider-hub credential, so the host can try other plugins
// — and also when a provider-hub file fails credential binding (unsigned
// key bound to another instance, or an invalid sig), so the file is never
// registered. StorageJSON carries the raw file (upstream_key + sig
// included) — the host echoes it into ExecutorRequest.StorageJSON via
// pluginTokenStorage.RawJSON.
func (s *Service) ParseAuth(provider, fileName string, raw []byte) (*auth.ParsedAuth, bool, error) {
	if strings.TrimSpace(provider) != "" && provider != auth.ProviderID {
		return nil, false, nil
	}
	doc, err := auth.ParseFile(raw)
	if err != nil {
		return nil, true, Statusf(400, "invalid_auth", "provider-hub auth file %s: %v", fileName, err)
	}
	if doc == nil {
		return nil, false, nil
	}
	if trust := s.Classify(doc.Instance, doc.UpstreamKey, doc.Sig); !trust.Accepted() {
		s.logf("warn", "provider-hub: rejected auth file %s (instance=%s, trust=%s)", fileName, doc.Instance, trust)
		return nil, false, nil
	}
	label := strings.TrimSpace(doc.Name)
	if label == "" {
		label = doc.Instance + "/" + auth.MaskKey(doc.UpstreamKey)
	}
	return &auth.ParsedAuth{
		Provider:    auth.ProviderID,
		FileName:    fileName,
		Label:       label,
		Disabled:    doc.Disabled,
		StorageJSON: raw,
		Metadata: map[string]any{
			"instance":  doc.Instance,
			"key_label": auth.MaskKey(doc.UpstreamKey),
		},
		Attributes: map[string]string{
			"instance":  doc.Instance,
			"key_label": auth.MaskKey(doc.UpstreamKey),
		},
	}, true, nil
}

// mintedAuthDoc renders the credential document for a configured key,
// signed with the CURRENT active secret.
func (s *Service) mintedAuthDoc(inst *config.Instance, key string) json.RawMessage {
	doc, err := json.Marshal(auth.Credential{
		Type:        auth.ProviderID,
		Kind:        auth.ProviderID,
		Instance:    inst.ID,
		UpstreamKey: key,
		Name:        inst.ID + "/" + auth.MaskKey(key),
		Sig:         s.sec.SignActive(inst.ID, key),
	})
	if err != nil {
		return nil // unreachable: marshalling a flat struct cannot fail
	}
	return doc
}

// reconcileAuths keeps exactly one auth file per configured key:
//   - files are discovered by CONTENT (not name): any provider-hub-*.json
//     already carrying an accepted credential for a config key becomes the
//     keeper for that key, and no new file is minted on top of it;
//   - every other provider-hub-*.json carrying a configured key
//     (duplicates, legacy minted names) or a foreign/rejected credential is
//     removed;
//   - keys with no keeper are minted via host.auth.save (signed, hashed
//     name).
//
// Foreign UNSIGNED files for keys not in config (runtime drops like T7's
// oc-key-3) are left alone; plugin-signed files for keys dropped from the
// keyset are pruned (the configured keyset is authoritative — a removed
// key must lose access). All failures are recorded — reconcile never
// fails registration.
func (s *Service) reconcileAuths(cfg config.Config) {
	var problems []string
	s.sec.Ensure() // persisted ring -> sigs from a previous boot stay valid

	// credFile is an on-disk provider-hub credential seen in auth-dir.
	type credFile struct {
		name, path, instance, key, sig string
		trust                          auth.Trust
	}
	var files []credFile
	var corrupt []credFile // unparseable files squatting on a minted name
	if entries, err := s.host.AuthList(); err != nil {
		problems = append(problems, fmt.Sprintf("auth list: %v", err))
	} else {
		for _, e := range entries {
			if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
				continue
			}
			raw, err := readFile(e.Path)
			if err != nil {
				continue
			}
			var doc auth.Credential
			unmarshalErr := json.Unmarshal(raw, &doc)
			kind := doc.Type
			if kind == "" {
				kind = doc.Kind
			}
			// Garbage under a plugin-minted file name (provider-hub-*-<10
			// hex>.json) can never serve — auth.parse rejects it — and it
			// can never become a keeper: remove it so reconcile can re-mint
			// a valid credential in its place. Files with valid content
			// under a non-minted name (drops, seeds, alien providers) stay
			// untouched regardless of content.
			if unmarshalErr != nil || kind != auth.ProviderID {
				if auth.IsMintedFileName(e.Name) {
					corrupt = append(corrupt, credFile{name: e.Name, path: e.Path})
				}
				continue
			}
			if _, err := auth.ParseFile(raw); err != nil && auth.IsMintedFileName(e.Name) {
				// Same treatment for structurally-broken provider-hub docs
				// under a minted name (missing instance/key).
				corrupt = append(corrupt, credFile{name: e.Name, path: e.Path})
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
	// keeper keys on (instance, key): two instances may legitimately reuse
	// the same upstream key material (each needs its own sig-bound file).
	keeper := map[string]credFile{} // keeper[inst+"\x00"+key]
	prune := corrupt
	for _, f := range files {
		f.trust = s.Classify(f.instance, f.key, f.sig)
		if !f.trust.Accepted() {
			if f.trust == auth.TrustUnknownInstance {
				if cfg.Instances[f.instance] == nil && f.sig != "" && s.sec.Verify(f.instance, f.key, f.sig) {
					// The instance vanished from the effective config and the
					// credential was plugin-minted (our sig verifies): removing
					// the instance must retract its credentials. Unsigned
					// foreign files stay untouched, as do files of a DISABLED
					// instance (still in cfg — they keep their disabled flag).
					prune = append(prune, f)
				}
				continue
			}
			prune = append(prune, f)
			continue
		}
		inst := cfg.Instances[f.instance]
		if inst == nil {
			continue
		}
		if _, ok := inst.KeySet[f.key]; !ok {
			if f.trust == auth.TrustSigned {
				// A plugin-signed credential for a key dropped from the
				// keyset was minted by an earlier config — prune it so
				// removing a key actually retracts access (config and UI
				// keysets are authoritative). Unsigned ad-hoc files (T7
				// runtime drops) still pass through untouched.
				prune = append(prune, f)
			}
			continue
		}
		// Duplicate credential files for the SAME (instance, key) pair
		// compete for a single keeper slot — the higher-trust (or
		// lexicographically first on ties) file wins, the rest is pruned.
		pair := f.instance + "\x00" + f.key
		if existing, ok := keeper[pair]; ok {
			if f.trust.Rank() > existing.trust.Rank() ||
				f.trust.Rank() == existing.trust.Rank() && f.name < existing.name {
				prune = append(prune, existing)
				keeper[pair] = f
			} else {
				prune = append(prune, f)
			}
			continue
		}
		keeper[pair] = f
	}

	for _, f := range prune {
		if err := removeFile(f.path); err != nil {
			problems = append(problems, fmt.Sprintf("prune %s: %v", f.name, err))
			continue
		}
		// The credential is gone — retract its account caches too (a
		// pruned key's plan/balance reads must not outlive the file;
		// corrupt entries carry no key and invalidate nothing).
		if f.key != "" && f.instance != "" {
			s.dropCredentialCaches(f.instance, cfg.Instances[f.instance], f.key)
		}
	}

	ids := make([]string, 0, len(cfg.Instances))
	for id := range cfg.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	type mintedRef struct{ inst, key, name string }
	var minted []mintedRef
	secretBefore := s.sec.Sentinel() // detects any secret change during minting
	for _, id := range ids {
		inst := cfg.Instances[id]
		if inst.Disabled {
			continue // disabled instances never mint credentials
		}
		for _, key := range inst.Keys {
			if _, covered := keeper[inst.ID+"\x00"+key]; covered {
				continue
			}
			name := auth.FileName(inst.ID, key)
			savedPath, err := s.host.AuthSave(name, s.mintedAuthDoc(inst, key))
			if err != nil {
				problems = append(problems, fmt.Sprintf("save %s: %v", name, err))
				continue
			}
			minted = append(minted, mintedRef{inst.ID, key, name})
			s.sec.NoteAuthDir(savedPath) // first save reveals auth-dir
		}
	}
	// If Ensure adopted a persisted secret mid-mint, files signed with the
	// abandoned ephemeral secret are bad-sig — re-save them all once.
	if s.sec.Sentinel() != secretBefore {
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
	snap.MintedAt = time.Now().UTC()
	s.snap.Store(&snap)
	s.mu.Unlock()
}

// syncDisabledFiles sets `disabled:true` on every provider-hub auth file
// claiming a DISABLED instance. Verified host behaviour (v8.0.35):
// disabled:true makes the watcher re-parse the file, auth.Disabled is
// set, the scheduler skips the credential and the host unregisters its
// published models (sdk/cliproxy/service_models.go
// registerModelsForAuthWithCache → unregisterModelsForAuthFenced).
//
// Direction matters: the flag is only ever SET here, never cleared —
// a credential-level disabled flag written by hand or via the host's own
// auth-files API stays intact on enabled instances. Re-enabling an
// instance clears the flag through enableInstanceFiles.
//
// Files are matched by CONTENT (the instance field), not name, and the
// binding check is bypassed deliberately: a file for a disabled instance
// fails Classify (unknown-instance for disabled configs) and must still
// be rewritten so its on-host auth becomes invalid. catalog_rev is bumped
// alongside so the watcher sees a content change.
func (s *Service) syncDisabledFiles(cfg config.Config) {
	if s.noPush || s.skipMint || s.host == nil {
		return
	}
	var disabled map[string]bool
	for id, inst := range cfg.Instances {
		if inst != nil && inst.Disabled {
			if disabled == nil {
				disabled = map[string]bool{}
			}
			disabled[id] = true
		}
	}
	if len(disabled) == 0 {
		return
	}
	s.rewriteInstanceFiles(disabled, true)
}

// enableInstanceFiles clears `disabled` on every provider-hub auth file
// claiming instanceID (called on instance enable). Note this normalizes
// any per-credential disabled flag on that instance too — instance-level
// enable is an explicit operator action.
func (s *Service) enableInstanceFiles(instanceID string) {
	if s.noPush || s.skipMint || s.host == nil {
		return
	}
	s.rewriteInstanceFiles(map[string]bool{instanceID: true}, false)
}

// rewriteInstanceFiles re-saves every file claiming one of the matched
// instances, setting or clearing the top-level `disabled` flag and
// bumping catalog_rev so the watcher observes a content change.
func (s *Service) rewriteInstanceFiles(match map[string]bool, disabled bool) {
	entries, err := s.host.AuthList()
	if err != nil {
		s.logf("warn", "provider-hub: disabled-flag sync: auth list: %v", err)
		return
	}
	rev := s.catalogRev.Add(1)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			continue
		}
		doc, err := auth.ParseFile(raw)
		if err != nil || doc == nil {
			continue
		}
		if !match[doc.Instance] || doc.Disabled == disabled {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		if disabled {
			fields["disabled"] = true
		} else {
			delete(fields, "disabled")
		}
		fields["catalog_rev"] = rev
		out, err := json.Marshal(fields)
		if err != nil {
			continue
		}
		if _, err := s.host.AuthSave(e.Name, out); err != nil {
			s.logf("warn", "provider-hub: disabled-flag sync %s: %v", e.Name, err)
		}
	}
}

// removeAuthsForInstance deletes every provider-hub auth file claiming
// instanceID (minted and runtime-added alike). The file deletions make the
// host retract the auths and their models — verified mechanism also used
// by the T7 runtime-add flow in reverse.
func (s *Service) removeAuthsForInstance(instanceID string) {
	if s.host == nil {
		return
	}
	inst := s.current().Config.Instances[instanceID]
	entries, err := s.host.AuthList()
	if err != nil {
		s.logf("warn", "provider-hub: remove auths for %s: auth list: %v", instanceID, err)
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			continue
		}
		doc, err := auth.ParseFile(raw)
		if err != nil || doc == nil || doc.Instance != instanceID {
			continue
		}
		if err := removeFile(e.Path); err != nil {
			s.logf("warn", "provider-hub: remove auth %s: %v", e.Name, err)
			continue
		}
		// Same cache retraction as disconnect/prune — inst may already
		// be out of config (nil): the plan cache still drops, the
		// adapter caches cannot be keyed without its BaseURL.
		s.dropCredentialCaches(instanceID, inst, doc.UpstreamKey)
	}
}

// pushCatalogModels re-saves every accepted provider-hub auth file bound
// to instanceID with a bumped `catalog_rev` field. This is the model-push
// channel (verified against host v8.0.35):
//
//   - `model.register`/`model.static` are skipped under
//     executor_model_scope:"oauth" — only `model.for_auth` exists.
//   - Re-saving IDENTICAL content is dropped by the file watcher
//     (authFileUnchanged hash-match, internal/watcher/events.go), so the
//     write must differ — `catalog_rev` is ignored by our parser and the
//     host's auth parser but changes the file hash.
//   - Changed file -> Write event -> synthesize -> authEqual=false ->
//     AuthUpdateActionModify -> completeModelRegistrationForAuth ->
//     ModelsForAuth re-runs per auth -> the new published set lands in
//     the registry/scheduler.
//
// Re-saving also preserves the credential's models[] widening (runtime
// drops like the T7 flow keep their extra models). Files that fail the
// structural parse or the binding check are skipped — except when the
// instance no longer exists in config, where every structurally-parseable
// file claiming it is re-saved so the host retracts its auths/models.
func (s *Service) pushCatalogModels(instanceID string) {
	if s.noPush || s.skipMint {
		return
	}
	if s.host == nil {
		return
	}
	entries, err := s.host.AuthList()
	if err != nil {
		s.logf("warn", "provider-hub: catalog push for %s: auth list: %v", instanceID, err)
		return
	}
	snap := s.current()
	inst := snap.Config.Instances[instanceID]
	rev := s.catalogRev.Add(1)
	// A file can be skipped transiently while reconcileAuths re-signs it
	// (minted with an ephemeral secret, persisted secret adopted mid-mint).
	// Sweep twice with a short delay so that window cannot drop the push.
	s.pushSweep(entries, instanceID, inst, rev)
	time.Sleep(150 * time.Millisecond)
	entries, err = s.host.AuthList()
	if err != nil {
		return
	}
	s.pushSweep(entries, instanceID, inst, rev)
}

// pushSweep re-saves every accepted auth file claiming instanceID with the
// given catalog_rev. Files that fail the structural parse or the binding
// check are skipped — except when inst is nil (instance removed from
// config): every parseable file claiming it is re-saved so the host
// retracts its auths and their published models.
//
// A file still carrying disabled:true on an ENABLED instance is skipped:
// an instance-enable just cleared the flag through enableInstanceFiles and
// a discovery-driven sweep that read the file a moment earlier must not
// write the stale flag back (the sweep would otherwise lose the race and
// leave a model-less credential behind).
func (s *Service) pushSweep(entries []auth.FileEntry, instanceID string, inst *config.Instance, rev uint64) {
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			continue
		}
		doc, err := auth.ParseFile(raw)
		if err != nil || doc == nil || doc.Instance != instanceID {
			continue
		}
		if inst != nil {
			if inst.Disabled || doc.Disabled {
				continue
			}
			if trust := s.Classify(doc.Instance, doc.UpstreamKey, doc.Sig); !trust.Accepted() {
				continue
			}
		}
		var fields map[string]any
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		fields["catalog_rev"] = rev
		out, err := json.Marshal(fields)
		if err != nil {
			continue
		}
		if _, err := s.host.AuthSave(e.Name, out); err != nil {
			s.logf("warn", "provider-hub: catalog push %s -> %s: %v", instanceID, e.Name, err)
		}
	}
}
