package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// closedTicket writes a ticket closed the given days ago and returns the name of its file.
func closedTicket(t *testing.T, dir, slug, status string, days int) string {
	t.Helper()
	closed := time.Now().AddDate(0, 0, -days).Format("2006-01-02 15:04")
	name := "20200101-1000-MED-" + slug + ".md"
	writeRunMainTask(t, dir, name, "# "+slug+"\n\nСтатус: "+status+"\n\n## Приёмка\n- check\n\n## Журнал\n- 2020-01-01 10:00 открыт — tester\n- "+closed+" "+status+" — tester: checked\n")
	return name
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestClosingArchivesOldTickets(t *testing.T) {
	for _, cmd := range [][]string{{"done", "now", "--check", "checked", "--doer", "maker"}, {"reject", "now", "--why", "no need"}} {
		for _, store := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, store %v", cmd[0], store), func(t *testing.T) {
				q := newUnblockQueue(t)
				archive := filepath.Join(filepath.Dir(q.dir), "tasks-archive")
				if store {
					folder := filepath.Join(q.home, "store")
					if err := os.Rename(q.dir, folder); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(folder, q.dir); err != nil {
						t.Fatal(err)
					}
					archive = filepath.Join(folder, "archive")
				}
				q.ticket(q.dir, "now", "в работе")
				old, rejected := closedTicket(t, q.dir, "old", "готово", 36), closedTicket(t, q.dir, "refused", "отклонён", 36)
				recent, open := closedTicket(t, q.dir, "recent", "готово", 34), closedTicket(t, q.dir, "open", "открыт", 400)
				if out := q.run(cmd...); !strings.Contains(out, "в архив: 2, ") {
					t.Errorf("the number is not told: %q", out)
				}
				for _, name := range []string{old, rejected} {
					if exists(t, filepath.Join(q.dir, name)) || !exists(t, filepath.Join(archive, name)) {
						t.Errorf("%s is not in the archive", name)
					}
				}
				for _, name := range []string{recent, open, "20260101-1000-MED-now.md"} {
					if !exists(t, filepath.Join(q.dir, name)) {
						t.Errorf("%s left its folder", name)
					}
				}
				if out := q.run("show", "git/p1/old"); !strings.Contains(out, "# old") {
					t.Errorf("tk show of an archived ticket: %q", out)
				}
			})
		}
	}
}

// The name of the first old ticket is taken in the archive: it stays and is told, the rest goes on.
func TestArchiveGoesPastATakenName(t *testing.T) {
	q := newUnblockQueue(t)
	archive := filepath.Join(filepath.Dir(q.dir), "tasks-archive")
	q.ticket(q.dir, "now", "в работе")
	taken, second := closedTicket(t, q.dir, "a-taken", "готово", 90), closedTicket(t, q.dir, "b-second", "готово", 90)
	writeTestFile(t, filepath.Join(archive, taken), "# Another\n")
	var out, errout bytes.Buffer
	if code := runMain([]string{"done", "now", "--check", "checked", "--doer", "maker", "--by", "tester"}, time.Now(), &out, &errout); code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errout.String())
	}
	if body := read(t, filepath.Join(q.dir, "20260101-1000-MED-now.md")); !strings.Contains(body, "Статус: готово") {
		t.Errorf("the ticket is not closed: %s", body)
	}
	if !exists(t, filepath.Join(q.dir, taken)) || read(t, filepath.Join(archive, taken)) != "# Another\n" || !strings.Contains(errout.String(), taken+" stays") {
		t.Errorf("the taken name: stderr=%q", errout.String())
	}
	if !exists(t, filepath.Join(archive, second)) || !strings.Contains(out.String(), "в архив: 1, ") {
		t.Errorf("the second old ticket did not go on: %q", out.String())
	}
	out.Reset()
	if code := runMain([]string{"archive"}, time.Now(), &out, &errout); code == 0 || !strings.Contains(out.String(), "archived 0") {
		t.Errorf("tk archive with a taken name: code=%d out=%q", code, out.String())
	}
}

// A ticket reopened while the archiving waits for the folder stays in it.
func TestArchiveReadsUnderTheLock(t *testing.T) {
	q := newUnblockQueue(t)
	name := closedTicket(t, q.dir, "old", "готово", 90)
	release, err := lockTasks(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []string, 1)
	go func() {
		moved, err := archiveFolder(q.dir, time.Now())
		if err != nil {
			t.Error(err)
		}
		done <- moved
	}()
	select {
	case moved := <-done:
		t.Errorf("the archiving did not wait for the lock: %v", moved)
		done <- moved
	case <-time.After(100 * time.Millisecond):
	}
	closedTicket(t, q.dir, "old", "открыт", 0)
	release()
	if moved := <-done; len(moved) != 0 || !exists(t, filepath.Join(q.dir, name)) {
		t.Errorf("a reopened ticket is archived: %v", moved)
	}
}

func TestArchiveTellsACommonFailureShortly(t *testing.T) {
	q := newUnblockQueue(t)
	for i := range 10 {
		writeTestFile(t, filepath.Join(filepath.Dir(q.dir), "tasks-archive", closedTicket(t, q.dir, fmt.Sprintf("old-%d", i), "готово", 90)), "# Another\n")
		if i+1 != toldFailures && i+1 != 10 {
			continue
		}
		moved, err := archiveFolder(q.dir, time.Now())
		if err == nil || len(moved) != 0 {
			t.Fatalf("moved %v, %v", moved, err)
		}
		if lines := strings.Split(err.Error(), "\n"); len(lines) != min(i+1, toldFailures+1) || i+1 == 10 && lines[toldFailures] != "and 7 more" {
			t.Errorf("%d failures: %v", i+1, err)
		}
	}
}

// Moving tickets into docs/tasks-archive does not bring the gate back, before the commit of the move and after it.
func TestArchivingKeepsThePassedGate(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 1\n")
	name := closedTicket(t, r.dir, "old", "готово", 90)
	gitTest(t, r.root, "add", "-A")
	gitTest(t, r.root, "commit", "-qm", "an old ticket")
	r.journal(t, "", gateOf(r.head(t)))
	if moved, err := archiveFolder(r.dir, time.Now().Add(-archiveAge)); err != nil || len(moved) != 1 || !exists(t, filepath.Join(r.root, "docs/tasks-archive", name)) {
		t.Fatalf("moved %v, %v", moved, err)
	}
	for _, state := range []string{"before the commit", "after the commit"} {
		writeTestFile(t, r.path, gateTicket)
		if code, stderr, body := r.done(t, options{}); code != 0 || !strings.Contains(body, "graft gate: зачтён") || r.gateCalls(t) != "" {
			t.Fatalf("%s: code=%d stderr=%q calls=%q", state, code, stderr, r.gateCalls(t))
		}
		gitTest(t, r.root, "add", "-A")
		gitTest(t, r.root, "commit", "-q", "--allow-empty", "-m", "tickets")
	}
	writeTestFile(t, filepath.Join(r.root, "docs/tasks-archive.go"), "package docs\n")
	writeTestFile(t, r.path, gateTicket)
	if code, _, _ := r.done(t, options{}); code == 0 || r.gateCalls(t) == "" {
		t.Error("a code file beside the archive did not bring the gate back")
	}
}
