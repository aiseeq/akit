package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTextAround(t *testing.T) {
	t.Parallel()
	const word = "СЛОВО"
	for _, c := range []struct {
		name, who, text, grep string
		n                     int
		want                  string
	}{
		{"at the start", "", "слово и всё после него", word, 5, "слово и вс…(+12)"},
		{"at the end", "", "всё до него слово", word, 5, "(+7)…него слово"},
		{"alone", "", "слово", word, 5, "слово"},
		{"in the middle", "", "абвгд слово ежзик", word, 3, "(+3)…гд слово еж…(+3)"},
		{"twice in one window", "", "яяяя слово бб слово юююю", word, 3, "(+2)…яя слово бб слово юю…(+2)"},
		{"windows that touch at a space", "", "слово12 456слово", word, 3, "слово12 456слово"},
		{"windows one character apart", "", "слово1234567слово", word, 3, "слово123…(+1)…567слово"},
		{"characters of two, three and four bytes", "", "1я€😀слово😀€я1", word, 3, "(+1)…я€😀слово😀€я…(+1)"},
		{"a huge window", "", "до слово после", word, int(^uint(0) >> 1), "до слово после"},
		{"lines and runs of spaces", "", "раз\n  слово\n\nдва", word, 20, "раз ⏎ слово ⏎ ⏎ два"},
		{"a pattern over two lines", "", "aaa foo\nbar bbb", `foo\nbar`, 2, "(+2)…a foo ⏎ bar b…(+2)"},
		{"from who into the text", "Bash", "git status --short", `^bash git`, 4, "git sta…(+11)"},
		{"in who only", "Bash", "0123456789012345", "bash", 4, "0123456789…(+6)"},
		{"in who and the space after it", "Bash", "0123456789012345", "bash ", 4, "0123456789…(+6)"},
		{"in who and in the text", "Bash", "0123456789 bash 0", "bash", 2, "(+9)…9 bash 0"},
	} {
		if got := textAround(c.who, c.text, regexp.MustCompile("(?i)"+c.grep), c.n, 10); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Wherever the edge of a window falls on a secret, its label stands whole or not at all, and nothing of the value shows.
func TestTextAroundHidesSecretsAtTheEdge(t *testing.T) {
	t.Parallel()
	body := "Q7wK2mXp9LzR4tVb8NcY"
	key := "sk" + "-proj-" + body
	re := regexp.MustCompile("слово")
	for _, text := range []string{"слово до " + key + " после", "перед " + key + " потом слово", key + " слово " + key, "слово " + key + " слово"} {
		for n := 1; n <= utf8.RuneCountInString(text); n++ {
			got := textAround("", text, re, n, 300)
			for i := 0; i+4 <= len(body); i++ {
				if strings.Contains(got, body[i:i+4]) {
					t.Fatalf("%d characters around: a piece of the key is in the output", n)
				}
			}
			if rest := hiddenLabel.ReplaceAllString(got, ""); strings.ContainsAny(rest, "[]") || strings.Contains(rest, "скрыто") {
				t.Fatalf("%d characters around: a cut label in %q", n, got)
			}
		}
	}
	// a word found inside a secret only: its label is what the window goes around
	got := textAround("", strings.Repeat("я", 50)+" "+key+" "+strings.Repeat("ю", 50), regexp.MustCompile("Q7wK"), 3, 10)
	if !strings.HasPrefix(got, "(+48)…яя [скрыто:") || !strings.HasSuffix(got, "] юю…(+48)") {
		t.Errorf("a match inside a secret: %q", got)
	}
	// a word of the label that stands in the text too is found in the text only
	got = textAround("", key+strings.Repeat("ю", 50)+" скрыто", regexp.MustCompile("скрыто"), 3, 10)
	if strings.Contains(got, "[") || !strings.HasSuffix(got, "…юю скрыто") {
		t.Errorf("a word of the label: %q", got)
	}
}

const aroundSession = "7a7a7a7a-0000-4000-8000-000000000007"

func TestDBAround(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	long := strings.Repeat("ж", 5000)
	paths = append(paths, writeReviewClaude(t, e, "-home-x-proj", aroundSession,
		userRecord("2026-10-25T09:00:00.000Z", "сосед "+long),
		userRecord("2026-10-25T09:01:00.000Z", long+" игла раз "+long),
		// three events of one line, two of one role
		`{"type":"assistant","timestamp":"2026-10-25T09:02:00.000Z","message":{"id":"m","role":"assistant","content":[`+
			`{"type":"text","text":"`+long+` игла два"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"игла три `+long+`"}},`+
			`{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"`+long+` игла четыре"}}]}}`))
	ch := newFakeCH(t, paths, map[string]int{})
	e.serve(t, ch)
	one, two := "7a7a7a7a:2 user (+4996)…жжжж игла раз жжжж…(+4996)", "7a7a7a7a:3 agent (+4996)…жжжж игла два"
	three, four := "7a7a7a7a:3 cmd Bash: игла три жжжж…(+4996)", "7a7a7a7a:3 cmd Bash: (+4996)…жжжж игла четыре"
	neighbour := "7a7a7a7a:1 user сосед жжжж…(+4996)"
	for _, c := range []struct {
		args      []string
		want, not []string
	}{
		{[]string{"7a7a7a7a", "--role", "all"}, []string{one, two, three, four}, []string{neighbour}},
		{[]string{"7a7a7a7a"}, []string{one, two}, []string{three}},
		{[]string{"--all", "--role", "all"}, []string{one, two, three, four}, nil},
		{[]string{"7a7a7a7a", "--raw", "tool_use"}, []string{two}, []string{one}},
		{[]string{"7a7a7a7a", "-C", "1", "--width", "10"}, []string{neighbour, one, two}, nil},
		{[]string{"7a7a7a7a", "--role", "all", "--max", "3"}, []string{two, three, four, "1 earlier not shown"}, []string{one}},
		{[]string{"7a7a7a7a", "--role", "all", "--max", "1"}, []string{four, "3 earlier not shown"}, []string{one, two, three}},
	} {
		args := append(slices.Clone(c.args), "--grep", "Игла (раз|два|три|четыре)", "--around", "5")
		code, out, errOut := runTL(t, e, args...)
		if code != 0 {
			t.Errorf("%q: exit %d: %s", args, code, errOut)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w+"\n") && !strings.Contains(out, w+" (") {
				t.Errorf("%q: no %q in\n%s", args, w, shortOutput(out))
			}
		}
		for _, w := range c.not {
			if strings.Contains(out, w) {
				t.Errorf("%q: %q in\n%s", args, w, shortOutput(out))
			}
		}
	}
	if last := ch.textPairs[len(ch.textPairs)-1]; strings.Count(last, "(") != 1 {
		t.Errorf("--max 1 read the texts of %s", last)
	}
	if ch.eventRunes = slices.DeleteFunc(ch.eventRunes, func(n int) bool { return n == 0 }); len(ch.eventRunes) > 0 {
		t.Errorf("the listing query of --around brought texts of %v characters: only the shown ones are read", ch.eventRunes)
	}
}

// A record loaded twice gives two equal events; both are cut.
func TestDBAroundRecordLoadedTwice(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	paths = append(paths, writeReviewClaude(t, e, "-home-x-proj", aroundSession, userRecord("2026-10-25T09:00:00.000Z", "long start needle")))
	ch := newFakeCH(t, paths, map[string]int{})
	for _, f := range ch.files {
		if strings.Contains(f.path, aroundSession) {
			f.events = append(f.events, f.events...)
		}
	}
	e.serve(t, ch)
	code, out, errOut := runTL(t, e, "7a7a7a7a", "--grep", "needle", "--around", "3")
	if want := "7a7a7a7a:1 user (+8)…rt needle"; code != 0 || strings.Count(out, want) != 2 {
		t.Errorf("exit %d, want %q twice in\n%s%s", code, want, out, errOut)
	}
}

// An event whose row the second read does not give is an error, not an event without a text.
func TestDBAroundTextGone(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	ch.gone = true
	e.serve(t, ch)
	code, out, errOut := runTL(t, e, "--all", "--role", "all", "--grep", ".", "--around", "3")
	if code == 0 || out != "" || !strings.Contains(errOut, "is gone between two reads") {
		t.Errorf("exit %d: %s%s", code, shortOutput(out), errOut)
	}
}

func TestAroundCombinations(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	for want, args := range map[string][]string{
		"--around works with --grep":       {"--raw", "x", "--around", "5"},
		"--around and --usage":             {"--grep", "x", "--around", "5", "--usage"},
		"--around needs a number > 0":      {"--grep", "x", "--around", "0"},
		"--around needs a number >= 0":     {"--grep", "x", "--around", "-1"},
		"--role, --around or -C":           {"--all", "--worktime", "--grep", "x", "--around", "5"},
		"--wait cannot be used with event": {"--wait", "go", "--grep", "x", "--around", "5"},
		"--json cannot be used with":       {"--json", "--raw", "x", "--grep", "x", "--around", "5"},
	} {
		if _, err := parseArgs(args, e.now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want %q", args, err, want)
		}
	}
	code, _, errOut := runTL(t, e, "7a7a7a7a:2", "--grep", "x", "--around", "5")
	if code != exitUsage || !strings.Contains(errOut, "REF combined with --around") {
		t.Errorf("REF: exit %d: %s", code, errOut)
	}
}
