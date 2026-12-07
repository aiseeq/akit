package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Against a live server (AKIT_CLICKHOUSE_TEST=1): --all --until through the database answers as the files do over
// what tlfeed wrote — with the starts it stores, with rows as loaded before them, after tlfeed --fill-starts, and
// over a table not migrated yet; only rows without a start read their first lines from raw.
func TestLiveDBUntilStarts(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := cmp.Or(os.Getenv("AKIT_CLICKHOUSE_URL"), "http://127.0.0.1:18123")
	e := fakeHome(t)
	day := time.Now().UTC().AddDate(0, 0, -1).Truncate(24 * time.Hour)
	since, until := day.Add(9*time.Hour), day.Add(11*time.Hour+30*time.Minute)
	e.now = day.Add(12 * time.Hour)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-other")
	head := func(at time.Time) string {
		return `{"type":"queue-operation","timestamp":"` + at.Format(time.RFC3339Nano) + `"}`
	}
	cases := []struct {
		rows  []string
		mtime time.Time
	}{
		{[]string{workRecord(t, "user", since.Add(-time.Hour), "EARLY", ""), workRecord(t, "user", since.Add(time.Hour), "INSIDE", "")}, since.Add(time.Hour + time.Second)},
		{[]string{workRecord(t, "user", since.Add(-time.Hour), "EARLY", ""), workRecord(t, "user", until.Add(time.Minute), "LATER", "")}, until.Add(time.Hour)},
		{[]string{head(until.Add(-500 * time.Millisecond)), workRecord(t, "user", until.Add(200*time.Millisecond), "AFTER", "")}, until.Add(400 * time.Millisecond)},
		{[]string{head(until.Add(70 * time.Minute)), workRecord(t, "user", until.Add(-time.Hour), "BEFORE", "")}, until.Add(2 * time.Hour)},
		{[]string{`{"type":"permission-mode"}`, workRecord(t, "user", until.Add(-time.Hour), "NO-HEAD", "")}, until.Add(time.Hour)},
	}
	for i, c := range cases {
		p := filepath.Join(dir, fmt.Sprintf("90000000-0000-4000-8000-%012d.jsonl", 950+i))
		writeWorkFile(t, p, c.rows)
		setMtime(t, p, c.mtime)
	}

	bin := filepath.Join(t.TempDir(), "tlfeed")
	if out, err := exec.Command("go", "build", "-o", bin, "../tlfeed").CombinedOutput(); err != nil {
		t.Fatalf("build tlfeed: %v\n%s", err, out)
	}
	db := fmt.Sprintf("tl_test_%08x", rand.Uint32())
	t.Cleanup(func() { liveQuery(t, base, "DROP DATABASE IF EXISTS "+db+" SYNC") })
	feed := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), bin, append(args, "--url", base, "--db", db, "--home", e.home, "--state", "")...)
		cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tlfeed %q: %v\n%s", args, err, out)
		}
	}
	feed("--once")
	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", db)

	windows := [][2]time.Time{{since, until}, {since, until.Add(time.Hour)}, {since, until.Add(-2 * time.Hour)}, {until, until.Add(time.Second)}}
	answer := func(stage string, raw bool) {
		t.Helper()
		for _, w := range windows {
			args := []string{"--all", "--role", "all", "--max", "0", "--project", "-home-x-other",
				"--since", w[0].Format(time.RFC3339Nano), "--until", w[1].Format(time.RFC3339Nano)}
			var trace bytes.Buffer
			e.dbTrace, e.fallback = &trace, &fallbackState{}
			e.backend = backendFiles
			fc, fo, fe := runTL(t, e, args...)
			e.backend = backendDB
			dc, do, de := runTL(t, e, args...)
			if fc != dc || fo != do || fe != de {
				t.Errorf("%s %q:\nfiles %d %q %q\ndatabase %d %q %q", stage, args, fc, fo, fe, dc, do, de)
			}
			if e.fallback.reason != "" || !strings.Contains(trace.String(), "tl: db events") {
				t.Errorf("%s %q: the server did not answer: %q\n%s", stage, args, e.fallback.reason, trace.String())
			}
			if got := strings.Contains(trace.String(), "tl: db files-start-"); got != raw && w[1].Equal(until) {
				t.Errorf("%s %q: raw read %t, want %t\n%s", stage, args, got, raw, trace.String())
			}
		}
	}
	answer("stored", false)
	liveQuery(t, base, fmt.Sprintf("INSERT INTO %[1]s.files SELECT * REPLACE (toDateTime64(0, 3, 'UTC') AS start_ts, 0 AS start_lines, ver + 1 AS ver) FROM %[1]s.files FINAL", db))
	answer("unfilled", true)
	feed("--fill-starts", "--fill-rate", "1000")
	answer("filled", false)
	liveQuery(t, base, fmt.Sprintf("ALTER TABLE %s.files DROP COLUMN start_lines, DROP COLUMN start_ts", db))
	answer("not migrated", true)
}
