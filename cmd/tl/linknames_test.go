package main

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// linkServer makes the transcripts the database of e and returns it: it keeps the ids link_names asked for.
func linkServer(t *testing.T, e *env, paths []string) *fakeCH {
	t.Helper()
	ch := newFakeCH(t, paths, nil)
	e.serve(t, ch)
	return ch
}

// The names are asked for the ids the answer shows and no others; an answer without links asks for none.
func TestLinkNamesAskForShownIDs(t *testing.T) {
	t.Parallel()
	const oldID, newID, badID = "11111111-0000-4000-8000-000000000001", "22222222-0000-4000-8000-000000000002", "33333333-0000-4000-8000-000000000003"
	const childID = "a4444444444444444"
	e := reviewHome(t)
	paths := []string{
		writeReviewClaude(t, e, "synthetic", oldID, userRecord("2026-11-13T07:00:00Z", "old marker")),
		writeReviewClaude(t, e, "synthetic", newID, userRecord("2026-11-13T08:00:00Z", "new marker"), userRecord("2026-11-13T08:00:01Z", "new marker again")),
		writeReviewClaude(t, e, filepath.Join("synthetic", oldID, "subagents"), "agent-"+childID, userRecord("2026-11-13T06:00:00Z", "child marker")),
	}
	broken := writeReviewClaude(t, e, "broken", badID, `{"type":"user","timestamp":"not-a-time","message":{"role":"user","content":"x"}}`)
	for _, tc := range []struct {
		name, ids string // ids of the only query, "" — none is sent
		code      int
		out       string
		args      []string
	}{
		{"no events", "", exitNone, "no events", []string{"--grep", "absent"}},
		{"all shown", "11111111 22222222 a4444444", 0, "11111111:1 ", []string{"--max", "0"}},
		{"one file", "11111111", 0, "11111111:1 ", []string{"--grep", "old marker"}},
		{"last events", "22222222", 0, "22222222:2 ", []string{"--max", "2"}},
		{"parent beside its child", "11111111 a4444444", 0, "== a4444444 sub of 11111111\n", []string{"--grep", "child"}},
		{"json", "", 0, "new marker", []string{"--raw", "new marker", "--json"}},
		{"unparsable line alone", "33333333", exitNone, "first: 33333333 ", []string{"--project", "broken"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := linkServer(t, &e, append(slices.Clone(paths), broken))
			args := append([]string{"--all", "--since", "2026-11-12T00:00:00Z"}, tc.args...)
			if tc.name != "unparsable line alone" {
				args = append(args, "--project", "synthetic")
			}
			code, out, stderr := runTL(t, e, args...)
			if code != tc.code || !strings.Contains(out, tc.out) {
				t.Fatalf("exit %d, want %d; no %q in %q, stderr %q", code, tc.code, tc.out, out, stderr)
			}
			var want []string
			if tc.ids != "" {
				want = []string{tc.ids}
			}
			if !slices.Equal(ch.linkIDs, want) {
				t.Errorf("asked for %q, want %q", ch.linkIDs, want)
			}
		})
	}
}

// --usage names every session it counts, whatever --max would show of a listing.
func TestLinkNamesOfUsage(t *testing.T) {
	t.Parallel()
	e := reviewHome(t)
	var paths []string
	for i := range 3 {
		paths = append(paths, writeReviewClaude(t, e, "synthetic", fmt.Sprintf("0000000%d-0000-4000-8000-000000000001", i+1),
			usageRecord(fmt.Sprintf("m%d", i), "claude-test-opus", "reply", 10, 0, 0, 5)))
	}
	ch := linkServer(t, &e, paths)
	opts := []string{"--all", "--usage", "--since", "2026-10-01T00:00:00Z"}
	code, out, stderr := runTL(t, e, opts...)
	for i := range paths {
		if !strings.Contains(out, fmt.Sprintf("\n0000000%d\t", i+1)) {
			t.Errorf("session %d has no link: exit %d, %q, stderr %q", i+1, code, out, stderr)
		}
	}
	if got := strings.Join(ch.linkIDs, "|"); got != "00000001 00000002 00000003" {
		t.Errorf("asked for %q", got)
	}
	if hits := make([]hit, 3); len(listedHits(hits, options{usage: true, max: 1})) != 3 {
		t.Error("--usage counts only the last --max events")
	}
}

// An id that is the start of another, or one shorter than a link, is found out by a transcript outside the answer.
func TestLinkNamesOfShortAgentIDs(t *testing.T) {
	t.Parallel()
	const parentID = "11111111-0000-4000-8000-000000000001"
	for _, tc := range []struct{ name, id, other, link string }{
		{"short alone", "abc", "abd", "abc:1 "},
		{"short starts another", "abc", "abcdef0123", "agent-abc.jsonl:1 "},
		{"eight characters start another", "abcdef01", "abcdef0123", "agent-abcdef01.jsonl:1 "},
		{"longer than a short one", "abcdef0123", "abc", "abcdef01:1 "},
		{"longer than its start", "abcdef0123", "abcdef01", "abcdef012:1 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := reviewHome(t)
			dir := filepath.Join("synthetic", parentID, "subagents")
			linkServer(t, &e, []string{
				writeReviewClaude(t, e, dir, "agent-"+tc.id, userRecord("2026-11-13T07:00:00Z", "shown marker")),
				writeReviewClaude(t, e, filepath.Join("other", parentID, "subagents"), "agent-"+tc.other, userRecord("2026-11-13T07:00:00Z", "outside")),
			})
			code, out, stderr := runTL(t, e, "--all", "--project", "synthetic", "--since", "2026-11-12T00:00:00Z")
			if code != 0 || !strings.Contains(out, tc.link) {
				t.Errorf("exit %d, no link %q in %q, stderr %q", code, tc.link, out, stderr)
			}
		})
	}
}

// A rollout copied into a folder outside worker shares its id with the original: the link of the original is its path
// while the copy is among the transcripts of the call, shown or not.
func TestLinkOfRolloutWithSelectedCopy(t *testing.T) {
	t.Parallel()
	const id = "12345678-0001-7000-8000-000000000001"
	e := reviewHome(t)
	original := writeReviewCodex(t, e, "synthetic", id, "original marker", e.now)
	copied := filepath.Join(e.home, ".codex", "sessions", "2026", "11", "14", filepath.Base(original))
	writeWorkFile(t, copied, []string{`{"timestamp":"2026-11-14T07:00:00Z","type":"session_meta","payload":{"id":"` + id + `"}}`})
	ch := linkServer(t, &e, []string{original, copied})
	args := []string{"--all", "--codex", "--grep", "original", "--since", "2026-11-13T00:00:00Z"}
	if _, out, _ := runTL(t, e, args...); !strings.Contains(out, " "+id[:8]+":2 ") {
		t.Errorf("a copy outside the call changes the link: %q", out)
	}
	if _, out, _ := runTL(t, e, append(args, "--codex-ext")...); !strings.Contains(out, ".jsonl:2 ") || strings.Contains(out, id[:8]+":2 ") {
		t.Errorf("one id of two transcripts of the call is a link: %q", out)
	}
	if want := []string{id[:8], id[:8]}; !slices.Equal(ch.linkIDs, want) {
		t.Errorf("asked for %q, want %q", ch.linkIDs, want)
	}
}

// The parent a subagent names may be no transcript of the database. It takes no short link from a session of the same id
// that is one, and its own link is its path.
func TestLinkBesideMissingParent(t *testing.T) {
	t.Parallel()
	const id = "cccccccc-0000-4000-8000-000000000001"
	e := reviewHome(t)
	linkServer(t, &e, []string{
		writeReviewClaude(t, e, "one", id, userRecord("2026-11-13T07:00:00Z", "marker")),
		writeReviewClaude(t, e, filepath.Join("one", id, "subagents"), "agent-a1111111111111111", userRecord("2026-11-13T07:00:01Z", "marker")),
		writeReviewClaude(t, e, filepath.Join("two", id, "subagents"), "agent-a2222222222222222", userRecord("2026-11-13T07:00:02Z", "marker")),
	})
	code, out, stderr := runTL(t, e, "--all", "--since", "2026-11-12T00:00:00Z")
	for _, want := range []string{" cccccccc:1 ", "== a1111111 sub of cccccccc\n", "== a2222222 sub of ~/.claude/projects/two/" + id + ".jsonl\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("exit %d, no %q in %q, stderr %q", code, want, out, stderr)
		}
	}
}

// Links made from the names link_names gives are the links made from all names.
func TestLinkNamesGiveLinksOfAllNames(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	digits := func(n int, set string) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = set[rnd.IntN(len(set))]
		}
		return string(b)
	}
	fake := &fakeCH{t: t}
	var all []string
	var sources []source
	d := &dbPath{files: map[string]*dbFile{}, ctx: t.Context()}
	for i := range 3000 {
		dir := fmt.Sprintf("/synthetic/p%d", i)
		start := digits(6, "0") + digits(2, "01")
		var path, session string
		switch rnd.IntN(5) {
		case 0, 1:
			path = dir + "/" + start + "-" + digits(4, "01") + "-4000-8000-" + digits(12, "01") + ".jsonl"
			session = start
		case 2:
			id := digits(rnd.IntN(12)+1, "0")
			path, session = dir+"/s/subagents/agent-"+id+".jsonl", id[:min(8, len(id))]
		case 3:
			id := start + digits(rnd.IntN(4), "01")
			path, session = dir+"/s/subagents/agent-"+id+".jsonl", start
		default:
			path = dir + "/named-" + digits(3, "01") + ".jsonl"
			session = path
		}
		kind := "claude"
		if rnd.IntN(10) == 0 {
			kind = transcriptdb.KindCodexExt
		} else {
			all = append(all, path)
		}
		fake.files = append(fake.files, &chFile{path: path, session: session, kind: kind})
		d.files[path] = &dbFile{path: path, session: session, kind: kind}
		src := transcript.NewSource(path)
		if strings.Contains(path, "/subagents/") {
			src.ID = session
		}
		sources = append(sources, src)
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	c, err := newCHClient(srv.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	d.c = c
	selected := sources[:300]
	kinds := map[string]int{}
	for range 200 {
		shown := make([]source, rnd.IntN(3)+1)
		for i := range shown {
			shown[i] = selected[rnd.IntN(len(selected))]
		}
		names, err := d.linkNames(shown)
		if err != nil {
			t.Fatal(err)
		}
		want := sourceLinkIDs(selected, selected, all, "/home", nil)
		for path, got := range sourceLinkIDs(shown, selected, names, "/home", nil) {
			if got != want[path] {
				t.Errorf("%s: link %q from %d names, %q from all", path, got, len(names), want[path])
			}
			switch {
			case strings.HasPrefix(got, "/"):
				kinds["path"]++
			case len(got) > linkLength:
				kinds["long"]++
			default:
				kinds["short"]++
			}
		}
	}
	if kinds["path"] == 0 || kinds["long"] == 0 {
		t.Errorf("the names do not cover the cases: %v", kinds)
	}
}

// Against a live server: linkNamesSQL gives the newest paths of the asked sessions, in a table with old versions of the
// files, for one id and for so many that they go as a table.
func TestLiveLinkNames(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := cmp.Or(os.Getenv("AKIT_CLICKHOUSE_URL"), "http://127.0.0.1:18123")
	e := reviewHome(t)
	writeReviewClaude(t, e, "synthetic", "11111111-0000-4000-8000-000000000001", userRecord("2026-11-13T07:00:00Z", "one"))
	bin := dbtest.BuildTlfeed(t)
	db := fmt.Sprintf("tl_test_%08x", rand.Uint32())
	t.Cleanup(func() { liveQuery(t, base, "DROP DATABASE IF EXISTS "+db+" SYNC") })
	cmd := exec.CommandContext(t.Context(), bin, "--once", "--url", base, "--db", db, "--home", e.home, "--state", "")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tlfeed: %v\n%s", err, out)
	}
	put := func(rows, id, path, session, kind string, ver int) {
		t.Helper()
		liveQuery(t, base, fmt.Sprintf("INSERT INTO %s.files (file_id, path, session, kind, ver) SELECT %s, %s, %s, '%s', %d FROM numbers(%s)", db, id, path, session, kind, ver, rows))
	}
	put("5000", "1000 + number", "concat('/many/', lower(hex(toUInt32(number))), '.jsonl')", "leftPad(lower(hex(toUInt32(number))), 8, '0')", "claude", 1)
	put("1", "1", "'/old/renamed'", "'22222222'", "claude", 1)
	put("1", "1", "'/new/renamed'", "'22222222'", "claude", 2)
	put("1", "2", "'/worker/moved'", "'22222222'", "codex", 1)
	put("1", "2", "'/outside/moved'", "'22222222'", transcriptdb.KindCodexExt, 2)
	put("1", "3", "'/named'", "'/named'", "claude", 1)
	put("1", "4", "'/agent-abc'", "'abc'", "sub", 1)

	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", db)
	c, err := newCHClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	d := &dbPath{c: c, ctx: t.Context()}
	ask := func(ids ...string) []string {
		t.Helper()
		sources := make([]source, len(ids))
		for i, id := range ids {
			sources[i] = source{Path: "/shown/agent-" + id + ".jsonl"}
		}
		names, err := d.linkNames(sources)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(names)
		return names
	}
	if got, want := ask("22222222333"), []string{"/agent-abc", "/named", "/new/renamed"}; !slices.Equal(got, want) {
		t.Errorf("one id: %q, want %q", got, want)
	}
	many := make([]string, 5000)
	for i := range many {
		many[i] = fmt.Sprintf("%08x", i)
	}
	if got := ask(many...); len(got) != 5002 {
		t.Errorf("5000 ids: %d names, want 5002", len(got))
	}
	if got := ask("abc"); len(got) != 5004 {
		t.Errorf("a short id: %d names, want all 5004", len(got))
	}
}
