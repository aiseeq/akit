package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiseeq/akit/transcript"
)

func TestCodexExtReferenceCollisions(t *testing.T) {
	const externalID = "a1234567-dcab-4000-8000-000000fedcab"
	const claudeID = "b1234567-1111-4000-8000-000000000002"
	for _, collision := range []struct{ name, otherID, directory string }{
		{"directory_uuid", "bbbb1100-1111-4000-8000-000000000006", "copy-" + externalID},
		{"suffix", "dedd1234-0000-4000-8000-0000b1234567", "copy"},
		{"directory_prefix", "dedd1234-0000-4000-8000-000000000006", "copy-b1234567"},
		{"shared_prefix", "b1234567-0000-4000-8000-000000000006", "copy"},
	} {
		t.Run(collision.name, func(t *testing.T) {
			e := fakeHome(t)
			root := filepath.Join(e.home, collision.directory, "sessions")
			writeWorkFile(t, transcript.CodexRootsFile(e.home), []string{filepath.Join(e.home, ".codex", "sessions"), root})
			rollout := func(root, id, marker string) string {
				path := filepath.Join(root, "2026", "10", "25", "rollout-2026-10-25T10-20-00-"+id+".jsonl")
				rows := extRolloutRows("/work/project", marker)
				rows[3] = rows[2]
				writeWorkFile(t, path, rows)
				return path
			}
			ext := rollout(filepath.Join(e.home, ".codex", "sessions"), externalID, "external marker")
			other := rollout(root, collision.otherID, "other marker")
			claude := writeReviewClaude(t, e, "collision", claudeID,
				userRecord("2026-10-25T10:20:00Z", "claude one"), userRecord("2026-10-25T10:20:01Z", "claude two"),
				userRecord("2026-10-25T10:20:02Z", "claude three"), userRecord("2026-10-25T10:20:03Z", "claude four"))
			ch := newFakeCH(t, []string{ext, other, claude}, nil)
			srv := httptest.NewServer(ch)
			defer srv.Close()
			t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
			cases := []struct {
				arg, marker string
				queries     int
			}{}
			if collision.name == "directory_uuid" {
				cases = append(cases, struct {
					arg, marker string
					queries     int
				}{externalID + ":3", "external marker", 2}, struct {
					arg, marker string
					queries     int
				}{"id:" + externalID + ":3", "external marker", 2}, struct {
					arg, marker string
					queries     int
				}{externalID + ":3-4", "external marker", 2})
			} else {
				cases = append(cases, struct {
					arg, marker string
					queries     int
				}{"b1234567:1-4", "claude four", 2})
			}
			for _, tc := range cases {
				e.backend = backendFiles
				fc, fo, fe := runTL(t, e, tc.arg)
				for _, backend := range []string{backendDBOnly, backendDB} {
					e.backend = backend
					before := len(ch.requests())
					dc, dout, de := runTL(t, e, tc.arg)
					queries := len(ch.requests()) - before
					if fc != 0 || dc != fc || dout != fo || !strings.Contains(fo, tc.marker) || queries != tc.queries {
						t.Errorf("%s %s: files=(%d,%q,%q), db=(%d,%q,%q), queries=%d want %d", backend, tc.arg, fc, fo, fe, dc, dout, de, queries, tc.queries)
					}
				}
			}
		})
	}
}
