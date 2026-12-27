package pressure

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
}

func commitRepo(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "init")
}

func makeTicket(t *testing.T, project, name, status, extra string) string {
	t.Helper()
	dir := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	body := "# test\n\nСтатус: " + status + "\n## Журнал\n" + extra
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRushProjectRealRepositoryForms(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	base := t.TempDir()
	main := filepath.Join(base, "main")
	initRepo(t, main)
	nested := filepath.Join(main, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := RushProject(nested); err != nil || got != main {
		t.Fatalf("main nested root = %q, %v", got, err)
	}

	outside := filepath.Join(base, "external-worktree")
	commitRepo(t, main)
	git(t, main, "worktree", "add", "-q", "-b", "external", outside)
	if got, err := RushProject(outside); err != nil || got != main {
		t.Fatalf("worktree primary root = %q, %v; want %q", got, err, main)
	}
	mainTicket := makeTicket(t, main, "20261201-1000-HIGH-ARCH-shared.md", "в работе", "")
	if err := SetRush(mustRushPath(t), Rush{Project: outside, Ticket: "shared", TicketStamp: "20261201-1000", Since: time.Now()}); err != nil {
		t.Fatalf("set rush from linked worktree: %v", err)
	}
	if got, active, err := CurrentRush(time.Now()); err != nil || !active || got.Project != mustCommonDir(t, main) {
		t.Fatalf("rush set from worktree = %+v active=%v err=%v", got, active, err)
	}
	if _, err := os.Stat(mainTicket); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{main, outside} {
		decision, _, err := InRush(dir, time.Now())
		if err != nil || decision != RushEligible {
			t.Fatalf("linked worktree eligibility %s = %v, %v", dir, decision, err)
		}
	}
	if err := SetRush(mustRushPath(t), Rush{Project: main, Ticket: "shared", TicketStamp: "20261201-1000", Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{main, outside} {
		decision, _, err := InRush(dir, time.Now())
		if err != nil || decision != RushEligible {
			t.Fatalf("main-set linked eligibility %s = %v, %v", dir, decision, err)
		}
	}

	first, second := filepath.Join(base, "sub-one"), filepath.Join(base, "sub-two")
	for _, p := range []string{first, second} {
		initRepo(t, p)
		commitRepo(t, p)
	}
	git(t, main, "-c", "protocol.file.allow=always", "submodule", "add", "-q", first, "modules/one")
	git(t, main, "-c", "protocol.file.allow=always", "submodule", "add", "-q", second, "modules/two")
	for _, p := range []string{"modules/one", "modules/two"} {
		full := filepath.Join(main, p)
		if got, err := RushProject(full); err != nil || got != full {
			t.Errorf("submodule %s root = %q, %v; want %q", p, got, err, full)
		}
	}
	if one, _ := RushCommonDir(filepath.Join(main, "modules/one")); one == filepath.Join(main, "modules/two") {
		t.Fatal("distinct submodules resolved to the same project")
	}

	separateWork, separateGit := filepath.Join(base, "separate-work"), filepath.Join(base, "git-data", "repo.git")
	if err := os.MkdirAll(filepath.Dir(separateGit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(separateWork, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, separateWork, "init", "-q", "--separate-git-dir", separateGit)
	if got, err := RushProject(separateWork); err != nil || got != separateWork {
		t.Fatalf("separate git dir root = %q, %v; want %q", got, err, separateWork)
	}
	if err := exec.Command("git", "--git-dir", separateGit, "config", "--unset-all", "core.worktree").Run(); err != nil {
		// git init may omit core.worktree when the marker is in its default location.
		if strings.Contains(err.Error(), "exit status") {
			t.Logf("core.worktree was absent already: %v", err)
		} else {
			t.Fatal(err)
		}
	}
	separateNested := filepath.Join(separateWork, "nested")
	if err := os.MkdirAll(separateNested, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := RushProject(separateNested); err != nil || got != separateWork {
		t.Fatalf("separate git dir nested fallback root = %q, %v; want %q", got, err, separateWork)
	}
	makeTicket(t, separateWork, "20261201-1000-HIGH-ARCH-separate.md", "в работе", "")
	if err := SetRush(mustRushPath(t), Rush{Project: separateWork, Ticket: "separate", TicketStamp: "20261201-1000", Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	gotRush, active, err := CurrentRush(time.Now())
	if err != nil || !active || gotRush.Root != separateWork {
		t.Fatalf("separate CurrentRush = %+v active=%v err=%v", gotRush, active, err)
	}
	decision, _, err := InRush(separateWork, time.Now())
	if err != nil || decision != RushEligible {
		t.Fatalf("separate InRush = %v, %v", decision, err)
	}

	lookalike := filepath.Join(base, "main-copy")
	initRepo(t, lookalike)
	if got, err := RushProject(lookalike); err != nil || got != lookalike {
		t.Fatalf("same-named other repository root = %q, %v", got, err)
	}
	plain := filepath.Join(base, "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := RushProject(plain); !errors.Is(err, ErrNotRepository) {
		t.Fatal("non-git directory resolved as a repository")
	}
}

func TestRushProjectOfFileIsNotRepository(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(file, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RushProject(file); !errors.Is(err, ErrNotRepository) {
		t.Errorf("RushProject(%s) error = %v; want ErrNotRepository", file, err)
	}
	child := filepath.Join(file, "child")
	if _, err := RushProject(child); !errors.Is(err, syscall.ENOTDIR) || errors.Is(err, ErrNotRepository) {
		t.Errorf("RushProject(%s) error = %v; want the error of the path", child, err)
	}
}

// A gitfile that leads to a file or below one is broken metadata: a rush must not take such a tree for a folder outside
// Git and answer that it does not cover it.
func TestRushRefusesGitfileThatLeadsToFile(t *testing.T) {
	base := t.TempDir()
	main := filepath.Join(base, "main")
	tree := filepath.Join(base, "tree")
	for _, dir := range []string{main, tree} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(t, main, "init", "-q")
	if err := os.WriteFile(filepath.Join(main, "file"), []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	rush := Rush{Project: filepath.Join(main, ".git"), Root: main}
	for _, gitdir := range []string{"../main/file", "../main/file/x"} {
		if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := RushProject(tree); err == nil || errors.Is(err, ErrNotRepository) {
			t.Errorf("gitdir: %s: RushProject error = %v; want broken metadata", gitdir, err)
		}
		if covers, err := rush.Covers(tree); err == nil || covers {
			t.Errorf("gitdir: %s: Covers = %v, %v; want an error", gitdir, covers, err)
		}
	}
}

func TestSiblingWorktreeRootResolvesCandidateBehindParentSymlink(t *testing.T) {
	base := t.TempDir()
	physicalParent := filepath.Join(base, "physical")
	if err := os.Mkdir(physicalParent, 0o755); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(physicalParent, "main")
	common := filepath.Join(base, "git-data", "repo.git")
	if err := os.MkdirAll(filepath.Dir(common), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, main, "init", "-q", "--separate-git-dir", common)
	fallback := filepath.Join(physicalParent, "linked")
	git(t, main, "worktree", "add", "-q", "--orphan", "-b", "linked", fallback)
	aliasParent := filepath.Join(base, "alias")
	if err := os.Symlink(physicalParent, aliasParent); err != nil {
		t.Fatal(err)
	}
	got, found, err := siblingWorktreeRoot(common, filepath.Join(aliasParent, "linked"))
	if err != nil || !found || got != main {
		t.Fatalf("siblingWorktreeRoot = %q, %v, %v; want %s, true, nil", got, found, err, main)
	}
}

// Another program and a build of an earlier version lock <state>.lock with a plain flock: a change waits for them.
func TestRushChangeWaitsForAnotherProgram(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rush.json")
	other, err := os.Create(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	changed := make(chan error, 1)
	go func() { changed <- ClearRush(path) }()
	select {
	case err := <-changed:
		t.Fatalf("changed beside another program: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
}

func TestClearRushIfSamePreservesReplacement(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	makeTicket(t, project, "20261201-1000-HIGH-ARCH-old.md", "готово", "")
	makeTicket(t, project, "20261201-1100-HIGH-ARCH-new.md", "в работе", "")
	path := mustRushPath(t)
	old := Rush{Project: project, Ticket: "old", TicketStamp: "20261201-1000", Since: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	if err := SetRush(path, old); err != nil {
		t.Fatal(err)
	}
	observed, err := ReadRush(path)
	if err != nil {
		t.Fatal(err)
	}
	newMode := Rush{Project: project, Ticket: "new", TicketStamp: "20261201-1100", Since: old.Since.Add(time.Second)}
	if err := SetRush(path, newMode); err != nil {
		t.Fatal(err)
	}
	cleared, err := ClearRushIfSame(path, observed)
	if err != nil || cleared {
		t.Fatalf("clear replaced mode = %v, %v", cleared, err)
	}
	got, err := ReadRush(path)
	if err != nil || got.Ticket != "new" {
		t.Fatalf("replacement not preserved: %+v, %v", got, err)
	}
}

func TestClearRushIfSameKeepsReenabledIdenticalMode(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	makeTicket(t, project, "20261201-1000-HIGH-ARCH-same.md", "в работе", "")
	path := mustRushPath(t)
	mode := Rush{Project: project, Ticket: "same", TicketStamp: "20261201-1000", Since: time.Date(2026, 12, 1, 12, 0, 0, 100, time.UTC)}
	if err := SetRush(path, mode); err != nil {
		t.Fatal(err)
	}
	observed, err := ReadRush(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetRush(path, mode); err != nil {
		t.Fatal(err)
	}
	current, err := ReadRush(path)
	if err != nil || current.ID == observed.ID {
		t.Fatalf("reenabled mode id = %q, previous = %q, err=%v", current.ID, observed.ID, err)
	}
	cleared, err := ClearRushIfSame(path, observed)
	if err != nil || cleared {
		t.Fatalf("stale removal cleared reenabled identical mode: %v, %v", cleared, err)
	}
	current, err = ReadRush(path)
	if err != nil || current.ID == "" {
		t.Fatalf("reenabled state was removed: %+v, %v", current, err)
	}
}

func mustRushPath(t *testing.T) string {
	t.Helper()
	path, err := RushPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func mustCommonDir(t *testing.T, dir string) string {
	t.Helper()
	common, err := RushCommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return common
}

func TestRushProjectBrokenNestedGitMarkerStopsParentSearch(t *testing.T) {
	root := filepath.Join(t.TempDir(), "parent")
	initRepo(t, root)
	nested := filepath.Join(root, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, ".git"), []byte("gitdir: /does/not/exist\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RushProject(nested); err == nil || errors.Is(err, ErrNotRepository) {
		t.Fatalf("broken nested marker did not return metadata error: %v", err)
	}
}

// Git takes an empty .git directory for no repository and looks further up.
func TestRushProjectSkipsEmptyGitDirectory(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "parent")
	initRepo(t, root)
	nested, lone := filepath.Join(root, "nested"), filepath.Join(base, "lone")
	for _, dir := range []string{nested, lone} {
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := RushProject(nested); err != nil || got != root {
		t.Fatalf("repository above an empty .git: got %q, %v, want %q", got, err, root)
	}
	if _, err := RushProject(lone); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("empty .git with no repository above: %v, want ErrNotRepository", err)
	}
}

func TestRushProjectRejectsGitMarkerWithJunkHEAD(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent")
	initRepo(t, parent)
	nested := filepath.Join(parent, "nested")
	gitDir := filepath.Join(nested, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(gitDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RushProject(nested); err == nil || errors.Is(err, ErrNotRepository) {
		t.Fatalf("junk git metadata accepted or parent selected: %v", err)
	}
}

func TestRushProjectRejectsNonHexDetachedHEAD(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent")
	initRepo(t, parent)
	nested := filepath.Join(parent, "nested")
	gitDir := filepath.Join(nested, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(gitDir, "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte(strings.Repeat("z", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RushProject(nested); err == nil || errors.Is(err, ErrNotRepository) {
		t.Fatalf("non-hex detached HEAD accepted or parent selected: %v", err)
	}
}

func TestReadRushDanglingSymlinkIsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rush")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRush(path); err == nil || !strings.Contains(err.Error(), "rush mode state") {
		t.Fatalf("ReadRush dangling symlink error = %v", err)
	}
}

func TestCurrentRushReportsUnreadableMatchingNeighbor(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	makeTicket(t, project, "20261201-1000-HIGH-ARCH-target.md", "в работе", "")
	neighbor := filepath.Join(project, "docs", "tasks", "20261201-1000-MED-other.md")
	if err := os.Symlink(filepath.Join(project, "missing-ticket"), neighbor); err != nil {
		t.Fatal(err)
	}
	if err := SetRush(mustRushPath(t), Rush{Project: project, Ticket: "target", TicketStamp: "20261201-1000", Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, active, err := CurrentRush(time.Now()); active || err == nil {
		t.Fatalf("unreadable stamp neighbor: active=%v err=%v", active, err)
	}
}

func TestCurrentRushReportsBrokenTasksSymlink(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	if err := os.MkdirAll(filepath.Join(project, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(project, "missing-tasks"), filepath.Join(project, "docs", "tasks")); err != nil {
		t.Fatal(err)
	}
	path := mustRushPath(t)
	if err := SetRush(path, Rush{Project: project, Ticket: "ticket", TicketStamp: "20261201-1000", Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, active, err := CurrentRush(time.Now()); active || err == nil {
		t.Fatalf("broken tasks symlink: active=%v err=%v", active, err)
	}
}

func TestCurrentRushLooksUpRenamesArchiveAndClosure(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	old := "20261201-1000-HIGH-ARCH-old-slug.md"
	oldPath := makeTicket(t, project, old, "в работе", "")
	path, _ := RushPath()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if err := SetRush(path, Rush{Project: project, Ticket: "old-slug", TicketStamp: "20261201-1000", Since: now}); err != nil {
		t.Fatal(err)
	}
	newName := "20261201-1000-MED-ARCH-new-slug.md"
	newPath := filepath.Join(project, "docs", "tasks", newName)
	body, _ := os.ReadFile(oldPath)
	body = []byte(strings.Replace(string(body), "## Журнал", "## Журнал\n- 2026-12-01 11:00 переименован — tester: "+old+" → "+newName, 1))
	if err := os.WriteFile(newPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(oldPath); err != nil {
		t.Fatal(err)
	}
	got, active, err := CurrentRush(now)
	if err != nil || !active || got.Ticket != "old-slug" {
		t.Fatalf("current rush = %+v, %v, %v", got, active, err)
	}
	archive := filepath.Join(project, "docs", "tasks-archive")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	archived := filepath.Join(archive, newName)
	if err := os.Rename(newPath, archived); err != nil {
		t.Fatal(err)
	}
	if _, active, err := CurrentRush(now); err != nil || !active {
		t.Fatalf("archived open ticket lost rush: active=%v err=%v", active, err)
	}
	body, _ = os.ReadFile(archived)
	if err := os.WriteFile(archived, []byte(strings.Replace(string(body), "Статус: в работе", "Статус: готово", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, active, err := CurrentRush(now); err != nil || active {
		t.Fatalf("closed ticket leaves rush active: active=%v err=%v", active, err)
	}
	if err := os.Remove(archived); err != nil {
		t.Fatal(err)
	}
	makeTicket(t, project, "20261202-1000-HIGH-ARCH-old-slug.md", "в работе", "")
	if _, active, err := CurrentRush(now); active || err == nil {
		t.Fatalf("new ticket with reused slug must not revive rush: active=%v err=%v", active, err)
	}
}

func TestRushEligibilityQuietAndOtherProject(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "project")
	other := filepath.Join(t.TempDir(), "project")
	initRepo(t, project)
	initRepo(t, other)
	makeTicket(t, project, "20261201-1000-HIGH-ARCH-rush-ticket.md", "в работе", "")
	path, _ := RushPath()
	now := time.Now()
	if err := SetRush(path, Rush{Project: project, Ticket: "rush-ticket", TicketStamp: "20261201-1000", Since: now}); err != nil {
		t.Fatal(err)
	}
	decision, _, err := InRush(project, now)
	if err != nil || decision != RushEligible {
		t.Fatalf("own project decision = %v, %v", decision, err)
	}
	decision, _, err = InRush(other, now)
	if err != nil || decision != RushOtherProject {
		t.Fatalf("other project decision = %v, %v", decision, err)
	}
	quiet, _ := QuietPath()
	if err := SetQuiet(quiet, QuietNote{Until: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	decision, _, err = InRush(project, now)
	if err != nil || decision != RushQuiet {
		t.Fatalf("quiet override decision = %v, %v", decision, err)
	}
	for name, dir := range map[string]string{"other project": other, "not a repository": t.TempDir()} {
		if decision, _, err = InRush(dir, now); err != nil || decision != RushOtherProject {
			t.Fatalf("%s in quiet mode: decision = %v, %v; want RushOtherProject", name, decision, err)
		}
	}
	if err := ClearRush(path); err != nil {
		t.Fatal(err)
	}
	if err := SetRush(path, Rush{Project: project, Ticket: "rush-ticket", TicketStamp: "20261201-1000", Since: now}); err != nil {
		t.Fatal(err)
	}
	decision, _, err = InRush(project, now)
	if err != nil || decision != RushQuiet {
		t.Fatalf("quiet-before-rush decision = %v, %v", decision, err)
	}
}

func TestReadRushAtomicReplacementAndCorruptJSON(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	makeTicket(t, project, "20261201-1000-HIGH-ARCH-ticket.md", "в работе", "")
	path, _ := RushPath()
	now := time.Now()
	if err := SetRush(path, Rush{Project: project, Ticket: "ticket", TicketStamp: "20261201-1000", Since: now}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range 50 {
				if _, err := ReadRush(path); err != nil {
					t.Errorf("atomic read: %v", err)
					return
				}
			}
		})
	}
	for range 150 {
		if err := SetRush(path, Rush{Project: project, Ticket: "ticket", TicketStamp: "20261201-1000", Since: now.Add(time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, active, err := CurrentRush(now); active || err == nil {
		t.Fatalf("corrupt JSON: active=%v err=%v", active, err)
	}
}

func TestRushOnlyForMatchingBranches(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	base := t.TempDir()
	main, other := filepath.Join(base, "main"), filepath.Join(base, "other")
	for _, repo := range []string{main, other} {
		initRepo(t, repo)
		commitRepo(t, repo)
	}
	git(t, other, "checkout", "-q", "-b", "hotfix/x")
	makeTicket(t, main, "20261201-1000-HIGH-ARCH-fix.md", "в работе", "")
	tree := func(name string, args ...string) string {
		dir := filepath.Join(base, name)
		git(t, main, append([]string{"worktree", "add", "-q", dir}, args...)...)
		return dir
	}
	hotfix, feature := tree("hot", "-b", "hotfix/x"), tree("feature", "-b", "feature/y")
	deep, detached := tree("deep", "-b", "hotfix/a/b"), tree("detached", "--detach")
	nested := filepath.Join(hotfix, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	path := mustRushPath(t)
	set := func(branches ...string) {
		t.Helper()
		if err := SetRush(path, Rush{Project: main, Ticket: "fix", TicketStamp: "20261201-1000", Since: time.Now(), Branches: branches}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(dir string, want RushDecision) {
		t.Helper()
		decision, rush, err := InRush(dir, time.Now())
		if err != nil || decision != want {
			t.Fatalf("%s with branches %q = %v, %v; want %v", filepath.Base(dir), rush.Branches, decision, err, want)
		}
		covered, err := rush.Covers(dir)
		if err != nil || covered != (want == RushEligible || want == RushQuiet) {
			t.Fatalf("%s with branches %q: covers = %v, %v", filepath.Base(dir), rush.Branches, covered, err)
		}
	}

	set()
	for _, dir := range []string{main, hotfix, nested, feature, deep, detached} {
		check(dir, RushEligible)
	}
	check(other, RushOtherProject)

	set("hotfix/*")
	for _, dir := range []string{hotfix, nested} {
		check(dir, RushEligible)
	}
	for _, dir := range []string{main, feature, deep, detached, other, base} {
		check(dir, RushOtherProject)
	}

	set("*")
	check(detached, RushOtherProject)

	set("release/*", "feature/y")
	check(feature, RushEligible)
	check(hotfix, RushOtherProject)

	named := func(dir, branch string, want RushDecision) {
		t.Helper()
		decision, rush, err := InRushBranch(dir, branch, time.Now())
		if err != nil || decision != want {
			t.Fatalf("%s for branch %q with branches %q = %v, %v; want %v", filepath.Base(dir), branch, rush.Branches, decision, err, want)
		}
		covered, err := rush.CoversBranch(dir, branch)
		if err != nil || covered != (want == RushEligible) {
			t.Fatalf("%s for branch %q with branches %q: covers = %v, %v", filepath.Base(dir), branch, rush.Branches, covered, err)
		}
	}
	set("*", "hotfix/*")
	named(detached, "hotfix/x", RushEligible)
	named(hotfix, "feature/y", RushOtherProject)
	named(hotfix, "", RushOtherProject)
	named(other, "hotfix/x", RushOtherProject)
	set()
	named(detached, "", RushEligible)

	set("hotfix/*")
	git(t, feature, "checkout", "-q", "-b", "hotfix/late")
	check(feature, RushEligible)

	quiet, err := QuietPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := SetQuiet(quiet, QuietNote{Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	check(hotfix, RushQuiet)
	check(detached, RushOtherProject)
}

func TestRushRejectsBadBranchPatterns(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	path := mustRushPath(t)
	for _, bad := range []string{"", " ", "hotfix/* release/*", "refs/heads/hotfix/*", "hotfix/["} {
		rush := Rush{Project: project, Ticket: "fix", TicketStamp: "20261201-1000", Since: time.Now(), Branches: []string{"ok/*", bad}}
		if err := SetRush(path, rush); err == nil {
			t.Errorf("SetRush accepted the pattern %q", bad)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("state after the rejected pattern %q: %v", bad, err)
		}
		rush.ID, rush.Project, rush.Root = "x", mustCommonDir(t, project), project
		data, err := json.Marshal(rush)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "rush")
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRush(file); err == nil {
			t.Errorf("ReadRush accepted the pattern %q", bad)
		}
	}
}

// With the reftable format HEAD holds a stub instead of the branch: an error, not a wrong answer.
func TestRushBranchOfReftableIsAnError(t *testing.T) {
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	if err := os.WriteFile(filepath.Join(project, ".git", "HEAD"), []byte("ref: refs/heads/.invalid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rush := Rush{Project: mustCommonDir(t, project), Branches: []string{"*"}}
	if covered, err := rush.Covers(project); err == nil || covered {
		t.Fatalf("covers = %v, %v; want an error", covered, err)
	}
	if covered, err := rush.CoversBranch(project, "main"); err != nil || !covered {
		t.Fatalf("covers the named branch = %v, %v", covered, err)
	}
}

// HEAD may have no blank after "ref:" or be a symbolic link to a ref that is packed: git takes both.
func TestRushBranchOfUncommonHead(t *testing.T) {
	project := filepath.Join(t.TempDir(), "repo")
	initRepo(t, project)
	commitRepo(t, project)
	git(t, project, "checkout", "-q", "-b", "hotfix/x")
	git(t, project, "pack-refs", "--all")
	head := filepath.Join(project, ".git", "HEAD")
	for name, write := range map[string]func() error{
		"no blank": func() error { return os.WriteFile(head, []byte("ref:refs/heads/hotfix/x\n"), 0o644) },
		"link":     func() error { return os.Symlink("refs/heads/hotfix/x", head) },
	} {
		if err := errors.Join(os.Remove(head), write()); err != nil {
			t.Fatal(err)
		}
		for pattern, want := range map[string]bool{"hotfix/*": true, "main": false} {
			rush := Rush{Project: mustCommonDir(t, project), Branches: []string{pattern}}
			if covered, err := rush.Covers(project); err != nil || covered != want {
				t.Errorf("%s, branches %s: covers = %v, %v; want %v", name, pattern, covered, err, want)
			}
		}
	}
}
