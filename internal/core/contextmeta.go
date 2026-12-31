package core

import (
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// metaView binds the catalog source, the P03 native cache and one
// config snapshot into a single resolution view (contract §2.4 — one
// generation per consumer). Cheap: three pointers plus the config
// struct copy; callers create it per request/status/publish pass.
func (s *Service) metaView(cfg config.Config) *catalog.MetaView {
	return catalog.NewMetaView(s.catalog, s.nativecat, cfg)
}

// MetaFor resolves the metadata the router needs for one routing target:
// context window, max output and capability flags. Sources merge
// field-by-field low→high as override → spec → catalog/runtime, matching
// docs/ADAPTIVE_CONTEXT_PLAN.md §6.1 and the P03 native-catalog
// precedence (runtime-verified > exact spec > override > unknown).
// The catalog leg reads the dynamic snapshot and the native cache —
// both atomic in-memory reads; no host RPC and no config lock on the
// request path. Missing values stay at 0/Unknown; nothing is inferred
// from the model name.
func (s *Service) MetaFor(target config.RouteTarget) modelmeta.Meta {
	return catalog.TargetMeta(target, s.metaView(s.current().Config))
}
