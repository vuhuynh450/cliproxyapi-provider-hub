package modelmeta

import (
	"reflect"
	"testing"
)

// TestSpecVisionHostCatalogCorrection is the P04 regression for the spec
// vision correction: the embedded spec claimed vision:true for three
// devin models that host catalog v8.1.40 measures as text-only
// (supported_input_modalities=["text"]; docs/P03_DESIGN.md §1.2,
// docs/INDEPENDENT_SMART_ROUTING_P03_RESULTS.md §1 divergence note). The
// spec fallback serves these values during the cold-start window before
// the native catalog populates, so a stale vision:true would advertise
// image input that the upstream cannot serve. swe-2-1 and swe-2 remain
// vision-capable (host catalog confirms text+image for both).
func TestSpecVisionHostCatalogCorrection(t *testing.T) {
	textOnly := []struct {
		provider, model string
	}{
		{"devin", "swe-2-flash"},
		{"devin", "deepseek-v4-flash"},
		{"devin", "deepseek-v4-pro"},
	}
	for _, tc := range textOnly {
		m := SpecFor(tc.provider, tc.model)
		if m.Vision || m.VisionSource != SourceSpec {
			t.Fatalf("%s/%s vision = %v/%v, want confirmed-false/spec (host catalog v8.1.40 text-only)",
				tc.provider, tc.model, m.Vision, m.VisionSource)
		}
		if got, want := m.InputModalities(), []string{"text"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s/%s input modalities = %v, want %v", tc.provider, tc.model, got, want)
		}
	}

	visionCapable := []struct {
		provider, model string
	}{
		{"devin", "swe-2-1"},
		{"devin", "swe-2"},
	}
	for _, tc := range visionCapable {
		m := SpecFor(tc.provider, tc.model)
		if !m.Vision || m.VisionSource != SourceSpec {
			t.Fatalf("%s/%s vision = %v/%v, want true/spec (host catalog text+image)",
				tc.provider, tc.model, m.Vision, m.VisionSource)
		}
		if got, want := m.InputModalities(), []string{"text", "image"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s/%s input modalities = %v, want %v", tc.provider, tc.model, got, want)
		}
	}
}
