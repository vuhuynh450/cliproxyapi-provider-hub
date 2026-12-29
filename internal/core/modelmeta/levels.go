package modelmeta

import (
	"fmt"
	"sort"
	"strings"
)

// Reasoning-level intersection engine — the single computation shared by
// catalog publication, the /v1/models interceptor, the management API
// (status + preview) and the runtime router (docs
// SMART_ROUTING_REASONING_PROMPT.md §3.1). Everything here is pure data
// in/data out: callers resolve per-target Meta through their own source
// chain and pass it in.

// LevelOrder is the canonical effort ladder the host understands,
// lowest-to-highest. "none" and "off" are DISTINCT entries: neither is
// ever equated with the other (spec §3.3 — no equivalence mapping
// without evidence across the whole path). Levels not on the ladder are
// kept but sort after every known level, alphabetically.
var LevelOrder = []string{"none", "off", "minimal", "low", "medium", "high", "xhigh", "max"}

var levelRank = func() map[string]int {
	out := make(map[string]int, len(LevelOrder))
	for i, l := range LevelOrder {
		out[l] = i
	}
	return out
}()

// NormalizeLevel canonicalizes one effort level: whitespace-trimmed and
// lower-cased. No equivalence mapping is applied.
func NormalizeLevel(level string) string {
	return strings.ToLower(strings.TrimSpace(level))
}

// NormalizeLevels canonicalizes a level set: trim + lowercase per entry,
// empty entries dropped, duplicates removed, stable-sorted by the
// canonical ladder (unknown levels last, alphabetical). The input slice
// is never mutated; a nil/empty input yields nil.
func NormalizeLevels(levels []string) []string {
	seen := make(map[string]struct{}, len(levels))
	out := make([]string, 0, len(levels))
	for _, l := range levels {
		n := NormalizeLevel(l)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, okI := levelRank[out[i]]
		rj, okJ := levelRank[out[j]]
		switch {
		case okI && okJ:
			return ri < rj
		case okI:
			return true
		case okJ:
			return false
		default:
			return out[i] < out[j]
		}
	})
	return out
}

// LevelState names the outcome class of one intersection computation
// (spec §3.5 — the four states are distinct and none of them may
// publish optional levels).
type LevelState string

const (
	// LevelStateNoTargets: no enabled target exists at all. Routing
	// keeps its existing no-target error; nothing is published.
	LevelStateNoTargets LevelState = "no_targets"
	// LevelStateMissing: at least one target lacks verified reasoning
	// metadata, so the true intersection cannot be computed.
	LevelStateMissing LevelState = "missing_data"
	// LevelStateUnsupported: at least one target is positively confirmed
	// to not support selectable effort levels (authoritative empty set).
	LevelStateUnsupported LevelState = "unsupported"
	// LevelStateEmpty: every target's support is known, but no level is
	// common to all of them.
	LevelStateEmpty LevelState = "empty_intersection"
	// LevelStateOK: the intersection is computable and non-empty.
	LevelStateOK LevelState = "ok"
)

// Per-target support classes (LevelTarget.State).
const (
	// LevelTargetOK: verified non-empty level set.
	LevelTargetOK = "ok"
	// LevelTargetMissing: no verified data either way.
	LevelTargetMissing = "missing_data"
	// LevelTargetUnsupported: authoritative record confirms no effort
	// levels (empty set from a non-Unknown source).
	LevelTargetUnsupported = "unsupported"
)

// LevelTargetInput is one enabled routing target fed into the
// intersection. Label is the caller-chosen identity surfaced back in the
// result (the target's model id); Meta is the resolved metadata for the
// exact provider/instance/model of that target.
type LevelTargetInput struct {
	Label string
	Meta  Meta
}

// LevelTarget reports one target's contribution to the intersection.
type LevelTarget struct {
	Label  string   `json:"label"`
	State  string   `json:"state"`            // LevelTargetOK/Missing/Unsupported
	Levels []string `json:"levels,omitempty"` // normalized, absent unless State == ok
}

// LevelResult is the intersection verdict for one alias.
//
// Levels is the intersection across every target with a verified
// non-empty set, in canonical order — published only when State is
// LevelStateOK. In the missing/unsupported states it still carries the
// partial intersection of the KNOWN targets so admin consumers can show
// what the set would collapse to; it is never a publishable answer on
// its own.
type LevelResult struct {
	State   LevelState    `json:"state"`
	Levels  []string      `json:"levels,omitempty"`
	Targets []LevelTarget `json:"targets,omitempty"`
	Reason  string        `json:"reason,omitempty"`
}

// levelSupport classifies one target's resolved metadata.
func levelSupport(m Meta) (levels []string, state string) {
	if m.LevelsSource == SourceUnknown {
		return nil, LevelTargetMissing
	}
	if len(m.Levels) == 0 {
		// A non-Unknown source asserting an empty set is a confirmed
		// negative: the provider is on record without effort levels.
		return nil, LevelTargetUnsupported
	}
	norm := NormalizeLevels(m.Levels)
	if len(norm) == 0 {
		return nil, LevelTargetMissing
	}
	return norm, LevelTargetOK
}

// IntersectLevels computes the shared reasoning-level set over the
// enabled targets of one alias. Disabled targets are excluded by the
// caller; health, quota, cooldown and per-request context fit never
// reach this computation (spec §3.4) — it is a pure function of config
// plus metadata.
func IntersectLevels(inputs []LevelTargetInput) LevelResult {
	res := LevelResult{}
	if len(inputs) == 0 {
		res.State = LevelStateNoTargets
		res.Reason = "no enabled targets"
		return res
	}
	targets := make([]LevelTarget, 0, len(inputs))
	var missing, unsupported []string
	var intersection []string
	first := true
	for _, in := range inputs {
		levels, state := levelSupport(in.Meta)
		targets = append(targets, LevelTarget{Label: in.Label, State: state, Levels: levels})
		switch state {
		case LevelTargetMissing:
			missing = append(missing, in.Label)
		case LevelTargetUnsupported:
			unsupported = append(unsupported, in.Label)
		default:
			if first {
				intersection = levels
				first = false
			} else {
				intersection = intersectPair(intersection, levels)
			}
		}
	}
	res.Targets = targets
	res.Levels = intersection
	switch {
	case len(unsupported) > 0:
		res.State = LevelStateUnsupported
		res.Reason = fmt.Sprintf("confirmed no effort-level support: %s", strings.Join(unsupported, ", "))
	case len(missing) > 0:
		res.State = LevelStateMissing
		res.Reason = fmt.Sprintf("no verified reasoning metadata for: %s", strings.Join(missing, ", "))
	case len(intersection) == 0:
		res.State = LevelStateEmpty
		res.Reason = "no reasoning level is common to every enabled target"
		res.Levels = nil
	default:
		res.State = LevelStateOK
	}
	return res
}

// intersectPair returns the set intersection of two canonicalized level
// slices, preserving the canonical ordering of a.
func intersectPair(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	inB := make(map[string]struct{}, len(b))
	for _, l := range b {
		inB[l] = struct{}{}
	}
	var out []string
	for _, l := range a {
		if _, ok := inB[l]; ok {
			out = append(out, l)
		}
	}
	return out
}

// HasLevel reports whether level is a member of the set.
func HasLevel(levels []string, level string) bool {
	level = NormalizeLevel(level)
	for _, l := range levels {
		if l == level {
			return true
		}
	}
	return false
}
