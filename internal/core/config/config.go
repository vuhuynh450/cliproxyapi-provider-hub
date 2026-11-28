// Package config parses and validates the plugin's config_yaml document
// (the YAML under plugins.configs.provider-hub).
package config

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
	"strconv"
	"time"
)

// Instance is one configured upstream provider.
type Instance struct {
	ID      string
	Adapter string
	BaseURL string
	Keys    []string
	// Models is the include-list: when non-empty it intersects the
	// discovered catalog (an empty discovery result then publishes
	// nothing). When empty the full discovered catalog is published.
	// It also serves as the bootstrap model list until the first
	// discovery completes.
	Models []string
	// Exclude removes upstream model names from the published list after
	// discovery (and after the config fallback). It does not affect the
	// credential-embedded models[] widening of runtime-dropped files.
	Exclude []string
	// RefreshInterval is the model-discovery poll period (clamped to
	// [RefreshIntervalMin, RefreshIntervalMax]).
	RefreshInterval time.Duration
	// AllowPrivateUpstream permits http schemes and non-public IPs in
	// base-url (SSRF guard bypass) for dev/on-prem upstreams. Default off:
	// base-url must be https and resolve to a public IP.
	AllowPrivateUpstream bool
	// Disabled retracts the instance's credentials and models without
	// removing its config. Set via the management overlay (or YAML); the
	// service re-saves its auth files with disabled:true so the host
	// unregisters them.
	Disabled bool
	// Plan is an optional Command Code plan pin (adapter-specific). Only
	// "go" (and its aliases) selects the legacy /alpha/generate transport
	// upfront; every other value — or none — starts on the Provider API,
	// where the plan-gate 403 fallback still applies. Ignored by other
	// adapters.
	Plan string
	// ZDR opts the instance into Command Code zero data retention
	// (adapter-specific): Provider API requests carry `x-cmd-zdr: 1`.
	// Ignored by other adapters.
	ZDR    bool
	KeySet map[string]struct{} // normalized keys, for status/dedup only
}

// Config is the validated plugin configuration.
type Config struct {
	Enabled   bool
	Priority  int
	Instances map[string]*Instance
	// Routing carries the smart-routing section (Phase-1 PoC):
	// virtual-model aliases with prioritized fallback targets.
	Routing Routing
	// Analytics carries the usage-analytics section (collection toggles,
	// retention and queue bounds; see analytics.go for defaults).
	Analytics Analytics
}

// IssueLevelInfo marks expected, informational notes the UI should not
// render as warnings. The zero Level value is a warning, so all existing
// constructors keep their current shape and the only named constant is
// "info".
const IssueLevelInfo = "info"

// Issue is a non-fatal validation problem surfaced via /status.
type Issue struct {
	Field   string `json:"field"`
	Message string `json:"message"`
	// Level is "warn" by default (omitted from JSON); set IssueLevelInfo
	// for expected behaviors that need no operator action.
	Level string `json:"level,omitempty"`
}

// raw mirrors the YAML document under plugins.configs.provider-hub.
// Accept both kebab-case (contract) and snake_case keys.
type rawConfig struct {
	Enabled   *bool                  `yaml:"enabled"`
	Priority  *int                   `yaml:"priority"`
	Instances map[string]rawInstance `yaml:"instances"`
	Routing   rawRouting             `yaml:"routing"`
	Analytics rawAnalytics           `yaml:"analytics"`
}

type rawInstance struct {
	Adapter string `yaml:"adapter"`
	// HubAdapter overrides `adapter` for this build only. It exists so a
	// shared POC config can keep `adapter: openai-chat` (the only value
	// the read-only POC plugin accepts) while the production build runs
	// the real adapter named by hub-adapter.
	HubAdapter      string   `yaml:"hub-adapter"`
	HubAdapterSnake string   `yaml:"hub_adapter"`
	BaseURL         string   `yaml:"base-url"`
	BaseURLSnake    string   `yaml:"base_url"`
	Keys            []string `yaml:"keys"`
	Models          []string `yaml:"models"`
	Exclude         []string `yaml:"exclude"`
	RefreshInterval string   `yaml:"refresh-interval"`
	RefreshSnake    string   `yaml:"refresh_interval"`
	// AllowPrivateUpstream disables the SSRF guard for this instance
	// (dev/on-prem http + private-IP upstreams such as the POC mocks).
	AllowPrivateUpstream      bool `yaml:"allow-private-upstream"`
	AllowPrivateUpstreamSnake bool `yaml:"allow_private_upstream"`
	// Disabled keeps the config but retracts credentials/models.
	Disabled bool `yaml:"disabled"`
	// Plan pins the Command Code transport selection (adapter-specific,
	// e.g. "go" selects the legacy gateway upfront).
	Plan string `yaml:"plan"`
	// ZDR opts the Command Code instance into zero data retention
	// (adapter-specific; sends x-cmd-zdr: 1 on Provider API requests).
	ZDR bool `yaml:"zdr"`
}

var knownTopLevelKeys = map[string]struct{}{
	"enabled": {}, "priority": {}, "instances": {}, "store": {}, "routing": {},
	"analytics": {},
}

// Adapter identifiers. AdapterOpenAICompat is the canonical generic
// OpenAI-compatible adapter; AdapterOpenAIChat is the legacy name kept as
// an alias so existing configs keep working.
const (
	AdapterOpenAICompat = "openai-compat"
	AdapterOpenAIChat   = "openai-chat"
	AdapterOllamaCloud  = "ollamacloud"
	// AdapterCommandCode is the native Command Code adapter (dual
	// Provider-API/legacy transport; see docs/COMMANDCODE_INTEGRATION_RESEARCH.md).
	AdapterCommandCode = "commandcode"
)

// Model-discovery poll bounds.
const (
	RefreshIntervalDefault = 5 * time.Minute
	RefreshIntervalMin     = 30 * time.Second
	RefreshIntervalMax     = time.Hour
)

// DefaultBaseURLs supplies the upstream base URL when an instance omits
// base-url. Only adapters with a canonical public endpoint are listed;
// the rest still require an explicit base-url. Kept here (not in the
// providers package) to avoid an import cycle.
var DefaultBaseURLs = map[string]string{
	AdapterOllamaCloud: "https://ollama.com",
	AdapterCommandCode: "https://api.commandcode.ai",
}

// NormalizeAdapter maps a configured adapter name to its canonical form
// and reports whether it is supported.
func NormalizeAdapter(name string) (string, bool) {
	switch name {
	case "", AdapterOpenAIChat, AdapterOpenAICompat:
		return AdapterOpenAICompat, true
	case AdapterOllamaCloud:
		return AdapterOllamaCloud, true
	case AdapterCommandCode:
		return AdapterCommandCode, true
	}
	return "", false
}

// ClampRefreshInterval brings v into [RefreshIntervalMin, RefreshIntervalMax].
// Non-positive input yields the default. The second return value reports
// whether clamping actually changed the value.
func ClampRefreshInterval(v time.Duration) (time.Duration, bool) {
	if v <= 0 {
		return RefreshIntervalDefault, false
	}
	switch {
	case v < RefreshIntervalMin:
		return RefreshIntervalMin, true
	case v > RefreshIntervalMax:
		return RefreshIntervalMax, true
	}
	return v, false
}

// ParseRefreshInterval decodes a refresh-interval value: a Go duration
// ("30s", "5m") or a bare number of seconds. Empty input yields the
// default.
func ParseRefreshInterval(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return RefreshIntervalDefault, nil
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d, nil
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(secs) * time.Second, nil
	}
	return 0, fmt.Errorf("invalid duration %q (use e.g. \"30s\", \"5m\" or seconds)", v)
}

// Parse decodes and validates the config_yaml document. A nil/empty or
// empty-mapping document yields an empty (but valid) config.
func Parse(data []byte) (Config, []Issue, error) {
	cfg := Config{Instances: map[string]*Instance{}, Analytics: defaultAnalytics()}
	var issues []Issue

	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return cfg, issues, nil
	}
	var r rawConfig
	if err := yaml.Unmarshal(data, &r); err != nil {
		return Config{}, nil, fmt.Errorf("invalid config YAML: %v", err)
	}
	if r.Enabled != nil {
		cfg.Enabled = *r.Enabled
	}
	if r.Priority != nil {
		cfg.Priority = *r.Priority
	}

	// Unknown top-level keys are reported but not fatal.
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err == nil && len(doc.Content) > 0 {
		root := doc.Content[0]
		if root.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(root.Content); i += 2 {
				key := root.Content[i].Value
				if _, ok := knownTopLevelKeys[key]; !ok {
					issues = append(issues, Issue{Field: key, Message: "unknown field (ignored)"})
				}
			}
		}
	}

	for id, ri := range r.Instances {
		instID := strings.TrimSpace(id)
		spec := specFromRaw(instID, ri)
		inst, iss, err := BuildInstance(spec, false)
		issues = append(issues, iss...)
		if err != nil {
			return Config{}, nil, fmt.Errorf("instances.%s: %v", id, err)
		}
		cfg.Instances[instID] = inst
	}

	// A present-but-empty instances map is fatal only when it was explicitly
	// provided (nil vs empty map distinction: yaml gives nil when absent).
	if r.Instances != nil && len(cfg.Instances) == 0 {
		return Config{}, nil, fmt.Errorf("instances: no valid instance configured")
	}

	routing, routingIssues, err := buildRouting(r.Routing, &cfg)
	if err != nil {
		return Config{}, nil, err
	}
	cfg.Routing = routing
	issues = append(issues, routingIssues...)

	analytics, analyticsIssues := buildAnalytics(r.Analytics)
	cfg.Analytics = analytics
	issues = append(issues, analyticsIssues...)

	return cfg, issues, nil
}

// Spec is the transport-neutral instance declaration. config.Parse builds
// one from rawInstance (YAML); the management surface builds one from the
// JSON request body — both funnel into BuildInstance.
type Spec struct {
	ID                   string
	Adapter              string
	BaseURL              string
	Keys                 []string
	Models               []string
	Exclude              []string
	RefreshInterval      string // "30s", "5m" or seconds
	AllowPrivateUpstream bool
	Disabled             bool
	// Plan and ZDR are adapter-specific knobs (Command Code); see the
	// Instance field docs.
	Plan string
	ZDR  bool
}

func specFromRaw(id string, ri rawInstance) Spec {
	// hub-adapter (or hub_adapter) wins over adapter when present.
	adapter := strings.TrimSpace(ri.HubAdapter)
	if adapter == "" {
		adapter = strings.TrimSpace(ri.HubAdapterSnake)
	}
	if adapter == "" {
		adapter = strings.TrimSpace(ri.Adapter)
	}
	base := ri.BaseURL
	if base == "" {
		base = ri.BaseURLSnake
	}
	refresh := ri.RefreshInterval
	if refresh == "" {
		refresh = ri.RefreshSnake
	}
	return Spec{
		ID:                   id,
		Adapter:              adapter,
		BaseURL:              base,
		Keys:                 ri.Keys,
		Models:               ri.Models,
		Exclude:              ri.Exclude,
		RefreshInterval:      refresh,
		AllowPrivateUpstream: ri.AllowPrivateUpstream || ri.AllowPrivateUpstreamSnake,
		Disabled:             ri.Disabled,
		Plan:                 strings.TrimSpace(ri.Plan),
		ZDR:                  ri.ZDR,
	}
}

// BuildInstance validates one instance spec. With strict=false (config
// parse) the SSRF DNS check is best-effort: private results and resolution
// failures are reported as issues instead of failing — the local
// administrator may point at internal hostnames that resolve differently
// inside the host's network. With strict=true (management/UI path) any
// non-public result or DNS failure rejects the instance: remote callers
// must not probe internal addresses through us.
func BuildInstance(spec Spec, strict bool) (*Instance, []Issue, error) {
	var issues []Issue
	instID := strings.TrimSpace(spec.ID)
	if err := validateInstanceID(instID); err != nil {
		return nil, nil, fmt.Errorf("invalid id: %v", err)
	}
	adapterName := strings.TrimSpace(spec.Adapter)
	adapter, ok := NormalizeAdapter(adapterName)
	if !ok {
		return nil, nil, fmt.Errorf("adapter: unsupported adapter %q", adapterName)
	}
	var baseURL string
	if strings.TrimSpace(spec.BaseURL) == "" {
		// Adapters with a canonical public endpoint may omit base-url.
		baseURL = DefaultBaseURLs[adapter]
		if baseURL == "" {
			return nil, nil, fmt.Errorf("base-url: must not be empty (adapter %q has no default)", adapter)
		}
	} else {
		var err error
		baseURL, err = NormalizeBaseURL(spec.BaseURL)
		if err != nil {
			return nil, nil, fmt.Errorf("base-url: %v", err)
		}
	}
	allowPrivate := spec.AllowPrivateUpstream
	if iss, err := ValidateUpstreamURL(baseURL, allowPrivate, strict); err != nil {
		return nil, nil, fmt.Errorf("base-url: %v", err)
	} else {
		for _, i := range iss {
			i.Field = "instances." + instID + ".base-url"
			issues = append(issues, i)
		}
	}
	interval, err := ParseRefreshInterval(spec.RefreshInterval)
	if err != nil {
		return nil, nil, fmt.Errorf("refresh-interval: %v", err)
	}
	if clamped, clampedOK := ClampRefreshInterval(interval); clampedOK {
		issues = append(issues, Issue{
			Field:   "instances." + instID + ".refresh-interval",
			Message: fmt.Sprintf("value %s outside [%s, %s]; clamped to %s", interval, RefreshIntervalMin, RefreshIntervalMax, clamped),
			Level:   IssueLevelInfo,
		})
		interval = clamped
	}
	inst := &Instance{
		ID:                   instID,
		Adapter:              adapter,
		BaseURL:              baseURL,
		KeySet:               map[string]struct{}{},
		RefreshInterval:      interval,
		AllowPrivateUpstream: allowPrivate,
		Disabled:             spec.Disabled,
		Plan:                 spec.Plan,
		ZDR:                  spec.ZDR,
	}
	for _, k := range spec.Keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if len(k) > 4096 || strings.ContainsAny(k, "\r\n") {
			return nil, nil, fmt.Errorf("keys: key must be a single line of at most 4096 chars")
		}
		if _, dup := inst.KeySet[k]; dup {
			continue
		}
		inst.KeySet[k] = struct{}{}
		inst.Keys = append(inst.Keys, k)
	}
	for _, m := range spec.Models {
		m = strings.TrimSpace(m)
		if m == "" || strings.ContainsAny(m, "\r\n\t ") || strings.Contains(m, "/") {
			return nil, nil, fmt.Errorf("models: invalid upstream model name %q", m)
		}
		inst.Models = append(inst.Models, m)
	}
	for _, m := range spec.Exclude {
		m = strings.TrimSpace(m)
		if m == "" || strings.ContainsAny(m, "\r\n\t ") || strings.Contains(m, "/") {
			return nil, nil, fmt.Errorf("exclude: invalid upstream model name %q", m)
		}
		inst.Exclude = append(inst.Exclude, m)
	}
	if len(inst.Keys) == 0 {
		issues = append(issues, Issue{Field: "instances." + instID + ".keys", Message: "no keys configured; instance cannot serve requests"})
	}
	if len(inst.Models) == 0 {
		issues = append(issues, Issue{
			Field:   "instances." + instID + ".models",
			Message: "no models configured; instance publishes the adapter's discovered catalog",
			Level:   IssueLevelInfo,
		})
	}
	return inst, issues, nil
}

func validateInstanceID(id string) error {
	if id == "" {
		return fmt.Errorf("must not be empty")
	}
	if len(id) > 128 {
		return fmt.Errorf("must be at most 128 characters")
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.':
		default:
			return fmt.Errorf("may only contain letters, digits, '-', '_' and '.'")
		}
	}
	// An all-punctuation id ("..", "._-") would produce path-unsafe or
	// colliding auth file names (auth.FileName sanitizes to the same
	// charset); require at least one alphanumeric character.
	if strings.Trim(id, "._-") == "" {
		return fmt.Errorf("must contain at least one letter or digit")
	}
	return nil
}

// NormalizeBaseURL validates a user-supplied upstream base URL and strips a
// trailing slash. http is allowed for local upstreams (POC mocks).
func NormalizeBaseURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("must not be empty")
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	u, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("scheme must be http or https")
	}
	if u.Host == "" {
		return "", fmt.Errorf("host is required")
	}
	if u.User != nil {
		return "", fmt.Errorf("credentials in the URL are not allowed; put keys in 'keys'")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("query strings and fragments are not allowed")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid port %q", p)
		}
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// ssrfResolver is replaceable in tests.
var ssrfResolver = func(ctx context.Context, host string) ([]net.IP, error) {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	return ips, err
}

// ValidateUpstreamURL applies the SSRF policy to an already-normalized
// base URL.
//
//   - allowPrivate=false (default): https only, and the host must be a
//     public IP — literal or resolved. http, loopback/private/link-local/
//     CGNAT/unspecified/multicast/benchmark ranges are rejected.
//   - allowPrivate=true: http + any address family allowed (dev and
//     on-prem upstreams; POC mocks live on 127.0.0.1).
//   - strict=false (config parse): DNS lookup is best-effort — resolution
//     failures and privately-resolving hostnames become issues, because
//     the local admin may legitimately point at internal names.
//   - strict=true (management path): DNS failure or a privately-resolving
//     host is fatal — remote callers must not use the plugin as a probe.
//
// Limitation: DNS is resolved at validation time only. A hostname whose
// answers change later (rebinding) is not re-checked; the request path
// connects via the host's transport, which resolves again — this is a
// best-effort guard, not a sandbox.
func ValidateUpstreamURL(baseURL string, allowPrivate, strict bool) ([]Issue, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("scheme must be http or https")
	}
	if u.User != nil {
		return nil, fmt.Errorf("credentials in the URL are not allowed")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("invalid port %q", p)
		}
	}
	if allowPrivate {
		// Structural checks above still apply; http schemes and private
		// address families are explicitly permitted (dev/on-prem).
		return nil, nil
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("scheme must be https (set allow-private-upstream for http/dev upstreams)")
	}
	// A trailing dot marks a FQDN to resolvers but turns net.ParseIP's
	// literal check off — strip it so "169.254.169.254." is still
	// classified as the literal it is.
	host := strings.TrimRight(u.Hostname(), ".")
	if host == "" {
		return nil, fmt.Errorf("host is required")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return nil, fmt.Errorf("host %s is a non-public IP (set allow-private-upstream for private upstreams)", host)
		}
		return nil, nil
	}
	// Non-canonical IPv4 literal forms (decimal 2130706433, hex
	// 0x7f000001, octal 0177.0.0.1, short 127.1) do not parse via
	// net.ParseIP, but libc-style resolvers (inet_aton) still convert
	// them to addresses — classify them as literals so a private
	// address can never slip past the DNS check in disguise.
	if ip := parseIPv4Loose(host); ip != nil {
		if !isPublicIP(ip) {
			return nil, fmt.Errorf("host %s is a non-public IP literal (set allow-private-upstream for private upstreams)", host)
		}
		return nil, nil
	}
	// All-numeric/-hex garbage that is neither a valid literal nor a
	// plausible hostname (e.g. "999.1", "0xzz") is refused outright:
	// some resolvers treat borderline forms as addresses, others as
	// names — failing closed avoids a resolver-dependent outcome.
	if looksNumericHost(host) {
		return nil, fmt.Errorf("host %q is not a valid hostname or public IP literal", host)
	}
	// Hostname: resolve and check every answer.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	ips, err := ssrfResolver(ctx, host)
	cancel()
	if err != nil || len(ips) == 0 {
		msg := fmt.Sprintf("cannot resolve %q", host)
		if err != nil {
			msg = fmt.Sprintf("cannot resolve %q: %v", host, err)
		}
		if strict {
			return nil, fmt.Errorf("%s (set allow-private-upstream for private upstreams)", msg)
		}
		return []Issue{{Message: msg + "; SSRF check deferred (set allow-private-upstream for private upstreams)"}}, nil
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			msg := fmt.Sprintf("host %q resolves to non-public IP %s (set allow-private-upstream for private upstreams)", host, ip)
			if strict {
				return nil, fmt.Errorf("%s", msg)
			}
			return []Issue{{Message: msg}}, nil
		}
	}
	return nil, nil
}

// parseIPv4Loose parses IPv4 literal forms that net.ParseIP rejects but
// inet_aton-style resolvers accept: fewer-than-4 parts (the last part
// fills the remaining bytes), and hex (0x) / octal (leading 0) / decimal
// per part. Returns nil when the string is not such a literal — it is
// then either a canonical literal (handled by net.ParseIP) or a hostname.
func parseIPv4Loose(host string) net.IP {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return nil
	}
	nums := make([]uint64, len(parts))
	for i, p := range parts {
		if p == "" {
			return nil
		}
		base := 10
		s := p
		if len(s) > 2 && (s[:2] == "0x" || s[:2] == "0X") {
			base, s = 16, s[2:]
		} else if len(s) > 1 && s[0] == '0' {
			base = 8
		}
		v, err := strconv.ParseUint(s, base, 32)
		if err != nil {
			return nil
		}
		nums[i] = v
	}
	switch len(nums) {
	case 1:
		if nums[0] > 0xffffffff {
			return nil
		}
		return net.IPv4(byte(nums[0]>>24), byte(nums[0]>>16), byte(nums[0]>>8), byte(nums[0]))
	case 2:
		if nums[0] > 0xff || nums[1] > 0xffffff {
			return nil
		}
		return net.IPv4(byte(nums[0]), byte(nums[1]>>16), byte(nums[1]>>8), byte(nums[1]))
	case 3:
		if nums[0] > 0xff || nums[1] > 0xff || nums[2] > 0xffff {
			return nil
		}
		return net.IPv4(byte(nums[0]), byte(nums[1]), byte(nums[2]>>8), byte(nums[2]))
	default:
		for _, n := range nums {
			if n > 0xff {
				return nil
			}
		}
		return net.IPv4(byte(nums[0]), byte(nums[1]), byte(nums[2]), byte(nums[3]))
	}
}

// looksNumericHost reports whether host consists solely of characters
// used by IPv4 literal notations (digits, hex letters, 'x', dots) and
// contains at least one digit. Such strings are ambiguous: a resolver
// may treat them as addresses (inet_aton quirks) even when they are not
// valid literals — the guard refuses them instead of asking DNS.
func looksNumericHost(host string) bool {
	if strings.HasPrefix(host, "0x") || strings.HasPrefix(host, "0X") {
		// Any 0x-prefixed host claims hex-literal intent: invalid hex is
		// refused outright rather than resolved as a name.
		return true
	}
	digit := false
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c == 'x' || c == 'X' || c == '.':
		case c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return digit
}

// isPublicIP reports whether ip is a globally-routable unicast address.
// Rejected: unspecified, loopback, RFC1918, link-local (incl. 169.254/16
// metadata endpoints), CGNAT 100.64/10, benchmarking 198.18/15, multicast,
// and the unspecified/reserved v6 ranges covered by the same checks.
func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	if ip.IsPrivate() { // RFC1918 v4 + ULA fc00::/7
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // "this host" 0.0.0.0/8
			return false
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // CGNAT 100.64.0.0/10
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // IETF assignments 192.0.0.0/24
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // benchmarking 198.18.0.0/15
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 2: // TEST-NET-1 docs
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100: // TEST-NET-2 docs
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113: // TEST-NET-3 docs
			return false
		case v4[0] >= 240: // reserved 240.0.0.0/4
			return false
		}
		return true
	}
	if len(ip) != net.IPv6len || ip[0]&0xe0 != 0x20 {
		// IPv6: only global unicast (2000::/3) counts as public — this
		// rejects site-local, NAT64 and other special ranges.
		return false
	}
	// Inside 2000::/3, exclude special-purpose and transition prefixes:
	//   2001::/23  — Teredo (2001::/32), benchmarking (2001:2::/48),
	//                ORCHIDv2, documentation 2001:10::/28; none is
	//                ordinary global unicast, and Teredo embeds an IPv4
	//                address that may be non-public.
	//   2001:db8::/32 — documentation range.
	//   2002::/16  — 6to4, embeds an IPv4 address that may be non-public.
	if ip[0] == 0x20 && ip[1] == 0x01 && ip[2]&0xfe == 0x00 {
		return false
	}
	if ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	if ip[0] == 0x20 && ip[1] == 0x02 {
		return false
	}
	return true
}
