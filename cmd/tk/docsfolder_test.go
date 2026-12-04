package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func docsFolderDirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func docsFolderGit(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func docsFolderNew(t *testing.T, cwd, to string) (int, string) {
	t.Helper()
	t.Chdir(cwd)
	args := []string{"new", "fresh", "--by", "tester"}
	if to != "" {
		args = append(args, "--to", to)
	}
	var out, errout bytes.Buffer
	code := runMain(args, time.Now(), &out, &errout)
	return code, out.String() + errout.String()
}

// docsFolderFresh lists the folders of the new ticket under base.
func docsFolderFresh(t *testing.T, base string) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(entry.Name(), "-fresh.md") {
			rel, relErr := filepath.Rel(base, filepath.Dir(path))
			if relErr != nil {
				return relErr
			}
			dirs = append(dirs, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

func TestNewPutsTicketsOfADocsFolderIntoItsProject(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, home string)
		cwd   string
		to    string // HOME/ stands for the home folder
		want  string
	}{
		{name: "absolute", to: "HOME/p/docs", want: "p/docs/tasks"},
		{name: "trailing slash", to: "HOME/p/docs/", want: "p/docs/tasks"},
		{name: "dot elements", to: "HOME/p/./docs/../docs", want: "p/docs/tasks"},
		{name: "tasks folder itself", to: "HOME/p/docs/tasks", want: "p/docs/tasks"},
		{name: "nested docs", to: "HOME/p/docs/docs", want: "p/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "p/docs/docs/tasks")) }},
		{name: "stray nested queue", to: "HOME/p/docs", want: "p/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "p/docs/docs/tasks")) }},
		{name: "symlink to docs", to: "HOME/link", want: "p/docs/tasks",
			setup: func(t *testing.T, home string) {
				if err := os.Symlink(filepath.Join(home, "p/docs"), filepath.Join(home, "link")); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "docs is a symlink", to: "HOME/p2/docs", want: "store/kept/tasks",
			setup: func(t *testing.T, home string) {
				docsFolderDirs(t, filepath.Join(home, "store/kept/tasks"), filepath.Join(home, "p2"))
				if err := os.Symlink(filepath.Join(home, "store/kept"), filepath.Join(home, "p2/docs")); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "docs folder without tasks", to: "HOME/bare/docs", want: "bare/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "bare/docs")) }},
		{name: "tasks folder with its own history", to: "HOME/p/docs/tasks", want: "p/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderGit(t, "init", "-q", filepath.Join(home, "p/docs/tasks")) }},
		{name: "docs is a file inside docs", to: "HOME/p/docs", want: "p/docs/tasks",
			setup: func(t *testing.T, home string) {
				if err := os.WriteFile(filepath.Join(home, "p/docs/docs"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "name docs", to: "docs", want: "git/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "git/docs/tasks")) }},
		{name: "name docs with slash", to: "docs/", want: "git/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "git/docs/tasks")) }},
		{name: "relative project docs", to: "p3/docs", want: "git/p3/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "git/p3/docs/tasks")) }},
		{name: "relative with dots", to: "./p3/docs/", want: "work/p3/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "work/p3/docs/tasks")) }},
		{name: "git project docs", to: "HOME/g/docs", want: "g/docs/tasks",
			setup: func(t *testing.T, home string) {
				docsFolderDirs(t, filepath.Join(home, "g/docs"))
				docsFolderGit(t, "init", "-q", filepath.Join(home, "g"))
			}},
		{name: "cwd docs outside git", cwd: "p/docs", want: "p/docs/tasks"},
		{name: "cwd docs with a stray nested queue", cwd: "p/docs", want: "p/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "p/docs/docs/tasks")) }},
		{name: "cwd inside the stray nested queue", cwd: "p/docs/docs/tasks", want: "p/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "p/docs/docs/tasks")) }},
		{name: "cwd docs without tasks outside git", cwd: "bare/docs", want: "bare/docs/tasks",
			setup: func(t *testing.T, home string) { docsFolderDirs(t, filepath.Join(home, "bare/docs")) }},
		{name: "cwd docs in git", cwd: "g/docs", want: "g/docs/tasks",
			setup: func(t *testing.T, home string) {
				docsFolderDirs(t, filepath.Join(home, "g/docs/docs/tasks"))
				docsFolderGit(t, "init", "-q", filepath.Join(home, "g"))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			docsFolderDirs(t, filepath.Join(home, "p/docs/tasks"), filepath.Join(home, "git"), filepath.Join(home, "work"))
			if tc.setup != nil {
				tc.setup(t, home)
			}
			code, text := docsFolderNew(t, filepath.Join(home, tc.cwd), strings.Replace(tc.to, "HOME", home, 1))
			if code != 0 {
				t.Fatalf("code=%d %s", code, text)
			}
			if got := docsFolderFresh(t, home); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("ticket is in %q, want %s", got, tc.want)
			}
		})
	}
}

func TestNewKeepsRealProjectsNamedDocs(t *testing.T) {
	for _, tc := range []struct {
		name string
		dirs []string
		kept string // a queue with a ticket
		git  string
		cwd  string
		to   string
		want string
	}{
		{name: "repository with its own queue", dirs: []string{"git/docs/docs/tasks"}, git: "git/docs", to: "HOME/git/docs", want: "git/docs/docs/tasks"},
		{name: "repository with a tasks folder too", dirs: []string{"git/docs/docs/tasks", "git/docs/tasks"}, git: "git/docs", to: "docs", want: "git/docs/docs/tasks"},
		{name: "docs folder of that repository", dirs: []string{"git/docs/docs/tasks"}, git: "git/docs", to: "HOME/git/docs/docs", want: "git/docs/docs/tasks"},
		{name: "new repository", dirs: []string{"git/docs", "git/tasks"}, git: "git/docs", to: "docs", want: "git/tasks/docs"},
		{name: "new repository by path", dirs: []string{"repos/docs"}, git: "repos/docs", to: "HOME/repos/docs", want: "repos/docs/docs/tasks"},
		{name: "cwd in a new repository", dirs: []string{"repos/docs"}, git: "repos/docs", cwd: "repos/docs", want: "repos/docs/docs/tasks"},
		{name: "project named tasks in docs", kept: "p/docs/tasks/docs/tasks", to: "HOME/p/docs/tasks", want: "p/docs/tasks/docs/tasks"},
		{name: "cwd in the repository", dirs: []string{"git/docs/docs/tasks", "git/docs/tasks"}, git: "git/docs", cwd: "git/docs", want: "git/docs/docs/tasks"},
		{name: "folder with its own queue", dirs: []string{"git/docs/docs/tasks"}, to: "HOME/git/docs", want: "git/docs/docs/tasks"},
		{name: "cwd in that folder", dirs: []string{"git/docs/docs/tasks"}, cwd: "git/docs", want: "git/docs/docs/tasks"},
		{name: "folder with tickets beside an empty tasks", dirs: []string{"git/docs/tasks"}, kept: "git/docs/docs/tasks", to: "HOME/git/docs", want: "git/docs/docs/tasks"},
		{name: "that folder by name", dirs: []string{"git/docs/tasks"}, kept: "git/docs/docs/tasks", to: "docs", want: "git/docs/docs/tasks"},
		{name: "cwd in that folder", dirs: []string{"git/docs/tasks"}, kept: "git/docs/docs/tasks", cwd: "git/docs", want: "git/docs/docs/tasks"},
		{name: "empty folder by name", dirs: []string{"git/docs"}, to: "docs", want: "git/docs/docs/tasks"},
		{name: "project next to a docs folder", dirs: []string{"git/docs/tasks", "git/p/docs/tasks"}, to: "p", want: "git/p/docs/tasks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			docsFolderDirs(t, filepath.Join(home, "git"), filepath.Join(home, "work"))
			for _, dir := range tc.dirs {
				docsFolderDirs(t, filepath.Join(home, dir))
			}
			if tc.kept != "" {
				docsFolderDirs(t, filepath.Join(home, tc.kept))
				writeRunMainTask(t, filepath.Join(home, tc.kept), "20200101-1000-MED-kept.md", "# Kept\n\nСтатус: готово\n")
			}
			if tc.git != "" {
				docsFolderGit(t, "init", "-q", filepath.Join(home, tc.git))
				if own := filepath.Join(home, tc.git, "docs/tasks"); !strings.Contains(tc.name, "new repository") {
					writeRunMainTask(t, own, "20200101-1000-MED-kept.md", "# Kept\n\nСтатус: открыт\n")
				}
			}
			code, text := docsFolderNew(t, filepath.Join(home, tc.cwd), strings.Replace(tc.to, "HOME", home, 1))
			if code != 0 {
				t.Fatalf("code=%d %s", code, text)
			}
			if got := docsFolderFresh(t, home); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("ticket is in %q, want %s", got, tc.want)
			}
		})
	}
}

func TestNewKeepsTheQueueOfAHomeNamedDocs(t *testing.T) {
	for _, linked := range []bool{false, true} {
		home := filepath.Join(t.TempDir(), "docs")
		docsFolderDirs(t, filepath.Join(home, "docs/tasks"), filepath.Join(home, "tasks"), filepath.Join(home, "sub"))
		t.Setenv("HOME", home)
		if linked {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(home, link); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", link)
		}
		for _, to := range []string{"", home} {
			if code, text := docsFolderNew(t, filepath.Join(home, "sub"), to); code != 0 {
				t.Fatalf("linked=%v code=%d %s", linked, code, text)
			}
			if got := docsFolderFresh(t, filepath.Dir(home)); len(got) != 1 || got[0] != "docs/docs/tasks" {
				t.Fatalf("linked=%v ticket is in %q", linked, got)
			}
			fresh, err := filepath.Glob(filepath.Join(home, "docs/tasks/*-fresh.md"))
			if err != nil || len(fresh) != 1 || os.Remove(fresh[0]) != nil {
				t.Fatalf("ticket %q: %v", fresh, err)
			}
		}
	}
}

func TestNewRefusesARepositoryNamedDocsWithOnlyTasks(t *testing.T) {
	for _, to := range []string{"docs", "", "separate", "separate docs"} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		repo := filepath.Join(home, "git/docs")
		docsFolderDirs(t, filepath.Join(repo, "tasks"))
		rest, separate := strings.CutPrefix(to, "separate")
		to = strings.TrimSpace(rest)
		if separate {
			docsFolderGit(t, "init", "-q", "--separate-git-dir", filepath.Join(home, "store.git"), repo)
		} else {
			docsFolderGit(t, "init", "-q", repo)
		}
		code, text := docsFolderNew(t, repo, to)
		if code == 0 || !strings.Contains(text, "--to "+filepath.Dir(repo)) {
			t.Errorf("--to %q: code=%d %s", to, code, text)
		}
		if got := docsFolderFresh(t, home); len(got) != 0 {
			t.Errorf("--to %q: ticket is in %q", to, got)
		}
		if _, err := os.Stat(filepath.Join(repo, "docs")); !os.IsNotExist(err) {
			t.Errorf("--to %q: docs was created: %v", to, err)
		}
	}
}

// A linked worktree leads to its main tree, whatever the worktree is called.
func TestNewFromAWorktreeNamedDocsUsesTheMainTree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo, worktree := filepath.Join(home, "git/p"), filepath.Join(home, "wt/docs")
	docsFolderDirs(t, filepath.Join(repo, "docs/tasks"))
	writeRunMainTask(t, filepath.Join(repo, "docs/tasks"), "20200101-1000-MED-kept.md", "# Kept\n\nСтатус: открыт\n")
	docsFolderGit(t, "init", "-q", repo)
	docsFolderGit(t, "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first")
	docsFolderGit(t, "-C", repo, "worktree", "add", "-q", worktree)
	docsFolderDirs(t, filepath.Join(worktree, "tasks"))
	if code, text := docsFolderNew(t, home, worktree); code != 0 {
		t.Fatalf("code=%d %s", code, text)
	}
	if got := docsFolderFresh(t, home); len(got) != 1 || got[0] != "git/p/docs/tasks" {
		t.Fatalf("ticket is in %q", got)
	}
}

func TestNewInAWorktreeNamedDocsWithItsOwnQueue(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo, worktree := filepath.Join(home, "repos/p"), filepath.Join(home, "wt/docs")
	docsFolderGit(t, "init", "-q", repo)
	docsFolderGit(t, "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first")
	docsFolderGit(t, "-C", repo, "worktree", "add", "-q", worktree)
	docsFolderDirs(t, filepath.Join(worktree, "tasks"))
	if code, text := docsFolderNew(t, worktree, ""); code != 0 {
		t.Fatalf("code=%d %s", code, text)
	}
	if got := docsFolderFresh(t, home); len(got) != 1 || got[0] != "wt/docs/docs/tasks" {
		t.Fatalf("ticket is in %q", got)
	}
}

func TestNewWarnsOfTicketsInANestedQueue(t *testing.T) {
	for _, tc := range []struct{ to, cwd, archive string }{
		{to: "HOME/p/docs"}, {to: "HOME/p/docs/docs"}, {cwd: "p/docs"}, {cwd: "p/docs/docs/tasks"},
		{to: "HOME/p/docs", archive: "p/docs/tasks-archive"}, {cwd: "p/docs", archive: "p/docs/tasks/archive"},
	} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		queue, nested := filepath.Join(home, "p/docs/tasks"), filepath.Join(home, "p/docs/docs/tasks")
		docsFolderDirs(t, queue, nested)
		writeRunMainTask(t, nested, "20200101-1000-HIGH-apart.md", "# Apart\n\nСтатус: открыт\n")
		kept := queue
		if tc.archive != "" {
			kept = filepath.Join(home, tc.archive)
			docsFolderDirs(t, kept)
		}
		writeRunMainTask(t, kept, "20200101-1000-MED-kept.md", "# Kept\n\nСтатус: готово\n")
		code, text := docsFolderNew(t, filepath.Join(home, tc.cwd), strings.Replace(tc.to, "HOME", home, 1))
		if code != 0 || !strings.Contains(text, nested+" holds tickets") || !strings.Contains(text, queue+"/") {
			t.Errorf("%+v: code=%d %s", tc, code, text)
		}
		if got := docsFolderFresh(t, home); len(got) != 1 || got[0] != "p/docs/tasks" {
			t.Errorf("%+v: ticket is in %q", tc, got)
		}
	}
}

func TestTicketsInANestedQueueStayReadable(t *testing.T) {
	for _, both := range []bool{false, true} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		queue, nested := filepath.Join(home, "git/docs/tasks"), filepath.Join(home, "git/docs/docs/tasks")
		docsFolderDirs(t, queue, nested)
		writeRunMainTask(t, nested, "20200101-1000-HIGH-apart.md", "# Apart\n\nСтатус: открыт\n\n## Журнал\n")
		if both {
			writeRunMainTask(t, queue, "20200101-1000-HIGH-kept.md", "# Kept\n\nСтатус: открыт\n\n## Журнал\n")
		}
		t.Chdir(filepath.Join(home, "git/docs"))
		var out, errout bytes.Buffer
		if code := runMain([]string{"ls"}, time.Now(), &out, &errout); code != 0 || !strings.Contains(out.String(), "apart") || strings.Contains(out.String(), "kept") {
			t.Errorf("both=%v code=%d out=%q err=%q", both, code, out.String(), errout.String())
		}
	}
}

// A link names the ticket where it lies, as tk show does.
func TestLinkToAProjectNamedDocsFindsItsTicket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	own, p := filepath.Join(home, "git/docs/docs/tasks"), filepath.Join(home, "git/p/docs/tasks")
	docsFolderDirs(t, own, p, filepath.Join(home, "git/docs/tasks"), filepath.Join(home, "work"))
	writeRunMainTask(t, own, "20200101-1000-MED-blocked.md", "# Blocked\n\nСтатус: открыт\n\n## Журнал\n")
	writeRunMainTask(t, filepath.Join(home, "git/docs/tasks"), "20200101-1000-MED-other.md", "# Other\n\nСтатус: открыт\n\n## Журнал\n")
	writeRunMainTask(t, p, "20200101-1000-MED-source.md", "# Source\n\nСтатус: открыт\n\n## Журнал\n")
	t.Chdir(filepath.Join(home, "git/p"))
	var out, errout bytes.Buffer
	if code := runMain([]string{"set", "source", "--blocks", "docs/blocked", "--by", "tester"}, time.Now(), &out, &errout); code != 0 {
		t.Fatalf("code=%d err=%q", code, errout.String())
	}
}

func TestQueueIsReadPastAStrayNestedOne(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "p/docs/tasks")
	docsFolderDirs(t, dir, filepath.Join(home, "p/docs/docs/tasks"))
	writeRunMainTask(t, dir, "20200101-1000-HIGH-kept.md", "# Kept\n\nСтатус: открыт\n\n## Журнал\n")
	t.Chdir(filepath.Join(home, "p/docs"))
	var out, errout bytes.Buffer
	if code := runMain([]string{"next", "--by", "tester"}, time.Now(), &out, &errout); code != 0 || !strings.Contains(out.String(), "kept") {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errout.String())
	}
}
