package usage

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// seedLegacyVirtualRows writes the three stored shapes the release must
// reconcile:
//
//	req-canon    "smart/vhcoding"          canonical, 100/20 on m1/p
//	req-legacy   "inst-a/smart/vhcoding"   legacy,     50/10 on m1/p
//	req-upstream "dept/smart/other"        real upstream model, 7/3 on m9/p2
//
// The canonical and legacy rows share one target so merging is proven by
// the target breakdown too.
func seedLegacyVirtualRows(t *testing.T, st *Store) {
	t.Helper()
	cases := []struct {
		reqID, virtualID, virtualName, attemptID, target, provider string
		in, out                                                    int64
	}{
		{"req-canon", "smart/vhcoding", "VH Coding", "req-canon:0", "m1", "p", 100, 20},
		{"req-legacy", "inst-a/smart/vhcoding", "Old VH", "req-legacy:0", "m1", "p", 50, 10},
		{"req-upstream", "dept/smart/other", "Dept Other", "req-upstream:0", "m9", "p2", 7, 3},
	}
	for i, c := range cases {
		at := scenarioBase.Add(time.Duration(i) * time.Minute)
		mustStart(t, st, Request{
			RequestID: c.reqID, VirtualModelID: c.virtualID, VirtualModelName: c.virtualName,
			StartedAt: at, Status: RequestInProgress,
		})
		mustAttempt(t, st, Attempt{
			AttemptID: c.attemptID, RequestID: c.reqID, Index: 0,
			VirtualModelID: c.virtualID, VirtualModelName: c.virtualName,
			TargetModelID: c.target, TargetProvider: c.provider, Reasoning: "low",
			StartedAt: at, CompletedAt: at.Add(100 * time.Millisecond),
			Status: StatusSuccess, Counters: testCounters(c.in, c.out),
		})
		mustFinish(t, st, Request{
			RequestID: c.reqID, VirtualModelID: c.virtualID, VirtualModelName: c.virtualName,
			StartedAt: at, CompletedAt: at.Add(100 * time.Millisecond), Status: RequestSuccess,
			AttemptCount: 1, SelectedTarget: c.target,
		})
	}
}

func TestNormalizeVirtualID(t *testing.T) {
	aliases := map[string]struct{}{
		"vhcoding":   {},
		"legacy-off": {},
	}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"canonical known", "smart/vhcoding", "smart/vhcoding"},
		{"canonical unknown", "smart/unknown", "smart/unknown"},
		{"legacy known", "inst-a/smart/vhcoding", "smart/vhcoding"},
		{"legacy disabled alias still folds", "inst-b/smart/legacy-off", "smart/legacy-off"},
		{"alias prefix does not match", "inst-a/smart/vhcoding2", "inst-a/smart/vhcoding2"},
		{"alias not configured", "dept/smart/other", "dept/smart/other"},
		{"multi segment prefix", "a/b/smart/vhcoding", "a/b/smart/vhcoding"},
		{"empty", "", ""},
		{"bare smart", "smart", "smart"},
		{"bare prefix only", "smart/", "smart/"},
		{"plain model", "vhcoding", "vhcoding"},
		{"trailing slash", "inst-a/smart/vhcoding/", "inst-a/smart/vhcoding/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := normalizeVirtualID(c.in, aliases); got != c.want {
				t.Fatalf("normalizeVirtualID(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
	// Without the config-owned alias set nothing can be recognized as
	// legacy: every id passes through.
	if got := normalizeVirtualID("inst-a/smart/vhcoding", nil); got != "inst-a/smart/vhcoding" {
		t.Fatalf("nil aliases normalized to %q", got)
	}
	if _, ok := canonicalVirtualAlias("inst-a/smart/vhcoding", aliases); ok {
		t.Fatal("legacy id must not be canonical")
	}
	if alias, ok := canonicalVirtualAlias("smart/vhcoding", aliases); !ok || alias != "vhcoding" {
		t.Fatalf("canonical alias = %q ok=%v", alias, ok)
	}
}

func TestAliasSetTrimsAndDropsBlanks(t *testing.T) {
	got := aliasSet([]string{" vhcoding ", "", "  ", "legacy-off"})
	if len(got) != 2 {
		t.Fatalf("alias set = %v, want 2 entries", got)
	}
	if _, ok := got["vhcoding"]; !ok {
		t.Fatalf("alias set missing trimmed key: %v", got)
	}
	if aliasSet(nil) != nil {
		t.Fatal("empty alias list should yield nil")
	}
}

func TestVirtualModelsMergesLegacyAlias(t *testing.T) {
	st := openTestStore(t)
	seedLegacyVirtualRows(t, st)
	ctx := context.Background()

	rows, err := st.VirtualModels(ctx, Filter{VirtualAliases: []string{"vhcoding"}})
	if err != nil {
		t.Fatalf("VirtualModels: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("virtual rows = %d, want 2 (merged alias + upstream): %+v", len(rows), rows)
	}
	byID := map[string]VirtualRow{}
	for _, r := range rows {
		byID[r.VirtualModelID] = r
	}
	merged, ok := byID["smart/vhcoding"]
	if !ok {
		t.Fatalf("merged canonical row missing: %+v", rows)
	}
	if merged.VirtualModelName != "VH Coding" {
		t.Fatalf("merged name = %q, want canonical display name", merged.VirtualModelName)
	}
	// Totals are the sum of the two attempts — merging groups, never
	// duplicating rows.
	if merged.InputTokens != 150 || merged.OutputTokens != 30 || merged.TotalTokens != 180 ||
		merged.Attempts != 2 || merged.Requests != 2 || merged.MissingUsage != 0 {
		t.Fatalf("merged row = %+v", merged)
	}
	if len(merged.Targets) != 1 {
		t.Fatalf("merged targets = %+v, want one merged m1/p target", merged.Targets)
	}
	tg := merged.Targets[0]
	if tg.TargetModelID != "m1" || tg.TargetProvider != "p" ||
		tg.TotalTokens != 180 || tg.Attempts != 2 {
		t.Fatalf("merged target = %+v", tg)
	}
	if tg.Share != 1 {
		t.Fatalf("merged target share = %v, want 1", tg.Share)
	}

	upstream, ok := byID["dept/smart/other"]
	if !ok {
		t.Fatalf("real upstream row must stay untouched: %+v", rows)
	}
	if upstream.TotalTokens != 10 || upstream.Attempts != 1 || upstream.Requests != 1 ||
		upstream.VirtualModelName != "Dept Other" {
		t.Fatalf("upstream row = %+v", upstream)
	}
	if !strings.HasPrefix(rows[0].VirtualModelID, "smart/") {
		t.Fatalf("rows not sorted by total: %+v", rows)
	}

	// Without the configured alias set the legacy row keeps its own group.
	rows, err = st.VirtualModels(ctx, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("unconfigured alias rows = %d, want 3: %+v", len(rows), rows)
	}
}

func TestModelsMergesLegacyAliasVirtualShare(t *testing.T) {
	st := openTestStore(t)
	seedLegacyVirtualRows(t, st)

	rows, err := st.Models(context.Background(), Filter{VirtualAliases: []string{"vhcoding"}}, true)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	byID := map[string]ModelRow{}
	for _, r := range rows {
		byID[r.TargetModelID] = r
	}
	m1, ok := byID["m1"]
	if !ok {
		t.Fatalf("m1 missing: %+v", rows)
	}
	if m1.TotalTokens != 180 || m1.Attempts != 2 {
		t.Fatalf("m1 totals = %+v (merge must not double count)", m1)
	}
	if len(m1.Virtuals) != 1 {
		t.Fatalf("m1 virtuals = %+v, want one merged group", m1.Virtuals)
	}
	mv := m1.Virtuals[0]
	if mv.VirtualModelID != "smart/vhcoding" || mv.VirtualModelName != "VH Coding" ||
		mv.TotalTokens != 180 || mv.Attempts != 2 {
		t.Fatalf("m1 merged virtual = %+v", mv)
	}
	m9, ok := byID["m9"]
	if !ok || len(m9.Virtuals) != 1 || m9.Virtuals[0].VirtualModelID != "dept/smart/other" {
		t.Fatalf("m9 upstream virtual must stay untouched: %+v", m9)
	}
	if m9.Virtuals[0].TotalTokens != 10 || m9.Virtuals[0].Attempts != 1 {
		t.Fatalf("m9 virtual totals = %+v", m9.Virtuals[0])
	}
}

func TestVirtualModelFilterMatchesCanonicalAndLegacy(t *testing.T) {
	st := openTestStore(t)
	seedLegacyVirtualRows(t, st)
	ctx := context.Background()
	aliases := []string{"vhcoding"}

	for _, input := range []string{"smart/vhcoding", "inst-a/smart/vhcoding"} {
		sum, err := st.Summary(ctx, Filter{VirtualModel: input, VirtualAliases: aliases})
		if err != nil {
			t.Fatalf("Summary(%s): %v", input, err)
		}
		if sum.Totals.Attempts != 2 || sum.Totals.Requests != 2 || sum.Totals.TotalTokens != 180 {
			t.Fatalf("Summary(%s) = %+v, want both recorded shapes", input, sum.Totals)
		}
		rows, err := st.VirtualModels(ctx, Filter{VirtualModel: input, VirtualAliases: aliases})
		if err != nil {
			t.Fatalf("VirtualModels(%s): %v", input, err)
		}
		if len(rows) != 1 || rows[0].VirtualModelID != "smart/vhcoding" ||
			rows[0].Attempts != 2 || rows[0].Requests != 2 || rows[0].TotalTokens != 180 {
			t.Fatalf("VirtualModels(%s) = %+v", input, rows)
		}
		page, err := st.Requests(ctx, Filter{VirtualModel: input, VirtualAliases: aliases}, 50, "")
		if err != nil {
			t.Fatalf("Requests(%s): %v", input, err)
		}
		if len(page.Rows) != 2 {
			t.Fatalf("Requests(%s) rows = %+v, want canonical+legacy", input, page.Rows)
		}
		for _, row := range page.Rows {
			if row.VirtualModelID != "smart/vhcoding" {
				t.Fatalf("Requests(%s) row id = %q", input, row.VirtualModelID)
			}
		}
	}

	// Without the alias set the canonical filter only sees its own rows.
	sum, err := st.Summary(ctx, Filter{VirtualModel: "smart/vhcoding"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Attempts != 1 || sum.Totals.Requests != 1 || sum.Totals.TotalTokens != 120 {
		t.Fatalf("canonical-only summary = %+v", sum.Totals)
	}

	// A real upstream id stays an exact match even with aliases set.
	sum, err = st.Summary(ctx, Filter{VirtualModel: "dept/smart/other", VirtualAliases: aliases})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Totals.Attempts != 1 || sum.Totals.Requests != 1 || sum.Totals.TotalTokens != 10 {
		t.Fatalf("upstream filter summary = %+v", sum.Totals)
	}

	// Unknown values keep the old exact-match contract.
	for _, unknown := range []string{"vhcoding", "inst-a/smart/vhcoding2", "%"} {
		sum, err = st.Summary(ctx, Filter{VirtualModel: unknown, VirtualAliases: aliases})
		if err != nil {
			t.Fatalf("Summary(%q): %v", unknown, err)
		}
		if sum.Totals.Attempts != 0 {
			t.Fatalf("%q must not match stored ids: %+v", unknown, sum.Totals)
		}
	}
}

func TestRequestsNormalizesLegacyVirtualID(t *testing.T) {
	st := openTestStore(t)
	seedLegacyVirtualRows(t, st)
	ctx := context.Background()

	page, err := st.Requests(ctx, Filter{VirtualAliases: []string{"vhcoding"}}, 50, "")
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}
	byID := map[string]RequestRow{}
	for _, row := range page.Rows {
		byID[row.RequestID] = row
	}
	if got := byID["req-legacy"].VirtualModelID; got != "smart/vhcoding" {
		t.Fatalf("legacy row id = %q, want canonical", got)
	}
	if got := byID["req-canon"].VirtualModelID; got != "smart/vhcoding" {
		t.Fatalf("canonical row id = %q", got)
	}
	if got := byID["req-upstream"].VirtualModelID; got != "dept/smart/other" {
		t.Fatalf("upstream row id = %q, want untouched", got)
	}
	// Ordering is still newest-first: upstream, legacy, canonical.
	if len(page.Rows) != 3 || page.Rows[0].RequestID != "req-upstream" ||
		page.Rows[1].RequestID != "req-legacy" || page.Rows[2].RequestID != "req-canon" {
		t.Fatalf("request order changed: %+v", page.Rows)
	}

	// Without aliases the stored legacy id is reported verbatim.
	page, err = st.Requests(ctx, Filter{}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range page.Rows {
		if row.RequestID == "req-legacy" && row.VirtualModelID != "inst-a/smart/vhcoding" {
			t.Fatalf("raw id = %q, want stored legacy id", row.VirtualModelID)
		}
	}
}

func TestExportCSVNormalizesLegacyVirtualID(t *testing.T) {
	st := openTestStore(t)
	seedLegacyVirtualRows(t, st)
	ctx := context.Background()
	aliases := []string{"vhcoding"}

	var buf bytes.Buffer
	if _, err := st.ExportCSV(ctx, ExportRequests, Filter{VirtualAliases: aliases}, &buf); err != nil {
		t.Fatalf("export requests: %v", err)
	}
	rows := parseCSV(t, buf.Bytes())
	if len(rows) != 4 {
		t.Fatalf("requests csv lines = %d, want header+3", len(rows))
	}
	header := rows[0]
	virtualCol := -1
	for i, h := range header {
		if h == "virtual_model" {
			virtualCol = i
		}
	}
	if virtualCol < 0 {
		t.Fatalf("virtual_model header missing: %v", header)
	}
	seen := map[string]int{}
	for _, row := range rows[1:] {
		seen[row[virtualCol]]++
	}
	if seen["smart/vhcoding"] != 2 || seen["dept/smart/other"] != 1 {
		t.Fatalf("virtual_model cells = %v", seen)
	}
	if strings.Contains(buf.String(), "inst-a/smart/") {
		t.Fatalf("csv leaks legacy instance id:\n%s", buf.String())
	}

	buf.Reset()
	if _, err := st.ExportCSV(ctx, ExportVirtual, Filter{VirtualAliases: aliases}, &buf); err != nil {
		t.Fatalf("export virtual: %v", err)
	}
	rows = parseCSV(t, buf.Bytes())
	types := map[string]int{}
	for _, row := range rows[1:] {
		types[row[0]]++
	}
	if types["virtual"] != 2 || types["target"] != 2 {
		t.Fatalf("virtual export rows = %v, want 2 virtual + 2 merged targets", types)
	}
	text := buf.String()
	if !strings.Contains(text, "smart/vhcoding") || !strings.Contains(text, "dept/smart/other") {
		t.Fatalf("virtual export missing canonical/upstream ids:\n%s", text)
	}
	if strings.Contains(text, "inst-a/smart/") {
		t.Fatalf("virtual export leaks legacy instance ids:\n%s", text)
	}

	// Export filters follow the same widened semantics as the queries.
	buf.Reset()
	n, err := st.ExportCSV(ctx, ExportModels,
		Filter{VirtualModel: "inst-a/smart/vhcoding", VirtualAliases: aliases}, &buf)
	if err != nil {
		t.Fatalf("export models: %v", err)
	}
	if n != 1 {
		t.Fatalf("filtered models rows = %d, want m1 only", n)
	}
	rows = parseCSV(t, buf.Bytes())
	if len(rows) != 2 || rows[1][0] != "m1" || rows[1][7] != "2" {
		t.Fatalf("filtered models csv = %v", rows)
	}
}
