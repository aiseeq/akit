package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestWaitCompletedSQLAgainstClickHouseLocal(t *testing.T) {
	bin := os.Getenv("AKIT_CLICKHOUSE_BIN")
	if bin == "" {
		t.Skip("AKIT_CLICKHOUSE_BIN is unset")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("AKIT_CLICKHOUSE_BIN %q is unavailable: %v", bin, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	stamp := now.Format("2006-01-02 15:04:05")
	common := clickHouseWaitFixture(stamp)
	mark := "INSERT INTO wait_complete_files VALUES (1, 7, 2, 1, 1);\n"
	done := "INSERT INTO wait_calls (ver, file_id, line, seq, rec, ts, gen, command) VALUES (1, 1, 2, 0, 'done', '" + stamp + "', 7, 'echo ok');\n"
	rawTable := `CREATE TABLE raw (file_id UInt64, line UInt32 CODEC(Delta, ZSTD(1)), off UInt64 CODEC(Delta, ZSTD(1)), raw String CODEC(ZSTD(3)), loaded_at DateTime64(3, 'UTC') DEFAULT now64(3) CODEC(Delta, ZSTD(1))) ENGINE=MergeTree ORDER BY (file_id, line) SETTINGS index_granularity=1024, index_granularity_bytes=1048576, non_replicated_deduplication_window=10000;
INSERT INTO raw (file_id, line, off, raw) VALUES (1, 2, 0, '{"type":"CommandExecution","payload":{"exit_code":0,"completed_at_ms":1767225600000}}');
`
	rawFail := `CREATE VIEW raw AS SELECT toUInt64(1) AS file_id, toUInt32(2) AS line, throwIf(1, 'raw was read') AS raw;
`
	boundary := transcript.EventRetentionBoundary(now)
	oldCall := boundary.Add(-time.Second).Format("2006-01-02 15:04:05")
	tests := []struct {
		name, setup string
		wantRaw     bool
	}{
		{name: "active mark", setup: mark + done + rawFail},
		{name: "missing mark", setup: done + rawTable, wantRaw: true},
		{name: "other parser version", setup: "INSERT INTO wait_complete_files VALUES (1, 7, 2, 2, 1);\n" + done + rawTable, wantRaw: true},
		{name: "other generation", setup: "INSERT INTO wait_complete_files VALUES (1, 8, 2, 1, 1);\n" + done + rawTable, wantRaw: true},
		{name: "too few lines", setup: "INSERT INTO wait_complete_files VALUES (1, 7, 1, 1, 1);\n" + done + rawTable, wantRaw: true},
		{name: "call older than retention", setup: mark + strings.Replace(done, stamp, oldCall, 1) + rawTable, wantRaw: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var rawRead bool
			d := &dbPath{e: env{now: now}, waitQueryTest: func(q chQuery) ([][]string, error) {
				if q.Name != "wait-completed" {
					t.Errorf("query log name = %q, want tl:wait-completed", q.Name)
				}
				if strings.Contains(q.SQL, "FROM raw") {
					rawRead = true
				}
				sql := substituteWaitParams(q.SQL, q.Params["retained"])
				out := runLocalSQL(t, bin, common+tc.setup+sql+" FORMAT TabSeparated")
				var rows [][]string
				for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
					if strings.TrimSpace(line) != "" {
						rows = append(rows, strings.Split(line, "\t"))
					}
				}
				return rows, nil
			}}
			files := []storedWaits{{waitFile: waitFile{src: source{Path: "rollout-test.jsonl"}, row: transcriptdb.File{ID: 1, Lines: 2}, gen: 7}, first: 1}}
			complete, rest, err := d.waitCompleted(files)
			if err != nil {
				t.Fatal(err)
			}
			if len(complete) != 1 || complete[0].rows != 1 || len(rest) != 0 {
				t.Fatalf("complete=%#v rest=%#v, want one completed file", complete, rest)
			}
			if rawRead != tc.wantRaw {
				t.Fatalf("raw read = %t, want %t", rawRead, tc.wantRaw)
			}
		})
	}
}

func clickHouseWaitFixture(stamp string) string {
	days := int(transcript.EventRetention / (24 * time.Hour))
	return fmt.Sprintf(`CREATE TABLE events (ts DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)), file_id UInt64, kind LowCardinality(String), line UInt32 CODEC(Delta, ZSTD(1)), role Enum8('user'=1,'ask'=2,'peer'=3,'agent'=4,'think'=5,'cmd'=6,'out'=7,'attach'=8,'note'=9)) ENGINE=MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (role, kind, file_id, line) TTL toDateTime(ts) + INTERVAL %d DAY DELETE WHERE NOT (kind IN ('claude', 'sub') AND role IN ('user', 'ask')) SETTINGS index_granularity=1024, index_granularity_bytes=131072, non_replicated_deduplication_window=10000, merge_with_ttl_timeout=604800;
CREATE TABLE wait_calls (ver UInt16, file_id UInt64, line UInt32 CODEC(Delta, ZSTD(1)), seq UInt16, rec Enum8('cmd'=1,'out'=2,'done'=3), ts DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)), started DateTime64(3, 'UTC') DEFAULT 0, call_id String CODEC(ZSTD(1)), message_id String CODEC(ZSTD(1)), who LowCardinality(String), sidechain Bool, bg Bool, poll Bool, running Bool, session String, command String CODEC(ZSTD(3)), err_text String CODEC(ZSTD(3)), ts_ns UInt32 DEFAULT 0, started_ns UInt32 DEFAULT 0, gen UInt64 DEFAULT 18446744073709551615, INDEX ts_mm ts TYPE minmax GRANULARITY 1) ENGINE=MergeTree PARTITION BY (ver, toYYYYMM(ts)) ORDER BY (file_id, line, seq, rec) TTL toDateTime(ts) + INTERVAL %d DAY DELETE SETTINGS index_granularity=1024, non_replicated_deduplication_window=10000, merge_with_ttl_timeout=604800;
CREATE TABLE wait_complete_files (file_id UInt64, gen UInt64, lines UInt32, parser_ver UInt16, ver UInt64) ENGINE=ReplacingMergeTree(ver) ORDER BY file_id;
INSERT INTO events (ts, file_id, kind, line, role) VALUES ('%s', 1, 'codex', 2, 'cmd');
`, days, days, stamp)
}

func substituteWaitParams(sql, retained string) string {
	return strings.NewReplacer(
		"{files:Array(UInt64)}", "[1]", "{lines:Array(UInt64)}", "[2]", "{gens:Array(UInt64)}", "[7]",
		"{ver:UInt16}", "1", "{first:Array(UInt64)}", "[1]", "{retained:DateTime64(3, 'UTC')}", "toDateTime64('"+retained+"', 3, 'UTC')",
	).Replace(sql)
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
