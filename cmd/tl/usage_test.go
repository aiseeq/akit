package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/price"
	"github.com/aiseeq/akit/v2/transcript"
)

func TestUsageDeduplicatesReplyAcrossSubagents(t *testing.T) {
	t.Parallel()
	hits := []hit{
		{src: source{Path: "parent/subagents/agent-a.jsonl", ID: "agent-a", ParentID: "session"}, ev: transcript.Event{Reply: &transcript.Reply{ID: "reply", RequestID: "request", Usage: &price.Usage{Output: 4}}}},
		{src: source{Path: "parent/subagents/agent-b.jsonl", ID: "agent-b", ParentID: "session"}, ev: transcript.Event{Reply: &transcript.Reply{ID: "reply", RequestID: "request", Usage: &price.Usage{Output: 9}}}},
	}
	replies := usageReplies(hits)
	if len(replies) != 1 || replies[0].r.Usage.Output != 9 {
		t.Fatalf("got %d replies, want the single largest copy: %+v", len(replies), replies)
	}
}

func TestUsageKeepsCodexRolloutsWithSharedPrefixSeparate(t *testing.T) {
	t.Parallel()
	hits := []hit{
		{src: source{Path: "/synthetic/rollout-2026-11-25T10-00-00-0199abcd-1111.jsonl"}, ev: transcript.Event{Line: 8, Tokens: &transcript.Tokens{Model: "gpt-test-unpriced", Last: &transcript.TokenUsage{Input: 3, Output: 5}}}},
		{src: source{Path: "/synthetic/rollout-2026-11-25T10-00-00-0199abcd-2222.jsonl"}, ev: transcript.Event{Line: 8, Tokens: &transcript.Tokens{Model: "gpt-test-unpriced", Last: &transcript.TokenUsage{Input: 7, Output: 9}}}},
	}
	if got := usageReplies(hits); len(got) != 2 {
		t.Fatalf("rollouts sharing the timestamp prefix collapsed: %+v", got)
	}
}

// usageRecord — ответ модели в записи Claude Code; один ответ Claude Code раскладывает на несколько записей с тем
// же id сообщения, расход в них растёт к последней.
func usageRecord(msgID, model, text string, in, write, read, out int64) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","requestId":"req-%s","message":{"id":%q,`+
		`"model":%q,"role":"assistant","content":[{"type":"text","text":%q}],"usage":{"input_tokens":%d,`+
		`"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d}}}`,
		msgID, msgID, model, text, in, write, read, out)
}

// testPrices — price table of the whole test package: fictional models, so a new model release changes no test.
// A model of a test that must have no price is named claude-test-unpriced.
const testPrices = "# checked: 2026-11-12\n" +
	"claude-test-opus\tbase\t4\t5\t8\t0.20\t20\n" +
	"claude-test-opus\tfast\t8\t10\t16\t0.40\t40\n" +
	"claude-test-sonnet\tbase\t2\t2.5\t4\t0.10\t10\n" +
	"claude-test-first\tbase\t1\t1.25\t2\t0.10\t5\n" +
	"claude-test-second\tbase\t0.10\t0.125\t0.20\t0.01\t0.50\n" +
	"gpt-test-model\tbase\t0.10\t0.125\t0.125\t0.01\t0.50\n"

func init() {
	if _, err := price.SetTableForTest(testPrices); err != nil {
		panic(err)
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		usageRecord("m1", "claude-test-opus", "part one", 10, 1000, 20000, 1),
		usageRecord("m1", "claude-test-opus", "part two", 10, 1000, 20000, 300),
		usageRecord("m2", "claude-test-sonnet", "other", 5, 0, 30000, 100),
		usageRecord("m3", "some-unknown-model", "unpriced", 1, 0, 0, 1),
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFixture(t, e, "--usage", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, errOut)
	}
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if len(rows) != 4 {
		t.Fatalf("want header, session, total and summary:\n%s", out)
	}
	if !strings.Contains(rows[0], "pct100_anthropic\tusd_api") || strings.Split(rows[2], "\t")[6] != "-" {
		t.Errorf("reply provider should have a '-' column without a rates file:\n%s", out)
	}
	if !strings.Contains(rows[3], "configure XDG_CONFIG_HOME/akit/rates.tsv") {
		t.Errorf("missing rates setup hint: %q", rows[3])
	}
	opus, _ := price.Cost("claude-test-opus", price.Usage{Input: 10, CacheWrite: 1000, CacheRead: 20000, Output: 300})
	sonnet, _ := price.Cost("claude-test-sonnet", price.Usage{Input: 5, CacheRead: 30000, Output: 100})
	f := strings.Split(rows[2], "\t")
	if f[0] != "total" || f[1] != "3" || f[2] != "16" || f[3] != "1000" || f[4] != "50000" || f[5] != "401" {
		t.Errorf("split reply counted twice or sums wrong: %q", rows[2])
	}
	if got, _ := strconv.ParseFloat(f[len(f)-1], 64); math.Abs(got-(opus+sonnet)) > 0.005 {
		t.Errorf("usd_api %v, want %.4f", got, opus+sonnet)
	}
	if !strings.Contains(rows[3], "1 reply(ies) without a price") {
		t.Errorf("unpriced reply not reported: %q", rows[3])
	}
	if !strings.Contains(rows[3], "read: "+path) || !strings.Contains(rows[3], "--no-session-persistence") {
		t.Errorf("summary does not name what was read and what is left out: %q", rows[3])
	}
	if code, _, _ := runFixture(t, e, "--usage", "--role", "user", path); code != exitNone {
		t.Errorf("--role user has no replies, code %d", code)
	}
}

func TestUsageWeek100(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "rates.tsv")
	content := "# synthetic rates\napi_usd_week\tprovider\tvalid_from\tplan_usd_month\n" +
		"1000\tanthropic\t2026-01-01\t200\n" +
		"1500\tanthropic\t2026-02-01\t200\n" +
		"2000\tanthropic\t2026-02-01\t200\n" +
		"9000\tanthropic\t2099-01-01\t200\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	rates, err := readUsageRates(path, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := rates["anthropic"]; got.apiWeek != 2000 || got.validFrom.Format(time.DateOnly) != "2026-02-01" {
		t.Fatalf("latest equal-date row = %+v", got)
	}
	var gotTally tally
	// $10 / ($2000 × $100 / $200 = $1000 API per $100 week) × 100 = 1.00%.
	gotTally.addWeek100("claude-example", 10, true, &usageLimits{rates: rates})
	if gotTally.pctWeek100["anthropic"] != 1 || gotTally.week100Replies["anthropic"] != 1 || gotTally.noWeek100 != 0 {
		t.Fatalf("$10 with plan $200 and api_usd_week $2000 = %+v", gotTally)
	}
	// The illustrative $1000 weekly API limit yields $500 API per $100 week: $10 is 2.00%.
	var example tally
	example.addWeek100("claude-example", 10, true, &usageLimits{rates: map[string]usageRate{"anthropic": {apiWeek: 1000, planMonth: 200}}})
	if example.pctWeek100["anthropic"] != 2 {
		t.Fatalf("$10 with plan $200 and api_usd_week $1000 = %.2f%%, want 2.00%%", example.pctWeek100["anthropic"])
	}
	mixedRates := map[string]usageRate{
		"anthropic": {apiWeek: 1000, planMonth: 200},
		"openai":    {apiWeek: 500, planMonth: 100},
	}
	var mixed tally
	mixed.addWeek100("claude-example", 10, true, &usageLimits{rates: mixedRates})
	mixed.addWeek100("gpt-example", 5, true, &usageLimits{rates: mixedRates})
	if mixed.pctWeek100["anthropic"] != 2 || mixed.pctWeek100["openai"] != 1 || mixed.week100Replies["anthropic"] != 1 || mixed.week100Replies["openai"] != 1 {
		t.Fatalf("mixed providers should calculate each reply using its provider rate: %+v", mixed)
	}
	var ollama tally
	ollama.addWeek100("deepseek-example", 5, true, &usageLimits{rates: map[string]usageRate{"ollama": {apiWeek: 500, planMonth: 100}}})
	if ollama.pctWeek100["ollama"] != 1 || ollama.noWeek100 != 0 {
		t.Fatalf("a model served by ollama counts toward its subscription: %+v", ollama)
	}
	var unknown tally
	unknown.addWeek100("mystery-model", 10, true, &usageLimits{rates: rates})
	if unknown.noWeek100 != 1 {
		t.Fatalf("unknown model should have no rate: %+v", unknown)
	}
	var missingProvider tally
	missingProvider.addWeek100("gpt-example", 10, true, &usageLimits{rates: rates})
	if missingProvider.noWeek100 != 1 {
		t.Fatalf("provider without a course should be counted: %+v", missingProvider)
	}
	if _, err := readUsageRates(filepath.Join(t.TempDir(), "absent.tsv"), time.Now()); err == nil {
		t.Fatal("missing rates file should be reported")
	}
}

// ChatGPT takes its week by the model, not by the API price alone.
func TestUsageWeighsModels(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	e.configHome = t.TempDir()
	dir := filepath.Join(e.configHome, "akit")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write(usageRatesPath(e), "valid_from\tprovider\tplan_usd_month\tapi_usd_week\n2026-01-01\tanthropic\t200\t1000\n2026-01-01\topenai\t100\tNaN\n")
	weightsPath := write(filepath.Join(dir, "weights.tsv"), "valid_from\tprovider\tmodel\tweek_pct_per_usd\trough\n"+
		"2026-02-01\topenai\tgpt-1-a\t0.05\t\n2026-02-03\topenai\tgpt-1-b\t0.4\trough\n2026-02-01\topenai\t*\t0.3\t\n")
	limits := usageLimits{}
	var err error
	if limits.rates, err = readUsageRates(usageRatesPath(e), e.now); err != nil {
		t.Fatal(err)
	}
	if limits.weights, err = readUsageWeights(usageRatesPath(e), e.now); err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]string{"gpt-1-a": "5.00", "gpt-1-b": "40.00", "gpt-1-c": "30.00"} {
		var got tally
		got.addWeek100(model, 100, true, &limits)
		if got.roughWeek != map[string]int{"gpt-1-b": 1, "gpt-1-c": 1}[model] {
			t.Errorf("%s: %d replies of a rough weight", model, got.roughWeek)
		}
		if pct := fmt.Sprintf("%.2f", got.pctWeek100["openai"]); pct != want || got.noWeek100 != 0 {
			t.Errorf("$100 of %s: %s%%, want %s%%", model, pct, want)
		}
	}

	cost, _ := price.Cost("gpt-test-model", price.Usage{Input: 1_000_000})
	path := write(filepath.Join(t.TempDir(), "s.jsonl"), usageRecord("o1", "gpt-test-model", "openai", 1_000_000, 0, 0, 0)+"\n")
	_, out, _ := runFixture(t, e, "--usage", path)
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if cell := strings.Split(rows[1], "\t")[7]; cell != fmt.Sprintf("%.2f", cost*0.3) {
		t.Errorf("the percent of the row: %s for $%v", cell, cost)
	}
	summary := rows[len(rows)-1]
	if !strings.Contains(summary, "; valid_from: anthropic=2026-01-01; by the weight of the model, newest row: openai=2026-02-03 ("+weightsPath+"), 1 reply(ies) by a preliminary weight or the one for models not measured;") ||
		strings.Contains(summary, "invalid subscription rate") {
		t.Errorf("summary: %s", summary)
	}
	ratesPath := usageRatesPath(e)
	if err := os.Rename(ratesPath, ratesPath+".away"); err != nil {
		t.Fatal(err)
	}
	both := write(filepath.Join(t.TempDir(), "both.jsonl"), usageRecord("o1", "gpt-test-model", "openai", 1_000_000, 0, 0, 0)+"\n"+
		usageRecord("a1", "claude-test-opus", "anthropic", 1, 0, 0, 0)+"\n")
	if _, out, _ = runFixture(t, e, "--usage", both); !strings.Contains(out, "no subscription rates") || strings.Contains(out, "valid_from") ||
		strings.Split(strings.Split(out, "\n")[1], "\t")[7] != fmt.Sprintf("%.2f", cost*0.3) {
		t.Errorf("weights without rates:\n%s", out)
	}
	if err := os.Rename(ratesPath+".away", ratesPath); err != nil {
		t.Fatal(err)
	}
	write(weightsPath, "bad\n")
	if _, out, _ = runFixture(t, e, "--usage", path); !strings.Contains(out, "; weights of models: "+weightsPath) || !strings.Contains(out, "openai=2026-01-01") {
		t.Errorf("broken weights are not reported:\n%s", out)
	}
	if err := os.Remove(weightsPath); err != nil {
		t.Fatal(err)
	}
	if _, out, _ = runFixture(t, e, "--usage", path); strings.Contains(out, "weight") {
		t.Errorf("no file of weights is no error:\n%s", out)
	}
}

func TestUsageProviderColumns(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	configHome := t.TempDir()
	e.configHome = configHome
	ratesDir := filepath.Join(configHome, "akit")
	if err := os.MkdirAll(ratesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeCost, ok := price.Cost("claude-test-opus", price.Usage{Input: 2_500_000})
	if !ok {
		t.Fatal("Claude fixture model has no API price")
	}
	openaiCost, ok := price.Cost("gpt-test-model", price.Usage{Input: 1_000_000})
	if !ok {
		t.Fatal("OpenAI fixture model has no API price")
	}
	ratesPath := filepath.Join(ratesDir, "rates.tsv")
	ratesText := fmt.Sprintf("valid_from\tprovider\tplan_usd_month\tapi_usd_week\n2026-01-01\tanthropic\t100\t%.12f\n2026-01-01\topenai\t100\t%.12f\n",
		claudeCost*50, openaiCost*50)
	if err := os.WriteFile(ratesPath, []byte(ratesText), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTranscript := func(name string, records ...string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(strings.Join(records, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	both := writeTranscript("both.jsonl",
		usageRecord("a1", "claude-test-opus", "anthropic", 2_500_000, 0, 0, 1),
		usageRecord("o1", "gpt-test-model", "openai", 1_000_000, 0, 0, 1))
	claudeOnly := writeTranscript("claude-only.jsonl",
		usageRecord("a2", "claude-test-opus", "anthropic", 3_750_000, 0, 0, 1))
	code, out, errOut := runFixture(t, e, "--usage", both, claudeOnly)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, errOut)
	}
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if rows[0] != "session\treplies\tinput\tcache_write\tcache_read\toutput\tpct100_anthropic\tpct100_openai\tusd_api" {
		t.Fatalf("provider columns missing or out of order: %q", rows[0])
	}
	if !strings.Contains(rows[1], "claude-only.jsonl") || strings.Split(rows[1], "\t")[6] != "3.00" {
		t.Fatalf("rows must sort by the maximum provider percentage (3%% first): %q", rows[1])
	}
	var bothRow, totalRow []string
	for _, row := range rows[1 : len(rows)-1] {
		fields := strings.Split(row, "\t")
		switch {
		case strings.Contains(fields[0], "both.jsonl"):
			bothRow = fields
		case fields[0] == "total":
			totalRow = fields
		}
	}
	if bothRow == nil {
		t.Fatalf("both session missing:\n%s", out)
	}
	if bothRow[6] != "2.00" || bothRow[7] != "2.00" {
		t.Errorf("Anthropic $10 and OpenAI at 2%% each must occupy separate cells: %q", bothRow)
	}
	if totalRow == nil || totalRow[6] != "5.00" || totalRow[7] != "2.00" {
		t.Errorf("totals must stay separate by provider: %q", totalRow)
	}
	if strings.Split(rows[1], "\t")[7] != "-" {
		t.Errorf("provider without replies should show '-': %q", rows[1])
	}
}

func TestUsageFutureRatesKeepProviderColumnsAndMissingSummary(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	e.configHome = t.TempDir()
	ratesDir := filepath.Join(e.configHome, "akit")
	if err := os.MkdirAll(ratesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ratesPath := filepath.Join(ratesDir, "rates.tsv")
	content := "valid_from\tprovider\tplan\tplan_usd_month\tapi_usd_week\n" +
		"2026-01-01\tanthropic\tmax\t200\t1000\n" +
		"2099-01-01\tanthropic\tfuture\t200\t9000\n" +
		"2099-01-01\topenai\tfuture\t100\t2000\n"
	if err := os.WriteFile(ratesPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(t.TempDir(), "future.jsonl")
	if err := os.WriteFile(transcriptPath, []byte(usageRecord("a", "claude-test-opus", "a", 2_500_000, 0, 0, 1)+"\n"+
		usageRecord("o", "gpt-test-model", "o", 1_000_000, 0, 0, 1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFixture(t, e, "--usage", transcriptPath)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if !strings.Contains(rows[0], "pct100_anthropic\tpct100_openai\tusd_api") || !strings.Contains(rows[0], "pct100_openai") {
		t.Fatalf("future-only provider column missing:\n%s", out)
	}
	if !strings.Contains(rows[3], "openai=missing") || !strings.Contains(rows[3], "anthropic=2026-01-01") {
		t.Fatalf("future rates summary changed: %q", rows[3])
	}
	if !strings.Contains(out, "\t-\t") {
		t.Fatalf("future-only provider did not show '-':\n%s", out)
	}
}

func TestUsageRateErrorTextRemainsStable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, row, want string
	}{
		{"bad-date", "not-a-date\tanthropic\tmax\t200\t1000", ":3:valid_from: invalid date"},
		{"bad-week", "2026-01-01\tanthropic\tmax\t200\tbad", ":3:api_usd_week: invalid value \"bad\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fakeHome(t)
			e.configHome = t.TempDir()
			ratesDir := filepath.Join(e.configHome, "akit")
			if err := os.MkdirAll(ratesDir, 0o755); err != nil {
				t.Fatal(err)
			}
			ratesPath := filepath.Join(ratesDir, "rates.tsv")
			body := "# synthetic\nvalid_from\tprovider\tplan\tplan_usd_month\tapi_usd_week\n" + tc.row + "\n"
			if err := os.WriteFile(ratesPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			transcriptPath := filepath.Join(t.TempDir(), "reply.jsonl")
			if err := os.WriteFile(transcriptPath, []byte(usageRecord("a", "claude-test-opus", "a", 2_500_000, 0, 0, 1)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, out, _ := runFixture(t, e, "--usage", transcriptPath)
			if !strings.Contains(out, ratesPath+tc.want) || strings.Contains(out, "parsing time") || strings.Contains(out, "ParseFloat") {
				t.Fatalf("course error text changed: %q", out)
			}
		})
	}
}

func TestUsageInvalidRateIsReportedAndNotUsed(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	configHome := t.TempDir()
	e.configHome = configHome
	ratesDir := filepath.Join(configHome, "akit")
	if err := os.MkdirAll(ratesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ratesPath := filepath.Join(ratesDir, "rates.tsv")
	if err := os.WriteFile(ratesPath, []byte("valid_from\tprovider\tplan_usd_month\tapi_usd_week\n2026-01-01\tanthropic\t200\tNaN\n2026-01-01\topenai\t100\t250\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(t.TempDir(), "invalid-rate.jsonl")
	records := []string{
		usageRecord("a1", "claude-test-opus", "anthropic", 2_500_000, 0, 0, 1),
		usageRecord("o1", "gpt-test-model", "openai", 1_000_000, 0, 0, 1),
	}
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(records, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFixture(t, e, "--usage", transcriptPath)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, errOut)
	}
	if strings.Contains(out, "\tNaN\t") || !strings.Contains(out, ratesPath+":2:api_usd_week") {
		t.Fatalf("invalid rate needs a file/line/column diagnostic and must not leak NaN:\n%s", out)
	}
	rows := strings.Split(strings.TrimSpace(out), "\n")
	fields := strings.Split(rows[1], "\t")
	if fields[6] != "-" || fields[7] == "-" {
		t.Fatalf("invalid Anthropic course must be '-' while OpenAI remains usable: %q", rows[1])
	}
}

func TestUsageInvalidRateNumbers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		column, value string
	}{
		{"api_usd_week", "NaN"}, {"api_usd_week", "+Inf"}, {"api_usd_week", "-Inf"},
		{"api_usd_week", "0"}, {"api_usd_week", "-1"}, {"api_usd_week", "not-a-number"},
		{"plan_usd_month", "NaN"}, {"plan_usd_month", "+Inf"}, {"plan_usd_month", "-Inf"},
		{"plan_usd_month", "0"}, {"plan_usd_month", "-1"}, {"plan_usd_month", "not-a-number"},
	} {
		t.Run(test.column+"="+test.value, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rates.tsv")
			plan, week := "200", "1000"
			if test.column == "plan_usd_month" {
				plan = test.value
			} else {
				week = test.value
			}
			body := "valid_from\tprovider\tplan_usd_month\tapi_usd_week\n2026-01-01\tanthropic\t" + plan + "\t" + week + "\n"
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			rates, err := readUsageRates(path, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			got := rates["anthropic"]
			if got.usable() || !strings.Contains(got.invalid, ":2:"+test.column+":") {
				t.Fatalf("course should be invalid at its source cell: %+v", got)
			}
		})
	}
}

func TestUsageColumnsIncludeReplyProviderWithoutCourse(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	e.configHome = t.TempDir()
	ratesDir := filepath.Join(e.configHome, "akit")
	if err := os.MkdirAll(ratesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ratesDir, "rates.tsv"), []byte("valid_from\tprovider\tplan_usd_month\tapi_usd_week\n2026-01-01\tanthropic\t200\t1000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(t.TempDir(), "mixed.jsonl")
	records := []string{
		usageRecord("a1", "claude-test-opus", "anthropic", 2_500_000, 0, 0, 1),
		usageRecord("o1", "gpt-test-model", "openai", 1_000_000, 0, 0, 1),
	}
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(records, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFixture(t, e, "--usage", transcriptPath)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, errOut)
	}
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if rows[0] != "session\treplies\tinput\tcache_write\tcache_read\toutput\tpct100_anthropic\tpct100_openai\tusd_api" {
		t.Fatalf("reply provider without a course needs a column: %q", rows[0])
	}
	fields := strings.Split(rows[1], "\t")
	if fields[6] != "2.00" || fields[7] != "-" {
		t.Fatalf("Anthropic course should be used and missing OpenAI course should be '-': %q", rows[1])
	}
}

func TestUsageNoRatesColumnsAndSortByAPIPrice(t *testing.T) {
	t.Parallel()
	for _, emptyFile := range []bool{false, true} {
		name := "missing-rates"
		if emptyFile {
			name = "empty-rates"
		}
		t.Run(name, func(t *testing.T) {
			e := fakeHome(t)
			e.configHome = t.TempDir()
			if emptyFile {
				ratesDir := filepath.Join(e.configHome, "akit")
				if err := os.MkdirAll(ratesDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(ratesDir, "rates.tsv"), []byte("valid_from\tprovider\tplan_usd_month\tapi_usd_week\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write := func(name, model string, input int64) string {
				t.Helper()
				path := filepath.Join(t.TempDir(), name)
				if err := os.WriteFile(path, []byte(usageRecord(name, model, "fixture", input, 0, 0, 1)+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			cheap := write("a-cheap.jsonl", "gpt-test-model", 1_000_000)
			expensive := write("z-expensive.jsonl", "claude-test-opus", 2_500_000)
			code, out, errOut := runFixture(t, e, "--usage", cheap, expensive)
			if code != 0 {
				t.Fatalf("code %d, stderr %s", code, errOut)
			}
			rows := strings.Split(strings.TrimSpace(out), "\n")
			if rows[0] != "session\treplies\tinput\tcache_write\tcache_read\toutput\tpct100_anthropic\tpct100_openai\tusd_api" {
				t.Errorf("model providers need columns with %s: %q", name, rows[0])
			}
			first := strings.Split(rows[1], "\t")
			if len(first) < 9 {
				t.Errorf("missing provider percentage fields in first row: %q", rows[1])
				return
			}
			if !strings.Contains(first[0], "z-expensive.jsonl") || first[6] != "-" || first[7] != "-" || first[8] != "10.00" {
				t.Fatalf("without percentages, rows should sort by usd_api descending and show '-': %q", rows[1])
			}
		})
	}
}

// Итог --all называет прочитанные папки: расход запусков без журнала в нём не виден.
func TestUsageScopeAll(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	projects := filepath.Join(e.home, ".claude", "projects")
	rec := usageRecord("m1", "claude-test-opus", "reply", 10, 0, 0, 1)
	if err := os.WriteFile(filepath.Join(projects, "-home-x-proj", "usage.jsonl"), []byte(rec+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		args       []string
		read       string
		codex      bool
		noUsageRow bool
	}{
		{[]string{"--all", "--usage"}, "read: " + projects + "/*;", false, false},
		{[]string{"--all", "--codex", "--usage"}, "read: " + projects + "/*;", true, false},
		{[]string{"--all", "--project", "proj", "--usage"}, "read: " + projects + "/*proj*;", false, false},
		{[]string{"--all", "--project", "/home/x/proj/", "--usage"}, "read: " + projects + "/*-home-x-proj*;", false, false},
		{[]string{"--all", "--no-subagents", "--usage"}, "read: " + projects + "/* without subagents;", false, false},
		// пустое окно: расхода нет, но охват и то, что не входит, всё равно названы
		{[]string{"--all", "--since", "1m", "--usage"}, "read: " + projects + "/*;", false, true},
	}
	for _, c := range cases {
		_, out, errOut := runFixture(t, e, c.args...)
		last := lastLine(out)
		codexIncluded := strings.Contains(last, "codex rollout token_count included")
		if !strings.Contains(last, c.read) || !strings.Contains(last, "--no-session-persistence") ||
			codexIncluded != c.codex || strings.Contains(last, "no model replies") != c.noUsageRow {
			t.Errorf("%v: summary %q, stderr %s", c.args, last, errOut)
		}
	}
}

func TestUsageCodexLastTokens(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	path := filepath.Join(t.TempDir(), "rollout-2026-10-25T10-00-00-0000.jsonl")
	data := strings.Join([]string{
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"session-1"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"turn_context","payload":{"model":"gpt-test-model"}}`,
		`{"timestamp":"2026-10-25T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":60,"cache_write_input_tokens":4,"output_tokens":7,"reasoning_output_tokens":3,"total_tokens":111},"last_token_usage":{"input_tokens":100,"cached_input_tokens":60,"cache_write_input_tokens":4,"output_tokens":7,"reasoning_output_tokens":3,"total_tokens":111}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFixture(t, e, "--usage", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %s", code, errOut)
	}
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if len(rows) < 3 || !strings.Contains(rows[0], "pct100_openai") || !strings.Contains(rows[len(rows)-2], "total\t1\t40\t4\t60\t7\t") {
		t.Fatalf("Codex token_count not priced as one turn:\n%s", out)
	}
}

func lastLine(s string) string {
	rows := strings.Split(strings.TrimSpace(s), "\n")
	return rows[len(rows)-1]
}
