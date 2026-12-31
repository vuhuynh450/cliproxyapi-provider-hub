// Reasoning-effort policy for virtual aliases
// (docs/SMART_ROUTING_REASONING_PROMPT.md §4-§5).
//
// resolveReasoning runs once per request AFTER alias resolution and BEFORE
// the target loop: it reads the client-selected effort from the payload,
// computes the enabled targets' level intersection (one snapshot shared by
// every retry attempt of this request) and decides what each attempt
// stamps. Rejections are *executor.StatusError thrown before any
// host.model.* call — upstream calls stay at zero.
//
// Modes (config.EffectiveReasoningMode):
//   - legacy: exact pre-feature behavior — per-target Reasoning overrides
//     stamp per attempt, client effort is never validated.
//   - auto:   a client effort must belong to the intersection; a valid
//     one is stamped canonically on every attempt, an absent one stamps
//     nothing (upstream default), per-target overrides are inert.
//   - fixed:  FixedEffort is the only level — client must omit it or send
//     exactly that level; it stamps on every attempt.
package router

import (
	"fmt"
	"strings"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/executor"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/modelmeta"
)

// reasoningDecision is the per-request effort verdict computed once and
// shared by every target attempt (fallback snapshot, spec §3.6).
type reasoningDecision struct {
	// mode is the effective reasoning mode (auto/fixed/legacy).
	mode string
	// effort is the canonical level stamped into every attempt body;
	// "" means "do not stamp" (legacy per-target overrides aside, which
	// stamp target.Reasoning instead). "" under auto also means verbatim
	// passthrough: TargetBody leaves the client's reasoning_effort /
	// reasoning.effort untouched — no stamp, no clean.
	effort string
	// intersection is the enabled targets' level intersection — the
	// publishable set under auto, the membership check under fixed.
	intersection modelmeta.LevelResult
}

// clientEffort extracts the client-selected effort level from a parsed
// payload. Two wire forms are recognized: top-level "reasoning_effort"
// (string) and "reasoning".{"effort": string}. Both present with
// DIFFERENT normalized values is a conflict — the request is ambiguous
// and must be rejected under auto/fixed (legacy ignores it entirely).
// A present-but-malformed value (non-string, or a string that is empty
// after trimming) sets malformed: auto/fixed reject it as
// invalid_reasoning_effort while the input is still observable (spec
// §5); legacy ignores it entirely.
func clientEffort(doc map[string]any) (effort string, conflict, present, malformed bool) {
	if doc == nil {
		return "", false, false, false
	}
	var a, b string
	if v, has := doc["reasoning_effort"]; has {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			malformed = true
		} else {
			a = modelmeta.NormalizeLevel(s)
		}
	}
	if rv, present := doc["reasoning"]; present {
		if r, ok := rv.(map[string]any); ok {
			if v, has := r["effort"]; has {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					malformed = true
				} else {
					b = modelmeta.NormalizeLevel(s)
				}
			}
		} else {
			// "reasoning" present but not an object (string/bool/number):
			// not a valid wire form, yet observable input — auto/fixed
			// must reject it instead of silently passing it verbatim
			// upstream (oracle closeout M6).
			malformed = true
		}
	}
	if a != "" && b != "" && a != b {
		return "", true, true, malformed
	}
	switch {
	case a != "":
		return a, false, true, malformed
	case b != "":
		return b, false, true, malformed
	default:
		return "", false, malformed, malformed
	}
}

// levelInputs builds the intersection inputs for the ENABLED targets of
// vm, resolving each target's metadata through metaFor (nil MetaFor ->
// Meta{} = missing data, never a guess).
func levelInputs(vm *config.VirtualModel, metaFor func(config.RouteTarget) modelmeta.Meta) []modelmeta.LevelTargetInput {
	if metaFor == nil {
		metaFor = func(config.RouteTarget) modelmeta.Meta { return modelmeta.Meta{} }
	}
	out := make([]modelmeta.LevelTargetInput, 0, len(vm.Targets))
	for _, t := range vm.Targets {
		if !t.Enabled {
			continue
		}
		out = append(out, modelmeta.LevelTargetInput{Label: t.Model, Meta: metaFor(t)})
	}
	return out
}

// levelsCanonical renders a level slice through the canonical normalizer
// (trim/lowercase/dedupe/ladder order); nil/empty stays nil.
func levelsCanonical(levels []string) []string {
	return modelmeta.NormalizeLevels(levels)
}

// reasoningStateForMeta derives the per-target reasoning_state surfaced
// on the status view: unknown source -> missing_data, a known source
// asserting an empty set -> unsupported, otherwise ok.
func reasoningStateForMeta(m modelmeta.Meta) string {
	switch {
	case m.LevelsSource == modelmeta.SourceUnknown:
		return "missing_data"
	case len(m.Levels) == 0:
		return "unsupported"
	default:
		return "ok"
	}
}

// resolveReasoning computes the request's effort decision. It returns a
// non-nil *executor.StatusError (400/409, non-retryable) when the client
// request or the stored configuration must be rejected BEFORE any
// upstream call; nil means the request proceeds with d.effort as the
// per-attempt stamp ("" = no stamp).
func (r *Router) resolveReasoning(vm *config.VirtualModel, doc *payloadDoc) (*reasoningDecision, *executor.StatusError) {
	mode := config.EffectiveReasoningMode(vm)

	// Legacy is the pre-feature contract, byte-for-byte: per-target
	// overrides stamp per attempt (caller passes target.Reasoning) and
	// the client effort is forwarded untouched — never validated, never
	// cleaned. Return before any metadata work: the intersection is not
	// needed for legacy decisions.
	if mode == config.ReasoningModeLegacy {
		return &reasoningDecision{mode: mode}, nil
	}

	var docMap map[string]any
	if doc != nil {
		docMap = doc.doc
	}
	effort, conflict, present, malformed := clientEffort(docMap)
	d := &reasoningDecision{mode: mode}

	// A present-but-malformed effort (non-string or whitespace-only) is
	// observable input: reject it under auto/fixed with 400 before any
	// upstream call — never forwarded blind (spec §5).
	if malformed {
		return nil, &executor.StatusError{
			Code: "invalid_reasoning_effort", HTTPStatus: 400,
			Message: fmt.Sprintf("provider-hub: smart: alias %q received a malformed reasoning effort (reasoning_effort / reasoning.effort must be a non-empty string)", vm.Alias),
		}
	}

	// The level intersection is only computed when a decision needs it:
	// fixed always (membership + the enforced stamp), auto only when the
	// client actually sent an effort to validate. Auto without an effort
	// stamps nothing and needs no metadata at all.
	needIntersection := mode == config.ReasoningModeFixed || present
	var intersection modelmeta.LevelResult
	if needIntersection {
		// One resolver instance per resolution: MetaForView binds a
		// single catalog generation so the intersection cannot straddle
		// a native-catalog refresh (P03 contract §2.4).
		var metaFor func(config.RouteTarget) modelmeta.Meta
		if factory := r.metaFor(); factory != nil {
			metaFor = factory()
		}
		intersection = modelmeta.IntersectLevels(levelInputs(vm, metaFor))
		d.intersection = intersection
	}

	switch mode {
	case config.ReasoningModeFixed:
		fixed := modelmeta.NormalizeLevel(vm.FixedEffort)
		if conflict {
			return nil, reasoningConflictError()
		}
		if present && effort != fixed {
			return nil, &executor.StatusError{
				Code: "invalid_reasoning_effort", HTTPStatus: 400,
				Message: fmt.Sprintf("provider-hub: smart: alias %q enforces a fixed reasoning effort %q; got %q — omit the field or send %q",
					vm.Alias, fixed, effort, fixed),
			}
		}
		// Membership check only when metadata can prove the level:
		// ok-state intersections that exclude the fixed level mean the
		// configuration went stale -> 409 (not the client's fault, so not
		// retried either way). EVERY other state rejects too — including
		// missing_data: an unverifiable fixed effort must never stamp a
		// level the targets may not support (closeout §1). The stored
		// config is kept; the alias recovers automatically once the
		// intersection verifies the level again.
		if intersection.State != modelmeta.LevelStateOK ||
			fixed == "" || !modelmeta.HasLevel(intersection.Levels, fixed) {
			return nil, fixedEffortInvalidError(vm.Alias, fixed, intersection)
		}
		d.effort = fixed
		return d, nil

	default: // auto (and any future mode degrades to auto semantics)
		if conflict {
			return nil, reasoningConflictError()
		}
		if !present {
			return d, nil // upstream default; nothing stamped
		}
		switch intersection.State {
		case modelmeta.LevelStateOK:
			if modelmeta.HasLevel(intersection.Levels, effort) {
				// Canonical form of the client level (normalized +
				// ladder position) — identical to effort itself since
				// intersection members are already canonical.
				d.effort = effort
				return d, nil
			}
			return nil, &executor.StatusError{
				Code: "invalid_reasoning_effort", HTTPStatus: 400,
				Message: fmt.Sprintf("provider-hub: smart: reasoning effort %q is not supported by every target of alias %q; valid levels: %s",
					effort, vm.Alias, strings.Join(levelsCanonical(intersection.Levels), ", ")),
			}
		case modelmeta.LevelStateEmpty, modelmeta.LevelStateUnsupported:
			return nil, &executor.StatusError{
				Code: "invalid_reasoning_effort", HTTPStatus: 400,
				Message: fmt.Sprintf("provider-hub: smart: alias %q has no common reasoning level across its targets (%s); omit the reasoning effort or ask the operator to fix the target set",
					vm.Alias, intersection.Reason),
			}
		default:
			// missing_data / no_targets: the intersection cannot be
			// verified, so the client's observed effort is REJECTED —
			// never forwarded blind to targets that may not support it
			// (closeout §2). Absent effort still passes through above
			// (upstream default); only a level the client actually sent
			// is refused. Legacy mode is unaffected: it returns before
			// any of this.
			return nil, &executor.StatusError{
				Code: "invalid_reasoning_effort", HTTPStatus: 400,
				Message: fmt.Sprintf("provider-hub: smart: alias %q reasoning metadata is incomplete (%s); the reasoning effort cannot be verified — omit the reasoning_effort/reasoning.effort field or retry once metadata is available",
					vm.Alias, intersection.Reason),
			}
		}
	}
}

// metaFor returns the per-resolution metadata resolver factory.
// MetaForView (P03) wins: it binds ONE catalog generation per call so
// every target of one intersection sees the same snapshot. MetaFor is
// the legacy fallback — it re-reads live state per target, kept for
// the status path and tests. Nil means "no metadata" (missing data,
// never a guess).
func (r *Router) metaFor() func() func(config.RouteTarget) modelmeta.Meta {
	if r.opts.MetaForView != nil {
		return r.opts.MetaForView
	}
	if r.opts.MetaFor == nil {
		return nil
	}
	return func() func(config.RouteTarget) modelmeta.Meta { return r.opts.MetaFor }
}

// reasoningConflictError is the 400 for a request naming two different
// effort levels at once (reasoning_effort vs reasoning.effort).
func reasoningConflictError() *executor.StatusError {
	return &executor.StatusError{
		Code: "reasoning_effort_conflict", HTTPStatus: 400,
		Message: "provider-hub: smart: conflicting reasoning effort: reasoning_effort and reasoning.effort name different levels — send exactly one",
	}
}

// fixedEffortInvalidError is the 409 for a stored fixed_effort that the
// current target metadata can no longer honor (or can prove impossible):
// a configuration problem surfaced at request time, not a client error.
func fixedEffortInvalidError(alias, fixed string, res modelmeta.LevelResult) *executor.StatusError {
	return &executor.StatusError{
		Code: "fixed_effort_invalid", HTTPStatus: 409,
		Message: fmt.Sprintf("provider-hub: smart: alias %q fixed reasoning effort %q is no longer supported by every target (%s; common levels: %s) — update reasoning_mode/fixed_effort or the target set",
			alias, fixed, res.Reason, strings.Join(levelsCanonical(res.Levels), ", ")),
	}
}
