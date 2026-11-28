package core

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/usage"
)

// TestServiceUsageFilterInjectsAliases proves the Service feeds the
// configured alias set into every usage read: rows recorded with the
// legacy "<inst>/smart/<alias>" id fold onto the canonical
// "smart/<alias>" group, including a disabled alias whose history must
// stay queryable.
func TestServiceUsageFilterInjectsAliases(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "usage.db")

	// Pre-existing data: canonical + legacy rows for "vhcoding" and a
	// legacy-only row for the disabled alias "legacy-off".
	st, err := usage.OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	seed := []struct {
		reqID, virtualID, target string
		in, out                  int64
	}{
		{"req-canon", "smart/vhcoding", "m1", 100, 20},
		{"req-legacy", "inst-a/smart/vhcoding", "m1", 50, 10},
		{"req-off", "inst-b/smart/legacy-off", "m2", 5, 5},
	}
	for i, c := range seed {
		at := time.Now().Add(-time.Minute).Add(time.Duration(i) * time.Second)
		total := c.in + c.out
		if err := st.InsertAttempt(ctx, usage.Attempt{
			AttemptID: c.reqID + ":0", RequestID: c.reqID, Index: 0,
			VirtualModelID: c.virtualID, VirtualModelName: "Name " + c.reqID,
			TargetModelID: c.target, TargetProvider: "p",
			StartedAt: at, CompletedAt: at.Add(100 * time.Millisecond),
			Status: usage.StatusSuccess,
			Counters: usage.Counters{
				Input: ptrInt64(c.in), Output: ptrInt64(c.out),
				Total: ptrInt64(total), ReportedTot: ptrInt64(total),
				Source: usage.SourceResponseBody, Completeness: usage.CompletenessReported,
			},
		}); err != nil {
			t.Fatalf("InsertAttempt(%s): %v", c.reqID, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	cfgYAML := fmt.Sprintf(`enabled: true
analytics:
  db-path: %q
routing:
  virtual-models:
    vhcoding:
      targets:
        - {model: "m1"}
    legacy-off:
      disabled: true
      targets:
        - {model: "m2"}
`, dbPath)

	s := newService(t, newFakeHost(t), &fakeUpstream{}, true)
	t.Cleanup(func() { s.usage.Shutdown(2 * time.Second) })
	if err := s.Configure([]byte(cfgYAML), true); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	got := s.usageAliases()
	if len(got) != 2 || got[0] != "legacy-off" || got[1] != "vhcoding" {
		t.Fatalf("usageAliases = %v, want both aliases incl. disabled", got)
	}

	rows, err := s.UsageVirtualModels(usage.Filter{})
	if err != nil {
		t.Fatalf("UsageVirtualModels: %v", err)
	}
	byID := map[string]usage.VirtualRow{}
	for _, r := range rows {
		byID[r.VirtualModelID] = r
	}
	if merged, ok := byID["smart/vhcoding"]; !ok || merged.Attempts != 2 || merged.TotalTokens != 180 {
		t.Fatalf("merged canonical row = %+v", byID["smart/vhcoding"])
	}
	if off, ok := byID["smart/legacy-off"]; !ok || off.Attempts != 1 || off.TotalTokens != 10 {
		t.Fatalf("disabled-alias row = %+v", byID["smart/legacy-off"])
	}
	if _, exists := byID["inst-a/smart/vhcoding"]; exists {
		t.Fatal("legacy id surfaced instead of canonical")
	}

	// A filter by either recorded shape matches the merged group.
	for _, input := range []string{"smart/vhcoding", "inst-a/smart/vhcoding"} {
		rows, err := s.UsageVirtualModels(usage.Filter{VirtualModel: input})
		if err != nil {
			t.Fatalf("UsageVirtualModels(%s): %v", input, err)
		}
		if len(rows) != 1 || rows[0].VirtualModelID != "smart/vhcoding" || rows[0].Attempts != 2 {
			t.Fatalf("UsageVirtualModels(%s) = %+v", input, rows)
		}
	}
}

func ptrInt64(v int64) *int64 { return &v }
