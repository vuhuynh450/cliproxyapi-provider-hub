package core

import (
	"path/filepath"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
)

// StaticModels implements `model.static`. With executor_model_scope=oauth
// the host skips this call entirely; it returns the full catalog anyway
// for debugging, because per-auth scoping comes from ModelsForAuth.
func (s *Service) StaticModels() []catalog.ModelInfo {
	cfg := s.current().Config
	return catalog.All(s.metaView(cfg), cfg)
}

// ModelsForAuth implements `model.for_auth`: the auth's instance is
// resolved from its attributes/metadata/storage (the same fields the
// executor sees), then only that instance's models are published — this is
// what keeps per-credential model scoping from laundering models across
// instances.
//
// P02: a credential whose storage is a signature-verified routing record
// (provider-hub.routing.json, kind="routing") takes the record branch
// BEFORE instance resolution — it has no instance binding by design. The
// record publishes exactly the enabled smart/* aliases, and only while
// `routing.independent` is on, routing is enabled and the record itself
// is not disabled; every other state publishes nothing (fail closed —
// config gates re-derive from the live snapshot on every call, so a
// stale record file or a forged copy can never resurrect aliases).
//
// P02.1 F3 canonical ownership: authID is the host-supplied credential
// identity (AuthID = the auth file's rel-path in auth-dir, same value
// auth.parse saw as FileName). A signature-valid record presented under
// ANY other identity — a byte-identical copy, a same-named file in a
// subdir, or no identity at all — is NOT the canonical record: it
// publishes nothing.
func (s *Service) ModelsForAuth(metadata map[string]any, attributes map[string]string, authID string, storageJSON []byte) ModelResult {
	snap := s.current()
	if rec, isRouting := s.routingRecordFor(attributes, metadata, authID, storageJSON); isRouting {
		if rec == nil || rec.Disabled ||
			!snap.Config.Routing.Independent || !snap.Config.Routing.Enabled {
			return ModelResult{Provider: ProviderID}
		}
		return ModelResult{
			Provider: ProviderID,
			Models:   catalog.ForAuthAliases(snap.Config, s.metaView(snap.Config)),
		}
	}
	instanceID := executor.ResolveInstanceID(attributes, metadata, storageJSON)
	if instanceID == "" {
		return ModelResult{Provider: ProviderID}
	}
	if inst := snap.Config.Instances[instanceID]; inst == nil || inst.Disabled {
		// Instance removed from config or disabled: publish nothing; the
		// credential becomes invisible to model-bound requests
		// (defense-in-depth — a host-registered foreign credential for a
		// deleted instance must surface zero models).
		s.logf("warn", "provider-hub: model.for_auth references unavailable instance %q", instanceID)
		return ModelResult{Provider: ProviderID}
	}
	return ModelResult{
		Provider: ProviderID,
		Models:   catalog.ForAuth(s.metaView(snap.Config), snap.Config, instanceID, storageJSON),
	}
}

// routingRecordFor classifies a credential presentation as a P02 routing
// record, re-parsing and re-verifying the storage against the secret
// ring on every call (the role="routing" marker is never trusted alone).
// Returns (rec, true) only for a signature-verified record presented
// under the CANONICAL host identity (authID ==
// auth.RoutingFileName); invalid routing-shaped input — or a valid
// record under any other/empty identity — yields (nil, true): claimed
// but untrusted, so consumers fail closed.
func (s *Service) routingRecordFor(attributes map[string]string, metadata map[string]any, authID string, storageJSON []byte) (*auth.RoutingRecord, bool) {
	s.sec.Ensure() // bind the persisted ring so restart-stable sigs verify
	rec, isRouting, err := auth.RoutingRecordForAuth(attributes, metadata, storageJSON, s.sec.All())
	if !isRouting {
		return nil, false
	}
	if err != nil || rec == nil || !routingRecordOwned(authID) {
		return nil, true
	}
	return rec, true
}

// routingRecordOwned is the P02.1 F3 ownership check: the host-supplied
// credential identity must be EXACTLY the canonical record file name —
// the same rel-path auth.parse received as FileName (separator-
// normalized). Empty authID (a direct-route/nil-auth presentation) is
// never trusted for record storage: no identity, no rights.
func routingRecordOwned(authID string) bool {
	return filepath.ToSlash(authID) == auth.RoutingFileName
}

// ModelResult mirrors pluginapi.ModelResponse on the wire (Provider +
// Models, PascalCase).
type ModelResult struct {
	Provider string              `json:"Provider"`
	Models   []catalog.ModelInfo `json:"Models"`
}
