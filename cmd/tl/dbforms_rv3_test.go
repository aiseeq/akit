package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
)

func TestDBWorktimeTokenCountPrefilterAnyPercentage(t *testing.T) {
	for _, tc := range []struct {
		name      string
		used      float64
		searchKey string
	}{
		{name: "integer", used: 50, searchKey: "50% of"},
		{name: "fractional", used: 50.4, searchKey: "50% of"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "rollout-2026-10-25T10-00-00-90000000-0000-4000-8000-000000000700.jsonl")
			raw := fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":%g,"window_minutes":10080}}}}`, tc.used)
			writeWorkFile(t, p, []string{raw})
			re := regexp.MustCompile("(?i)" + worktimePattern(tc.searchKey))
			var all, filtered []string
			_, err := transcript.Read(p, nil, func(ev transcript.Event) {
				if isKeyEvent(ev.Role) && re.MatchString(ev.Who+" "+ev.Shown()) {
					all = append(all, ev.Shown())
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			literals, err := worktimePrefilter(worktimePattern(tc.searchKey))
			if err != nil {
				t.Fatal(err)
			}
			_, err = transcript.ReadWithTools(p, worktimeKeep(literals), func(ev transcript.Event) {
				if isKeyEvent(ev.Role) && re.MatchString(ev.Who+" "+ev.Shown()) {
					filtered = append(filtered, ev.Shown())
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 1 || len(filtered) != len(all) || filtered[0] != all[0] {
				t.Fatalf("prefilter changed synthesized token_count event: all=%q filtered=%q", all, filtered)
			}
			if !strings.Contains(all[0], "limit 50% of 10080 min") {
				t.Fatalf("unexpected synthesized event text for used_percent=%g: %q", tc.used, all[0])
			}
		})
	}
}

func TestDBWorktimeUnicodeOriginalTextMatchesFiles(t *testing.T) {
	e := fakeHome(t)
	if err := os.Remove(filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000798.jsonl")
	writeWorkFile(t, path, []string{
		workRecord(t, "agent", e.now.Add(-time.Hour), "İ", ""),
		workRecord(t, "agent", e.now.Add(-55*time.Minute), "done", ""),
	})
	ch := newFakeCH(t, []string{path}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendFiles
	fc, fo, _ := runTL(t, e, "--all", "--worktime", "--grep", "i")
	e.backend = backendDB
	dc, dout, de := runTL(t, e, "--all", "--worktime", "--grep", "i")
	if fc != dc || fo != dout || strings.Contains(de, "reading files instead") {
		t.Fatalf("files=(%d,%q) database=(%d,%q,%q)", fc, fo, dc, dout, de)
	}
}
