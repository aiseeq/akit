package gitroot

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCleanLocalEnvPreservingConfig(t *testing.T) {
	clean, err := CleanLocalEnvPreservingConfig([]string{
		"GIT_DIR=/foreign", "GIT_WORK_TREE=/foreign", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_PARAMETERS=",
		"GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*", "PATH=/bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(clean, "\n")
	for _, kept := range []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_PARAMETERS=", "PATH=/bin"} {
		if !slices.Contains(clean, kept) {
			t.Errorf("lost %q in %v", kept, clean)
		}
	}
	for _, removed := range []string{"GIT_DIR=", "GIT_WORK_TREE="} {
		if strings.Contains(joined, removed) {
			t.Errorf("kept repository binding %q in %v", removed, clean)
		}
	}
}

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

// TestProjectOfAnotherOwner: safe.directory given in the environment holds, as a container or a CI job gives it.
func TestProjectOfAnotherOwner(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "init", "-q")
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "safe.directory")
	t.Setenv("GIT_CONFIG_VALUE_0", "*")
	if main, err := MainRoot(repo); main != repo || err != nil {
		t.Errorf("MainRoot %q, %v; want %q", main, err, repo)
	}
	if is, err := Bare(repo); is || err != nil {
		t.Errorf("Bare %v, %v; want false", is, err)
	}
}
