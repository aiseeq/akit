package gitroot

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMainFromCommon(t *testing.T) {
	for _, tc := range []struct{ common, want string }{
		{"/repo/.git", "/repo"}, {"/repo/other", ""}, {"/repo/.git ", ""}, {"", ""},
	} {
		if got := MainFromCommon(tc.common); got != tc.want {
			t.Errorf("MainFromCommon(%q) = %q, want %q", tc.common, got, tc.want)
		}
	}
}

func TestMainWorktreeRepositories(t *testing.T) {
	base := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	check := func(dir, want string, bare bool) {
		t.Helper()
		paths := strings.Split(run(dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir"), "\n")
		if len(paths) != 3 {
			t.Fatalf("unexpected paths: %q", paths)
		}
		git := func(args ...string) (string, error) {
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
			out, err := cmd.Output()
			return string(out), err
		}
		got, err := MainWorktree(paths[0], paths[1], paths[2], git)
		if bare {
			if got != "" || !errors.Is(err, ErrBareRepository) {
				t.Fatalf("bare: %q, %v", got, err)
			}
			return
		}
		if err != nil || got != want {
			t.Fatalf("MainWorktree(%s) = %q, %v; want %q", dir, got, err, want)
		}
	}
	main := filepath.Join(base, "checkout")
	run(base, "init", "-q", main)
	linked := filepath.Join(base, "linked")
	run(main, "worktree", "add", "-q", "--orphan", "-b", "linked", linked)
	check(main, main, false)
	check(linked, main, false)
	metadata := filepath.Join(base, "metadata", "other")
	if err := os.MkdirAll(filepath.Dir(metadata), 0755); err != nil {
		t.Fatal(err)
	}
	separate := filepath.Join(base, "separate")
	run(base, "init", "-q", "--separate-git-dir", metadata, separate)
	check(separate, separate, false)
	separateLinked := filepath.Join(base, "separate-linked")
	run(separate, "worktree", "add", "-q", "--orphan", "-b", "linked", separateLinked)
	run(separate, "config", "core.worktree", "../../separate")
	check(separateLinked, separate, false)
	bare := filepath.Join(base, "bare")
	run(base, "init", "-q", "--bare", bare)
	bareLinked := filepath.Join(base, "bare-linked")
	run(bare, "worktree", "add", "-q", "--orphan", "-b", "linked", bareLinked)
	check(bareLinked, "", true)
	git := func(args ...string) (string, error) { return run(bare, args...), nil }
	got, err := MainWorktree("", bare, bare, git)
	if got != "" || !errors.Is(err, ErrBareRepository) {
		t.Fatalf("bare repository: %q, %v", got, err)
	}
}

func TestMainWorktreeOutput(t *testing.T) {
	failure := errors.New("failure")
	for _, tc := range []struct {
		name, list, config, gitDir, want string
		listErr, configErr               error
		bare                             bool
	}{
		{name: "normal", list: "worktree /main\nHEAD abc\n\nworktree /linked\n", gitDir: "/common", want: "/main"},
		{name: "line ends of Windows", list: "worktree /main\r\nHEAD abc\r\n\r\n", gitDir: "/common", want: "/main"},
		{name: "bare", list: "worktree /common\nbare\n", gitDir: "/common", bare: true},
		{name: "owner", list: "worktree /common\n", gitDir: "/common", want: "/root"},
		{name: "owner, unclean paths", list: "worktree /common/\n", gitDir: "/x/../common", want: "/root"},
		{name: "configured", list: "worktree /common\n", gitDir: "/other", config: "../main\n", want: "/main"},
		{name: "absolute config", list: "worktree /common\n", gitDir: "/other", config: "/elsewhere\n", want: "/elsewhere"},
		{name: "missing config", list: "worktree /common\n", gitDir: "/other", configErr: failure},
		{name: "config error with output", list: "worktree /common\n", gitDir: "/other", config: "/elsewhere\n", configErr: failure},
		{name: "empty config", list: "worktree /common\n", gitDir: "/other"},
		{name: "empty list"}, {name: "malformed", list: "HEAD abc\n"}, {name: "failure", listErr: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git := func(args ...string) (string, error) {
				if args[0] == "worktree" {
					return tc.list, tc.listErr
				}
				if args[0] == "config" {
					return tc.config, tc.configErr
				}
				return "", fmt.Errorf("unexpected command %v", args)
			}
			got, err := MainWorktree("/root", tc.gitDir, "/common", git)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if tc.bare && !errors.Is(err, ErrBareRepository) {
				t.Fatalf("bare: %v", err)
			}
			if tc.want == "" && err == nil {
				t.Fatal("expected error")
			}
			if tc.want != "" && err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The main tree is the same from anywhere in the repository. The folder above a bare .git holds no files of the
// repository: its linked tree stays the root.
func TestMainProject(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project, linked := filepath.Join(base, "project"), filepath.Join(base, "linked")
	plain, plainLinked, folder := filepath.Join(base, "plain"), filepath.Join(base, "plain-linked"), filepath.Join(base, "plain", "sub")
	for _, args := range [][]string{
		{"init", "-q", "--bare", filepath.Join(project, ".git")},
		{"-C", filepath.Join(project, ".git"), "worktree", "add", "-q", "--orphan", "-b", "linked", linked},
		{"init", "-q", plain},
		{"-C", plain, "worktree", "add", "-q", "--orphan", "-b", "linked", plainLinked},
	} {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, root, main string }{
		{linked, linked, project},
		{plain, plain, plain}, {folder, plain, plain}, {plainLinked, plain, plain},
		{base, base, ""},
	} {
		root, main, err := MainProject(tc.path)
		if root != tc.root || main != tc.main || err != nil {
			t.Errorf("MainProject(%s) = %q, %q, %v; want %q, %q", tc.path, root, main, err, tc.root, tc.main)
		}
	}
}

// Git that fails is not a path outside Git, nor a repository with files.
func TestMainProjectReportsAFailureOfGit(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for name, script := range map[string]string{
		"no answer":           "exit 1",
		"bare or not unknown": `case "$*" in *--is-bare-repository) exit 1 ;; esac; echo /repo/.git`,
	} {
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if root, main, err := MainProject("/repo/sub"); err == nil || root != "/repo/sub" {
			t.Errorf("%s: MainProject = %q, %q, %v; want the path itself and an error", name, root, main, err)
		}
	}
}
