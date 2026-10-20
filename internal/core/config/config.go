// Package config parses and validates the plugin's config_yaml document
// (the YAML under plugins.configs.provider-hub).
package config

import (
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// Instance is one configured upstream provider.
type Instance struct {
	ID      string
	Adapter string
	BaseURL string
	Keys    []string
	Models  []string
	KeySet  map[string]struct{} // normalized keys, for status/dedup only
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
	Adapter      string   `yaml:"adapter"`
	BaseURL      string   `yaml:"base-url"`
	BaseURLSnake string   `yaml:"base_url"`
	Keys         []string `yaml:"keys"`
	Models       []string `yaml:"models"`
}

var knownTopLevelKeys = map[string]struct{}{
	"enabled": {}, "priority": {}, "instances": {}, "store": {},
}

// AdapterOpenAIChat is the only upstream adapter implemented so far.
const AdapterOpenAIChat = "openai-chat"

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
		adapter := strings.TrimSpace(ri.Adapter)
		if adapter == "" {
			adapter = AdapterOpenAIChat
		}
		if adapter != AdapterOpenAIChat {
			return Config{}, nil, fmt.Errorf("instances.%s.adapter: unsupported adapter %q (only %q is implemented)", instID, adapter, AdapterOpenAIChat)
		}
		base := ri.BaseURL
		if base == "" {
			base = ri.BaseURLSnake
		}
		baseURL, err := NormalizeBaseURL(base)
		if err != nil {
			return Config{}, nil, fmt.Errorf("instances.%s.base-url: %v", instID, err)
		}
		inst := &Instance{
			ID:      instID,
			Adapter: adapter,
			BaseURL: baseURL,
			KeySet:  map[string]struct{}{},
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
		if len(inst.Keys) == 0 {
			issues = append(issues, Issue{Field: "instances." + instID + ".keys", Message: "no keys configured; instance cannot serve requests"})
		}
		if len(inst.Models) == 0 {
			issues = append(issues, Issue{Field: "instances." + instID + ".models", Message: "no models configured; instance publishes nothing"})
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
