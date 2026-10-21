// Command Code plan/version gate reading + credential redaction — ports of
// the reference redact.ts. readGate classifies a 403 body once: the version
// gate (a minVersion field or "out of date" wording — fatal, never a flip)
// is checked before the plan gate (upgrade_required / "doesn't include API
// access" — flips the session to the legacy transport), because the two
// gates collide on the same code.
package providers

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	ccBearerPattern  = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
	ccCredentialPat  = regexp.MustCompile(`(?i)\b(?:api[-_ ]?key|apikey|access[-_ ]?token|refresh[-_ ]?token|token|secret|password|authorization)\s*[=:]\s*[^\s,;)]+`)
	ccUserTokenPat   = regexp.MustCompile(`(?i)\b(?:user|cc)_[A-Za-z0-9_-]{8,}\b`)
	ccQuerySecretPat = regexp.MustCompile(`(?i)([?&](?:api[-_ ]?key|apikey|access_token|refresh_token|token|secret|password)=)[^&#\s]+`)
	ccStandalonePat  = regexp.MustCompile(`\b(?:sk|rk|ghp|github_pat|xox[baprs])[-_A-Za-z0-9]{16,}\b|\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\b`)
)

// ccRedactText strips credential-shaped material from any string that may
// reach an error, log line or stream part (reference
// redactCommandCodeErrorText). Upstream bodies may echo credentials; the
// key itself is never included in messages we build either way.
func ccRedactText(value string) string {
	value = ccBearerPattern.ReplaceAllString(value, "Bearer [redacted]")
	value = ccCredentialPat.ReplaceAllStringFunc(value, func(m string) string {
		i := strings.IndexAny(m, "=:")
		if i < 0 {
			return "[redacted]"
		}
		return m[:i+1] + "[redacted]"
	})
	value = ccUserTokenPat.ReplaceAllString(value, "[redacted]")
	value = ccQuerySecretPat.ReplaceAllString(value, "${1}[redacted]")
	value = ccStandalonePat.ReplaceAllString(value, "[redacted]")
	return value
}

// The plan gate's own words: the documented upgrade_required code, or the
// plan phrasing the live /provider/v1/messages 403 carries when the code is
// absent (reference issue #175).
var ccPlanUpgradePattern = regexp.MustCompile(`(?i)upgrade_required|upgrade to (?:goat|provider)|without api access|doesn['’]t include api access`)

// The version gate's markers: a body naming a minimum accepted client
// version (minVersion) or saying the client is out of date.
var ccVersionGatePattern = regexp.MustCompile(`(?i)\bminversion\b|out[-\s]of[-\s]date`)

// ccGateReading is one reading of a 403 body: which gate produced it and
// what it named. The reading is exclusive — a body is one gate or the
// other, never both.
type ccGateReading struct {
	VersionGate    bool
	MinimumVersion string
	PlanGate       bool
}

// ccReadGate classifies a response body; any status other than 403 is
// neither gate.
func ccReadGate(status int, body []byte) ccGateReading {
	if status != 403 {
		return ccGateReading{}
	}
	var candidates []string
	versionGate := false
	minVersion := ""

	pushStrings := func(rec map[string]any) {
		for _, key := range []string{"code", "type", "message"} {
			if s, ok := rec[key].(string); ok {
				candidates = append(candidates, s)
			}
		}
	}
	readMinVersion := func(rec map[string]any) {
		switch v := rec["minVersion"].(type) {
		case string:
			versionGate = true
			if minVersion == "" {
				minVersion = v
			}
		case float64:
			versionGate = true
			if minVersion == "" {
				minVersion = strconv.FormatFloat(v, 'f', -1, 64)
			}
		}
	}

	text := strings.TrimSpace(string(body))
	if text != "" {
		candidates = append(candidates, text)
	}
	var doc map[string]any
	if json.Unmarshal(body, &doc) == nil && doc != nil {
		if inner, ok := doc["error"].(map[string]any); ok {
			pushStrings(inner)
			readMinVersion(inner)
		}
		pushStrings(doc)
		readMinVersion(doc)
	}
	// The version-gate guard: wording that asks for a client update is a
	// version gate even when it borrows the plan gate's code.
	for _, c := range candidates {
		if ccVersionGatePattern.MatchString(c) {
			versionGate = true
			break
		}
	}
	plan := false
	if !versionGate {
		for _, c := range candidates {
			if ccPlanUpgradePattern.MatchString(c) {
				plan = true
				break
			}
		}
	}
	return ccGateReading{VersionGate: versionGate, MinimumVersion: minVersion, PlanGate: plan}
}

// ccErrorMessage extracts a human-readable message from an upstream error
// payload (reference commandCodeErrorMessage): nested error/message/code/
// detail fields plus a status suffix, all redacted.
func ccErrorMessage(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case map[string]any:
		var parts []string
		seen := map[string]bool{}
		for _, key := range []string{"message", "errorMessage", "error", "detail", "details", "code", "type", "reason"} {
			if part := ccErrorMessage(v[key]); part != "" && !seen[part] {
				seen[part] = true
				parts = append(parts, part)
			}
		}
		for _, key := range []string{"status", "statusCode", "httpStatus"} {
			switch s := v[key].(type) {
			case string:
				p := "status: " + s
				if !seen[p] {
					seen[p] = true
					parts = append(parts, p)
				}
			case float64:
				p := fmt.Sprintf("status: %s", strconv.FormatFloat(s, 'f', -1, 64))
				if !seen[p] {
					seen[p] = true
					parts = append(parts, p)
				}
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return ccRedactText(strings.Join(parts, ": "))
	}
	return ""
}
