package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
			raw := fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":%g,"window_minutes":10080}}}}`, tc.used)
			e := keyCorpus(t, true, []string{raw})
			if code, out := keyAnswer(t, e, tc.searchKey); code != 0 || !strings.Contains(out, "total\t15m") {
				t.Fatalf("key %q: exit=%d stdout=%q", tc.searchKey, code, out)
			}
		})
	}
}

func TestDBWorktimeUnicodeOriginalText(t *testing.T) {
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
	dc, dout, de := runTL(t, e, "--all", "--worktime", "--grep", "i")
	if dc != exitNone || !strings.Contains(dout, "no sessions with matching key") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", dc, dout, de)
	}
}
