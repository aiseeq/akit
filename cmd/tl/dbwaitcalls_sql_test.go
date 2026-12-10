package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestWaitCompletedSQLAgainstClickHouseLocal(t *testing.T) {
	bin := os.Getenv("AKIT_CLICKHOUSE_BIN")
	if bin == "" {
		t.Skip("AKIT_CLICKHOUSE_BIN is unset")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("AKIT_CLICKHOUSE_BIN %q is unavailable: %v", bin, err)
	}
	params := strings.NewReplacer(
		"{files:Array(UInt64)}", "[1]", "{lines:Array(UInt64)}", "[2]", "{gens:Array(UInt64)}", "[7]",
		"{ver:UInt16}", "1", "{first:Array(UInt64)}", "[1]", "{retained:DateTime64(3, 'UTC')}", "toDateTime64('2026-01-01 00:00:00', 3, 'UTC')",
	)
	covered := "file_id IN (SELECT file_id FROM wait_complete_files FINAL WHERE parser_ver = {ver:UInt16} AND gen = transform(file_id, {files:Array(UInt64)}, {gens:Array(UInt64)}, toUInt64(0)) AND lines >= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0)))"
	base := `CREATE TABLE events (ts DateTime64(3, 'UTC'), file_id UInt64, kind LowCardinality(String), line UInt32, role Enum8('user' = 1, 'ask' = 2, 'peer' = 3, 'agent' = 4, 'think' = 5, 'cmd' = 6, 'out' = 7, 'attach' = 8, 'note' = 9)) ENGINE=MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (role, kind, file_id, line) SETTINGS index_granularity=1024;
CREATE TABLE wait_calls (ver UInt16, file_id UInt64, line UInt32, seq UInt16, rec Enum8('cmd' = 1, 'out' = 2, 'done' = 3), ts DateTime64(3, 'UTC'), gen UInt64, command String) ENGINE=MergeTree PARTITION BY (ver, toYYYYMM(ts)) ORDER BY (file_id, line, seq, rec) SETTINGS index_granularity=1024;
CREATE TABLE wait_complete_files (file_id UInt64, gen UInt64, lines UInt32, parser_ver UInt16, ver UInt64) ENGINE=ReplacingMergeTree(ver) ORDER BY file_id;
INSERT INTO events (ts, file_id, kind, line, role) VALUES ('2026-01-02 00:00:00', 1, 'codex', 2, 'cmd');
INSERT INTO wait_calls (ver, file_id, line, seq, rec, ts, gen, command) VALUES (1, 1, 2, 0, 'done', '2026-01-02 00:00:00', 7, 'echo ok');
INSERT INTO wait_complete_files VALUES (1, 7, 2, 1, 1), (2, 9, 1, 1, 1);
`
	regularRaw := `CREATE TABLE raw (file_id UInt64, line UInt32, raw String) ENGINE=MergeTree ORDER BY (file_id, line) SETTINGS index_granularity=1024;
INSERT INTO raw VALUES (1, 2, '{"type":"CommandExecution","payload":{"exit_code":0,"completed_at_ms":1767225600000}}');
`
	rawFailView := "CREATE VIEW raw AS SELECT toUInt64(1) AS file_id, toUInt32(2) AS line, throwIf(1, 'raw was read') AS raw;\n"
	activeSQL := params.Replace(waitCompletedMarkedSQL()) + " FORMAT TabSeparated"
	rawSQL := params.Replace(waitCompletedRawSQL(params.Replace(covered))) + " FORMAT TabSeparated"
	markSQL := params.Replace(waitCompletedMarkSQL()) + " FORMAT TabSeparated"
	oldSQL := params.Replace(waitCompletedOldSQL()) + " FORMAT TabSeparated"
	mainSQL := params.Replace(wantCompleted)

	for _, tc := range []struct {
		name, mutation string
		wantRaw        bool
	}{
		{name: "active mark", mutation: rawFailView, wantRaw: false},
		{name: "at boundary", mutation: "TRUNCATE TABLE wait_calls; INSERT INTO wait_calls (ver, file_id, line, seq, rec, ts, gen, command) VALUES (1, 1, 2, 0, 'done', '2026-01-01 00:00:00', 7, 'echo ok');\n" + rawFailView, wantRaw: false},
		{name: "missing mark", mutation: "DROP TABLE wait_complete_files; CREATE TABLE wait_complete_files (file_id UInt64, gen UInt64, lines UInt32, parser_ver UInt16, ver UInt64) ENGINE=ReplacingMergeTree(ver) ORDER BY file_id; CREATE TABLE raw (file_id UInt64, line UInt32, raw String) ENGINE=MergeTree ORDER BY (file_id, line) SETTINGS index_granularity=1024; INSERT INTO raw VALUES (1, 2, '{\"type\":\"CommandExecution\",\"payload\":{\"exit_code\":0}}');\n", wantRaw: true},
		{name: "other parser version", mutation: "TRUNCATE TABLE wait_complete_files; INSERT INTO wait_complete_files VALUES (1, 7, 2, 2, 1);\nCREATE TABLE raw (file_id UInt64, line UInt32, raw String) ENGINE=MergeTree ORDER BY (file_id, line) SETTINGS index_granularity=1024; INSERT INTO raw VALUES (1, 2, '{\"type\":\"CommandExecution\",\"payload\":{\"exit_code\":0}}');\n", wantRaw: true},
		{name: "other generation", mutation: "TRUNCATE TABLE wait_complete_files; INSERT INTO wait_complete_files VALUES (1, 8, 2, 1, 1);\nCREATE TABLE raw (file_id UInt64, line UInt32, raw String) ENGINE=MergeTree ORDER BY (file_id, line) SETTINGS index_granularity=1024; INSERT INTO raw VALUES (1, 2, '{\"type\":\"CommandExecution\",\"payload\":{\"exit_code\":0}}');\n", wantRaw: true},
		{name: "too few lines", mutation: "TRUNCATE TABLE wait_complete_files; INSERT INTO wait_complete_files VALUES (1, 7, 1, 1, 1);\nCREATE TABLE raw (file_id UInt64, line UInt32, raw String) ENGINE=MergeTree ORDER BY (file_id, line) SETTINGS index_granularity=1024; INSERT INTO raw VALUES (1, 2, '{\"type\":\"CommandExecution\",\"payload\":{\"exit_code\":0}}');\n", wantRaw: true},
		{name: "call older than boundary", mutation: "TRUNCATE TABLE wait_calls; INSERT INTO wait_calls (ver, file_id, line, seq, rec, ts, gen, command) VALUES (1, 1, 2, 0, 'done', '2025-12-31 23:59:59', 7, 'echo ok');\nCREATE TABLE raw (file_id UInt64, line UInt32, raw String) ENGINE=MergeTree ORDER BY (file_id, line) SETTINGS index_granularity=1024; INSERT INTO raw VALUES (1, 2, '{\"type\":\"CommandExecution\",\"payload\":{\"exit_code\":0}}');\n", wantRaw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			markOut := runLocalSQL(t, bin, base+tc.mutation+markSQL)
			oldOut := runLocalSQL(t, bin, base+tc.mutation+oldSQL)
			wantMark, wantOld := "1", ""
			if tc.name == "missing mark" || tc.name == "other parser version" || tc.name == "other generation" || tc.name == "too few lines" {
				wantMark = ""
			}
			if tc.name == "call older than boundary" {
				wantOld = "1"
			}
			if strings.TrimSpace(markOut) != wantMark || strings.TrimSpace(oldOut) != wantOld {
				t.Fatalf("mark=%q want %q; old=%q want %q", markOut, wantMark, oldOut, wantOld)
			}
			if !tc.wantRaw {
				got := runLocalSQL(t, bin, base+tc.mutation+activeSQL)
				wantSetup := strings.Replace(base+tc.mutation, rawFailView, "", 1) + regularRaw
				want := runLocalSQL(t, bin, wantSetup+mainSQL)
				if strings.TrimSpace(got) != strings.TrimSpace(want) {
					t.Fatalf("marked query differs from main SQL:\nmarked: %q\nmain: %q", got, want)
				}
				estimate := runLocalSQL(t, bin, base+tc.mutation+"EXPLAIN ESTIMATE "+activeSQL)
				if strings.Contains(estimate, "raw") {
					t.Fatalf("marked query estimates raw reads:\n%s", estimate)
				}
				if strings.Contains(waitCompletedMarkedSQL(), "raw") {
					t.Fatal("marked SQL mentions raw")
				}
				return
			}
			out := runLocalSQL(t, bin, base+tc.mutation+"SELECT 'MARK';\n"+markSQL+";\nSELECT 'OLD';\n"+oldSQL+";\n"+rawSQL)
			if strings.TrimSpace(out) == "" {
				t.Fatal("raw fallback SQL returned no result")
			}
			gotMain := runLocalSQL(t, bin, base+tc.mutation+mainSQL)
			gotRaw := runLocalSQL(t, bin, base+tc.mutation+rawSQL)
			if strings.TrimSpace(gotRaw) != strings.TrimSpace(gotMain) {
				t.Fatalf("raw fallback differs from main SQL:\nraw: %q\nmain: %q", gotRaw, gotMain)
			}
		})
	}
}

func runLocalSQL(t *testing.T, bin, query string) string {
	t.Helper()
	cmd := exec.Command(bin, "local", "--multiquery", "--query", query)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("clickhouse local: %v\n%s", err, out)
	}
	return string(out)
}
