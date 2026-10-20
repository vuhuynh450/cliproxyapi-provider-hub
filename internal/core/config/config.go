// Package config parses and validates the plugin's config_yaml document
// (the YAML under plugins.configs.provider-hub).
package config

import (
	"fmt"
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
	KeySet          map[string]struct{} // normalized keys, for status/dedup only
}

// Config is the validated plugin configuration.
type Config struct {
	Enabled   bool
	Priority  int
	Instances map[string]*Instance
}

// Issue is a non-fatal validation problem surfaced via /status.
type Issue struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// raw mirrors the YAML document under plugins.configs.provider-hub.
// Accept both kebab-case (contract) and snake_case keys.
type rawConfig struct {
	Enabled   *bool                  `yaml:"enabled"`
	Priority  *int                   `yaml:"priority"`
	Instances map[string]rawInstance `yaml:"instances"`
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
}

var knownTopLevelKeys = map[string]struct{}{
	"enabled": {}, "priority": {}, "instances": {}, "store": {},
}

// Adapter identifiers. AdapterOpenAICompat is the canonical generic
// OpenAI-compatible adapter; AdapterOpenAIChat is the legacy name kept as
// an alias so existing configs keep working.
const (
	AdapterOpenAICompat = "openai-compat"
	AdapterOpenAIChat   = "openai-chat"
	AdapterOllamaCloud  = "ollamacloud"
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
}

// NormalizeAdapter maps a configured adapter name to its canonical form
// and reports whether it is supported.
func NormalizeAdapter(name string) (string, bool) {
	switch name {
	case "", AdapterOpenAIChat, AdapterOpenAICompat:
		return AdapterOpenAICompat, true
	case AdapterOllamaCloud:
		return AdapterOllamaCloud, true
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
	cfg := Config{Instances: map[string]*Instance{}}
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
		if err := validateInstanceID(instID); err != nil {
			return Config{}, nil, fmt.Errorf("instances.%s: invalid id: %v", id, err)
		}
		// hub-adapter (or hub_adapter) wins over adapter when present.
		adapterName := strings.TrimSpace(ri.HubAdapter)
		if adapterName == "" {
			adapterName = strings.TrimSpace(ri.HubAdapterSnake)
		}
		if adapterName == "" {
			adapterName = strings.TrimSpace(ri.Adapter)
		}
		adapter, ok := NormalizeAdapter(adapterName)
		if !ok {
			return Config{}, nil, fmt.Errorf("instances.%s.adapter: unsupported adapter %q", instID, adapterName)
		}
		base := ri.BaseURL
		if base == "" {
			base = ri.BaseURLSnake
		}
		var baseURL string
		if strings.TrimSpace(base) == "" {
			// Adapters with a canonical public endpoint may omit base-url.
			baseURL = DefaultBaseURLs[adapter]
			if baseURL == "" {
				return Config{}, nil, fmt.Errorf("instances.%s.base-url: must not be empty (adapter %q has no default)", instID, adapter)
			}
		} else {
			var err error
			baseURL, err = NormalizeBaseURL(base)
			if err != nil {
				return Config{}, nil, fmt.Errorf("instances.%s.base-url: %v", instID, err)
			}
		}
		refresh := ri.RefreshInterval
		if refresh == "" {
			refresh = ri.RefreshSnake
		}
		interval, err := ParseRefreshInterval(refresh)
		if err != nil {
			return Config{}, nil, fmt.Errorf("instances.%s.refresh-interval: %v", instID, err)
		}
		if clamped, clampedOK := ClampRefreshInterval(interval); clampedOK {
			issues = append(issues, Issue{
				Field:   "instances." + instID + ".refresh-interval",
				Message: fmt.Sprintf("value %s outside [%s, %s]; clamped to %s", interval, RefreshIntervalMin, RefreshIntervalMax, clamped),
			})
			interval = clamped
		}
		inst := &Instance{
			ID:              instID,
			Adapter:         adapter,
			BaseURL:         baseURL,
			KeySet:          map[string]struct{}{},
			RefreshInterval: interval,
		}
		for _, k := range ri.Keys {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			if len(k) > 4096 || strings.ContainsAny(k, "\r\n") {
				return Config{}, nil, fmt.Errorf("instances.%s.keys: key must be a single line of at most 4096 chars", instID)
			}
			if _, dup := inst.KeySet[k]; dup {
				continue
			}
			inst.KeySet[k] = struct{}{}
			inst.Keys = append(inst.Keys, k)
		}
		for _, m := range ri.Models {
			m = strings.TrimSpace(m)
			if m == "" || strings.ContainsAny(m, "\r\n\t ") || strings.Contains(m, "/") {
				return Config{}, nil, fmt.Errorf("instances.%s.models: invalid upstream model name %q", instID, m)
			}
			inst.Models = append(inst.Models, m)
		}
		for _, m := range ri.Exclude {
			m = strings.TrimSpace(m)
			if m == "" || strings.ContainsAny(m, "\r\n\t ") || strings.Contains(m, "/") {
				return Config{}, nil, fmt.Errorf("instances.%s.exclude: invalid upstream model name %q", instID, m)
			}
			inst.Exclude = append(inst.Exclude, m)
		}
		if len(inst.Keys) == 0 {
			issues = append(issues, Issue{Field: "instances." + instID + ".keys", Message: "no keys configured; instance cannot serve requests"})
		}
		if len(inst.Models) == 0 {
			issues = append(issues, Issue{Field: "instances." + instID + ".models", Message: "no models configured; instance publishes the adapter's discovered catalog"})
		}
		cfg.Instances[instID] = inst
	}

	// A present-but-empty instances map is fatal only when it was explicitly
	// provided (nil vs empty map distinction: yaml gives nil when absent).
	if r.Instances != nil && len(cfg.Instances) == 0 {
		return Config{}, nil, fmt.Errorf("instances: no valid instance configured")
	}

	return cfg, issues, nil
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
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}
