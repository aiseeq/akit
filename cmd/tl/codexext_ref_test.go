package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexExtReferenceFormsMatchFiles(t *testing.T) {
	e := fakeHome(t)
	const id = "a1234567-0000-4000-8000-000000000001"
	path := filepath.Join(e.home, ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-20-00-"+id+".jsonl")
	rows := extRolloutRows("/work/project", "external message")
	rows = append(rows[:3], rows[2])
	writeWorkFile(t, path, rows)
	ch := newFakeCH(t, []string{path}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	for _, tc := range []struct {
		arg  string
		code int
	}{
		{id, exitUsage}, {id[:8], exitUsage}, {"id:" + id, exitUsage},
		{id + ":3", 0}, {id + ":3-4", 0}, {id[:8] + ":3", 0},
		{"id:" + id + ":3", 0},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			e.backend = backendFiles
			fc, fo, fe := runTL(t, e, tc.arg)
			e.backend = backendDBOnly
			dc, dout, de := runTL(t, e, tc.arg)
			if fc != tc.code || dc != fc || dout != fo || tc.code == 0 && !strings.Contains(fo, "external message") {
				t.Errorf("files=(%d,%q,%q), db-only=(%d,%q,%q); want exit %d", fc, fo, fe, dc, dout, de, tc.code)
			}
		})
	}
}
