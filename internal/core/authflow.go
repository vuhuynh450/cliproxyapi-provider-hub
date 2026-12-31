package core

import (
	"encoding/json"
	"path/filepath"
	"strings"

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
	if auth.IsRoutingDoc(raw) {
		// P02 routing record: claimed by kind BEFORE the credential
		// parse. Valid or not it is always handled — an invalid record
		// parses disabled so the host registers it inert and never falls
		// back to a generic credential interpretation (fail closed).
		return s.parseRoutingRecordAuth(fileName, raw)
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

// parseRoutingRecordAuth handles auth.parse for kind="routing"
// documents (P02). The signature is re-verified against the secret ring
// on every parse — a copied, forged or corrupt record is registered
// DISABLED (handled, never enabled, never unhandled) so it can neither
// publish models nor execute. A verified record parses with its own
// disabled flag and the role="routing" marker; consumers re-verify the
// storage on every use — the marker alone is never proof.
//
// P02.1 F3 canonical ownership: the host passes FileName as the
// credential's rel-path inside auth-dir, and later surfaces it back as
// AuthID (model.for_auth, executor.*). Only the exact canonical name
// provider-hub.routing.json may carry record rights — a byte-identical
// copy under ANY other name (including a same-named file in a subdir,
// whose FileName/AuthID carries the "sub/" prefix) verifies its sig but
// is NOT the record: it parses handled+disabled with storage STRIPPED
// so no other branch can mistake the rejected copy for the record.
// Invalid routing docs stay handled+disabled regardless of name.
func (s *Service) parseRoutingRecordAuth(fileName string, raw []byte) (*auth.ParsedAuth, bool, error) {
	s.sec.Ensure() // bind the persisted ring so restart-stable sigs verify
	rec, err := auth.ParseRoutingRecord(raw, s.sec.All())
	if err != nil || rec == nil {
		s.logf("warn", "provider-hub: rejected routing record %s (%v)", fileName, err)
		return &auth.ParsedAuth{
			Provider:    auth.ProviderID,
			FileName:    fileName,
			Label:       "smart-routing",
			Disabled:    true,
			StorageJSON: raw,
			Metadata:    map[string]any{"role": "routing"},
			Attributes:  map[string]string{"role": "routing"},
		}, true, nil
	}
	if filepath.ToSlash(fileName) != auth.RoutingFileName {
		s.logf("warn", "provider-hub: routing record copy %s rejected — canonical name is %s", fileName, auth.RoutingFileName)
		return &auth.ParsedAuth{
			Provider: auth.ProviderID,
			FileName: fileName,
			Label:    "smart-routing",
			Disabled: true,
			// StorageJSON deliberately stripped: the host must not hand
			// the rejected copy's routing document to model.for_auth /
			// executor paths where another branch could mistake it.
			Metadata:   map[string]any{"role": "routing"},
			Attributes: map[string]string{"role": "routing"},
		}, true, nil
	}
	return &auth.ParsedAuth{
		Provider:    auth.ProviderID,
		FileName:    fileName,
		Label:       "smart-routing",
		Disabled:    rec.Disabled,
		StorageJSON: raw,
		Metadata:    map[string]any{"role": "routing"},
		Attributes:  map[string]string{"role": "routing"},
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
