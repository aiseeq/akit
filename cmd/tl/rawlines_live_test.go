package main

import (
	"bytes"
	"cmp"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// Against a live server: a search answers the same from event_lines as from raw, whether the loader wrote the rows with
// the lines or filled them after a loader without the table.
func TestLiveEventLines(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := cmp.Or(os.Getenv("AKIT_CLICKHOUSE_URL"), "http://127.0.0.1:18123")
	e := fakeHome(t)
	e.now = time.Now().UTC().Truncate(time.Second)
	at := e.now.Add(-20 * 24 * time.Hour)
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

	bin := dbtest.BuildTlfeed(t)
	db := fmt.Sprintf("tl_test_%08x", rand.Uint32())
	t.Cleanup(func() { liveQuery(t, base, "DROP DATABASE IF EXISTS "+db+" SYNC") })
	run := t.TempDir()
	feed := func(mode string) {
		t.Helper()
		cmd := exec.Command(bin, mode, "--url", base, "--db", db, "--home", e.home, "--state", "")
		cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+run, "XDG_STATE_HOME="+run)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tlfeed %s: %v\n%s", mode, err, out)
		}
	}
	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", db)
	e.connect = nil
	patterns := []string{"kill-guard", "kill.guard", "KILL_guard", "illguar", `quoted\\":\\"text`, `\\\\new`, "модел", "Удал.*модел", "удал(или|ены)", "straße", "strasse", "istanbul", "İstanbul", "ı",
		"ſtrange", "strange", "kelvin", `\\there`, "/usr/", "100%", "_under_", "%", "🙂", "ёлка", `line\\nnext`, "git push", `git\s+push`, "push|модел", `"name":"Bash".*python`, `"model": ?"model-[a-z]+`,
		`"signature":"`, "weigh", "longpath/end", "longpath", "(?-i)Kill_Guard", "(?-i)KILL_GUARD", "(?-i)модел", "(?-i)МОДЕЛ", "fi", "(?-i)FI", "nowhere-at-all", "x", ".",
		"в git", "не в", "не", "id", "is it", "в main", "step 42", "42 of", "git    push", "git   push", ": is", ":b is", "push far", "git push|не в", "коммит.*не в", "не вв", "(?-i)не в", "NO SUCH"}
	want := map[string]string{}
	answer := func(stage, asked string) {
		t.Helper()
		for _, pattern := range patterns {
			for _, since := range []string{"30d", "10d"} {
				var trace bytes.Buffer
				e.dbTrace = &trace
				code, out, errOut := runTL(t, e, "--all", "--since", since, "--role", "all", "--max", "0", "--raw", pattern)
				got := fmt.Sprintf("%d\n%s\n%s", code, out, errOut)
				if key := since + pattern; want[key] == "" {
					want[key] = got
				} else if got != want[key] {
					t.Errorf("%s, %s %q:\n%s\nwant\n%s", stage, since, pattern, got, want[key])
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
		}
	}
	feed("--once")
	liveQuery(t, base, fmt.Sprintf("INSERT INTO %[1]s.files SELECT * REPLACE (4294967295 AS el_from, ver + 1 AS ver) FROM %[1]s.files FINAL", db))
	answer("not filled", "raw-lines")
	liveQuery(t, base, "TRUNCATE TABLE "+db+".event_lines")
	feed("--once")
	answer("filled", "event-lines")
	feed("--check")
	liveQuery(t, base, "ALTER TABLE "+db+".event_lines MODIFY COMMENT ''")
	liveQuery(t, base, "ALTER TABLE "+db+".event_lines DROP INDEX pair")
	answer("before the index of pairs", "event-lines")
	liveQuery(t, base, "DROP DATABASE "+db+" SYNC")
	feed("--once")
	answer("written with the lines", "event-lines")
	feed("--check")
	if got := liveQuery(t, base, "SELECT countIf(raw LIKE '%Qk9YQk9Y%'), countIf(raw LIKE '%weigh%') FROM "+db+".event_lines"); strings.TrimSpace(got) != "0\t1" {
		t.Errorf("rows with base64 and with its line: %q, want 0 and 1", got)
	}
}

// Against a live server: the tokens of the indexes are those that LineWords and LinePairs tell.
func TestLiveLineTokens(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := cmp.Or(os.Getenv("AKIT_CLICKHOUSE_URL"), "http://127.0.0.1:18123")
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
		transcriptdb.LineWordsSQL, transcriptdb.LinePairsSQL, chStrings(lines)))
	for i, row := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		want := chStrings(indexTokens(wordIndex, lines[i])) + "\t" + chStrings(indexTokens(pairIndex, lines[i]))
		if row != want {
			t.Fatalf("%q:\n got %s\nwant %s", lines[i], row, want)
		}
	}
}
