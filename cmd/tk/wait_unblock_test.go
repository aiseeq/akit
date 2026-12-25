package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type unblockQueue struct {
	t    *testing.T
	home string
	dir  string
}

func newUnblockQueue(t *testing.T) unblockQueue {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "git", "p1")
	q := unblockQueue{t: t, home: home, dir: filepath.Join(project, "docs", "tasks")}
	docsFolderDirs(t, q.dir, filepath.Join(home, "git", "p2", "docs", "tasks"), filepath.Join(home, "work"))
	t.Chdir(project)
	return q
}

func (q unblockQueue) ticket(dir, slug, status string) {
	q.t.Helper()
	writeRunMainTask(q.t, dir, "20260101-1000-MED-"+slug+".md", "# "+slug+"\n\nСтатус: "+status+"\n\n## Приёмка\n- check\n\n## Журнал\n- 2026-01-01 10:00 открыт — tester\n")
}

// waiting writes a wait without a date, a form tk wait no longer takes.
func (q unblockQueue) waiting(slug, until string) {
	q.t.Helper()
	body := "# " + slug + "\n\nСтатус: ждёт\n"
	if until != "" {
		body += "Ждёт: " + until + "\n"
	}
	writeRunMainTask(q.t, q.dir, "20260101-1100-MED-"+slug+".md", body+"\n## Приёмка\n- check\n\n## Журнал\n- 2026-01-01 11:00 ждёт — tester — "+until+"\n")
}

func (q unblockQueue) run(args ...string) string {
	q.t.Helper()
	var out, errout bytes.Buffer
	if code := runMain(append(args, "--by", "tester"), time.Now(), &out, &errout); code != 0 {
		q.t.Fatalf("tk %v: code=%d out=%q err=%q", args, code, out.String(), errout.String())
	}
	return out.String()
}

func (q unblockQueue) done(slug string) {
	q.t.Helper()
	q.run("done", slug, "--check", "checked", "--doer", "maker")
}

func (q unblockQueue) wakes(slug string) bool {
	q.t.Helper()
	var out, errout bytes.Buffer
	runMain([]string{"next", "--by", "taker"}, time.Now(), &out, &errout)
	woke := strings.HasPrefix(out.String(), slug+" ждёт ")
	if woke != strings.Contains(out.String(), " сработало: ") {
		q.t.Fatalf("wake of %s without its mark: %q %q", slug, out.String(), errout.String())
	}
	return woke
}

func TestLosingTheOnlyBlockerWakesAWait(t *testing.T) {
	remove := map[string]func(q unblockQueue){
		"done":   func(q unblockQueue) { q.done("blocker") },
		"reject": func(q unblockQueue) { q.run("reject", "blocker", "--why", "no need") },
		"unblocks": func(q unblockQueue) {
			q.run("set", "blocker", "--unblocks", "waiter")
		},
	}
	for name, off := range remove {
		for _, until := range []string{"ответ", ""} {
			t.Run(fmt.Sprintf("%s/%q", name, until), func(t *testing.T) {
				q := newUnblockQueue(t)
				q.ticket(q.dir, "blocker", "в работе")
				q.waiting("waiter", until)
				q.run("set", "blocker", "--blocks", "waiter")
				if q.wakes("waiter") {
					t.Fatal("woke with the blocker open")
				}
				off(q)
				if name == "unblocks" {
					q.done("blocker")
				}
				if !q.wakes("waiter") {
					t.Fatal("the wait was stranded")
				}
			})
		}
	}
}

// tk knows the closing of a ticket it reads in the text, not the rest of the condition: the line names the one that
// fired and does not call the condition met.
func TestNextNamesWhatFired(t *testing.T) {
	for _, c := range []struct{ until, want string }{
		{"закрытия first-part и second-part, выкатки v0.13 и ответа заказчика", "сработало: закрыт first-part, закрыт second-part;"},
		{"2026-01-01 12:00 или закрытия first-part", "сработало: наступил срок, закрыт first-part;"},
		{"2026-01-01 12:00 ответ", "сработало: наступил срок;"},
		{"2099-01-01 12:00 закрытия first-part", "сработало: закрыт first-part;"},
	} {
		q := newUnblockQueue(t)
		q.ticket(q.dir, "first-part", "в работе")
		q.ticket(q.dir, "second-part", "в работе")
		q.waiting("waiter", c.until)
		q.done("second-part")
		if strings.Contains(c.until, "second-part") && q.wakes("waiter") {
			t.Errorf("%s: woke with first open", c.until)
		}
		q.done("first-part")
		out := q.run("next")
		if !strings.Contains(out, c.want+" остальной текст условия не проверен") || strings.Contains(out, "условие наступило") {
			t.Errorf("%s: %q", c.until, out)
		}
		var next struct {
			Fired []string `json:"triggered_by"`
		}
		if err := json.Unmarshal([]byte(q.run("next", "--json")), &next); err != nil || "сработало: "+strings.Join(next.Fired, ", ")+";" != c.want {
			t.Errorf("%s: json %q %v", c.until, next.Fired, err)
		}
	}
}

// One ticket is named once, however many names the wait has for it and however many times it was closed.
func TestNextNamesAFiredTicketOnce(t *testing.T) {
	for _, until := range []string{
		"закрытия first-part и p1/first-part",
		"закрытия first-part и 20260101-1000-MED-first-part",
		"закрытия git/p1/first-part и p1/first-part",
	} {
		q := newUnblockQueue(t)
		q.ticket(q.dir, "first-part", "в работе")
		q.waiting("waiter", until)
		q.done("first-part")
		if out := q.run("next"); strings.Count(out, "закрыт ") != 1 {
			t.Errorf("%s: %q", until, out)
		}
	}
	for _, until := range []string{"ответа", "закрытия p1/first-part"} {
		q := newUnblockQueue(t)
		q.ticket(q.dir, "first-part", "в работе")
		q.waiting("waiter", until)
		q.run("set", "first-part", "--blocks", "waiter")
		q.done("first-part")
		q.run("start", "first-part", "--reopen")
		q.run("set", "first-part", "--blocks", "waiter")
		q.done("first-part")
		if out := q.run("next"); strings.Count(out, "закрыт ") != 1 {
			t.Errorf("%s, closed twice: %q", until, out)
		}
	}
}

// The queue no longer holds a blocker that went to the archive, so its name in the text stands for it.
func TestNextNamesAnArchivedBlockerOnce(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "first-part", "в работе")
	q.waiting("waiter", "закрытия first-part")
	q.run("set", "first-part", "--blocks", "waiter")
	q.done("first-part")
	q.run("archive", "--older", "0s")
	if out := q.run("next"); strings.Count(out, "закрыт ") != 1 {
		t.Errorf("%q", out)
	}
}

func TestNextNamesAnUnlinkedBlocker(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "first-part", "в работе")
	q.waiting("waiter", "ответа")
	for range 2 {
		q.run("set", "first-part", "--blocks", "waiter")
		q.run("set", "first-part", "--unblocks", "waiter")
	}
	if out := q.run("next"); strings.Count(out, "снята связь с first-part") != 1 {
		t.Errorf("%q", out)
	}
}

// A wait of a date alone has no other words to check.
func TestNextOfADateAloneHasNoRest(t *testing.T) {
	for _, until := range []string{"2026-01-01 12:00", "2026-01-01"} {
		q := newUnblockQueue(t)
		q.waiting("waiter", until)
		if out := q.run("next"); !strings.Contains(out, "сработало: наступил срок") || strings.Contains(out, "остальной текст") {
			t.Errorf("%s: %q", until, out)
		}
	}
}

func TestDoneNamesTheWokenWaitAsNext(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--blocks", "waiter")
	out := q.run("done", "blocker", "--check", "checked", "--doer", "maker")
	if !strings.Contains(out, "разблокирован waiter") || !strings.Contains(out, "waiter ждёт") {
		t.Fatalf("out=%q", out)
	}
}

func TestCrossProjectBlockerWakesAWait(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(filepath.Join(q.home, "git/p2/docs/tasks"), "blocker", "в работе")
	q.waiting("waiter", "ответ")
	t.Chdir(filepath.Join(q.home, "git/p2"))
	q.run("set", "blocker", "--blocks", "git/p1/waiter")
	q.done("blocker")
	t.Chdir(filepath.Join(q.home, "git/p1"))
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}

func TestASecondBlockerKeepsTheWait(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "first", "в работе")
	q.ticket(q.dir, "second", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "first", "--blocks", "waiter")
	q.run("set", "second", "--blocks", "waiter")
	q.done("first")
	if q.wakes("waiter") {
		t.Fatal("woke with the second blocker open")
	}
	q.done("second")
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}

func TestATransferredBlockerKeepsTheWaitUntilUnlinked(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "first", "в работе")
	q.ticket(q.dir, "second", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "first", "--blocks", "waiter")
	q.run("set", "second", "--blocks", "waiter")
	if err := os.WriteFile(filepath.Join(q.dir, ".transferred.jsonl"), []byte(`{"slug":"second","stem":"20260101-1000-MED-second","key":"ABC-7","url":"https://tracker.example/ABC-7"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(q.dir, "20260101-1000-MED-second.md")); err != nil {
		t.Fatal(err)
	}
	q.done("first")
	if q.wakes("waiter") {
		t.Fatal("woke with the transferred blocker linked")
	}
	q.run("set", "ABC-7", "--unblocks", "waiter")
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}

func TestUnlinkingATransferredBlockerWakesAWait(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--blocks", "waiter")
	if err := os.WriteFile(filepath.Join(q.dir, ".transferred.jsonl"), []byte(`{"slug":"blocker","stem":"20260101-1000-MED-blocker","key":"ABC-7","url":"https://tracker.example/ABC-7"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(q.dir, "20260101-1000-MED-blocker.md")); err != nil {
		t.Fatal(err)
	}
	if q.wakes("waiter") {
		t.Fatal("woke with the transferred blocker linked")
	}
	q.run("set", "ABC-7", "--unblocks", "waiter")
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}

// The whole path by commands: tk wait always takes a date.
func TestLosingABlockerWakesAWaitWithADateAhead(t *testing.T) {
	for name, off := range map[string]func(q unblockQueue){
		"done":   func(q unblockQueue) { q.done("blocker") },
		"reject": func(q unblockQueue) { q.run("reject", "blocker", "--why", "no need") },
		"unblocks": func(q unblockQueue) {
			q.run("set", "blocker", "--unblocks", "waiter")
			q.done("blocker")
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newUnblockQueue(t)
			q.ticket(q.dir, "blocker", "в работе")
			q.ticket(q.dir, "waiter", "открыт")
			q.run("set", "blocker", "--blocks", "waiter")
			q.run("wait", "waiter", "--until", time.Now().Add(48*time.Hour).Format("2006-01-02 15:04")+": ответ")
			if q.wakes("waiter") {
				t.Fatal("woke with the blocker open")
			}
			off(q)
			if !q.wakes("waiter") {
				t.Fatal("the wait was stranded")
			}
		})
	}
}

func TestABlockerGoneBeforeTheWaitDoesNotWakeIt(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.ticket(q.dir, "other", "в работе")
	q.ticket(q.dir, "waiter", "открыт")
	q.run("set", "blocker", "--blocks", "waiter")
	q.run("set", "other", "--blocks", "waiter")
	q.done("blocker")
	q.run("set", "other", "--unblocks", "waiter")
	q.done("other")
	q.run("wait", "waiter", "--until", time.Now().Add(48*time.Hour).Format("2006-01-02 15:04")+": ответ")
	if q.wakes("waiter") {
		t.Fatal("a blocker closed before the wait woke it")
	}
}

func TestAReopenedBlockerKeepsTheWaitUntilClosedAgain(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--blocks", "waiter")
	q.done("blocker")
	q.run("start", "blocker", "--reopen")
	if q.wakes("waiter") {
		t.Fatal("woke with the blocker open again")
	}
	q.done("blocker")
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}

// A hand-written header may name what is no ticket: it neither holds the wait nor fails it.
// A ticket of another project moved to a tracker is found by the short name too.
func TestABlockerThatIsNoTicketDoesNotHoldTheWait(t *testing.T) {
	for _, c := range []struct {
		ref   string
		wakes bool
	}{
		{"p2/ghost", true},
		{"nowhere/ghost", true},
		{"ответ заказчика", true},
		{"ABC-7 https://tracker.example/ABC-7", true},
		{"p2/moved", false},
		{"git/p2/moved", false},
	} {
		t.Run(c.ref, func(t *testing.T) {
			q := newUnblockQueue(t)
			q.ticket(q.dir, "other-job", "в работе")
			q.waiting("waiter", "после other-job\nЗаблокирован: "+c.ref)
			ledger := `{"slug":"moved","stem":"20260101-1000-MED-moved","key":"ABC-8","url":"https://tracker.example/ABC-8"}` + "\n"
			if err := os.WriteFile(filepath.Join(q.home, "git", "p2", "docs", "tasks", ".transferred.jsonl"), []byte(ledger), 0o644); err != nil {
				t.Fatal(err)
			}
			q.done("other-job")
			if got := q.wakes("waiter"); got != c.wakes {
				t.Fatalf("wakes = %v, want %v", got, c.wakes)
			}
		})
	}
}

// A blocker opened again or moved to a tracker holds the wait whatever other ticket its text names;
// a date that has come still wakes it.
func TestAHoldingBlockerOutweighsAClosedTicketNamedInTheText(t *testing.T) {
	move := func(q unblockQueue) {
		if err := os.WriteFile(filepath.Join(q.dir, ".transferred.jsonl"), []byte(`{"slug":"first-job","stem":"20260101-1000-MED-first-job","key":"ABC-7","url":"https://tracker.example/ABC-7"}`+"\n"), 0o644); err != nil {
			q.t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(q.dir, "20260101-1000-MED-first-job.md")); err != nil {
			q.t.Fatal(err)
		}
	}
	reopen := func(q unblockQueue) {
		q.done("first-job")
		q.run("start", "first-job", "--reopen")
	}
	for _, c := range []struct {
		state string
		off   func(q unblockQueue)
		wakes []bool // by the texts below
	}{
		{"open", func(unblockQueue) {}, []bool{false, false, false, true}},
		{"reopened", reopen, []bool{false, false, false, true}},
		{"transferred", move, []bool{false, false, false, true}},
		{"closed", func(q unblockQueue) { q.done("first-job") }, []bool{true, true, true, true}},
		{"unlinked", func(q unblockQueue) { q.run("set", "first-job", "--unblocks", "waiter") }, []bool{true, true, false, true}},
	} {
		for i, until := range []string{"проверки", "после other-job", "после first-job и other-job", "2026-01-02 12:00 или после other-job"} {
			t.Run(c.state+"/"+until, func(t *testing.T) {
				q := newUnblockQueue(t)
				q.ticket(q.dir, "first-job", "в работе")
				q.ticket(q.dir, "other-job", "в работе")
				q.waiting("waiter", until)
				q.run("set", "first-job", "--blocks", "waiter")
				c.off(q)
				q.done("other-job")
				if got := q.wakes("waiter"); got != c.wakes[i] {
					t.Fatalf("wakes = %v, want %v", got, c.wakes[i])
				}
			})
		}
	}
}

func TestADeletedOrArchivedBlockerStillWakes(t *testing.T) {
	for _, archived := range []bool{false, true} {
		q := newUnblockQueue(t)
		q.ticket(q.dir, "blocker", "в работе")
		q.waiting("waiter", "ответ")
		q.run("set", "blocker", "--blocks", "waiter")
		q.done("blocker")
		path := filepath.Join(q.dir, "20260101-1000-MED-blocker.md")
		if archived {
			archive := filepath.Join(filepath.Dir(q.dir), "tasks-archive")
			docsFolderDirs(t, archive)
			if err := os.Rename(path, filepath.Join(archive, filepath.Base(path))); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if !q.wakes("waiter") {
			t.Fatalf("archived=%v: the wait was stranded", archived)
		}
	}
}

// Losing a ticket it blocks is no condition of a wait.
func TestUnlinkingWhatItBlocksDoesNotWakeAWait(t *testing.T) {
	q := newUnblockQueue(t)
	q.waiting("waiter", "ответ")
	q.ticket(q.dir, "blocked", "в работе")
	q.run("note", "waiter", "пишут: блокирующих нет")
	q.run("set", "waiter", "--blocks", "blocked")
	q.run("set", "waiter", "--unblocks", "blocked")
	q.done("blocked")
	if q.wakes("waiter") {
		t.Fatal("woke without a condition")
	}
}

func TestANoteAboutABlockerDoesNotWakeAWait(t *testing.T) {
	for _, note := range []string{
		"блокирующая связь с blocker снята", "блокирующий релиз закрыт", "блокирующий blocker закрыт", "связь с blocker снята",
		"разблокирован — tester — blocker: закрыт", "blocker: связь снята",
		"первая строка\n- 2026-01-02 10:00 разблокирован — tester — blocker: закрыт",
	} {
		q := newUnblockQueue(t)
		q.ticket(q.dir, "blocker", "готово")
		q.waiting("waiter", "ответ")
		text := filepath.Join(q.home, "note.txt")
		if err := os.WriteFile(text, []byte(note), 0o644); err != nil {
			t.Fatal(err)
		}
		q.run("note", "waiter", "--text", text)
		if q.wakes("waiter") {
			t.Errorf("woke on the note %q", note)
		}
	}
}

func TestUnlinkingWithoutALinkDoesNotWakeAWait(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--unblocks", "waiter")
	q.done("blocker")
	if q.wakes("waiter") {
		t.Fatal("woke without a link taken off")
	}
}

func TestLosingTheLastBlockerWakesAWaitWithUnresolvedText(t *testing.T) {
	for _, until := range []string{"ответ от Jira.", "PROJ-12…15", "git/p2/docs/tasks/20260101-1000-MED-x.md"} {
		for _, off := range []string{"done", "unblocks"} {
			q := newUnblockQueue(t)
			q.ticket(q.dir, "blocker", "в работе")
			q.waiting("waiter", until)
			q.run("set", "blocker", "--blocks", "waiter")
			if off == "unblocks" {
				q.run("set", "blocker", "--unblocks", "waiter")
			}
			q.done("blocker")
			if !q.wakes("waiter") {
				t.Errorf("%s %q: the wait was stranded", off, until)
			}
		}
	}
}

func TestAnOpenTicketNamedInTheWaitStillKeepsIt(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.ticket(q.dir, "open-one", "в работе")
	q.waiting("waiter", "закрытия open-one")
	q.run("set", "blocker", "--blocks", "waiter")
	q.done("blocker")
	if q.wakes("waiter") {
		t.Fatal("woke with the named ticket open")
	}
}

// A wait often names its own ticket, as in the path of a file it waits for: that ticket is open as long as it waits.
func TestTheOwnNameInAWaitDoesNotHoldIt(t *testing.T) {
	for _, until := range []string{
		"2099-01-01 10:00: then finish late-waiter",
		"2099-01-01 10:00: reports/late-waiter/next.txt",
		"2099-01-01 10:00: git/p1/late-waiter",
		"2099-01-01 10:00: 20260101-1100-MED-late-waiter",
		"2099-01-01 10:00: after open-one, then finish late-waiter",
	} {
		q := newUnblockQueue(t)
		q.ticket(q.dir, "blocker", "в работе")
		q.ticket(q.dir, "open-one", "в работе")
		q.waiting("late-waiter", until)
		q.run("set", "blocker", "--blocks", "late-waiter")
		if q.wakes("late-waiter") {
			t.Fatalf("%q: woke on its own name", until)
		}
		q.done("blocker")
		if strings.Contains(until, "open-one") {
			if q.wakes("late-waiter") {
				t.Errorf("%q: woke with the named ticket open", until)
			}
			q.done("open-one")
		}
		if !q.wakes("late-waiter") {
			t.Errorf("%q: the wait was stranded", until)
		}
	}
}

// The record of a lost blocker passes every reader of the journal.
func TestUnblockedRecordPassesTheReaders(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--blocks", "waiter")
	q.done("blocker")
	for _, args := range [][]string{{"lint"}, {"ls"}, {"ls", "--json"}, {"show", "waiter"}, {"show", "waiter", "--json"}} {
		var out, errout bytes.Buffer
		if code := runMain(args, time.Now(), &out, &errout); code != 0 {
			t.Errorf("tk %v: code=%d out=%q err=%q", args, code, out.String(), errout.String())
		}
		if args[0] == "show" && !strings.Contains(out.String(), "разблокирован — tester — blocker: закрыт") {
			t.Errorf("tk %v lacks the record: %q", args, out.String())
		}
		if slices.Equal(args, []string{"ls", "--json"}) && !strings.Contains(out.String(), `"actors":{"tester":"`+time.Now().Format("2006")) {
			t.Errorf("the record gives no actor time: %s", out.String())
		}
	}
	q.run("start", "waiter")
	q.run("done", "waiter", "--check", "checked", "--doer", "maker")
	q.run("archive", "--older", "0d")
	if got, err := filepath.Glob(filepath.Join(filepath.Dir(q.dir), "tasks-archive", "*-waiter.md")); err != nil || len(got) != 1 {
		t.Fatalf("archived %q: %v", got, err)
	}
}

// Only a ticket in the queue can be open again: the archive is not read.
func TestAClosedBlockerIsNotLookedUpInTheArchive(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--blocks", "waiter")
	q.done("blocker")
	if err := os.Remove(filepath.Join(q.dir, "20260101-1000-MED-blocker.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(q.dir), "tasks-archive"), []byte("not a folder"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}

func TestCanTakeSeesTheWokenWaitFromTheCache(t *testing.T) {
	q := newUnblockQueue(t)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(q.home, ".cache"))
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--blocks", "waiter")
	q.done("blocker")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(q.dir, "20260101-1100-MED-waiter.md"), old, old); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var out, errout bytes.Buffer
		if code := runMain([]string{"ls", "--json"}, time.Now(), &out, &errout); code != 0 {
			t.Fatalf("code=%d err=%q", code, errout.String())
		}
		var rows []struct {
			Slug    string `json:"slug"`
			CanTake bool   `json:"can_take"`
		}
		if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Slug != "waiter" || !rows[0].CanTake {
			t.Fatalf("rows=%+v", rows)
		}
	}
}

func (q unblockQueue) reopened(slug string) {
	q.t.Helper()
	q.ticket(q.dir, slug, "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", slug, "--blocks", "waiter")
	q.done(slug)
	q.run("start", slug, "--reopen")
	if q.wakes("waiter") {
		q.t.Fatal("woke with the blocker opened again")
	}
}

func (q unblockQueue) moved(slug, key string) {
	q.t.Helper()
	if err := os.WriteFile(filepath.Join(q.dir, ".transferred.jsonl"), []byte(`{"slug":"`+slug+`","stem":"20260101-1000-MED-`+slug+`","key":"`+key+`","url":"https://tracker.example/`+key+`"}`+"\n"), 0o644); err != nil {
		q.t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(q.dir, "20260101-1000-MED-"+slug+".md")); err != nil {
		q.t.Fatal(err)
	}
}

// The close took the link off the header, so nothing there is left for --unblocks to remove.
func TestUnblocksReleasesAWaitFromAReopenedBlocker(t *testing.T) {
	for name, relink := range map[string]bool{"no link": false, "linked again": true} {
		t.Run(name, func(t *testing.T) {
			q := newUnblockQueue(t)
			q.reopened("blocker")
			if relink {
				q.run("set", "blocker", "--blocks", "waiter")
			}
			q.run("set", "blocker", "--unblocks", "waiter")
			var out, errout bytes.Buffer
			runMain([]string{"next", "--by", "taker"}, time.Now(), &out, &errout) // the tester has the blocker in work
			if !strings.Contains(out.String(), "сработало: снята связь с blocker;") {
				t.Fatalf("the wait was stranded: %q %q", out.String(), errout.String())
			}
			path := filepath.Join(q.dir, "20260101-1100-MED-waiter.md")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			q.run("set", "blocker", "--unblocks", "waiter")
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("a repeat wrote to the ticket: %v\n%s", err, after)
			}
		})
	}
}

func TestABlockerReopenedAndMovedHoldsTheWaitUntilUnlinked(t *testing.T) {
	for name, relink := range map[string]bool{"no link": false, "linked again": true} {
		t.Run(name, func(t *testing.T) {
			q := newUnblockQueue(t)
			q.reopened("blocker")
			if relink {
				q.run("set", "blocker", "--blocks", "waiter")
			}
			q.moved("blocker", "ABC-7")
			if q.wakes("waiter") {
				t.Fatal("woke with the blocker moved to a tracker")
			}
			q.run("set", "ABC-7", "--unblocks", "waiter")
			if !q.wakes("waiter") {
				t.Fatal("the wait was stranded")
			}
			body, err := os.ReadFile(filepath.Join(q.dir, "20260101-1100-MED-waiter.md"))
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(body), "связь снята"); n != 1 {
				t.Fatalf("one --unblocks left %d records:\n%s", n, body)
			}
		})
	}
}

// tk set takes no other key for a moved ticket, so a wait held by one could not be ended.
func TestABlockerMovedUnderAnotherKeyDoesNotStrandTheWait(t *testing.T) {
	q := newUnblockQueue(t)
	q.reopened("blocker")
	q.moved("blocker", "gh-5")
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}

// A slug can come back: the ledger row is of an earlier ticket, the blocker itself is closed and archived.
func TestAnArchivedBlockerWithTheNameOfAMovedOneStillWakes(t *testing.T) {
	q := newUnblockQueue(t)
	q.ticket(q.dir, "blocker", "в работе")
	q.waiting("waiter", "ответ")
	q.run("set", "blocker", "--blocks", "waiter")
	q.done("blocker")
	name := "20260101-1000-MED-blocker.md"
	content, err := os.ReadFile(filepath.Join(q.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	q.moved("blocker", "ABC-7")
	archive := filepath.Join(filepath.Dir(q.dir), "tasks-archive")
	docsFolderDirs(t, archive)
	if err := os.WriteFile(filepath.Join(archive, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
	if !q.wakes("waiter") {
		t.Fatal("the wait was stranded")
	}
}
