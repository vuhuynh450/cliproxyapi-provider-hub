package config

import (
	"strings"
	"testing"
)

// issueByField finds the first issue on a field.
func issueByField(issues []Issue, field string) *Issue {
	for i := range issues {
		if issues[i].Field == field {
			return &issues[i]
		}
	}
	return nil
}

func TestAnalyticsDefaults(t *testing.T) {
	// Empty/absent documents collect with the defaults.
	for _, doc := range []string{"", "  \n", "enabled: true\n"} {
		cfg, _, err := Parse([]byte(doc))
		if err != nil {
			t.Fatalf("Parse(%q): %v", doc, err)
		}
		a := cfg.Analytics
		if !a.Enabled || a.RetentionDays != DefaultAnalyticsRetentionDays ||
			a.QueueSize != DefaultAnalyticsQueueSize || a.DBPath != "" {
			t.Fatalf("Parse(%q): analytics = %+v", doc, a)
		}
	}
}

func TestAnalyticsBackwardCompat(t *testing.T) {
	// A pre-analytics config must parse unchanged and default-on.
	doc := `instances:
  a:
    base-url: "https://x"
    keys: ["k"]
`
	cfg, issues, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if iss := issueByField(issues, "analytics"); iss != nil {
		t.Fatalf("analytics must not be an unknown field: %+v", issues)
	}
	if !cfg.Analytics.Enabled || cfg.Analytics.RetentionDays != 90 || cfg.Analytics.QueueSize != 8192 {
		t.Fatalf("legacy config analytics = %+v", cfg.Analytics)
	}
}

func TestAnalyticsKebabAndSnake(t *testing.T) {
	check := func(t *testing.T, doc string) {
		cfg, _, err := Parse([]byte(doc))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		a := cfg.Analytics
		if a.Enabled || a.RetentionDays != 30 || a.QueueSize != 2048 || a.DBPath != "/tmp/u.db" {
			t.Fatalf("analytics = %+v", a)
		}
	}
	t.Run("kebab", func(t *testing.T) {
		check(t, `analytics:
  enabled: false
  retention-days: 30
  queue-size: 2048
  db-path: "/tmp/u.db"
`)
	})
	t.Run("snake", func(t *testing.T) {
		check(t, `analytics:
  enabled: false
  retention_days: 30
  queue_size: 2048
  db_path: "/tmp/u.db"
`)
	})
	t.Run("kebab wins", func(t *testing.T) {
		cfg, _, err := Parse([]byte(`analytics:
  retention-days: 30
  retention_days: 45
`))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if cfg.Analytics.RetentionDays != 30 {
			t.Fatalf("kebab must win over snake: %+v", cfg.Analytics)
		}
	})
}

func TestAnalyticsClamp(t *testing.T) {
	cases := []struct {
		name       string
		doc        string
		want       Analytics
		clampField string
	}{
		{"retention low", "analytics:\n  retention-days: 0\n", Analytics{Enabled: true, RetentionDays: 1, QueueSize: 8192}, "analytics.retention-days"},
		{"retention high", "analytics:\n  retention-days: 99999\n", Analytics{Enabled: true, RetentionDays: 3650, QueueSize: 8192}, "analytics.retention-days"},
		{"queue low", "analytics:\n  queue-size: 10\n", Analytics{Enabled: true, RetentionDays: 90, QueueSize: 1024}, "analytics.queue-size"},
		{"queue high", "analytics:\n  queue-size: 1000000\n", Analytics{Enabled: true, RetentionDays: 90, QueueSize: 65536}, "analytics.queue-size"},
	}
	for _, tc := range cases {
		cfg, issues, err := Parse([]byte(tc.doc))
		if err != nil {
			t.Fatalf("%s: Parse: %v", tc.name, err)
		}
		if cfg.Analytics != tc.want {
			t.Fatalf("%s: analytics = %+v, want %+v", tc.name, cfg.Analytics, tc.want)
		}
		iss := issueByField(issues, tc.clampField)
		if iss == nil || iss.Level != IssueLevelInfo || !strings.Contains(iss.Message, "clamped") {
			t.Fatalf("%s: want info clamp issue on %s: %+v", tc.name, tc.clampField, issues)
		}
	}
}

func TestAnalyticsEnabledFalse(t *testing.T) {
	cfg, _, err := Parse([]byte("analytics:\n  enabled: false\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Analytics.Enabled {
		t.Fatalf("enabled: false must stick: %+v", cfg.Analytics)
	}
	// Other knobs keep their defaults.
	if cfg.Analytics.RetentionDays != 90 || cfg.Analytics.QueueSize != 8192 {
		t.Fatalf("defaults lost: %+v", cfg.Analytics)
	}
}

func TestAnalyticsInvalidType(t *testing.T) {
	// Wrong-typed values fail YAML decode — same convention as every
	// other typed config field (a hard Parse error).
	for _, doc := range []string{
		"analytics:\n  retention-days: \"ninety\"\n",
		"analytics:\n  queue-size: [1]\n",
		"analytics:\n  enabled: \"yesplease\"\n",
	} {
		if _, _, err := Parse([]byte(doc)); err == nil {
			t.Fatalf("Parse(%q): want error", doc)
		}
	}
}
