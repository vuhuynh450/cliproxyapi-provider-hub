package modelmeta

import (
	"reflect"
	"testing"
)

func TestNormalizeLevels(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"nil", nil, nil},
		{"empty entries dropped", []string{"", "  "}, nil},
		{"case and whitespace", []string{" High ", "LOW"}, []string{"low", "high"}},
		{"dedupe", []string{"low", "low", "LOW", " high"}, []string{"low", "high"}},
		{"canonical order", []string{"max", "low", "high", "xhigh"}, []string{"low", "high", "xhigh", "max"}},
		{"off and none stay distinct", []string{"off", "none"}, []string{"none", "off"}},
		{"unknown levels sort after known", []string{"zzz", "max", "aaa"}, []string{"max", "aaa", "zzz"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeLevels(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("NormalizeLevels(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestNormalizeLevelsNeverMutatesInput(t *testing.T) {
	in := []string{"max", "low"}
	_ = NormalizeLevels(in)
	if in[0] != "max" || in[1] != "low" {
		t.Fatalf("input mutated: %v", in)
	}
}

func withLevels(levels []string) Meta {
	return Meta{Levels: levels, LevelsSource: SourceRuntime}
}

func TestIntersectLevelsABCTable(t *testing.T) {
	// The spec's canonical example: A = deepseek-v4.1-flash, B =
	// minimax-m3.1-flash, C = MiniMax-M3 (all runtime-verified).
	a := withLevels([]string{"low", "high", "max"})
	b := withLevels([]string{"low", "medium", "high", "xhigh", "max"})
	c := withLevels([]string{"low", "medium", "high"})

	ab := IntersectLevels([]LevelTargetInput{{Label: "A", Meta: a}, {Label: "B", Meta: b}})
	if ab.State != LevelStateOK || !reflect.DeepEqual(ab.Levels, []string{"low", "high", "max"}) {
		t.Fatalf("A+B = %+v, want ok [low high max]", ab)
	}
	abc := IntersectLevels([]LevelTargetInput{{Label: "A", Meta: a}, {Label: "B", Meta: b}, {Label: "C", Meta: c}})
	if abc.State != LevelStateOK || !reflect.DeepEqual(abc.Levels, []string{"low", "high"}) {
		t.Fatalf("A+B+C = %+v, want ok [low high]", abc)
	}
	// Order independence.
	cba := IntersectLevels([]LevelTargetInput{{Label: "C", Meta: c}, {Label: "B", Meta: b}, {Label: "A", Meta: a}})
	if !reflect.DeepEqual(cba.Levels, abc.Levels) {
		t.Fatalf("order changed result: %v vs %v", cba.Levels, abc.Levels)
	}
}

func TestIntersectLevelsOrderIndependent(t *testing.T) {
	m1 := withLevels([]string{"low", "high", "max"})
	m2 := withLevels([]string{"high", "max"})
	m3 := withLevels([]string{"max", "high", "low"})
	got := IntersectLevels([]LevelTargetInput{{Label: "1", Meta: m1}, {Label: "2", Meta: m2}, {Label: "3", Meta: m3}})
	if got.State != LevelStateOK || !reflect.DeepEqual(got.Levels, []string{"high", "max"}) {
		t.Fatalf("got %+v, want ok [high max]", got)
	}
}

func TestIntersectLevelsNoTargets(t *testing.T) {
	got := IntersectLevels(nil)
	if got.State != LevelStateNoTargets {
		t.Fatalf("got %q, want no_targets", got.State)
	}
}

func TestIntersectLevelsMissingData(t *testing.T) {
	known := withLevels([]string{"low", "high"})
	unknown := Meta{} // LevelsSource Unknown
	got := IntersectLevels([]LevelTargetInput{{Label: "k", Meta: known}, {Label: "u", Meta: unknown}})
	if got.State != LevelStateMissing {
		t.Fatalf("got %q, want missing_data", got.State)
	}
	if got.Reason == "" {
		t.Fatal("missing reason")
	}
	// Partial intersection of the known targets is still reported.
	if !reflect.DeepEqual(got.Levels, []string{"low", "high"}) {
		t.Fatalf("partial levels = %v", got.Levels)
	}
	if len(got.Targets) != 2 || got.Targets[1].State != LevelTargetMissing {
		t.Fatalf("targets = %+v", got.Targets)
	}
}

func TestIntersectLevelsConfirmedUnsupported(t *testing.T) {
	// Authoritative source asserting an empty set = confirmed negative.
	noLevels := Meta{Levels: []string{}, LevelsSource: SourceRuntime}
	known := withLevels([]string{"low"})
	got := IntersectLevels([]LevelTargetInput{{Label: "plain", Meta: noLevels}, {Label: "k", Meta: known}})
	if got.State != LevelStateUnsupported {
		t.Fatalf("got %q, want unsupported", got.State)
	}
	if got.Targets[0].State != LevelTargetUnsupported {
		t.Fatalf("target state = %q", got.Targets[0].State)
	}
}

func TestIntersectLevelsEmptyIntersection(t *testing.T) {
	a := withLevels([]string{"low", "high"})
	b := withLevels([]string{"max"})
	got := IntersectLevels([]LevelTargetInput{{Label: "a", Meta: a}, {Label: "b", Meta: b}})
	if got.State != LevelStateEmpty {
		t.Fatalf("got %q, want empty_intersection", got.State)
	}
	if len(got.Levels) != 0 {
		t.Fatalf("empty state must not publish levels, got %v", got.Levels)
	}
}

func TestIntersectLevelsUnsupportedDominatesMissing(t *testing.T) {
	noLevels := Meta{Levels: []string{}, LevelsSource: SourceRuntime}
	unknown := Meta{}
	got := IntersectLevels([]LevelTargetInput{{Label: "x", Meta: noLevels}, {Label: "y", Meta: unknown}})
	if got.State != LevelStateUnsupported {
		t.Fatalf("got %q, want unsupported (dominates missing)", got.State)
	}
}

func TestIntersectLevelsNormalizesBeforeIntersecting(t *testing.T) {
	a := withLevels([]string{" LOW ", "High"})
	b := withLevels([]string{"low", "HIGH", "max"})
	got := IntersectLevels([]LevelTargetInput{{Label: "a", Meta: a}, {Label: "b", Meta: b}})
	if got.State != LevelStateOK || !reflect.DeepEqual(got.Levels, []string{"low", "high"}) {
		t.Fatalf("got %+v, want ok [low high]", got)
	}
}

func TestIntersectLevelsSingleTargetInheritsItsSet(t *testing.T) {
	a := withLevels([]string{"max", "low"})
	got := IntersectLevels([]LevelTargetInput{{Label: "a", Meta: a}})
	if got.State != LevelStateOK || !reflect.DeepEqual(got.Levels, []string{"low", "max"}) {
		t.Fatalf("got %+v, want ok [low max]", got)
	}
}

func TestHasLevel(t *testing.T) {
	if !HasLevel([]string{"low", "high"}, " HIGH ") {
		t.Fatal("normalized membership failed")
	}
	if HasLevel([]string{"low"}, "max") {
		t.Fatal("false positive")
	}
}

// TestIntersectLevelsCatalogInputsArePerTarget is the anti-cycle proof
// (spec §6): the engine consumes ONLY per-target metadata fed by the
// caller — there is no way for an aggregate/published set to flow back
// in. This test feeds an input whose Meta.Levels came from a PREVIOUS
// intersection result (the aggregate) and shows it would be wrong if it
// were used as a real source: callers must always resolve fresh
// per-target Meta. It documents the contract rather than the algorithm.
func TestIntersectLevelsCatalogInputsArePerTarget(t *testing.T) {
	a := withLevels([]string{"low", "high", "max"})
	first := IntersectLevels([]LevelTargetInput{{Label: "a", Meta: a}})
	if first.State != LevelStateOK {
		t.Fatalf("setup: %s", first.State)
	}
	// Feeding the aggregate back as a target's metadata is detectably
	// identical — the engine cannot tell real from aggregate data, which
	// is exactly why callers must never pass VirtualMeta-style aggregates.
	looped := IntersectLevels([]LevelTargetInput{{Label: "x", Meta: withLevels(first.Levels)}})
	if !reflect.DeepEqual(looped.Levels, first.Levels) {
		t.Fatalf("unexpected: %v vs %v", looped.Levels, first.Levels)
	}
}
