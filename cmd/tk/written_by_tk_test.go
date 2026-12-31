package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/taskstate"
)

// byTK gives, for the records of a ticket of the queue whose line has text, whether tk made them by itself.
func (q unblockQueue) byTK(slug, text string) bool {
	q.t.Helper()
	files, err := filepath.Glob(filepath.Join(q.dir, "*-"+slug+".md"))
	if err != nil || len(files) != 1 {
		q.t.Fatalf("ticket %s: files %v, err %v", slug, files, err)
	}
	body, err := os.ReadFile(files[0])
	if err != nil {
		q.t.Fatal(err)
	}
	records := taskstate.JournalRecords(string(body))
	found, by := 0, false
	for i, record := range records {
		if strings.Contains(record.Line, text) {
			found++
			by = taskstate.WrittenByTK(records, i)
		}
	}
	if found != 1 {
		q.t.Fatalf("ticket %s: %d records with %q in\n%s", slug, found, text, body)
	}
	return by
}

func (q unblockQueue) wantByTK(slug, text string, want bool) {
	q.t.Helper()
	if got := q.byTK(slug, text); got != want {
		q.t.Errorf("ticket %s, record %q: by tk %v, want %v", slug, text, got, want)
	}
}

func TestRecordsOfALinkAreByTK(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "открыт")
	q.ticket(q.dir, "blocked", "открыт")
	q.run("set", "blocker", "--blocks", "blocked")
	q.wantByTK("blocker", "заблокирован blocked", true)
	q.wantByTK("blocked", "блокирует blocker", true)

	q.run("set", "blocked", "--prio", "HIGH", "--why", "a deadline")
	q.wantByTK("blocker", "приоритет MED → HIGH: блокирует blocked", true)
	q.wantByTK("blocker", "переименован", true)
	q.wantByTK("blocked", "переименован", false)

	q.run("set", "blocked", "--prio", "MED")
	q.wantByTK("blocker", "заблокированный blocked понижен", true)

	q.run("set", "blocker", "--unblocks", "blocked")
	q.wantByTK("blocker", "связь с blocked снята", true)
	q.wantByTK("blocked", "разблокирован — tester — blocker: связь снята", true)
}

func TestRecordsOfACloseAreByTK(t *testing.T) {
	q := newUnblockQueue(t)
	for _, slug := range []string{"first", "second", "third"} {
		q.ticket(q.dir, slug, "открыт")
	}
	q.run("set", "first", "--blocks", "second")
	q.run("set", "second", "--blocks", "third")
	q.done("first")
	q.wantByTK("second", "разблокирован — tester — first: закрыт", true)
	q.done("third")
	q.wantByTK("second", "заблокированный third закрыт", true)
}

func TestRecordsOfAMoveAreByTK(t *testing.T) {
	q := newUnblockQueue(t)
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s' '{\"key\":\"EXT-1\"}'\n"
	if err := os.WriteFile(filepath.Join(q.home, "git", ".tk-transfer"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"first", "second", "third"} {
		q.ticket(q.dir, slug, "открыт")
	}
	q.run("set", "first", "--blocks", "second")
	q.run("set", "second", "--blocks", "third")
	q.run("transfer", "third", "--estimate", "2h")
	q.wantByTK("second", "заблокированный third перенесён в EXT-1", true)

	q.moved("first", "EXT-2")
	q.run("set", "second", "--prio", "HIGH", "--why", "a deadline")
	q.wantByTK("second", "блокирующий EXT-2 вне tk", true)
}

func TestTheRecordOfNoReasonIsByTK(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "alone", "открыт")
	q.run("set", "alone", "--prio", "HIGH")
	q.wantByTK("alone", "без причины", true)
	q.wantByTK("alone", "переименован", false)
}

func TestWhatASessionDoesWithATicketIsNotByTK(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "alone", "открыт")
	q.run("note", "alone", "не блокирует release-080, проверил")
	q.wantByTK("alone", "release-080", false)
	q.run("set", "alone", "--title", "another title")
	q.wantByTK("alone", "заголовок — ", false)
	q.run("set", "alone", "--back", "someone")
	q.wantByTK("alone", "заказчик — ", false)
	plan := filepath.Join(t.TempDir(), "plan.md")
	if err := os.WriteFile(plan, []byte("## План\n- блокирует release-081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	q.run("set", "alone", "--text", plan)
	q.wantByTK("alone", "разделы: ", false)
	q.run("start", "alone")
	q.wantByTK("alone", "в работе", false)
}

// The name of a project is that of its folder, whatever characters it has.
func TestABlockerOfAProjectWithAnOddNameWakesAWait(t *testing.T) {
	for _, project := range []string{"c++", "my lib"} {
		for _, end := range [][]string{
			{"done", "blocker", "--check", "checked", "--doer", "maker"},
			{"set", "blocker", "--unblocks", "git/p1/waiter"},
		} {
			t.Run(project+" "+end[0], func(t *testing.T) {
				q := newUnblockQueue(t)
				other := filepath.Join(q.home, "git", project)
				docsFolderDirs(t, filepath.Join(other, "docs", "tasks"))
				q.ticket(filepath.Join(other, "docs", "tasks"), "blocker", "открыт")
				q.ticket(q.dir, "waiter", "открыт")
				t.Chdir(other)
				q.run("set", "blocker", "--blocks", "git/p1/waiter")
				t.Chdir(filepath.Join(q.home, "git", "p1"))
				q.run("wait", "waiter", "--until", "2099-01-01 12:00: an answer")
				t.Chdir(other)
				q.run(end...)
				t.Chdir(filepath.Join(q.home, "git", "p1"))
				if !q.wakes("waiter") {
					t.Error("the wait goes on without its blocker")
				}
				q.wantByTK("waiter", "разблокирован", true)
			})
		}
	}
}
