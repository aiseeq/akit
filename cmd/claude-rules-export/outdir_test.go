package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// git runs git in dir without the user's configuration and with an identity for commits.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "protocol.file.allow=always"}, args...)...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return string(out)
}

func commitAll(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "export")
}

// committedExport is an export made into an empty repository and committed there.
func committedExport(t *testing.T) (src, rules, out string) {
	t.Helper()
	src, rules = fixture(t)
	out = filepath.Join(t.TempDir(), "out")
	git(t, filepath.Dir(out), "init", "-q", out)
	if code, _, stderr := runExport(t, "--src-home", src, "--rules", rules, out); code != 0 {
		t.Fatalf("first run: code %d %q", code, stderr)
	}
	commitAll(t, out)
	return src, rules, out
}

func refused(t *testing.T, src, rules, out, want string) {
	t.Helper()
	before := snapshot(t, out)
	code, _, stderr := runExport(t, "--src-home", src, "--rules", rules, out)
	if code != exitUsage || !strings.Contains(stderr, want) {
		t.Errorf("code %d %q, want a refusal with %q", code, stderr, want)
	}
	if after := snapshot(t, out); after != before {
		t.Errorf("OUT_DIR changed:\n%s\n---\n%s", before, after)
	}
}

// What git cannot bring back is never cleared: one such thing in OUT_DIR refuses the run and leaves all of it.
func TestExportRefusesUncommitted(t *testing.T) {
	const script = "skills/jira/run.sh"
	for _, c := range []struct {
		name   string
		change func(t *testing.T, out string)
		want   string
	}{
		{"edited", func(t *testing.T, out string) {
			write(t, filepath.Join(out, script), "#!/bin/sh\necho changed\n", 0o755)
		}, script},
		{"edited, same size", func(t *testing.T, out string) {
			write(t, filepath.Join(out, script), "#!/bin/sh\necho ko\n", 0o755)
		}, script},
		{"staged", func(t *testing.T, out string) {
			write(t, filepath.Join(out, script), "#!/bin/sh\necho changed\n", 0o755)
			git(t, out, "add", "-A")
		}, script},
		{"mode", func(t *testing.T, out string) {
			if err := os.Chmod(filepath.Join(out, script), 0o644); err != nil {
				t.Fatal(err)
			}
		}, script},
		{"link retargeted", func(t *testing.T, out string) {
			p := filepath.Join(out, "skills/jira/README.md")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("run.sh", p); err != nil {
				t.Fatal(err)
			}
		}, "skills/jira/README.md"},
		{"untracked", func(t *testing.T, out string) {
			write(t, filepath.Join(out, "skills/jira/notes.md"), "mine\n", 0o644)
		}, "notes.md"},
		{"untracked, hidden by the configuration", func(t *testing.T, out string) {
			git(t, out, "config", "status.showUntrackedFiles", "no")
			write(t, filepath.Join(out, "notes.md"), "mine\n", 0o644)
		}, "notes.md"},
		{"ignored", func(t *testing.T, out string) {
			write(t, filepath.Join(out, ".git/info/exclude"), "*.local\n", 0o644)
			write(t, filepath.Join(out, "skills/jira/key.local"), "mine\n", 0o644)
		}, "key.local"},
		{"repository inside", func(t *testing.T, out string) {
			git(t, out, "init", "-q", "skills/own")
			write(t, filepath.Join(out, "skills/own/f"), "mine\n", 0o644)
		}, "skills/own"},
		{"submodule", func(t *testing.T, out string) {
			own := filepath.Join(t.TempDir(), "own")
			git(t, filepath.Dir(own), "init", "-q", own)
			write(t, filepath.Join(own, "f"), "x\n", 0o644)
			commitAll(t, own)
			git(t, out, "submodule", "--quiet", "add", own, "skills/own")
			commitAll(t, out)
		}, "skills/own"},
		{"assume-unchanged", func(t *testing.T, out string) {
			git(t, out, "update-index", "--assume-unchanged", script)
			write(t, filepath.Join(out, script), "#!/bin/sh\necho changed\n", 0o755)
		}, script},
		{"skip-worktree", func(t *testing.T, out string) {
			git(t, out, "update-index", "--skip-worktree", script)
			write(t, filepath.Join(out, script), "#!/bin/sh\necho changed\n", 0o755)
		}, script},
	} {
		t.Run(c.name, func(t *testing.T) {
			src, rules, out := committedExport(t)
			c.change(t, out)
			refused(t, src, rules, out, c.want)
		})
	}
}

// A second export is refused while the first one is not committed: git has no copy of it yet.
func TestExportRefusesUncommittedExport(t *testing.T) {
	src, rules := fixture(t)
	out := filepath.Join(t.TempDir(), "out")
	git(t, filepath.Dir(out), "init", "-q", out)
	if code, _, stderr := runExport(t, "--src-home", src, "--rules", rules, out); code != 0 {
		t.Fatalf("first run: code %d %q", code, stderr)
	}
	refused(t, src, rules, out, "git cannot bring back")
}

// Private data in the build leaves OUT_DIR as it was, a new one is not made; the build itself is kept and named.
// With the list corrected the same call goes through, nothing to commit or undo in between.
func TestExportWithPrivateDataLeavesOutDir(t *testing.T) {
	src, rules, out := committedExport(t)
	builds := t.TempDir()
	t.Setenv("TMPDIR", builds)
	const skill = "skills/jira/SKILL.md"
	write(t, filepath.Join(src, ".claude", skill), "личное: x\nnew text, fixture@example.org\n", 0o644)
	before := snapshot(t, out)
	fresh := filepath.Join(t.TempDir(), "fresh")
	for _, dir := range []string{out, fresh} {
		code, stdout, _ := runExport(t, "--src-home", src, "--rules", rules, dir)
		if code != exitDirty || !strings.Contains(stdout, skill+":1: email") {
			t.Fatalf("%s: code %d %q, want the hit", dir, code, stdout)
		}
		if after := snapshot(t, out); after != before {
			t.Fatalf("%s: OUT_DIR changed:\n%s\n---\n%s", dir, before, after)
		}
		if _, err := os.Lstat(fresh); !os.IsNotExist(err) {
			t.Fatalf("%s: a new OUT_DIR was made: %v", dir, err)
		}
		_, named, _ := strings.Cut(stdout, "the build is in ")
		build, _, _ := strings.Cut(named, ",")
		if filepath.Dir(build) != builds {
			t.Fatalf("%s: the build is not named: %q", dir, stdout)
		}
		if got := read(t, filepath.Join(build, skill)); got != "new text, fixture@example.org\n" {
			t.Errorf("%s: build %q", dir, got)
		}
		if err := os.RemoveAll(build); err != nil {
			t.Fatal(err)
		}
	}

	write(t, filepath.Join(rules, "manifest/replace.tsv"), "fixture@example.org\t<mail>\n", 0o644)
	if code, stdout, stderr := runExport(t, "--src-home", src, "--rules", rules, out); code != 0 {
		t.Fatalf("after the correction: code %d %q %q", code, stdout, stderr)
	}
	if got := read(t, filepath.Join(out, skill)); got != "new text, <mail>\n" {
		t.Errorf("export %q", got)
	}
	if left, err := os.ReadDir(builds); err != nil || len(left) != 0 {
		t.Errorf("a clean run left its build: %v %v", left, err)
	}
}

// A clean repository of something else is not an export to replace. One without files is taken.
func TestExportRefusesOtherRepository(t *testing.T) {
	src, rules := fixture(t)
	out := filepath.Join(t.TempDir(), "out")
	git(t, filepath.Dir(out), "init", "-q", out)
	git(t, out, "commit", "-q", "--allow-empty", "-m", "start")
	if code, _, stderr := runExport(t, "--src-home", src, "--rules", rules, out); code != 0 {
		t.Fatalf("repository without files: code %d %q", code, stderr)
	}

	other := filepath.Join(t.TempDir(), "other")
	git(t, filepath.Dir(other), "init", "-q", other)
	write(t, filepath.Join(other, "main.go"), "package main\n", 0o644)
	write(t, filepath.Join(other, "CLAUDE.md"), "# rules\n", 0o644)
	commitAll(t, other)
	refused(t, src, rules, other, "without an earlier export")
}

// A folder that holds something and is not the root of its own repository is refused, whatever repository is
// around it or is named by the environment.
func TestExportRefusesFolderWithoutOwnRepository(t *testing.T) {
	src, rules, repo := committedExport(t)
	plain := filepath.Join(t.TempDir(), "plain")
	write(t, filepath.Join(plain, "notes.md"), "mine\n", 0o644)
	refused(t, src, rules, plain, "not a git repository")
	refused(t, src, rules, filepath.Join(repo, "skills"), "not the root")

	broken := filepath.Join(t.TempDir(), "broken")
	write(t, filepath.Join(broken, ".git/HEAD"), "ref\n", 0o644)
	refused(t, src, rules, broken, "not a git repository")

	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	git(t, filepath.Dir(elsewhere), "init", "-q", elsewhere)
	git(t, elsewhere, "config", "core.worktree", repo)
	write(t, filepath.Join(elsewhere, "notes.md"), "mine\n", 0o644)
	refused(t, src, rules, elsewhere, "give a new folder")

	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
	t.Setenv("GIT_WORK_TREE", plain)
	refused(t, src, rules, plain, "not a git repository")
}

// A linked worktree is a repository root too; its .git file stays.
func TestExportIntoLinkedWorktree(t *testing.T) {
	src, rules, repo := committedExport(t)
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "other", wt)
	link := read(t, filepath.Join(wt, ".git"))
	if code, _, stderr := runExport(t, "--src-home", src, "--rules", rules, wt); code != 0 {
		t.Fatalf("code %d %q", code, stderr)
	}
	if got := read(t, filepath.Join(wt, ".git")); got != link {
		t.Errorf(".git file changed: %q", got)
	}
	if status := git(t, wt, "status", "--porcelain"); status != "" {
		t.Errorf("the same export differs from the committed one:\n%s", status)
	}
}

// Git does not keep empty folders: one a skill brought stays in OUT_DIR after the commit and must not stop the
// next run.
func TestExportReplacesEmptyFolder(t *testing.T) {
	src, rules := fixture(t)
	if err := os.MkdirAll(filepath.Join(src, ".claude/skills/jira/empty/deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	git(t, filepath.Dir(out), "init", "-q", out)
	for run := 1; run <= 2; run++ {
		if code, _, stderr := runExport(t, "--src-home", src, "--rules", rules, out); code != 0 {
			t.Fatalf("run %d: code %d %q", run, code, stderr)
		}
		if st, err := os.Stat(filepath.Join(out, "skills/jira/empty/deep")); err != nil || !st.IsDir() {
			t.Fatalf("run %d: empty folder: %v %v", run, st, err)
		}
		if run == 1 {
			commitAll(t, out)
		}
	}
}

// A run that fails after clearing says that OUT_DIR is incomplete.
func TestReplaceExportNamesIncompleteFolder(t *testing.T) {
	_, _, out := committedExport(t)
	stage := t.TempDir()
	if err := os.Symlink("x", filepath.Join(stage, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := replaceExport(out, stage); err == nil || !strings.Contains(err.Error(), "left incomplete") {
		t.Errorf("error %v", err)
	}
}

// A .git skill and paths equal without regard to case fail the build before OUT_DIR is touched.
func TestExportRefusesUnsafeNames(t *testing.T) {
	for _, c := range []struct{ name, skills, want string }{
		{".git skill", "jira\n.GIT\n", "invalid skill name"},
		{"case collision", "jira\nJira\n", "differ only in case"},
	} {
		t.Run(c.name, func(t *testing.T) {
			src, rules, out := committedExport(t)
			write(t, filepath.Join(src, ".claude/skills/.GIT/SKILL.md"), "x\n", 0o644)
			write(t, filepath.Join(src, ".claude/skills/Jira/SKILL.md"), "x\n", 0o644)
			write(t, filepath.Join(rules, "manifest/skills.txt"), c.skills, 0o644)
			refused(t, src, rules, out, c.want)
		})
	}
}

// snapshot is the paths, modes, contents and link targets of a folder in one string, .git left out.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && d.IsDir() {
			return filepath.SkipDir
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		b.WriteString(p + " " + st.Mode().String())
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			b.WriteString(" -> " + l)
		case st.Mode().IsRegular():
			b.WriteString(" " + read(t, p))
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The usual OUT_DIR lies inside a read folder, next to an exported file: two runs in a row leave the source whole.
func TestExportIntoWorkFolder(t *testing.T) {
	src, rules := fixture(t)
	out := filepath.Join(src, "work", "claude-rules")
	git(t, src, "init", "-q", out)
	for run := 1; run <= 2; run++ {
		if code, _, stderr := runExport(t, "--src-home", src, "--rules", rules, out); code != 0 {
			t.Fatalf("run %d: code %d %q", run, code, stderr)
		}
		if run == 1 {
			commitAll(t, out)
		}
	}
	if read(t, filepath.Join(src, "work/CLAUDE.md")) != "# Work rules\n" || read(t, filepath.Join(out, "work/CLAUDE.md")) != "# Work rules\n" {
		t.Error("source or export wrong")
	}
}
