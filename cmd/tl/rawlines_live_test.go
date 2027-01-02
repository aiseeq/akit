package main

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// Against a live server: a search answers the same from event_lines as from raw, whether the loader wrote the rows with
// the lines or filled them after a loader without the table.
func TestLiveEventLines(t *testing.T) {
	base := dbtest.Live(t)
	e := fakeHome(t)
	e.now = time.Now().UTC().Truncate(time.Second)
	at := e.now.Add(-20 * 24 * time.Hour)
	// before the days asked for, and within those the database keeps: tl does not ask it about older ones
	shiftHome(t, e.home, time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), e.now.AddDate(0, 0, -40))
	var rows []string
	for i, text := range []string{"kill-guard stops it", "Kill_Guard, KILL.GUARD", "skillguarded", `say "quoted":"text" and C:\new\table`, "Удалили старую модель", "модели удалены",
		"straße STRASSE", "İstanbul istanbul ı", "ſtrange Kelvin", "tab\there", "a/usr/bin b", "100% _under_ x", "emoji 🙂 end", "Ёлка ёлка", "line\nnext line", "\x02", "git   push", "git push", "FİX", "FIX",
		"коммит в git, не в main", "нив gitlab", "не важно", "step 42 of 7", "step 43 of 7", "a:b is it", "is this it", "git    push far",
		`{"data":"` + strings.Repeat("/srv/longpath", 20) + `/end","n":1}`, "data:image/png;base64," + strings.Repeat("iVBO", 50)} {
		rows = append(rows, workRecord(t, "user", at.Add(time.Duration(i)*24*time.Hour), text, ""))
	}
	rows = append(rows, `{"type":"assistant","timestamp":"`+e.now.Add(-time.Hour).Format(time.RFC3339Nano)+`","message":{"role":"assistant","model":"model-one","content":[`+
		`{"type":"thinking","thinking":"weigh it","signature":"`+strings.Repeat("Qk9Y", 100)+`"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"python3 x.py"}}]}}`)
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-other", "90000000-0000-4000-8000-000000000960.jsonl")
	writeWorkFile(t, path, rows)
	setMtime(t, path, e.now.Add(-time.Minute))

	feed := dbtest.NewLoader(t, base, e.home)
	db := feed.DB
	e.connect = nil
	patterns := []string{"kill-guard", "kill.guard", "KILL_guard", "illguar", `quoted\\":\\"text`, `\\\\new`, "модел", "Удал.*модел", "удал(или|ены)", "straße", "strasse", "istanbul", "İstanbul", "ı",
		"ſtrange", "strange", "kelvin", `\\there`, "/usr/", "100%", "_under_", "%", "🙂", "ёлка", `line\\nnext`, "git push", `git\s+push`, "push|модел", `"name":"Bash".*python`, `"model": ?"model-[a-z]+`,
		`"signature":"`, "weigh", "longpath/end", "longpath", "(?-i)Kill_Guard", "(?-i)KILL_GUARD", "(?-i)модел", "(?-i)МОДЕЛ", "fi", "(?-i)FI", "nowhere-at-all", "x", ".",
		"в git", "не в", "не", "id", "is it", "в main", "step 42", "42 of", "git    push", "git   push", ": is", ":b is", "push far", "git push|не в", "коммит.*не в", "не вв", "(?-i)не в", "NO SUCH"}
	var want sync.Map // the answer of the first stage to a pattern since a day
	ask := func(t *testing.T, stage, asked, pattern, since string) {
		e := e
		var trace bytes.Buffer
		e.dbTrace = &trace
		code, out, errOut := runTL(t, e, "--all", "--since", since, "--role", "all", "--max", "0", "--raw", pattern)
		got := fmt.Sprintf("%d\n%s\n%s", code, out, errOut)
		if first, seen := want.LoadOrStore(since+pattern, got); seen && got != first {
			t.Errorf("%s, %s %q:\n%s\nwant\n%s", stage, since, pattern, got, first)
		}
		_, few, _ := runTL(t, e, "--all", "--since", since, "--role", "all", "--max", "2", "--raw", pattern)
		all := listed(out)
		if last := all[max(0, len(all)-2):]; !slices.Equal(listed(few), last) || strings.Contains(few, fmt.Sprintf("; %d earlier not shown", len(all)-2)) != (len(all) > 2) {
			t.Errorf("%s, %s %q, --max 2: %s\nwant the end of\n%s", stage, since, pattern, few, out)
		}
		if code > exitNone || !strings.Contains(trace.String(), "tl: db "+asked) {
			t.Errorf("%s, %s %q: code %d, want a query %s\n%s%s", stage, since, pattern, code, asked, errOut, trace.String())
		}
	}
	// the patterns of a stage go side by side, the stages one after another: each changes the tables
	answer := func(stage, asked string) {
		t.Helper()
		t.Run(stage, func(t *testing.T) {
			for _, pattern := range patterns {
				t.Run(pattern, func(t *testing.T) {
					t.Parallel()
					ask(t, stage, asked, pattern, "30d")
					ask(t, stage, asked, pattern, "10d")
				})
			}
		})
	}
	feed.Run(t, "--once")
	liveQuery(t, base, fmt.Sprintf("INSERT INTO %[1]s.files SELECT * REPLACE (4294967295 AS el_from, ver + 1 AS ver) FROM %[1]s.files FINAL", db))
	answer("not filled", "raw-lines")
	liveQuery(t, base, "TRUNCATE TABLE "+db+".event_lines")
	feed.Run(t, "--once")
	answer("filled", "event-lines")
	feed.Run(t, "--check")
	liveQuery(t, base, "ALTER TABLE "+db+".event_lines MODIFY COMMENT ''")
	liveQuery(t, base, "ALTER TABLE "+db+".event_lines DROP INDEX piece")
	answer("before the index of pieces", "event-lines")
	liveQuery(t, base, "DROP DATABASE "+db+" SYNC")
	feed.Run(t, "--once")
	answer("written with the lines", "event-lines")
	feed.Run(t, "--check")
	if got := liveQuery(t, base, "SELECT countIf(raw LIKE '%Qk9YQk9Y%'), countIf(raw LIKE '%weigh%') FROM "+db+".event_lines"); strings.TrimSpace(got) != "0\t1" {
		t.Errorf("rows with base64 and with its line: %q, want 0 and 1", got)
	}
}

// Against a live server: the tokens of the indexes are those that the searches of tests take.
func TestLiveLineTokens(t *testing.T) {
	base := dbtest.Live(t)
	rnd := rand.New(rand.NewPCG(3, 4))
	parts := []string{" ", " ", ", ", `"`, `":`, `\n`, `\"`, "'", "[", "/", "-", "_", ".", ":", "a", "b", "git", "Push", "42", "7", "в", "Не", "—", "é", "🙂", "S", "Q", "\x02", "\x7f", "{", "`", "@"}
	var lines []string
	for range 3000 {
		var b strings.Builder
		for range 1 + rnd.IntN(12) {
			b.WriteString(parts[rnd.IntN(len(parts))])
		}
		lines = append(lines, b.String())
	}
	got := liveQuery(t, base, fmt.Sprintf("SELECT toString(tokens(%s, 'splitByNonAlpha')), toString(%s) FROM (SELECT arrayJoin(range(length(%[3]s))) AS i, %[3]s[i + 1] AS raw) ORDER BY i FORMAT TabSeparatedRaw",
		transcriptdb.LineWordsSQL, transcriptdb.LinePiecesSQL, chStrings(lines)))
	for i, row := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		want := chStrings(lineWords(lines[i])) + "\t" + chStrings(linePieces(lines[i]))
		if row != want {
			t.Fatalf("%q:\n got %s\nwant %s", lines[i], row, want)
		}
	}
}

// TestLiveGrepOverTheIndex: over a table with the text index on hay a condition of --grep gives the events that Go's
// regexp gives, whether it asks the dictionary of the index or reads hay.
func TestLiveGrepOverTheIndex(t *testing.T) {
	base := dbtest.Live(t)
	db := fmt.Sprintf("tl_grep_%d", os.Getpid())
	liveQuery(t, base, "CREATE DATABASE "+db)
	t.Cleanup(func() { liveQuery(t, base, "DROP DATABASE "+db+" SYNC") })
	liveQuery(t, base, "CREATE TABLE "+db+".events (file_id UInt64, line UInt32, seq UInt64, who LowCardinality(String), text String, "+
		"hay String MATERIALIZED lowerUTF8(concat(who, ' ', text)), INDEX hay_ng hay TYPE text(tokenizer = ngrams(3))) ENGINE = MergeTree ORDER BY (file_id, line)")
	rnd := rand.New(rand.NewPCG(8, 9))
	parts := []string{" ", " ", "Б", "в", "Не", "x", "X", "%", "_", `\`, "'", "id", "ID", "tk", "error", "Маска", "İ", "ı", "ſ", "\u212A", "σ", "Σ", "é", "🙂", "\n", "\t", "7", "100%_", "-"}
	piece := func(most int) string {
		var b strings.Builder
		for range rnd.IntN(most + 1) {
			b.WriteString(parts[rnd.IntN(len(parts))])
		}
		return b.String()
	}
	var whos, texts []string
	for range 4000 {
		whos = append(whos, []string{"", "", "Bash", "x"}[rnd.IntN(4)])
		texts = append(texts, piece(1+rnd.IntN(8)))
	}
	rows := fmt.Sprintf("SELECT 1, i + 1, 0, %s[i + 1], %s[i + 1] FROM (SELECT number AS i FROM numbers(%d))", chStrings(whos), chStrings(texts), len(texts))
	liveQuery(t, base, "INSERT INTO "+db+".events (file_id, line, seq, who, text) "+rows)
	patterns := []string{"x", "б", "%", "_", `\\`, "'", "не", "id", " %", " x", "x ", "tk", "100%_", "маска", "error", "x|не", "id.*error", "ſ", "k", "s", "task", "İ", "i", "😀"}
	for range 60 {
		patterns = append(patterns, regexp.QuoteMeta(piece(3)))
	}
	found := 0
	for _, pattern := range patterns {
		re := regexp.MustCompile("(?i)" + pattern)
		var want []string
		either := map[string]bool{} // events that match by another form of a letter alone
		for i, text := range texts {
			text, line := whos[i]+" "+text, strconv.Itoa(i+1)
			if match := re.MatchString(text); match != re.MatchString(asGrepSees(text, pattern)) {
				either[line] = true
			} else if match {
				want = append(want, line)
			}
		}
		found += len(want)
		for _, many := range []bool{true, false} {
			cond, params, err := grepCondition(pattern, many)
			if err != nil {
				t.Fatal(err)
			}
			q := url.Values{"database": {db}}
			for name, value := range params {
				q.Set("param_"+name, value)
			}
			got := liveQuery(t, base+"/?"+q.Encode(), "SELECT arrayStringConcat(arraySort(x -> toUInt32(x), groupArray(toString(line))), ' ') FROM events WHERE "+cond)
			lines := slices.DeleteFunc(strings.Fields(got), func(line string) bool { return either[line] })
			if !slices.Equal(lines, want) {
				t.Errorf("%q, many %t: %s\n got %.300q\nwant %.300q", pattern, many, cond, lines, want)
			}
		}
	}
	if found < 1000 {
		t.Errorf("the test proves little: %d events found", found)
	}
}
