package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/transcript"
)

func TestAllAndSessionRejectedBeforeDatabase(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	e.serve(t, ch)
	for _, args := range [][]string{{"--all", dbOtherSession[:8]}, {"--all", "--role", "user", "--grep", "-i", "upshift", "--since", "2026-10-24"}} {
		code, _, stderr := runTL(t, e, args...)
		if code != exitUsage || stderr != "tl: --all and SESSION together; pick one\n" {
			t.Errorf("%q: exit=%d stderr=%q", args, code, stderr)
		}
	}
	if got := ch.requests(); len(got) != 0 {
		t.Fatalf("malformed --all invocation queried database: %v", got)
	}
}

func TestAllAndRefRefusedBeforeDatabase(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	e.serve(t, ch)
	ref := dbOtherSession[:8] + ":99999"
	code, out, stderr := runTL(t, e, "--all", ref)
	if code != exitUsage || out != "" || !strings.Contains(stderr, "REF combined with --all") {
		t.Fatalf("REF: exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if got := ch.requests(); len(got) != 0 {
		t.Fatalf("REF path queried database: %v", got)
	}
}

func TestDBSubagentsOmitsDiskOnlyFileWithoutFallback(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	diskOnly := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", dbOtherSession, "subagents", "agent-deadbeef.jsonl")
	writeWorkFile(t, diskOnly, []string{userRecord("2026-10-25T10:10:50.000Z", "disk-only-subagent-marker")})
	ch := newFakeCH(t, paths, unloaded)
	e.serve(t, ch)
	codeDB, outDB, errDB := runTL(t, e, dbOtherSession[:8], "--subagents", "--max", "0")
	if codeDB != 0 || !strings.Contains(outDB, "задача субагенту: sub") || strings.Contains(outDB, "disk-only-subagent-marker") {
		t.Fatalf("unexpected subagent listing: exit=%d stdout=%q stderr=%q", codeDB, outDB, errDB)
	}
	if !slices.Contains(ch.requests(), "files") {
		t.Fatalf("missing files query: requests=%v stderr=%q", ch.requests(), errDB)
	}
}

func TestDBContextDoesNotReadUnselectedLongText(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	e.serve(t, ch)
	code, out, stderr := runTL(t, e, "--all", "--grep", "needle", "-C", "1", "--max", "0")
	if code != 0 || out == "" {
		t.Fatalf("context query: exit=%d stderr=%q output=%q", code, stderr, out)
	}
	shown := strings.Count(out, "\n") - 1 - strings.Count("\n"+out, "\n== ")
	if ch.eventRunes = slices.DeleteFunc(ch.eventRunes, func(n int) bool { return n == 0 }); len(ch.eventRunes) > 0 || len(ch.textPairs) != 1 {
		t.Fatalf("the query of -C brought texts of %v characters, texts were read %d times", ch.eventRunes, len(ch.textPairs))
	}
	if asked := strings.Count(ch.textPairs[0], "("); asked != shown {
		t.Fatalf("texts of %d events were read for %d shown", asked, shown)
	}
}

func TestReviewHugeContext(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	e.serve(t, ch)
	checkDBOutput(t, e, 0, "needle alpha", "", dbOtherSession[:8], "--grep", "needle alpha", "-C", "9223372036854775807", "--max", "0")
}

// A child that is on disk but not loaded yet must not let stored, already removed children back into the list.
func TestDiskOnlyChildKeepsRemovedStoredChildOut(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	var parentPath string
	for _, p := range paths {
		if filepath.Base(p) == dbOtherSession+".jsonl" {
			parentPath = p
			break
		}
	}
	if parentPath == "" {
		t.Fatal("no parent transcript in the corpus")
	}
	parent, err := transcript.SourceAt(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(filepath.Dir(parentPath), dbOtherSession, "subagents")
	live := filepath.Join(subdir, "agent-deadbeef.jsonl")
	removed := filepath.Join(subdir, "agent-feedface.jsonl")
	// Keep only the new unindexed child on disk.
	others, err := filepath.Glob(filepath.Join(subdir, "agent-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range others {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	writeWorkFile(t, live, []string{userRecord("2026-10-25T10:10:50.000Z", "disk-only")})
	d := &dbPath{opts: options{args: []string{parentPath}, subagents: true}, e: e, files: map[string]*dbFile{
		parentPath: {path: parentPath, session: parent.ID},
		removed:    {path: removed, kind: "sub", parent: parent.ID, session: "feedface"},
	}}
	got, err := d.resolveSessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range got {
		if s.Path == removed {
			t.Fatalf("removed child %s listed although %s is on disk", removed, live)
		}
	}
}
