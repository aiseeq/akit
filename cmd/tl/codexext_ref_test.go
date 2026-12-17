package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexExtReferenceForms(t *testing.T) {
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
			dc, dout, de := runTL(t, e, tc.arg)
			if dc != tc.code || dc == 0 && strings.Count(dout, "external message") != 1+strings.Count(tc.arg, ":3-4") || dc != 0 && dout != "" {
				t.Errorf("exit=%d stdout=%q stderr=%q, want exit %d", dc, dout, de, tc.code)
			}
		})
	}
}
