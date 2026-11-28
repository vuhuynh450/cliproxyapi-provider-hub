package core

import (
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// MetaFor resolves the metadata the router needs for one routing target:
// context window, max output and capability flags. Sources merge
// field-by-field low→high as override → spec → catalog, matching
// docs/ADAPTIVE_CONTEXT_PLAN.md §6.1. The catalog leg reads the dynamic
// snapshot (atomic load) — no host RPC and no config lock on the request
// path. Missing values stay at 0/Unknown; nothing is inferred from the
// model name.
func (s *Service) MetaFor(target config.RouteTarget) modelmeta.Meta {
	return catalog.TargetMeta(target, s.catalog)
}
