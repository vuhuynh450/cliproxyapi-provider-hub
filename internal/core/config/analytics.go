package config

import "fmt"

// Analytics configures the usage-analytics collector (the "Sử dụng token"
// tab). Collection is local-only: token counters + model identifiers +
// timing, persisted under the host auth-dir unless DBPath overrides it.
type Analytics struct {
	// Enabled gates the whole feature (default true).
	Enabled bool
	// RetentionDays bounds detailed rows; clamped to
	// [MinAnalyticsRetentionDays, MaxAnalyticsRetentionDays].
	RetentionDays int
	// QueueSize bounds the async writer's pending records; clamped to
	// [MinAnalyticsQueueSize, MaxAnalyticsQueueSize].
	QueueSize int
	// DBPath is an optional absolute DB override; empty means
	// <auth-dir>/provider-hub.usage.db.
	DBPath string
}

// Analytics bounds and defaults (config.Parse applies them; an absent
// analytics: section yields defaultAnalytics()).
const (
	DefaultAnalyticsEnabled       = true
	DefaultAnalyticsRetentionDays = 90
	DefaultAnalyticsQueueSize     = 8192
	MinAnalyticsRetentionDays     = 1
	MaxAnalyticsRetentionDays     = 3650
	MinAnalyticsQueueSize         = 1024
	MaxAnalyticsQueueSize         = 65536
)

// rawAnalytics mirrors the YAML `analytics:` section; kebab-case and
// snake_case keys are both accepted like the rest of the config surface.
// Pointer ints distinguish "absent" (default) from "explicit value"
// (clamped, so 0 is clamped not defaulted).
type rawAnalytics struct {
	Enabled            *bool  `yaml:"enabled"`
	RetentionDays      *int   `yaml:"retention-days"`
	RetentionDaysSnake *int   `yaml:"retention_days"`
	QueueSize          *int   `yaml:"queue-size"`
	QueueSizeSnake     *int   `yaml:"queue_size"`
	DBPath             string `yaml:"db-path"`
	DBPathSnake        string `yaml:"db_path"`
}

// defaultAnalytics returns the config used when no analytics: section is
// present (collection on, DB beside the auth files).
func defaultAnalytics() Analytics {
	return Analytics{
		Enabled:       DefaultAnalyticsEnabled,
		RetentionDays: DefaultAnalyticsRetentionDays,
		QueueSize:     DefaultAnalyticsQueueSize,
	}
}

// buildAnalytics folds the raw section into Analytics, clamping out-of-
// range knobs and reporting each clamp as an info-level issue.
func buildAnalytics(r rawAnalytics) (Analytics, []Issue) {
	out := defaultAnalytics()
	var issues []Issue
	if r.Enabled != nil {
		out.Enabled = *r.Enabled
	}
	retention := firstInt(r.RetentionDays, r.RetentionDaysSnake)
	if retention != nil {
		out.RetentionDays = clampAnalyticsInt("analytics.retention-days", *retention,
			MinAnalyticsRetentionDays, MaxAnalyticsRetentionDays, &issues)
	}
	queue := firstInt(r.QueueSize, r.QueueSizeSnake)
	if queue != nil {
		out.QueueSize = clampAnalyticsInt("analytics.queue-size", *queue,
			MinAnalyticsQueueSize, MaxAnalyticsQueueSize, &issues)
	}
	out.DBPath = r.DBPath
	if out.DBPath == "" {
		out.DBPath = r.DBPathSnake
	}
	return out, issues
}

// firstInt returns the kebab-case value when set, else the snake one —
// kebab wins on the same key like every other raw-fold in the package.
func firstInt(a, b *int) *int {
	if a != nil {
		return a
	}
	return b
}

// clampAnalyticsInt bounds v into [min, max] and appends an info-level
// issue when clamping actually changed the value (ClampRefreshInterval
// pattern).
func clampAnalyticsInt(field string, v, min, max int, issues *[]Issue) int {
	clamped := v
	switch {
	case clamped < min:
		clamped = min
	case clamped > max:
		clamped = max
	}
	if clamped != v {
		*issues = append(*issues, Issue{
			Field:   field,
			Message: fmt.Sprintf("value %d outside [%d, %d]; clamped to %d", v, min, max, clamped),
			Level:   IssueLevelInfo,
		})
	}
	return clamped
}
