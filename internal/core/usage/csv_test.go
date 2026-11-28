package usage

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"strings"
	"testing"
	"time"
)

func parseCSV(t *testing.T, b []byte) [][]string {
	t.Helper()
	if !bytes.HasPrefix(b, utf8BOM) {
		t.Fatal("csv missing UTF-8 BOM")
	}
	if !bytes.Contains(b, []byte("\r\n")) {
		t.Fatal("csv missing CRLF line endings")
	}
	r := csv.NewReader(bytes.NewReader(b[len(utf8BOM):]))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	return rows
}

func TestExportRequestsCSVEscapingAndInjection(t *testing.T) {
	st := openTestStore(t)
	virtual := `=cmd|' /C calc'!A0, "quoted"`
	attempt := Attempt{
		AttemptID: "r:0", RequestID: "r", Index: 0,
		VirtualModelID: virtual, VirtualModelName: "Name",
		TargetModelID: "@evil", TargetProvider: "-provider",
		Reasoning: "+reason\r\nline",
		StartedAt: scenarioBase, CompletedAt: scenarioBase.Add(120 * time.Millisecond),
		Status: StatusSuccess, Counters: testCounters(10, 5),
	}
	mustAttempt(t, st, attempt)

	var buf bytes.Buffer
	n, err := st.ExportCSV(context.Background(), ExportRequests, Filter{}, &buf)
	if err != nil {
		t.Fatalf("ExportCSV: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	rows := parseCSV(t, buf.Bytes())
	if len(rows) != 2 {
		t.Fatalf("csv lines = %d, want header+1", len(rows))
	}
	header := rows[0]
	for _, want := range []string{
		"timestamp", "request_id", "attempt_id", "virtual_model", "actual_model",
		"provider", "reasoning", "input_tokens", "output_tokens", "cached_tokens",
		"cache_write_tokens", "reasoning_tokens", "total_tokens", "reported_total_tokens",
		"duration_ms", "status", "error_category", "error_status", "may_have_consumed",
		"usage_source", "usage_completeness",
	} {
		if !contains(header, want) {
			t.Fatalf("csv header missing %q: %v", want, header)
		}
	}
	row := rows[1]
	cell := func(name string) string {
		for i, h := range header {
			if h == name {
				return row[i]
			}
		}
		t.Fatalf("header %q not found", name)
		return ""
	}
	// Formula injection: every dangerous lead gets an apostrophe prefix.
	if got := cell("virtual_model"); !strings.HasPrefix(got, "'=") {
		t.Fatalf("virtual_model = %q, want apostrophe prefix", got)
	}
	if !strings.Contains(cell("virtual_model"), `"quoted"`) {
		t.Fatalf("quoted content mangled: %q", cell("virtual_model"))
	}
	if got := cell("actual_model"); got != "'@evil" {
		t.Fatalf("actual_model = %q", got)
	}
	if got := cell("provider"); got != "'-provider" {
		t.Fatalf("provider = %q", got)
	}
	// csv.Reader normalizes CRLF inside quoted fields to LF; the guard
	// and content must still survive.
	if got := cell("reasoning"); !strings.HasPrefix(got, "'+reason") || !strings.HasSuffix(got, "line") {
		t.Fatalf("reasoning = %q", got)
	}
	if cell("input_tokens") != "10" || cell("output_tokens") != "5" ||
		cell("total_tokens") != "15" || cell("duration_ms") != "120" {
		t.Fatalf("token/duration cells wrong: %v", row)
	}
	if cell("usage_completeness") != "reported" || cell("usage_source") != "response_body" {
		t.Fatalf("usage cells = %v", row)
	}
}

func TestExportVirtualAndModelsCSV(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)

	var buf bytes.Buffer
	n, err := st.ExportCSV(context.Background(), ExportVirtual, Filter{}, &buf)
	if err != nil {
		t.Fatalf("export virtual: %v", err)
	}
	// 2 virtual rows + 3 target rows.
	if n != 5 {
		t.Fatalf("virtual export rows = %d, want 5", n)
	}
	rows := parseCSV(t, buf.Bytes())
	if len(rows) != 6 {
		t.Fatalf("virtual csv lines = %d, want 6", len(rows))
	}
	if rows[0][0] != "row_type" || rows[0][1] != "virtual_model" {
		t.Fatalf("virtual header = %v", rows[0])
	}
	types := map[string]int{}
	for _, r := range rows[1:] {
		types[r[0]]++
	}
	if types["virtual"] != 2 || types["target"] != 3 {
		t.Fatalf("row types = %v", types)
	}

	buf.Reset()
	n, err = st.ExportCSV(context.Background(), ExportModels, Filter{}, &buf)
	if err != nil {
		t.Fatalf("export models: %v", err)
	}
	if n != 3 {
		t.Fatalf("models export rows = %d, want 3", n)
	}
	rows = parseCSV(t, buf.Bytes())
	if rows[0][0] != "target_model" || rows[0][1] != "provider" {
		t.Fatalf("models header = %v", rows[0])
	}
}

func TestExportRowCap(t *testing.T) {
	old := exportRowCap
	exportRowCap = 2
	t.Cleanup(func() { exportRowCap = old })

	st := openTestStore(t)
	seedScenario(t, st)
	var buf bytes.Buffer
	n, err := st.ExportCSV(context.Background(), ExportRequests, Filter{}, &buf)
	if !errors.Is(err, ErrExportTooLarge) {
		t.Fatalf("err = %v, want ErrExportTooLarge", err)
	}
	if n != 0 {
		t.Fatalf("rows = %d, want 0 on error", n)
	}
	if !strings.Contains(err.Error(), "export_too_large") {
		t.Fatalf("message missing wire token: %v", err)
	}
}

func TestExportNoSecrets(t *testing.T) {
	st := openTestStore(t)
	seedScenario(t, st)
	var buf bytes.Buffer
	if _, err := st.ExportCSV(context.Background(), ExportRequests, Filter{}, &buf); err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(buf.String())
	for _, forbidden := range []string{"authorization", "api_key", "apikey", "bearer", "sk-", "payload", "response_body\":", "completion\":", "tool_args"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("csv leaks forbidden marker %q", forbidden)
		}
	}
}

func TestExportUnknownKind(t *testing.T) {
	st := openTestStore(t)
	var buf bytes.Buffer
	if _, err := st.ExportCSV(context.Background(), "bogus", Filter{}, &buf); err == nil {
		t.Fatal("unknown kind must error")
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
