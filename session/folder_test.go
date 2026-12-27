package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectFolder(t *testing.T) {
	for cwd, want := range map[string]string{
		"/home/u/.cache/run-1_x": "-home-u--cache-run-1-x",
		"/home/u/Проект 2":       "-home-u--------2",
		"/w/a\U0001F600b":        "-w-a--b",
		"/w/€":                   "-w--",
		"":                       "",
	} {
		if got := ProjectFolder(cwd); got != want {
			t.Errorf("ProjectFolder(%q) = %q, want %q", cwd, got, want)
		}
	}
}

const (
	padID    = "00000000-0000-4000-8000-000000000001"
	padOther = "00000000-0000-4000-8000-0000000000ab"
)

func TestScratchpadNumber(t *testing.T) {
	if got := ScratchpadNumber(padID); got != "646178507792" {
		t.Errorf("ScratchpadNumber = %s", got)
	}
	for n := range 200 { // one in ten of the numbers begins with a zero
		if got := ScratchpadNumber(padID + string(rune('a'+n%26)) + string(rune('a'+n/26))); len(got) != 12 {
			t.Fatalf("ScratchpadNumber = %q, want 12 digits", got)
		}
	}
}

func TestParseScratchpad(t *testing.T) {
	old := Scratchpad{ID: padOther, Project: "-home-u-git-app"}
	for path, want := range map[string]Scratchpad{
		"/tmp/claude-1000/s/646178507792":                                           {Number: "646178507792"},
		"/tmp/claude-1000/s/646178507792/scratchpad/claude-7/s/1":                   {Number: "646178507792"},
		"/c/claude-tmp/claude-1/-home-u-git-app/" + padOther:                        old,
		"/c/claude-1/-home-u-git-app/00000000-0000-4000-8000-0000000000AB/tasks/x/": old,
		"/home/claude-1/.cache/claude-tmp/claude-1000/s/646178507792":               {Number: "646178507792"},
		"/tmp/claude-1000/-home-u":                                                  {Project: "-home-u"},
		"/tmp/claude-1000/-home-u/tasks":                                            {Project: "-home-u"},
		"/tmp/claude-1000/-home-u/00000000-0000-4000-8000-00000000000g":             {Project: "-home-u"},
		"/tmp/claude-1000/-home-u/00000000x0000-4000-8000-000000000001":             {Project: "-home-u"},
	} {
		if got, ok := ParseScratchpad(path); !ok || got != want {
			t.Errorf("ParseScratchpad(%s) = %+v, %v; want %+v", path, got, ok, want)
		}
	}
	for _, path := range []string{
		"", "/", "/tmp/claude-1000", "/tmp/claude-1000/s", "/tmp/claude-1000/s/64617850779", "/tmp/claude-1000/s/64617850779x",
		"/tmp/claude-tmp/s/646178507792", "/tmp/claude-/s/646178507792", "/tmp/s/646178507792",
		"/tmp/claude-1000/home/" + padID,
	} {
		if got, ok := ParseScratchpad(path); ok || got != (Scratchpad{}) {
			t.Errorf("ParseScratchpad(%s) = %+v, %v; want none", path, got, ok)
		}
	}
}

func TestScratchpads(t *testing.T) {
	projects := t.TempDir()
	write := func(age time.Duration, parts ...string) {
		t.Helper()
		path := filepath.Join(append([]string{projects}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	const moved, folder = "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
	write(0, "-app", padID+".jsonl")
	write(0, "-app", padID, "subagents", "agent-1.jsonl") // the folder of the same session
	write(3*time.Hour, "-a", moved+".jsonl")
	write(time.Hour, "-b", moved+".jsonl")
	write(2*time.Hour, "-c", moved+".jsonl")
	write(0, "-app", folder, "subagents", "agent-1.jsonl") // its transcript is gone
	write(0, "-app", "notes.jsonl")
	write(0, "-app", padOther+".txt")
	write(0, "stray", padOther+".jsonl")
	pads, err := ReadScratchpads(projects)
	if err != nil {
		t.Fatal(err)
	}
	if len(pads) != 3 || len(pads[ScratchpadNumber(padID)]) != 1 || len(pads[ScratchpadNumber(moved)]) != 3 {
		t.Fatalf("scratchpads: %+v", pads)
	}
	for id, project := range map[string]string{padID: "-app", moved: "-b", folder: "-app"} {
		want := Scratchpad{Number: ScratchpadNumber(id), ID: id, Project: project}
		if got, ok := pads.Of("/tmp/claude-1/s/" + want.Number + "/scratchpad/x"); !ok || got != want {
			t.Errorf("Of(%s) = %+v, %v; want %+v", id, got, ok, want)
		}
	}
	unknown := Scratchpad{Number: ScratchpadNumber(padOther)}
	if got, ok := pads.Of("/tmp/claude-1/s/" + unknown.Number); !ok || got != unknown {
		t.Errorf("a number of no known session: %+v, %v", got, ok)
	}
	old := Scratchpad{ID: padOther, Project: "-gone"}
	if got, ok := pads.Of("/tmp/claude-1/-gone/" + padOther); !ok || got != old {
		t.Errorf("the older layout: %+v, %v", got, ok)
	}
	if got, ok := pads.Of("/tmp/claude-1/other"); ok {
		t.Errorf("no session's folder: %+v", got)
	}
	if _, err := ReadScratchpads(filepath.Join(projects, "missing")); err == nil {
		t.Error("no error without the projects folder")
	}
}

func TestProjectInPath(t *testing.T) {
	const home = "/fake/home"
	for _, tc := range []struct {
		path, name, space string
	}{
		{home + "/git/alpha", "alpha", "git"},
		{home + "/git/alpha/sub", "alpha", "git"},
		{home + "/work/beta", "beta", "work"},
		{home + "/work/beta/sub", "beta", "work"},
		{home + "/.cache/worktrees/gamma", "gamma", ""},
		{home + "/.cache/worktrees/gamma/sub", "gamma", ""},
		{home + "/agent-data/ticket/lead", "lead", ""},
		{home + "/agent-data/ticket/lead/sub", "lead", ""},
		{home + "/agent-data/month/delta", "delta", ""},
		{home + "/agent-data/month/delta/sub", "delta", ""},
		{home + "/.claude/data/epsilon", "epsilon", ""},
		{home + "/.claude/data/epsilon/sub", "epsilon", ""},
		{home + "/run/123/zeta", "zeta", ""},
		{home + "/run/123/zeta/sub", "zeta", ""},
		{home + "/run/worker-a.0123456789abcdef/tree/sub", "", ""},
		{home + "/run/worker-a.0123456789abcdef/x/0", "", ""},
		{home + "/run/worker-a.0123456789abcdef/use-1", "", ""},
		{home + "/run/worker-move-0123abcd/game", "game", ""},
		{home + "/run/worker-base.lTXH-0123abcd/game", "game", ""},
		{home + "/run/merge.0123456789abcdef/game", "game", ""},
		{home + "/git/worker-a.0123456789abcdef", "worker-a.0123456789abcdef", "git"},
		{home + "/git", "", ""},
		{home + "/work", "", ""},
		{home + "/.cache/worktrees", "", ""},
		{home + "/agent-data/ticket", "", ""},
		{home + "/agent-data/month", "", ""},
		{home + "/.claude/data", "", ""},
		{home + "/run", "", ""},
		{home + "/run/123", "", ""},
		{home + "/git-old/x", "", ""},
		{"/other/git/alpha", "", ""},
		{"relative/git/alpha", "", ""},
		{home + "/work/../git/theta", "theta", "git"},
	} {
		if gotName, gotSpace := ProjectInPath(home, tc.path); gotName != tc.name || gotSpace != tc.space {
			t.Errorf("ProjectInPath(%q) = (%q, %q), want (%q, %q)", tc.path, gotName, gotSpace, tc.name, tc.space)
		}
	}
}
