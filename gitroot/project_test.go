package gitroot

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestProjectWithForeignGitDir: a hook of git runs its commands with GIT_DIR of its own repository, and the answer is
// about the path that was asked for.
func TestProjectWithForeignGitDir(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, bare := filepath.Join(dir, "repo"), filepath.Join(dir, "other.git")
	for _, args := range [][]string{{"init", "-q", repo}, {"init", "-q", "--bare", bare}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	for _, foreign := range []string{bare, filepath.Join(dir, "missing")} {
		t.Setenv("GIT_DIR", foreign)
		if main, err := MainRoot(repo); main != repo || err != nil {
			t.Errorf("GIT_DIR=%s: MainRoot %q, %v; want %q", foreign, main, err, repo)
		}
		if is, err := Bare(repo); is || err != nil {
			t.Errorf("GIT_DIR=%s: Bare %v, %v; want false", foreign, is, err)
		}
	}
}
