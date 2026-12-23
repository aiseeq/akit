package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/ticketref"
)

func TestSpaceRootReferencesThroughRunMain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stamp := time.Now().Format("20060102-1504")
	roots := map[string]string{
		"home": home,
		"git":  filepath.Join(home, "git"),
		"work": filepath.Join(home, "work"),
	}
	for _, root := range roots {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	project := filepath.Join(home, "git", "project")
	for _, root := range []string{home, filepath.Join(home, "git"), filepath.Join(home, "work"), project} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct{ root, slug string }{
		{home, "home-ticket"}, {filepath.Join(home, "git"), "git-ticket"},
		{filepath.Join(home, "work"), "work-ticket"}, {project, "project-ticket"},
	} {
		duplicateIDTicket(t, item.root, item.slug, "открыт", stamp)
	}
	outsideRoot := filepath.Join(home, "loose-project")
	if err := os.MkdirAll(filepath.Join(outsideRoot, "docs", "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ticketRef(project, outsideRoot, "loose-ticket"); err == nil {
		t.Fatal("ticket outside the supported roots was given a link")
	}
	for _, tc := range []struct {
		cwd, from, target, reverse string
	}{
		{home, "home-ticket", "git/project/project-ticket", "home/home-ticket"},
		{project, "project-ticket", "home/home-ticket", "git/project/project-ticket"},
		{project, "project-ticket", "git/git-ticket", "git/project/project-ticket"},
		{filepath.Join(home, "git"), "git-ticket", "git/project/project-ticket", "git/git-ticket"},
		{project, "project-ticket", "work/work-ticket", "git/project/project-ticket"},
		{filepath.Join(home, "work"), "work-ticket", "git/project/project-ticket", "work/work-ticket"},
		{filepath.Join(home, "git"), "git-ticket", "work/work-ticket", "git/git-ticket"},
	} {
		t.Chdir(tc.cwd)
		var stdout, stderr bytes.Buffer
		if code := runMain([]string{"set", tc.from, "--blocks", tc.target, "--by", "tester"}, time.Now(), &stdout, &stderr); code != 0 {
			t.Fatalf("set %s --blocks %s: code %d, stderr %q", tc.from, tc.target, code, stderr.String())
		}
		_, targetDir, targetID, _, err := resolveBlockLocation(options{baseRoot: tc.cwd}, tc.target)
		if err != nil {
			t.Fatal(err)
		}
		linked, err := find(targetDir, targetID)
		if err != nil || !slices.Contains(headerLinks(linked.body, blockedPrefix), tc.reverse) {
			t.Fatalf("reverse link for %s: %v, body %q", tc.target, err, linked.body)
		}
		stdout.Reset()
		stderr.Reset()
		if code := runMain([]string{"set", tc.from, "--unblocks", tc.target, "--by", "tester"}, time.Now(), &stdout, &stderr); code != 0 {
			t.Fatalf("remove %s -> %s: code %d, stderr %q", tc.from, tc.target, code, stderr.String())
		}
	}
}

func TestMissingTicketNamesTheOneOfASpaceRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "git", "project")
	stamp := time.Now().Format("20060102-1504")
	for _, item := range []struct{ root, slug string }{{home, "home-ticket"}, {project, "project-ticket"}} {
		if err := os.MkdirAll(filepath.Join(item.root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
		duplicateIDTicket(t, item.root, item.slug, "открыт", stamp)
	}
	t.Chdir(project)
	for _, tc := range []struct {
		flag, target string
		code         int
		want         []string
	}{
		{"--blocks", "home-ticket", 1, []string{"there is home/home-ticket"}},
		{"--unblocks", "home-ticket", 0, []string{"there is home/home-ticket"}},
		{"--blocks", "nowhere/home-ticket", 1, []string{"home/SLUG", "git/SLUG", "work/SLUG"}},
		{"--unblocks", "nowhere/home-ticket", 1, []string{"home/SLUG", "git/SLUG", "work/SLUG"}},
	} {
		var stdout, stderr bytes.Buffer
		code := runMain([]string{"set", "project-ticket", tc.flag, tc.target, "--by", "tester"}, time.Now(), &stdout, &stderr)
		if (code == 0) != (tc.code == 0) {
			t.Errorf("%s %s: code %d", tc.flag, tc.target, code)
		}
		for _, want := range tc.want {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("%s %s: no %q in %q", tc.flag, tc.target, want, stderr.String())
			}
		}
	}
	var stdout, stderr bytes.Buffer
	if code := runMain([]string{"set", "project-ticket", "--unblocks", "absent-ticket", "--by", "tester"}, time.Now(), &stdout, &stderr); code != 0 || strings.Contains(stderr.String(), "there is") {
		t.Errorf("a ticket that is nowhere: code %d, %q", code, stderr.String())
	}
}

func TestSpaceRootIDReferencesEnterProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, root := range []string{home, filepath.Join(home, "git"), filepath.Join(home, "work")} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Format("20060102-1504")
	for _, item := range []struct{ root, slug string }{
		{home, "home-ticket"}, {filepath.Join(home, "git"), "git-ticket"}, {filepath.Join(home, "work"), "work-ticket"},
	} {
		duplicateIDTicket(t, item.root, item.slug, "открыт", stamp)
	}
	t.Chdir(filepath.Join(home, "work"))
	for _, ref := range []string{"home/home-ticket", "git/git-ticket", "work/work-ticket"} {
		var stdout, stderr bytes.Buffer
		if code := runMain([]string{"show", ref}, time.Now(), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Статус: открыт") {
			t.Errorf("show %s: code %d stdout %q stderr %q", ref, code, stdout.String(), stderr.String())
		}
	}
}

func TestSpaceRootReferencesRejectAmbiguityAndMissingTicketsWithoutWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, root := range []string{home, filepath.Join(home, "git"), filepath.Join(home, "git", "home"), filepath.Join(home, "git", "git"), filepath.Join(home, "work", "home"), filepath.Join(home, "work", "current")} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Format("20060102-1504")
	source := duplicateIDTicket(t, filepath.Join(home, "work", "current"), "source-ticket", "открыт", stamp)
	if _, err := destinationProject("home"); err == nil || !strings.Contains(err.Error(), " exists in both ") {
		t.Fatalf("expected ambiguous destination project, got %v", err)
	}
	_, homeErr := twoPartReferenceProject("home")
	if homeErr == nil {
		t.Fatal("ambiguous home root unexpectedly resolved")
	}
	homePaths := []string{home, filepath.Join(home, "git", "home"), filepath.Join(home, "work", "home")}
	if want := "ambiguous among " + strings.Join(homePaths, ", "); !strings.Contains(homeErr.Error(), want) {
		t.Errorf("ambiguous home root paths: want %q in %v", want, homeErr)
	}
	for _, tc := range []struct {
		ref   string
		paths []string
	}{
		{"home/absent-ticket", []string{home, filepath.Join(home, "git", "home"), filepath.Join(home, "work", "home")}},
		{"git/absent-ticket", []string{filepath.Join(home, "git"), filepath.Join(home, "git", "git")}},
	} {
		before, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(filepath.Join(home, "work", "current"))
		var stdout, stderr bytes.Buffer
		code := runMain([]string{"set", "source-ticket", "--blocks", tc.ref, "--by", "tester"}, time.Now(), &stdout, &stderr)
		if code != exitUsage {
			t.Errorf("ambiguous ref %q: code %d, stderr %q", tc.ref, code, stderr.String())
		}
		if want := "ambiguous among " + strings.Join(tc.paths, ", "); !strings.Contains(stderr.String(), want) {
			t.Errorf("ambiguous ref %q: want paths %q in stderr %q", tc.ref, want, stderr.String())
		}
		after, err := os.ReadFile(source)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("ambiguous ref changed source: %v", err)
		}
	}
	missingHome := t.TempDir()
	t.Setenv("HOME", missingHome)
	for _, root := range []string{missingHome, filepath.Join(missingHome, "git"), filepath.Join(missingHome, "work"), filepath.Join(missingHome, "work", "current")} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	missingSource := duplicateIDTicket(t, filepath.Join(missingHome, "work", "current"), "source-ticket", "открыт", stamp)
	t.Chdir(filepath.Join(missingHome, "work", "current"))
	for _, ref := range []string{"home/missing-ticket", "git/missing-ticket", "work/missing-ticket"} {
		before, _ := os.ReadFile(missingSource)
		var stdout, stderr bytes.Buffer
		code := runMain([]string{"set", "source-ticket", "--blocks", ref, "--by", "tester"}, time.Now(), &stdout, &stderr)
		after, _ := os.ReadFile(missingSource)
		if code != exitUsage || !strings.Contains(stderr.String(), "not found") || !bytes.Equal(before, after) {
			t.Errorf("missing root ticket %q: code %d, stderr %q, modified=%t", ref, code, stderr.String(), !bytes.Equal(before, after))
		}
	}
}

func TestSpaceRootWaitReferencesAreListedAndWake(t *testing.T) {
	for _, remove := range []string{"done", "reject", "unblocks"} {
		t.Run(remove, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			homeDir := filepath.Join(home, "docs", "tasks")
			workRoot := filepath.Join(home, "work")
			workDir := filepath.Join(workRoot, "docs", "tasks")
			for _, dir := range []string{homeDir, workDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			stamp := time.Now().Add(-time.Hour).Format("2006-01-02 15:04")
			writeRunMainTask(t, homeDir, "20261201-1000-MED-blocker.md", "# Blocker\n\nСтатус: в работе\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" открыт — tester\n")
			waiterPath := writeRunMainTask(t, workDir, "20261201-1100-HIGH-waiter.md", "# Waiter\n\nСтатус: ждёт\nЖдёт: после home/blocker\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" ждёт — tester — после home/blocker\n")
			t.Chdir(home)
			var out, stderr bytes.Buffer
			if code := runMain([]string{"set", "blocker", "--blocks", "work/waiter", "--by", "tester"}, time.Now(), &out, &stderr); code != 0 {
				t.Fatalf("set root block: code %d stderr %q", code, stderr.String())
			}
			t.Chdir(workRoot)
			out.Reset()
			stderr.Reset()
			if code := runMain([]string{"ls", "--all"}, time.Now(), &out, &stderr); code != 0 || !strings.Contains(out.String(), "после home/blocker") {
				t.Fatalf("ls root wait: code %d stdout %q stderr %q", code, out.String(), stderr.String())
			}
			resolved, id, ok, err := waitReferenceTargetErrUsing(workRoot, "home/blocker", ticketref.FindProject)
			if err != nil || !ok || resolved != home || id != "blocker" {
				t.Fatalf("resolve home wait: project %q id %q ok %t err %v", resolved, id, ok, err)
			}
			t.Chdir(home)
			out.Reset()
			stderr.Reset()
			var args []string
			switch remove {
			case "done":
				args = []string{"done", "blocker", "--check", "checked", "--by", "tester", "--doer", "maker"}
			case "reject":
				args = []string{"reject", "blocker", "--why", "declined", "--by", "tester"}
			case "unblocks":
				args = []string{"set", "blocker", "--unblocks", "work/waiter", "--by", "tester"}
			}
			if code := runMain(args, time.Now(), &out, &stderr); code != 0 {
				t.Fatalf("%s root blocker: code %d stderr %q", remove, code, stderr.String())
			}
			if remove == "unblocks" {
				if content, err := os.ReadFile(waiterPath); err != nil || strings.Contains(string(content), blockedPrefix) {
					t.Fatalf("unblocks retained wait link: %v %q", err, content)
				}
				out.Reset()
				stderr.Reset()
				if code := runMain([]string{"done", "blocker", "--check", "checked", "--by", "tester", "--doer", "maker"}, time.Now(), &out, &stderr); code != 0 {
					t.Fatalf("done after unlink: code %d stderr %q", code, stderr.String())
				}
			}
			t.Chdir(workRoot)
			out.Reset()
			stderr.Reset()
			if code := runMain([]string{"next", "--by", "tester"}, time.Now(), &out, &stderr); code != 0 || !strings.Contains(out.String(), "закрыт home/blocker;") || !strings.Contains(out.String(), "после home/blocker") {
				t.Fatalf("wait did not wake after %s: code %d stdout %q stderr %q", remove, code, out.String(), stderr.String())
			}
		})
	}
}

func TestSpaceRootReferenceUsesSymlinkedHome(t *testing.T) {
	parent := t.TempDir()
	realHome := filepath.Join(parent, "real-home")
	home := filepath.Join(parent, "home-link")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, home); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	stamp := time.Now().Format("20060102-1504")
	homeTask := duplicateIDTicket(t, home, "root-ticket", "открыт", stamp)
	project := filepath.Join(home, "work", "sample")
	projectTask := duplicateIDTicket(t, project, "project-ticket", "открыт", stamp)
	t.Chdir(home)
	var stdout, stderr bytes.Buffer
	if code := runMain([]string{"set", "root-ticket", "--blocks", "work/sample/project-ticket", "--by", "tester"}, time.Now(), &stdout, &stderr); code != 0 {
		t.Fatalf("link from symlinked home: code %d stderr %q", code, stderr.String())
	}
	content, err := os.ReadFile(projectTask)
	if err != nil || !strings.Contains(string(content), "Заблокирован: home/root-ticket") {
		t.Fatalf("symlinked home reverse reference: %v %q", err, content)
	}
	content, err = os.ReadFile(homeTask)
	if err != nil || !strings.Contains(string(content), "Блокирует: work/sample/project-ticket") {
		t.Fatalf("symlinked home forward reference: %v %q", err, content)
	}
}

func TestSpaceRootReferenceWithoutTaskStoreFailsClearly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "work", "sample")
	source := duplicateIDTicket(t, project, "source-ticket", "открыт", time.Now().Format("20060102-1504"))
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	var stdout, stderr bytes.Buffer
	code := runMain([]string{"set", "source-ticket", "--blocks", "home/missing-ticket", "--by", "tester"}, time.Now(), &stdout, &stderr)
	after, readErr := os.ReadFile(source)
	if code != exitUsage || !strings.Contains(stderr.String(), "~ has neither docs/tasks nor an archive") || readErr != nil || !bytes.Equal(before, after) {
		t.Fatalf("missing root store: code %d stderr %q changed=%t readErr=%v", code, stderr.String(), !bytes.Equal(before, after), readErr)
	}
}

func TestSpaceRootReverseReferenceAmbiguityDoesNotWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	paths := []string{home, filepath.Join(home, "git", "home"), filepath.Join(home, "work", "home"), filepath.Join(home, "work", "sample")}
	for _, root := range paths {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Format("20060102-1504")
	rootTask := duplicateIDTicket(t, home, "root-ticket", "открыт", stamp)
	projectTask := duplicateIDTicket(t, filepath.Join(home, "work", "sample"), "project-ticket", "открыт", stamp)
	rootBefore, err := os.ReadFile(rootTask)
	if err != nil {
		t.Fatal(err)
	}
	projectBefore, err := os.ReadFile(projectTask)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	var stdout, stderr bytes.Buffer
	code := runMain([]string{"set", "root-ticket", "--blocks", "work/sample/project-ticket", "--by", "tester"}, time.Now(), &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("ambiguous reverse reference: code %d stderr %q", code, stderr.String())
	}
	for _, path := range paths[:3] {
		if !strings.Contains(stderr.String(), path) {
			t.Errorf("ambiguous reverse reference omitted %s: %q", path, stderr.String())
		}
	}
	rootAfter, rootErr := os.ReadFile(rootTask)
	projectAfter, projectErr := os.ReadFile(projectTask)
	if rootErr != nil || projectErr != nil || !bytes.Equal(rootBefore, rootAfter) || !bytes.Equal(projectBefore, projectAfter) {
		t.Fatalf("ambiguous reverse reference wrote files: rootErr=%v projectErr=%v", rootErr, projectErr)
	}
}

func TestSpaceRootWaitReferenceFindsArchivedRootTicket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	archive := filepath.Join(home, "docs", "tasks-archive")
	workRoot := filepath.Join(home, "work")
	workTasks := filepath.Join(workRoot, "docs", "tasks")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workTasks, 0o755); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-time.Hour).Format("2006-01-02 15:04")
	writeRunMainTask(t, archive, "20261201-1000-MED-blocker.md", "# Blocker\n\nСтатус: готово\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" открыт — tester\n- "+time.Now().Format("2006-01-02 15:04")+" готово — tester — done\n")
	writeRunMainTask(t, workTasks, "20261201-1100-HIGH-waiter.md", "# Waiter\n\nСтатус: ждёт\nЖдёт: после home/blocker\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" ждёт — tester — после home/blocker\n")
	t.Chdir(workRoot)
	var stdout, stderr bytes.Buffer
	if code := runMain([]string{"ls", "--all"}, time.Now(), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "после home/blocker") {
		t.Fatalf("list archived root wait: code %d stdout %q stderr %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := runMain([]string{"next", "--by", "tester"}, time.Now(), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "сработало: закрыт ") || !strings.Contains(stdout.String(), "после home/blocker") {
		t.Fatalf("archived root wait did not wake: code %d stdout %q stderr %q", code, stdout.String(), stderr.String())
	}
}

// A wait on a root without tickets, or on one a project shares its name with, is of no known ticket: the rest of the
// tickets can be worked on.
func TestSpaceRootWaitWithoutTicketStopsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "work", "current")
	for _, dir := range []string{project, filepath.Join(home, "git"), filepath.Join(home, "git", "git")} {
		if err := os.MkdirAll(filepath.Join(dir, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Add(-time.Hour).Format("2006-01-02 15:04")
	dir := filepath.Join(project, "docs", "tasks")
	for i, ref := range []string{"home/missing", "git/missing"} {
		writeRunMainTask(t, dir, fmt.Sprintf("20261201-110%d-HIGH-waiter-%d.md", i, i), "# Waiter\n\nСтатус: ждёт\nЖдёт: после "+ref+"\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" ждёт — tester — после "+ref+"\n")
	}
	writeRunMainTask(t, dir, "20261201-1200-HIGH-free.md", "# Free\n\nСтатус: открыт\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" открыт — tester\n")
	t.Chdir(project)
	for _, args := range [][]string{{"next", "--by", "tester"}, {"ls", "--all"}} {
		var stdout, stderr bytes.Buffer
		if code := runMain(args, time.Now(), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "free") {
			t.Errorf("%v: code %d stdout %q stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestSpaceRootArchiveAndProjectNameAmbiguity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	archive := filepath.Join(home, "docs", "tasks-archive")
	project := filepath.Join(home, "git", "home")
	caller := filepath.Join(home, "work", "caller")
	for _, dir := range []string{archive, filepath.Join(project, "docs", "tasks"), filepath.Join(caller, "docs", "tasks")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Format("20060102-1504")
	source := duplicateIDTicket(t, caller, "source-ticket", "открыт", stamp)
	writeRunMainTask(t, archive, "20261201-1000-MED-archived.md", "# Archived\n\nСтатус: готово\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" готово — tester\n")
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(caller)
	var stdout, stderr bytes.Buffer
	code := runMain([]string{"set", "source-ticket", "--blocks", "home/archived", "--by", "tester"}, time.Now(), &stdout, &stderr)
	if code != exitUsage || !strings.Contains(stderr.String(), home) || !strings.Contains(stderr.String(), project) {
		t.Fatalf("archive/project ambiguity: code %d stderr %q", code, stderr.String())
	}
	after, readErr := os.ReadFile(source)
	if readErr != nil || !bytes.Equal(before, after) {
		t.Fatalf("archive/project ambiguity changed source: %v", readErr)
	}
}

func TestSpaceRootWorkWaitReferenceIsListedAndBlocks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	homeDir := filepath.Join(home, "docs", "tasks")
	workDir := filepath.Join(home, "work", "docs", "tasks")
	for _, dir := range []string{homeDir, workDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Add(-time.Hour).Format("2006-01-02 15:04")
	writeRunMainTask(t, workDir, "20261201-1000-MED-blocker.md", "# Blocker\n\nСтатус: в работе\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" открыт — tester\n")
	writeRunMainTask(t, homeDir, "20261201-1100-HIGH-waiter.md", "# Waiter\n\nСтатус: ждёт\nЖдёт: после work/blocker\n\n## Приёмка\n- check\n\n## Журнал\n- "+stamp+" ждёт — tester — после work/blocker\n")
	t.Chdir(home)
	var out, stderr bytes.Buffer
	if code := runMain([]string{"ls", "--all"}, time.Now(), &out, &stderr); code != 0 || !strings.Contains(out.String(), "после work/blocker") {
		t.Fatalf("ls work wait: code %d stdout %q stderr %q", code, out.String(), stderr.String())
	}
	resolved, id, ok, err := waitReferenceTargetErrUsing(home, "work/blocker", ticketref.FindProject)
	if err != nil || !ok || resolved != filepath.Join(home, "work") || id != "blocker" {
		t.Fatalf("resolve work wait: project %q id %q ok %t err %v", resolved, id, ok, err)
	}
	t.Chdir(filepath.Join(home, "work"))
	out.Reset()
	stderr.Reset()
	if code := runMain([]string{"done", "blocker", "--check", "checked", "--by", "tester", "--doer", "maker"}, time.Now(), &out, &stderr); code != 0 {
		t.Fatalf("close work blocker: code %d stderr %q", code, stderr.String())
	}
	t.Chdir(home)
	out.Reset()
	stderr.Reset()
	if code := runMain([]string{"next", "--by", "tester"}, time.Now(), &out, &stderr); code != 0 || !strings.Contains(out.String(), "сработало: закрыт ") || !strings.Contains(out.String(), "после work/blocker") {
		t.Fatalf("work wait did not wake: code %d stdout %q stderr %q", code, out.String(), stderr.String())
	}
}
