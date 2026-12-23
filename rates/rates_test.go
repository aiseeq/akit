package rates

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexPlan(t *testing.T) {
	tests := []struct {
		planType string
		want     string
		usdMonth float64
		ok       bool
	}{
		{planType: "self_serve_business_prolite", want: "business-prolite", usdMonth: 100, ok: true},
		{planType: "prolite", want: "pro-100", usdMonth: 100, ok: true},
		{planType: "promax", want: "pro-500", usdMonth: 500, ok: true},
		{planType: "free", ok: false},
		{planType: "", ok: false},
		{planType: "unknown", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.planType, func(t *testing.T) {
			got, ok := CodexPlan(tt.planType)
			if got != tt.want || ok != tt.ok {
				t.Errorf("CodexPlan(%q) = %q, %v; want %q, %v", tt.planType, got, ok, tt.want, tt.ok)
			}
			usdMonth, ok := CodexPlanPrice(tt.planType)
			if usdMonth != tt.usdMonth || ok != tt.ok {
				t.Errorf("CodexPlanPrice(%q) = %v, %v; want %v, %v", tt.planType, usdMonth, ok, tt.usdMonth, tt.ok)
			}
		})
	}
}

func readFixture(t *testing.T, body string) Table {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rates.tsv")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	table, err := Read(path, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestLatestUsesDateThenLastRow(t *testing.T) {
	table := readFixture(t, "valid_from\tprovider\tplan\tplan_usd_month\tapi_usd_week\n"+
		"2026-01-01\tanthropic\told\t200\t1000\n"+
		"2026-02-01\tanthropic\tfirst\t200\t1500\n"+
		"2026-02-01\tanthropic\tlast\t200\t2000\n")
	row, ok := table.Latest("anthropic", "")
	if !ok || row.Plan != "last" || row.Line != 4 || row.APIUSDWeek != 2000 {
		t.Fatalf("latest tied row = %+v, %v; want line 4", row, ok)
	}
	row, ok = table.Latest("anthropic", "first")
	if !ok || row.Line != 3 {
		t.Fatalf("selected plan row = %+v, %v; want line 3", row, ok)
	}
}

func TestLatestIgnoresFutureRowsButRetainsProvider(t *testing.T) {
	table := readFixture(t, "valid_from\tprovider\tplan\tplan_usd_month\tapi_usd_week\n"+
		"2026-01-01\tanthropic\tcurrent\t200\t1000\n"+
		"2099-01-01\tanthropic\tfuture\t200\t9000\n"+
		"2099-01-01\tfuture-only\tfuture\t200\t9000\n")
	row, ok := table.Latest("anthropic", "")
	if !ok || row.Plan != "current" || row.Line != 2 {
		t.Fatalf("future row replaced active rate: %+v, %v", row, ok)
	}
	if _, ok := table.Latest("future-only", ""); ok {
		t.Fatal("future-only provider returned an active rate")
	}
	if len(table.Providers) != 2 || table.Providers[0] != "anthropic" || table.Providers[1] != "future-only" {
		t.Fatalf("provider names including future-only row = %q", table.Providers)
	}
}

func TestCellByColumnName(t *testing.T) {
	table := readFixture(t, "valid_from\tprovider\tplan\tplan_usd_month\tapi_usd_week\ttier\tsource\n"+
		"2026-01-01\tanthropic\tmax\t200\t1000\tdefault_claude_max_20x\tsurvey\n"+
		"2026-02-01\tanthropic\tmax\t200\t1500\t\tbench\n"+
		"2026-02-01\topenai\tpro\t200\t900\tpro_tier\tbench\n"+
		"2026-04-01\tanthropic\tmax\t200\t9999\tlater\tfuture\n")
	row, ok := table.Latest("anthropic", "max")
	if !ok || row.Line != 3 {
		t.Fatalf("latest = %+v, %v; want line 3", row, ok)
	}
	if !table.HasColumn("tier") || table.HasColumn("measured") {
		t.Errorf("HasColumn tier = %v, measured = %v; want true, false", table.HasColumn("tier"), table.HasColumn("measured"))
	}
	if v, ok := row.Cell("tier"); !ok || v != "" {
		t.Errorf("empty tier = %q, %v; want empty string, column present", v, ok)
	}
	if v, ok := row.Cell("source"); !ok || v != "bench" {
		t.Errorf("source = %q, %v; want bench", v, ok)
	}
	if v, ok := row.Cell("measured"); ok || v != "" {
		t.Errorf("missing column = %q, %v; want empty, false", v, ok)
	}
	// The selected row of another provider keeps its own non-empty cell.
	if r, _ := table.Latest("openai", ""); r.Line != 4 {
		t.Fatalf("openai latest line = %d; want 4", r.Line)
	} else if v, ok := r.Cell("tier"); !ok || v != "pro_tier" {
		t.Errorf("openai tier = %q, %v; want pro_tier", v, ok)
	}
	// A row carries its cells: a row of another table answers from its own file, a literal row has none.
	other := readFixture(t, "valid_from\tprovider\tplan_usd_month\tapi_usd_week\ttier\n2026-01-01\tanthropic\t200\t1000\tother_tier\n")
	if v, ok := other.Rows[0].Cell("tier"); !ok || v != "other_tier" {
		t.Errorf("other table tier = %q, %v; want other_tier", v, ok)
	}
	if v, ok := (Rate{Line: 3}).Cell("tier"); ok || v != "" {
		t.Errorf("literal row tier = %q, %v; want empty, false", v, ok)
	}
	// Without the column in the header, no row has it.
	plain := readFixture(t, "valid_from\tprovider\tplan_usd_month\tapi_usd_week\n2026-01-01\topenai\t200\t1000\n")
	if r, _ := plain.Latest("openai", ""); plain.HasColumn("tier") {
		t.Error("HasColumn tier without the column = true")
	} else if _, ok := r.Cell("tier"); ok {
		t.Error("Cell tier without the column: ok = true")
	}
}
