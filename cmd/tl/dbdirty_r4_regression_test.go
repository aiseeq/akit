package main

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDBOnlyWaitAdmissionSnapshotMatrix(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lines     int
		queueBody string
		wantCode  int
		wantOut   string
		wantErr   string
		queued    bool
	}{
		{name: "zero snapshot", lines: 0, queueBody: "echo queued; exit 0", wantCode: exitUsage, wantErr: "transcript is loaded in part (dirty=1"},
		{name: "rows loaded during queue wait", lines: 1, queueBody: "echo queued; printf 'four lines\\n'; exit 0", wantCode: 0, wantOut: "queued\nfour lines\n", queued: true},
		{name: "queue returns 125", lines: 1, queueBody: "echo queued; exit 125", wantCode: 125, wantOut: "queued\n", wantErr: "exit 125", queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			ch := waitServer(t, files)
			dbOnlyEnvironment(t, e, os.Getenv("TL_CLICKHOUSE_URL"))
			ch.row = func(name string, _ int, f *chFile, row *waitFileRow) {
				if name == "wait-files" && f.path == files["plain"] {
					row.dirty, row.lines, row.evLines = 1, tc.lines, tc.lines
				}
			}
			queueDir := t.TempDir()
			marker := filepath.Join(queueDir, "called")
			graft := filepath.Join(queueDir, "graft")
			script := fmt.Sprintf("#!/bin/sh\ntouch %q\n%s\n", marker, tc.queueBody)
			if err := os.WriteFile(graft, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", queueDir+string(os.PathListSeparator)+"/usr/bin:/bin")
			unsetEnv(t, "GRAFT_THREADS")
			old := heavyThreshold
			heavyThreshold = 1
			t.Cleanup(func() { heavyThreshold = old })
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			var out, stderr bytes.Buffer
			code := start([]string{"00000011-0000", "00000012-0000", "--wait-all"}, e.now, &out, &stderr)
			if code != tc.wantCode || out.String() != tc.wantOut || !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("wait admission result: exit=%d stdout=%q stderr=%q; want exit=%d stdout=%q stderr containing %q", code, out.String(), stderr.String(), tc.wantCode, tc.wantOut, tc.wantErr)
			}
			_, statErr := os.Stat(marker)
			if tc.queued != nilExists(statErr) {
				t.Fatalf("queue marker presence does not match queued=%v: stat error=%v", tc.queued, statErr)
			}
			if tc.lines == 0 {
				records := readShadowRecords(t, journal)
				if len(records) != 1 || len(records[0].Refused) != 1 || records[0].DBCode != code {
					t.Fatalf("zero-line refusal journal: %+v", records)
				}
			}
		})
	}
}

func TestDBOnlyRepeatedDirtyREFsJournalOneCause(t *testing.T) {
	for _, tc := range []struct {
		name string
		file int
		ref  string
	}{
		{"grouped Claude REF", 1, dbOtherSession + ":1,2"},
		{"grouped Codex REF", 3, "0199aaaa-0000-7000-8000-000000000001:4,5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			ch.files[tc.file].dirty, ch.files[tc.file].lines, ch.files[tc.file].evLines = 1, 0, 0
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			var out, stderr bytes.Buffer
			code := start([]string{tc.ref}, e.now, &out, &stderr)
			if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "transcript is loaded in part (dirty=1") {
				t.Fatalf("dirty grouped REF was not refused: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			records := readShadowRecords(t, journal)
			if len(records) != 1 || len(records[0].Refused) != 1 || records[0].DBCode != code ||
				strings.Contains(records[0].Refused[0], "event query failed") {
				t.Fatalf("grouped REF should journal one refusal cause: %+v", records)
			}
		})
	}
}

func nilExists(err error) bool { return err == nil }
