package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		if err != nil || !slicesContains(headerLinks(linked.body, blockedPrefix), tc.reverse) {
			t.Fatalf("reverse link for %s: %v, body %q", tc.target, err, linked.body)
		}
		stdout.Reset()
		stderr.Reset()
		if code := runMain([]string{"set", tc.from, "--unblocks", tc.target, "--by", "tester"}, time.Now(), &stdout, &stderr); code != 0 {
			t.Fatalf("remove %s -> %s: code %d, stderr %q", tc.from, tc.target, code, stderr.String())
		}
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
	for _, root := range []string{home, filepath.Join(home, "git"), filepath.Join(home, "git", "home"), filepath.Join(home, "git", "git"), filepath.Join(home, "work", "current")} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Now().Format("20060102-1504")
	source := duplicateIDTicket(t, filepath.Join(home, "work", "current"), "source-ticket", "открыт", stamp)
	for _, tc := range []struct{ ref, firstPath, secondPath string }{
		{"home/absent-ticket", home, filepath.Join(home, "git", "home")},
		{"git/absent-ticket", filepath.Join(home, "git"), filepath.Join(home, "git", "git")},
	} {
		before, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(filepath.Join(home, "work", "current"))
		var stdout, stderr bytes.Buffer
		code := runMain([]string{"set", "source-ticket", "--blocks", tc.ref, "--by", "tester"}, time.Now(), &stdout, &stderr)
		if code != exitUsage || !strings.Contains(stderr.String(), tc.firstPath) || !strings.Contains(stderr.String(), tc.secondPath) {
			t.Errorf("ambiguous ref %q: code %d, stderr %q", tc.ref, code, stderr.String())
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
			resolved, id, ok, err := waitReferenceTargetErrUsing(workRoot, "home/blocker", resolveWaitProject)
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
			if code := runMain([]string{"next", "--by", "tester"}, time.Now(), &out, &stderr); code != 0 || !strings.Contains(out.String(), "условие наступило") || !strings.Contains(out.String(), "после home/blocker") {
				t.Fatalf("wait did not wake after %s: code %d stdout %q stderr %q", remove, code, out.String(), stderr.String())
			}
		})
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
	resolved, id, ok, err := waitReferenceTargetErrUsing(home, "work/blocker", resolveWaitProject)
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
	if code := runMain([]string{"next", "--by", "tester"}, time.Now(), &out, &stderr); code != 0 || !strings.Contains(out.String(), "условие наступило") || !strings.Contains(out.String(), "после work/blocker") {
		t.Fatalf("work wait did not wake: code %d stdout %q stderr %q", code, out.String(), stderr.String())
	}
}

func slicesContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
