package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A search over all sessions names each before its first event, so the first lines hold events, and leaves the path out;
// a named session keeps its path: tl ID is the way to it.
func TestSessionHeaderStandsBeforeItsFirstEvent(t *testing.T) {
	t.Parallel()
	const first, second = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"
	e := reviewHome(t)
	linkServer(t, &e, []string{
		writeReviewClaude(t, e, "one", first, userRecord("2026-11-13T07:00:00Z", "marker one"), userRecord("2026-11-13T07:00:03Z", "marker three")),
		writeReviewClaude(t, e, filepath.Join("one", first, "subagents"), "agent-a1111111111111111", userRecord("2026-11-13T07:00:01Z", "marker sub")),
		writeReviewClaude(t, e, "two", second, userRecord("2026-11-13T07:00:02Z", "marker two")),
	})
	heads := func(args ...string) string {
		t.Helper()
		code, out, stderr := runTL(t, e, args...)
		if code != 0 {
			t.Fatalf("%q: exit %d, stderr %q", args, code, stderr)
		}
		var lines []string
		for l := range strings.Lines(out) {
			switch f := strings.Fields(l); {
			case f[0] == "==":
				lines = append(lines, strings.TrimSpace(l))
			case f[0] != "tl:":
				lines = append(lines, f[2])
			}
		}
		return strings.Join(lines, "\n")
	}
	want := "== aaaaaaaa\naaaaaaaa:1\n== a1111111 sub of aaaaaaaa\na1111111:1\n== bbbbbbbb\nbbbbbbbb:1\naaaaaaaa:2"
	if got := heads("--all", "--since", "2026-11-12T00:00:00Z", "--grep", "marker"); got != want {
		t.Errorf("--all:\n%s\nwant:\n%s", got, want)
	}
	path := "~/.claude/projects/one/" + first + ".jsonl"
	if got := heads("aaaaaaaa", "--max", "1"); got != "== aaaaaaaa "+path+"\naaaaaaaa:2" {
		t.Errorf("the named session does not give its path:\n%s", got)
	}
}
