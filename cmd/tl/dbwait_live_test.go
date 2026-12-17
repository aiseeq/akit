package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// liveQuery sends q to the live server and gives its answer.
func liveQuery(t *testing.T, base, q string) string {
	t.Helper()
	resp, err := http.Post(base+"/", "text/plain", strings.NewReader(q))
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %s %s", q, resp.Status, body)
	}
	return strings.TrimSpace(string(body))
}

// shiftHome moves the transcripts under home from the day from to the day to: the times in their lines, the times in
// milliseconds of the completions, and the dates in their paths.
func shiftHome(t *testing.T, home string, from, to time.Time) {
	t.Helper()
	delta := to.Sub(from)
	ms := regexp.MustCompile(`"(started|completed)_at_ms":(\d+)`)
	var paths []string
	if err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".jsonl") {
			paths = append(paths, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.ReplaceAll(data, []byte(from.Format("2006-01-02")), []byte(to.Format("2006-01-02")))
		data = ms.ReplaceAllFunc(data, func(m []byte) []byte {
			sub := ms.FindSubmatch(m)
			n, _ := strconv.ParseInt(string(sub[2]), 10, 64)
			if n == 0 {
				return m
			}
			return fmt.Appendf(nil, `"%s_at_ms":%d`, sub[1], n+delta.Milliseconds())
		})
		moved := strings.ReplaceAll(path, from.Format("2006-01-02"), to.Format("2006-01-02"))
		moved = strings.ReplaceAll(moved, from.Format("/2006/01/02/"), to.Format("/2006/01/02/"))
		if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
			t.Fatal(err)
		}
		if moved != path {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(moved, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Against a live server (AKIT_CLICKHOUSE_TEST=1, as the tests of tlfeed, which fills the database here): the queries of
// --wait and --wait-all run on the server over what the loader wrote and match the expected wait times; rows of other
// generations change nothing. For --wait-all a call before the window that shares an id with one in it, or with such a
// call, or a poll answered in it, is read from the records with it; a command line without records, as if loaded before
// the table, that shares a call id of Claude or of Codex or a message with the records sends its transcript to its
// lines, and one that does not leaves its transcript to the records. The corpus is moved to yesterday, so that the
// loader keeps its rows within retention.
func TestLiveDBWait(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := cmp.Or(os.Getenv("AKIT_CLICKHOUSE_URL"), "http://127.0.0.1:18123")
	e, files, _ := waitCorpus(t)
	files["early-repeated"] = writeReviewClaude(t, e, "-home-x-proj", "00000042-0000-4000-8000-000000000001",
		earlyUse("08:00:00", "m1", "k1"), earlyUse("10:20:00", "m2", "k1"), earlyOut("10:20:10", "k1"))
	files["early-answered"] = writeReviewClaude(t, e, "-home-x-proj", "00000043-0000-4000-8000-000000000001",
		earlyUse("08:00:00", "m1", "k1"), earlyOut("08:00:10", "k1"), earlyUse("10:20:00", "m2", "k2"), earlyOut("10:20:10", "k2"))
	files["early-chain"] = writeReviewClaude(t, e, "-home-x-proj", "00000049-0000-4000-8000-000000000001",
		earlyUse("07:00:00", "m0", "k1"), earlyUse("08:59:00", "m1", "k1"), earlyUse("10:20:00", "m1", "k2"), earlyOut("10:20:05", "k1"), earlyOut("10:20:10", "k2"))
	files["early-poll"] = filepath.Join(e.home, ".local", "state", "worker", "t48", "codex", "sessions", "2026", "10", "25",
		"rollout-2026-10-25T08-50-00-00000048-0000-7000-8000-000000000001.jsonl")
	codexLong := func(at, id string) string { return codexExecRow(at, id, fmt.Sprintf(codexStart, "long")) }
	codexRunning := func(at, id string) string {
		return codexExecOutput(t, at, id, `{"wall_time_seconds":30.0,"session_id":68634,"output":""}`)
	}
	writeWorkFile(t, files["early-poll"], []string{`{"timestamp":"2026-10-25T08:50:00Z","type":"session_meta","payload":{"id":"cp"}}`,
		codexLong("08:58:00", "p1"), codexRunning("08:58:30", "p1"), codexExecRow("08:59:30", "p2", fmt.Sprintf(codexPoll, 68634)), codexExecOutput(t, "09:03:00", "p2", "done\n"),
		codexLong("10:20:00", "w1"), codexRunning("10:20:30", "w1"), codexExecRow("10:20:31", "w2", fmt.Sprintf(codexPoll, 68634)), codexExecOutput(t, "10:21:00", "w2", "done\n")})
	// the records of these begin at their third line
	files["before-table"] = writeReviewClaude(t, e, "-home-x-proj", "00000044-0000-4000-8000-000000000001",
		earlyUse("06:00:00", "m0", "k0"), earlyOut("06:00:10", "k0"), earlyUse("08:00:00", "m1", "k1"), earlyOut("08:00:10", "k1"), earlyUse("10:20:00", "m2", "k2"), earlyOut("10:20:10", "k2"))
	files["before-table-shared"] = writeReviewClaude(t, e, "-home-x-proj", "00000045-0000-4000-8000-000000000001",
		earlyUse("06:00:00", "m0", "k2"), earlyUse("07:00:00", "m1", "k0"), earlyUse("08:00:00", "m1", "k1"), earlyOut("08:00:10", "k1"), earlyUse("10:20:00", "m2", "k2"), earlyOut("10:20:10", "k2"))
	files["before-table-message"] = writeReviewClaude(t, e, "-home-x-proj", "00000046-0000-4000-8000-000000000001",
		earlyUse("06:00:00", "m2", "k8"), earlyOut("06:00:10", "k8"), earlyUse("08:00:00", "m1", "k1"), earlyOut("08:00:10", "k1"), earlyUse("10:20:00", "m2", "k2"), earlyOut("10:20:10", "k2"))
	// its third line is taken for its message, and its first shares the id of that call
	files["before-table-taken"] = writeReviewClaude(t, e, "-home-x-proj", "00000050-0000-4000-8000-000000000001",
		earlyUse("06:00:00", "m0", "k1"), earlyOut("06:00:10", "k1"), earlyUse("08:59:00", "m1", "k1"), earlyUse("10:20:00", "m1", "k2"), earlyOut("10:20:10", "k2"))
	// its third line is taken for its id, and its first shares the message of that call
	files["before-table-taken-message"] = writeReviewClaude(t, e, "-home-x-proj", "00000051-0000-4000-8000-000000000001",
		earlyUse("06:00:00", "m5", "k0"), earlyOut("06:00:10", "k0"), earlyUse("08:00:00", "m5", "k2"), earlyUse("10:20:00", "m2", "k2"), earlyOut("10:20:10", "k2"))
	files["before-table-codex"] = filepath.Join(e.home, ".local", "state", "worker", "t47", "codex", "sessions", "2026", "10", "25",
		"rollout-2026-10-25T10-00-00-00000047-0000-7000-8000-000000000001.jsonl")
	codexRun := func(at, id string) string {
		return codexExecRow(at, id, fmt.Sprintf("await tools.exec_command({cmd:%q})", waitProgram+" run"))
	}
	writeWorkFile(t, files["before-table-codex"], []string{`{"timestamp":"2026-10-25T06:00:00Z","type":"session_meta","payload":{"id":"cx"}}`,
		codexRun("06:00:00", "cx2"), codexRun("08:00:00", "cx1"), codexExecOutput(t, "08:00:10", "cx1", "ok\n"), codexRun("10:20:00", "cx2"), codexExecOutput(t, "10:20:10", "cx2", "ok\n")})
	from := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	day := time.Now().UTC().AddDate(0, 0, -1).Truncate(24 * time.Hour)
	shiftHome(t, e.home, from, day)
	e.now = e.now.Add(day.Sub(from))
	shifted := func(path string) string {
		path = strings.ReplaceAll(path, from.Format("2006-01-02"), day.Format("2006-01-02"))
		return strings.ReplaceAll(path, from.Format("/2006/01/02/"), day.Format("/2006/01/02/"))
	}
	names := map[string]string{}
	for name, path := range files {
		names[shifted(path)] = name
	}
	var paths []string
	for path := range names {
		paths = append(paths, path)
	}
	ch := newFakeCH(t, paths, nil)
	bin := filepath.Join(t.TempDir(), "tlfeed")
	if out, err := exec.Command("go", "build", "-o", bin, "../tlfeed").CombinedOutput(); err != nil {
		t.Fatalf("build tlfeed: %v\n%s", err, out)
	}
	db := fmt.Sprintf("tl_test_%08x", rand.Uint32())
	t.Cleanup(func() { liveQuery(t, base, "DROP DATABASE IF EXISTS "+db+" SYNC") })
	feed := exec.CommandContext(context.Background(), bin, "--once", "--url", base, "--db", db, "--home", e.home, "--state", "")
	feed.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir())
	if out, err := feed.CombinedOutput(); err != nil {
		t.Fatalf("tlfeed --once: %v\n%s", err, out)
	}
	liveQuery(t, base, fmt.Sprintf("DELETE FROM %[1]s.wait_calls WHERE file_id IN (SELECT file_id FROM %[1]s.files FINAL WHERE match(path, '0000004[4-7]-0000-|0000005[01]-0000-')) AND line < 3", db))
	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", db)
	dbWaitPause = time.Millisecond
	t.Cleanup(func() { dbWaitPause = 500 * time.Millisecond })

	forms := slices.Clone(waitForms)
	forms = append(forms, []string{"--all", "--since", "2026-10-25T10:00:00Z", "--wait-all"}, []string{"--all", "--codex", "--since", "2026-10-25T10:00:00Z", "--wait-all"}, []string{"--all", "--since", "2026-10-25T10:00:00Z", "--wait", waitProgram})
	for i, args := range forms {
		forms[i] = slices.Clone(args)
		for j, a := range forms[i] {
			forms[i][j] = strings.ReplaceAll(a, from.Format("2006-01-02"), day.Format("2006-01-02"))
		}
	}
	read := regexp.MustCompile(`(?m)^tl: db wait lines of (.+?): `)
	answer := func() []string { // the transcripts each form reads the lines of
		t.Helper()
		var all []string
		for _, args := range forms {
			var trace bytes.Buffer
			e.dbTrace = &trace
			want, got := expectedWait(t, e, ch.files, args...), waitAnswer(t, e, args...)
			if got != want {
				t.Errorf("%q:\nexpected: %s\ndb: %s", args, want, got)
			}
			if strings.Contains(trace.String(), "wait lines of all:") {
				t.Errorf("%q: failed wait records: %s", args, trace.String())
			}
			var lines []string
			for _, m := range read.FindAllStringSubmatch(trace.String(), -1) {
				lines = append(lines, cmp.Or(names[m[1]], m[1]))
			}
			slices.Sort(lines)
			all = append(all, fmt.Sprintf("%q: %v", args, slices.Compact(lines)))
		}
		return all
	}
	before := answer()
	for i, args := range forms {
		if !slices.Contains(args, "--wait-all") || !slices.Contains(args, day.Format("2006-01-02")+"T10:00:00Z") {
			continue
		}
		if strings.Contains(before[i], "early-") ||
			!strings.Contains(before[i], "before-table-shared") || !strings.Contains(before[i], "before-table-message") || !strings.Contains(before[i], "before-table-taken ") || !strings.Contains(before[i], "before-table-taken-message") ||
			strings.Contains(before[i], "before-table ") || strings.Contains(before[i], "before-table]") ||
			strings.Contains(before[i], "before-table-codex") != slices.Contains(args, "--codex") {
			t.Errorf("the lines of the early calls: %s", before[i])
		}
	}
	for _, line := range before {
		if strings.Contains(line, " plain") || strings.Contains(line, "[plain") {
			t.Errorf("the records of plain were not taken: %s", line)
		}
	}
	// rows of another generation and of none, with other commands: the queries do not take them
	liveQuery(t, base, fmt.Sprintf("INSERT INTO %[1]s.wait_calls SELECT * REPLACE (gen + 1 AS gen, concat('x', command) AS command, concat('x', call_id) AS call_id) FROM %[1]s.wait_calls", db))
	liveQuery(t, base, fmt.Sprintf("INSERT INTO %[1]s.wait_calls SELECT * REPLACE (18446744073709551615 AS gen, concat('y', command) AS command) FROM %[1]s.wait_calls WHERE gen IN (SELECT gen FROM %[1]s.files FINAL)", db))
	if after := answer(); !slices.Equal(after, before) {
		t.Errorf("rows of other generations changed what is read:\nbefore %q\nafter  %q", before, after)
	}
}
