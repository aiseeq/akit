package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// Against a live server: a files table made before start_ts and start_lines takes them from the schema, in the
// fresh layout, and its rows read as loaded before them: start_lines 0, which tl and --fill-starts take for unknown.
func TestLiveFilesStartMigration(t *testing.T) {
	t.Parallel()
	srv, fresh := liveServer(t)
	_, old := liveServer(t)
	exec := func(q string) {
		t.Helper()
		if _, err := srv.query(context.Background(), q, time.Minute); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, db := range []string{old, fresh} {
		exec(statements(db)[0])
	}
	for _, s := range statements(old) {
		if !strings.HasPrefix(s, "CREATE TABLE IF NOT EXISTS "+old+".files\n") {
			continue
		}
		var kept []string
		for l := range strings.SplitSeq(s, "\n") {
			if f := strings.Fields(l); len(f) == 0 || !slices.Contains([]string{"start_ts", "start_lines"}, f[0]) {
				kept = append(kept, l)
			}
		}
		exec(strings.Join(kept, "\n"))
	}
	exec("INSERT INTO " + old + ".files (file_id, path, lines, ver) VALUES (1, '/p.jsonl', 5, 1)")
	for _, db := range []string{old, fresh} {
		for _, s := range statements(db) {
			exec(s)
		}
	}
	layout := func(db string) string {
		return scalar(t, srv, "SELECT name, type FROM system.columns WHERE database = '"+db+"' AND table = 'files' ORDER BY position FORMAT TabSeparated")
	}
	if a, b := layout(old), layout(fresh); a != b || !strings.Contains(a, "start_lines") {
		t.Fatalf("migrated files differ from fresh ones\nmigrated:\n%s\nfresh:\n%s", a, b)
	}
	if got := scalar(t, srv, "SELECT toUnixTimestamp64Milli(start_ts), start_lines FROM "+old+".files FINAL FORMAT TabSeparated"); got != "0\t0" {
		t.Fatalf("a row loaded before the columns has %q", got)
	}
}
