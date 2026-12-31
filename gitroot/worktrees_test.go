package gitroot

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseWorktrees(t *testing.T) {
	const zero = "0000000000000000000000000000000000000000"
	out := "worktree /repo.git\x00bare\x00\x00" +
		"worktree /with a space\x00HEAD abc0\x00branch refs/heads/fix/a\x00\x00" +
		"worktree /unborn\x00HEAD " + zero + "\x00branch refs/heads/new\x00\x00" +
		"worktree /line\nHEAD end\x00HEAD def\x00detached\x00locked my reason\x00\x00" +
		"worktree /gone\x00HEAD def\x00detached\x00locked\x00prunable gitdir file points to non-existent location\x00\x00"
	want := []Worktree{
		{Path: "/repo.git", Bare: true},
		{Path: "/with a space", Head: "abc0", Branch: "fix/a"},
		{Path: "/unborn", Branch: "new"},
		{Path: "/line\nHEAD end", Head: "def", Locked: true, LockReason: "my reason"},
		{Path: "/gone", Head: "def", Locked: true, Prunable: true},
	}
	got, err := ParseWorktrees(out)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ParseWorktrees = %+v, %v\nwant %+v", got, err, want)
	}
	for _, bad := range []string{
		"", "worktree /a\n\n", "worktree /a\x00HEAD ab", "HEAD abc\x00\x00", "worktree \x00\x00", "worktree /a\x00\x00HEAD abc\x00\x00",
	} {
		if got, err := ParseWorktrees(bad); err == nil {
			t.Errorf("ParseWorktrees(%q) = %+v, want an error", bad, got)
		}
	}
}

func TestParseWorktreesOfGit(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, locked, gone := filepath.Join(base, "main tree"), filepath.Join(base, "locked\ntree"), filepath.Join(base, "gone")
	runGitTest(t, base, "init", "-q", "-b", "trunk", main)
	runGitTest(t, main, "worktree", "add", "-q", "--orphan", "-b", "topic/a", locked)
	runGitTest(t, main, "worktree", "lock", "--reason", "my reason", locked)
	runGitTest(t, main, "worktree", "add", "-q", "--orphan", "-b", "b", gone)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	got, err := ParseWorktrees(runGitTest(t, main, "worktree", "list", "--porcelain", "-z"))
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got[1:], func(a, b Worktree) int { return strings.Compare(b.Path, a.Path) })
	want := []Worktree{
		{Path: main, Branch: "trunk"},
		{Path: locked, Branch: "topic/a", Locked: true, LockReason: "my reason"},
		{Path: gone, Branch: "b", Prunable: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func ExampleParseWorktrees() {
	trees, err := ParseWorktrees("worktree /project\x00HEAD 1f2e\x00branch refs/heads/main\x00\x00")
	fmt.Println(trees[0].Path, trees[0].Branch, err)
	// Output: /project main <nil>
}
