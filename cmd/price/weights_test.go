package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/rates"
)

func TestWeightOfModel(t *testing.T) {
	path := ratesFixture(t, "valid_from\tprovider\tplan\tplan_usd_month\tapi_usd_week\tcents_per_api_usd\tcaution\n"+
		"2026-01-01\topenai\tpro\t100\t400\t5\t1\n2026-01-01\tanthropic\tmax\t200\t1000\t5\t1\n")
	weights := rates.WeightsPath(path)
	ask := func(args ...string) (int, string, string) {
		return invoke(t, append([]string{"--usd", "100", "--rates", path, "--provider"}, args...)...)
	}
	if code, out, errOut := ask("openai"); code != 0 || !strings.Contains(out, "API = 25%") || strings.Contains(out, "average") {
		t.Fatalf("no weights: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, _, errOut := ask("openai", "--model", "gpt-1-a"); code != exitData || !strings.Contains(errOut, weights) {
		t.Fatalf("--model without weights: code=%d err=%q", code, errOut)
	}
	if err := os.WriteFile(weights, []byte("valid_from\tprovider\tmodel\tweek_pct_per_usd\trough\n"+
		"2026-02-01\topenai\tgpt-1-a\t0.05\t\n2026-02-01\topenai\tgpt-1-b\t0.4\trough\n2026-02-01\topenai\t*\t0.3\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
		want string // in the output, in the error of a refusal
	}{
		{[]string{"openai", "--model", "gpt-1-a"}, 0, "$100 API = 5% of one $100 openai subscription week\nweight: model=gpt-1-a 0.05% for $1; measured 2026-02-01 (" + weights + ":2)\n"},
		{[]string{"openai", "--model=openai/gpt-1-b"}, 0, "= 40% of one $100 openai subscription week\nweight: model=gpt-1-b 0.4% for $1, preliminary; measured"},
		{[]string{"openai", "--model", "gpt-1-c"}, 0, "= 30% of one $100 openai subscription week\nweight: model=gpt-1-c 0.3% for $1, the spare one: the model has no weight of its own; measured"},
		{[]string{"openai"}, 0, "note: this is an average"},
		{[]string{"openai", "--unit", "usd"}, 0, "$100 API = $5 subscription\nrate:"},
		{[]string{"anthropic"}, 0, "= 20%"},
		{[]string{"openai", "--model", "gpt-1-a", "--unit", "usd"}, exitUsage, "--unit week"},
		{[]string{"openai", "--model", "gpt-1-a", "--plan", "pro"}, exitUsage, "--plan"},
		{[]string{"openai", "--model", "astra"}, exitUsage, "short name"},
		{[]string{"openai", "--model", "claude-1"}, exitUsage, "not a model of --provider openai"},
		{[]string{"anthropic", "--model", "claude-1"}, exitUsage, "leave out --model"},
	} {
		code, out, errOut := ask(tc.args...)
		if code != tc.code || !strings.Contains(out+errOut, tc.want) || (code != 0) != (out == "") {
			t.Errorf("%v: code=%d out=%q err=%q", tc.args, code, out, errOut)
		}
		if average := strings.Contains(out, "average"); average != (len(tc.args) == 1 && tc.args[0] == "openai") {
			t.Errorf("%v: the note of the average: %v", tc.args, average)
		}
	}
	full, errOut := brokenWriter{}, strings.Builder{}
	opts := options{amount: 1, provider: "openai", model: "gpt-1-a", unit: "week", ratesPath: path}
	if code := run(opts, env{}, time.Now(), full, &errOut); code != exitData || !strings.Contains(errOut.String(), "write result") {
		t.Errorf("a failed write: code=%d err=%q", code, errOut.String())
	}
	if err := os.WriteFile(weights, []byte("bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := ask("openai", "--model", "gpt-1-a"); code != exitData || !strings.Contains(errOut, weights) {
		t.Errorf("--model with broken weights: code=%d err=%q", code, errOut)
	}
	if code, out, errOut := ask("anthropic"); code != 0 || !strings.Contains(out, "= 20%") || !strings.Contains(out, "is not known: weights of models: "+weights) {
		t.Errorf("broken weights and one rate: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, _ := ask("openai", "--unit", "usd"); code != 0 || strings.Contains(out, weights) {
		t.Errorf("broken weights and dollars: code=%d out=%q", code, out)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }
