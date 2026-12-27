package rates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const weightsHeader = "valid_from\tprovider\tmodel\tweek_pct_per_usd\trough\n"

func readWeights(t *testing.T, content string) (Weights, error) {
	t.Helper()
	path := WeightsPath(filepath.Join(t.TempDir(), "rates.tsv"))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return ReadWeights(path, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
}

func TestWeights(t *testing.T) {
	w, err := readWeights(t, "# synthetic\n"+weightsHeader+
		"2026-02-01\topenai\tgpt-a\t0.5\t\n"+
		"2026-01-01\topenai\tgpt-a\t0.9\t\n"+ // older, though below
		"2026-01-01\topenai\tgpt-b\t0.6\t\n"+
		"2026-01-01\topenai\tgpt-b\t0.1\tyes\n"+ // of one date the lower row
		"2026-01-01\topenai\t*\t0.2\t\n"+
		"2026-04-01\topenai\tgpt-b\t7\t\n") // not valid yet
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model      string
		pct        float64
		own, rough bool
	}{
		{"gpt-a", 0.5, true, false}, {"openai/gpt-a", 0.5, true, false}, {"gpt-b", 0.1, true, true},
		{"gpt-a-mini", 0.2, false, true}, {"*", 0.2, false, true},
	} {
		got, ok := w.Of("openai", tc.model)
		if !ok || got.Pct != tc.pct || got.Own != tc.own || got.Rough != tc.rough {
			t.Errorf("%s: %+v, %v", tc.model, got, ok)
		}
	}
	if most, ok := w.Largest("openai"); !ok || most != 0.5 {
		t.Errorf("largest: %v, %v", most, ok)
	}
	if date, ok := w.Measured("openai"); !ok || date.Format(time.DateOnly) != "2026-02-01" {
		t.Errorf("measured: %v, %v", date, ok)
	}
	for _, none := range []Weights{w, {}} {
		_, of := none.Of("anthropic", "claude-a")
		_, largest := none.Largest("anthropic")
		if _, measured := none.Measured("anthropic"); of || largest || measured {
			t.Error("a provider without weights has them")
		}
	}
}

func TestWeightsErrors(t *testing.T) {
	for _, tc := range []struct{ content, want string }{
		{"valid_from\tprovider\tmodel\trough\n", "header missing week_pct_per_usd"},
		{"valid_from\tprovider\tmodel\tweek_pct_per_usd\n", "header missing rough"},
		{"bad\n", "weights of models: "},
		{weightsHeader + "2026-01-01\topenai\t*\t0\t\n", ":2:week_pct_per_usd: invalid value"},
		{weightsHeader + "2026-01-01\topenai\t\t1\t\n", ":2:model: empty"},
		{weightsHeader + "2026-01-01\topenai\tgpt-a\t1\t\n", "provider openai has no row for the model *"},
	} {
		if _, err := readWeights(t, tc.content); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}
