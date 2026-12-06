package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// searchCaseSession is the session of the search cases: user replies around the edges of a window, a regular
// expression of alternatives, .* and Cyrillic that some of them match and some only nearly do, the same words from
// an agent and from a subagent, and usage records on both sides of the start of a one-day window before e.now.
const searchCaseSession = "5e5e5e5e-0000-4000-8000-00000000000b"

// searchCaseGrep has the shape of a search of one's own quotes: a stem, a stem before any of several words, and
// any of several words before the stem.
const searchCaseGrep = "списк|удал.*(gizmo|гизмо|модел)|(gizmo|гизмо).*удал"

func writeSearchCaseSession(t *testing.T, e env) []string {
	t.Helper()
	usageAt := func(at, msgID, model, text string, out int64) string {
		return strings.Replace(usageRecord(msgID, model, text, 3, 0, 100, out), "2026-10-25T10:00:00Z", at, 1)
	}
	main := writeReviewClaude(t, e, "-home-x-proj", searchCaseSession,
		userRecord("2026-10-23T20:00:00.000Z", "удалить модель целиком"),
		userRecord("2026-10-24T05:59:59.999Z", "списки до окна"),
		userRecord("2026-10-24T06:00:00.000Z", "Списки на границе окна"),
		userRecord("2026-10-24T07:00:00.000Z", "удали старую модель"),
		agentRecord("2026-10-24T07:01:00.000Z", "удаляю модель, как просили"),
		userRecord("2026-10-24T07:02:00.000Z", "ГИЗМО больше не нужен, удаляй"),
		userRecord("2026-10-24T07:03:00.000Z", "модель удалена вчера"),
		userRecord("2026-10-24T07:04:00.000Z", "удали\nмодель-сироту"),
		userRecord("2026-10-24T07:05:00.000Z", "gizmo: списка дел нет"),
		userRecord("2026-10-24T07:06:00.000Z", "удалённые ключи"),
		// one of the words without the stem after it, though with the letters of the prefilter of the stem (у…ал)
		userRecord("2026-10-24T07:07:00.000Z", "гизмо у нас остался"),
		userRecord("2026-10-25T09:00:00.000Z", "списки ровно на конце окна"),
		userRecord("2026-10-25T09:00:00.001Z", "списки после окна"),
		usageAt("2026-10-23T20:00:01Z", "u1", "claude-haiku-4-5", "ответ за двое суток", 11),
		usageAt("2026-10-24T11:59:59.999Z", "u2", "claude-haiku-5-5", "ответ за миг до суток", 12),
		usageAt("2026-10-24T12:00:00Z", "u3", "claude-opus-4-5", "ответ ровно в начале суток", 13),
		usageAt("2026-10-25T08:00:00Z", "u4", "claude-sonnet-4-5", "ответ внутри суток", 14),
	)
	sub := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", searchCaseSession, "subagents", "agent-e5e5e5e5.jsonl")
	writeWorkFile(t, sub, []string{
		userRecord("2026-10-24T08:00:00.000Z", "списка задач субагенту"),
		agentRecord("2026-10-24T08:00:10.000Z", "готов"),
	})
	if err := os.WriteFile(strings.TrimSuffix(sub, ".jsonl")+".meta.json", []byte(`{"description":"Synthetic case subagent"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{main, sub}
}

// searchCase is a form the database path must print as the files do, and what the files print for it: what it
// finds, and what is near it in text, role, kind or time and must not be found.
type searchCase struct {
	args      []string
	want, not []string
}

var searchCaseWindow = []string{"--since", "2026-10-24 06:00", "--until", "2026-10-25 09:00", "--role", "user", "--grep", searchCaseGrep}

var searchCases = []searchCase{
	{
		args: append([]string{"--all", "--no-subagents"}, searchCaseWindow...),
		want: []string{"Списки на границе окна", "удали старую модель", "ГИЗМО больше не нужен", "gizmo: списка дел нет", "списки ровно на конце окна"},
		not: []string{"удалить модель целиком", "списки до окна", "удаляю модель", "модель удалена вчера", "сироту", "удалённые ключи",
			"гизмо у нас остался", "списки после окна", "субагенту"},
	},
	{
		args: append([]string{"--all", "--max", "0"}, searchCaseWindow...),
		want: []string{"Списки на границе окна", "списка задач субагенту", "списки ровно на конце окна"},
		not:  []string{"списки до окна", "удаляю модель", "модель удалена вчера", "гизмо у нас остался", "списки после окна"},
	},
	{
		args: []string{"--all", "--usage", "--since", "1d"},
		// of the four replies of the session the two from the start of the day before now on: 13 and 14 output
		want: []string{"\n5e5e5e5e\t2\t6\t0\t200\t27\t"},
	},
}

// The search cases print on the database what they print on the files, next to the corpus of TestDBPrintsAsFiles:
// a regular expression of alternatives, .* and Cyrillic in a window of user replies with and without subagents,
// and the usage of the day before now. The files find what each case must find and nothing it must not, so that
// the same answer of the database is not two empty or two wrong ones.
func TestDBSearchCasesPrintAsFiles(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	paths = append(paths, writeSearchCaseSession(t, e)...)
	ch := newFakeCH(t, paths, map[string]int{})
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	forms := make([][]string, 0, len(searchCases))
	for _, c := range searchCases {
		forms = append(forms, c.args)
	}
	printsAsFiles(t, e, ch, forms, func(args []string, out string) {
		c := searchCases[slices.IndexFunc(searchCases, func(c searchCase) bool { return slices.Equal(c.args, args) })]
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("files %q: no %q in\n%s", c.args, w, out)
			}
		}
		for _, n := range c.not {
			if strings.Contains(out, n) {
				t.Errorf("files %q: %q found in\n%s", c.args, n, out)
			}
		}
	})
	if !slices.Contains(ch.requests(), "usage") || !slices.Contains(ch.requests(), "events") {
		t.Errorf("queries %v", ch.requests())
	}
}
