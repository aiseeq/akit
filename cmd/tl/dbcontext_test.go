package main

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/dbtest"
)

// contextCorpus writes sessions of n events a second apart, the match standing in the events of marks, and returns their
// paths.
func contextCorpus(t *testing.T, e env, start time.Time, n int, marks ...[]int) (paths []string) {
	t.Helper()
	for file, marked := range marks {
		records := make([]string, n)
		for i := range records {
			text := "plain "
			if slices.Contains(marked, i) {
				text = "needle "
			}
			at := start.Add(time.Duration(i)*time.Second + time.Duration(file)*time.Millisecond).Format("2006-01-02T15:04:05.000Z")
			records[i] = userRecord(at, text+strconv.Itoa(i))
		}
		id := fmt.Sprintf("7e7e7e%02d-0000-4000-8000-000000000008", file)
		p := writeReviewClaude(t, e, "-home-x-near", id, records...)
		setMtime(t, p, start.Add(time.Hour))
		paths = append(paths, p)
	}
	return paths
}

// contextMarks are the matches of contextCorpus for checkContext: one beside another, at both ends of a file, alone, and a
// session without any.
var contextMarks = [][]int{{0, 9, 11, 39}, {20}, nil}

func checkContext(t *testing.T, e env, start time.Time, n int) {
	t.Helper()
	for _, radius := range []int{1, 2, 30, int(^uint(0) >> 1)} {
		for _, limit := range []int{0, 5} {
			type event struct{ file, at int }
			var want []event
			for file, marked := range contextMarks {
				for i := range n {
					if slices.ContainsFunc(marked, func(m int) bool { return max(i-m, m-i) <= radius }) {
						want = append(want, event{file, i})
					}
				}
			}
			slices.SortFunc(want, func(a, b event) int { return (a.at-b.at)*len(contextMarks) + a.file - b.file })
			left := ""
			if limit > 0 && len(want) > limit {
				left = fmt.Sprintf("; %d earlier not shown", len(want)-limit)
				want = want[len(want)-limit:]
			}
			code, out, errOut := runTL(t, e, "--all", "--project", "-home-x-near", "--since", start.Add(-time.Minute).Format(time.RFC3339), "--grep", "needle",
				"-C", strconv.Itoa(radius), "--max", strconv.Itoa(limit))
			var got []string
			for line := range strings.Lines(out) {
				if f := strings.Fields(line); len(f) > 1 && (f[len(f)-2] == "plain" || f[len(f)-2] == "needle") {
					got = append(got, f[2][:8]+" "+f[len(f)-1])
				}
			}
			var wanted []string
			for _, w := range want {
				wanted = append(wanted, fmt.Sprintf("7e7e7e%02d %d", w.file, w.at))
			}
			if code != 0 || !slices.Equal(got, wanted) || !strings.Contains(out, fmt.Sprintf("tl: %d event(s), times ", len(want))) ||
				!strings.Contains(out, left) {
				t.Errorf("-C %d --max %d: exit %d %q\n got %v\nwant %v%s\n%s", radius, limit, code, errOut, got, wanted, left, out[max(0, len(out)-300):])
			}
		}
	}
}

func TestContextGivesTheNeighbours(t *testing.T) {
	t.Parallel()
	e, _, _ := dbCorpus(t)
	start := e.now.Add(-time.Hour).Truncate(time.Second).UTC()
	paths := contextCorpus(t, e, start, 40, contextMarks...)
	ch := newFakeCH(t, paths, map[string]int{})
	e.serve(t, ch)
	checkContext(t, e, start, 40)
}

// TestLongListingReadsTheShownTextsAlone: a --max of thousands is still a listing of the last events, not of them all.
func TestLongListingReadsTheShownTextsAlone(t *testing.T) {
	t.Parallel()
	e, _, _ := dbCorpus(t)
	start := e.now.Add(-time.Hour).Truncate(time.Second).UTC()
	ch := newFakeCH(t, contextCorpus(t, e, start, 40, contextMarks...), map[string]int{})
	e.serve(t, ch)
	code, out, errOut := runTL(t, e, "--all", "--project", "-home-x-near", "--since", start.Add(-time.Minute).Format(time.RFC3339), "--grep", "needle", "--max", "50000")
	if code != 0 || !strings.Contains(out, "tl: 5 event(s)") {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	if slices.ContainsFunc(ch.eventRunes, func(n int) bool { return n > 0 }) || len(ch.eventRunes) != 5 || len(ch.textPairs) != 1 {
		t.Errorf("the event query brought texts of %v characters, texts were read %d times", ch.eventRunes, len(ch.textPairs))
	}
}

// The same as TestContextGivesTheNeighbours against a server, which runs the SQL.
func TestLiveContextGivesTheNeighbours(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := cmp.Or(os.Getenv("AKIT_CLICKHOUSE_URL"), "http://127.0.0.1:18123")
	e := fakeHome(t)
	start := time.Now().Add(-3 * time.Hour).Truncate(time.Second).UTC()
	e.now = start.Add(2 * time.Hour)
	contextCorpus(t, e, start, 40, contextMarks...)
	db := fmt.Sprintf("tl_test_%08x", rand.Uint32())
	t.Cleanup(func() { liveQuery(t, base, "DROP DATABASE IF EXISTS "+db+" SYNC") })
	cmd := exec.CommandContext(t.Context(), dbtest.BuildTlfeed(t), "--once", "--url", base, "--db", db, "--home", e.home, "--state", "")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tlfeed: %v\n%s", err, out)
	}
	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", db)
	e.connect = nil
	checkContext(t, e, start, 40)
}
