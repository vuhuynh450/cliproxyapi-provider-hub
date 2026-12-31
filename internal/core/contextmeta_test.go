package core

import (
	"testing"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/catalog"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// metadaterSource is a catalog.Source that also implements
// catalog.Metadater — MetaFor's catalog leg reads it as runtime
// (discovery) metadata.
type metadaterSource struct {
	catalog.Source
	meta map[string]catalog.ModelInfo
}

func (f metadaterSource) ModelMeta(instID, upstream string) catalog.ModelInfo {
	return f.meta[instID+"\x00"+upstream]
}

// TestMetaForSources: MetaFor merges override → spec → catalog per field.
// devin/swe-2-1 resolves purely from the embedded spec; the commandcode
// target takes its runtime-discovered context while the spec table fills
// the max output the upstream did not publish.
//
// P03: commandcode must be a configured INSTANCE for the discovery leg
// to apply — an unconfigured "commandcode/…" target is now classified
// native (provider not an instance) and bypasses Metadater entirely.
func TestMetaForSources(t *testing.T) {
	src := metadaterSource{
		Source: catalog.Static{},
		meta: map[string]catalog.ModelInfo{
			"commandcode\x00deepseek/deepseek-v4.1-flash": {
				ID:            "commandcode/deepseek/deepseek-v4.1-flash",
				ContextLength: 1000000, // runtime-verified; no output data
			},
		},
	}
	s := New(newFakeHost(t), "test", Options{Catalog: src, SkipMint: true})
	// Declare commandcode as an instance so "commandcode/…" targets
	// classify custom (instance wins) and the discovery leg applies.
	if err := s.Configure([]byte(`enabled: true
instances:
  commandcode:
    adapter: openai-chat
    base-url: "http://127.0.0.1:1"
    allow-private-upstream: true
    keys: ["k"]
    models: ["m1"]
`), false); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	// Spec-only target: 262144/65536 tagged spec.
	got := s.MetaFor(config.RouteTarget{Model: "devin/swe-2-1", Enabled: true})
	if got.ContextWindow != 262144 || got.ContextSource != modelmeta.SourceSpec {
		t.Fatalf("swe context = %d/%v, want 262144/spec", got.ContextWindow, got.ContextSource)
	}
	if got.MaxOutput != 65536 || got.MaxOutputSource != modelmeta.SourceSpec {
		t.Fatalf("swe output = %d/%v, want 65536/spec", got.MaxOutput, got.MaxOutputSource)
	}

	// Runtime context + spec output: catalog wins for context (higher
	// priority), spec fills the missing output.
	got = s.MetaFor(config.RouteTarget{Model: "commandcode/deepseek/deepseek-v4.1-flash", Enabled: true})
	if got.ContextWindow != 1000000 || got.ContextSource != modelmeta.SourceRuntime {
		t.Fatalf("deepseek context = %d/%v, want 1000000/runtime", got.ContextWindow, got.ContextSource)
	}
	if got.MaxOutput != 393216 || got.MaxOutputSource != modelmeta.SourceSpec {
		t.Fatalf("deepseek output = %d/%v, want 393216/spec", got.MaxOutput, got.MaxOutputSource)
	}

	// Override fills gaps left by every other source.
	got = s.MetaFor(config.RouteTarget{Model: "acme/mystery", ContextWindow: 128000, MaxOutput: 8192, Enabled: true})
	if got.ContextWindow != 128000 || got.ContextSource != modelmeta.SourceOverride {
		t.Fatalf("override context = %d/%v, want 128000/override", got.ContextWindow, got.ContextSource)
	}
	if got.MaxOutput != 8192 || got.MaxOutputSource != modelmeta.SourceOverride {
		t.Fatalf("override output = %d/%v, want 8192/override", got.MaxOutput, got.MaxOutputSource)
	}

	// Unknown model: every field stays Unknown.
	got = s.MetaFor(config.RouteTarget{Model: "acme/mystery", Enabled: true})
	if got.ContextWindow != 0 || got.MaxOutput != 0 || got.Tools || got.Vision ||
		got.Confidence != "unknown" {
		t.Fatalf("unknown model = %+v, want all-Unknown", got)
	}
}
