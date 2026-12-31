package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func signalLine(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errout := runTK(t, append([]string{"signal", "--by", "watcher"}, args...)...)
	if code != 0 || errout != "" {
		t.Fatalf("tk signal %q: code %d, stderr %q", args, code, errout)
	}
	return strings.TrimSuffix(out, "\n")
}

func ticketNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return strings.Join(names, " ")
}

func TestSignal(t *testing.T) {
	root, dir := testRunMainRoot(t)
	text := filepath.Join(root, "text.md")
	writeTestFile(t, text, "## Что сделать\nПочинить.\n\n## Приёмка\n- Копия есть.\n")
	alarm := func(note string) (outcome, slug, path string) {
		t.Helper()
		line := signalLine(t, "backup-red", "--note", note, "--title", "Копии нет", "--text", text)
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 {
			t.Fatalf("the line of a ticket: %q", line)
		}
		return fields[0], fields[1], fields[2]
	}

	if got := signalLine(t, "backup-red", "--note", "восстановлено"); got != "none" {
		t.Errorf("a class with no tickets and no --text: %q", got)
	}
	if names := ticketNames(t, dir); names != "" {
		t.Fatalf("created without --text: %s", names)
	}
	// Its name only begins alike.
	writeRunMainTask(t, dir, "20260101-1000-MED-backup-red-disk.md", "# Other\n\nСтатус: открыт\n\n## Приёмка\n- check\n\n## Журнал\n")

	outcome, slug, first := alarm("первый сбой")
	if outcome != "created" || slug != "backup-red" || !filepath.IsAbs(first) {
		t.Fatalf("the first alarm: %s %s %s", outcome, slug, first)
	}
	if body := read(t, first); !strings.Contains(body, "# Копии нет\n") || !strings.Contains(body, "Копия есть.") || strings.Contains(body, "первый сбой") {
		t.Errorf("the new ticket:\n%s", body)
	}
	if outcome, slug, path := alarm("второй сбой\nлог: x.log"); outcome != "noted" || slug != "backup-red" || path != first {
		t.Errorf("an alarm with an open ticket: %s %s %s", outcome, slug, path)
	}
	if got := signalLine(t, "backup-red", "--note", "восстановлено"); got != "noted backup-red "+first {
		t.Errorf("a note alone: %q", got)
	}
	for _, want := range []string{"note — watcher: второй сбой\n", "лог: x.log", "note — watcher: восстановлено"} {
		if body := read(t, first); !strings.Contains(body, want) {
			t.Errorf("no %q in\n%s", want, body)
		}
	}

	if code, _, errout := runTK(t, "reject", "backup-red", "--why", "починено", "--by", "master"); code != 0 {
		t.Fatal(errout)
	}
	closed := read(t, first)
	if got := signalLine(t, "backup-red", "--note", "сбой"); got != "none backup-red "+first {
		t.Errorf("the last closed one: %q", got)
	}
	outcome, slug, second := alarm("сбой того же дня")
	if outcome != "created" || slug != "backup-red-2" || second == first {
		t.Errorf("after a close on the same day: %s %s %s", outcome, slug, second)
	}
	if read(t, first) != closed {
		t.Error("the closed ticket has changed")
	}
	if outcome, slug, _ := alarm("ещё"); outcome != "noted" || slug != "backup-red-2" {
		t.Errorf("the open one of two: %s %s", outcome, slug)
	}
}

func TestSignalLeavesATrackedTicketAlone(t *testing.T) {
	root, dir := testRunMainRoot(t)
	gitTest(t, root, "init", "-q")
	other := t.TempDir()
	gitTest(t, other, "init", "-q")
	path := writeRunMainTask(t, dir, "20260101-1000-MED-red-1231.md", "# Red\n\nСтатус: в работе\n\n## Приёмка\n- check\n\n## Журнал\n")
	if got := signalLine(t, "red", "--note", "сбой"); got != "noted red-1231 "+path {
		t.Fatalf("a file git does not know: %q", got)
	}
	gitTest(t, root, "add", ".")
	gitTest(t, root, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-qm", "tickets")
	text := filepath.Join(t.TempDir(), "text.md")
	writeTestFile(t, text, "## Что сделать\nПочинить.\n\n## Приёмка\n- Да.\n")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git")) // as in a hook of git
	for _, args := range [][]string{{"red", "--note", "сбой"}, {"red", "--note", "сбой", "--text", text}} {
		if got := signalLine(t, args...); got != "tracked red-1231 "+path {
			t.Errorf("%q: %q", args, got)
		}
	}
	if err := os.Unsetenv("GIT_DIR"); err != nil {
		t.Fatal(err)
	}
	if status := gitTest(t, root, "status", "--porcelain"); status != "" {
		t.Errorf("the tree has changed: %s", status)
	}
}

// The answer is any output of git, its errors included: no variable of git may add to it or change the pathspec.
func TestFileTrackedWithVariablesOfGit(t *testing.T) {
	root := t.TempDir()
	gitTest(t, root, "init", "-q")
	known, unknown := filepath.Join(root, "known.md"), filepath.Join(root, "unknown.md")
	writeTestFile(t, known, "x\n")
	gitTest(t, root, "add", ".")
	writeTestFile(t, unknown, "x\n")
	for _, name := range []string{"GIT_TRACE", "GIT_LITERAL_PATHSPECS"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "1")
			for path, want := range map[string]bool{known: true, unknown: false} {
				if got, err := fileTracked(path); err != nil || got != want {
					t.Errorf("fileTracked(%s) = %v, %v; want %v", filepath.Base(path), got, err, want)
				}
			}
		})
	}
}

func TestOfClass(t *testing.T) {
	t.Parallel()
	for slug, want := range map[string]bool{
		"red": true, "red-2": true, "red-1224": true, "red-20261126-0523": true,
		"red-": false, "red2": false, "red-disk": false, "red-2-disk": false, "red--2": false, "red-2a": false, "re": false, "infra-red": false,
	} {
		if got := ofClass(slug, "red"); got != want {
			t.Errorf("%s: %v, want %v", slug, got, want)
		}
	}
}

func TestSignalUsage(t *testing.T) {
	testRunMainRoot(t)
	for _, args := range [][]string{
		{}, {"red"}, {"red", "--note", " "}, {"red", "--note", "a\x00b"}, {"Red", "--note", "x"}, {"red", "blue", "--note", "x"},
		{"red", "--note", "x", "--title", "T"}, {"red", "--note", "x", "--journal"}, {"red", "--note", "x", "--blocks", "other"},
	} {
		if code, out, errout := runTK(t, append([]string{"signal"}, args...)...); code != exitUsage || out != "" || errout == "" {
			t.Errorf("tk signal %q: code %d, stdout %q, stderr %q", args, code, out, errout)
		}
	}
}

// While the draft of one alarm is checked, another alarm makes the ticket: the first goes there as a note, whatever the
// answer on its draft is.
func TestSignalWhileTheDraftIsChecked(t *testing.T) {
	for name, answer := range map[string]string{"publish": publishAnswer, "returned": fixAnswer} {
		t.Run(name, func(t *testing.T) {
			w := newDraftWorld(t)
			w.answer(answer)
			w.hook("printf '# Red\\n\\nСтатус: открыт\\n\\n## Приёмка\\n- check\\n\\n## Журнал\\n' >\"$HOME/git/tasks/store-name/20260101-1000-MED-red.md\"\n")
			w.run(0, "signal", "red", "--note", "second alarm", "--text", w.text("repair"))
			if !strings.HasPrefix(w.out, "noted red ") {
				t.Errorf("stdout %q", w.out)
			}
			w.wantIn(w.ticket("red"), "second alarm")
		})
	}
}

// A rival makes the ticket after the first look at the folder and before the draft is handed over: a note, not "already exists".
func TestSignalJustBeforeTheDraftIsChecked(t *testing.T) {
	w := newDraftWorld(t)
	calls := 0
	session = func() string { // read once the first look is over; newDraftWorld puts it back
		calls++
		if calls == 1 {
			if names := ticketNames(t, w.store); names != "" {
				t.Fatalf("too early: %s", names)
			}
			w.write(filepath.Join(w.store, "20260101-1000-MED-red.md"), "# Red\n\nСтатус: открыт\n\n## Приёмка\n- check\n\n## Журнал\n")
		}
		return "author"
	}
	w.run(0, "signal", "red", "--note", "second alarm", "--by", "watcher", "--text", w.text("repair"))
	if !strings.HasPrefix(w.out, "noted red ") {
		t.Errorf("stdout %q", w.out)
	}
	w.wantIn(w.ticket("red"), "second alarm")
	w.wantCalls(0)
}

func TestSignalReturnedDraftNamesTheCommand(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.run(exitDraft, "signal", "red", "--note", "alarm", "--text", w.text("repair"))
	w.wantIn(w.err, "повтори tk signal red --text ")
}

func TestSignalRefusedDespiteNamesTheCommand(t *testing.T) {
	w := newDraftWorld(t)
	w.run(exitNone, "signal", "red", "--note", "alarm", "--text", w.text("repair"), "--despite", "master: no reason")
	w.wantIn(w.err, "повтори tk signal без него")
}

// A rival makes the ticket right before a CRIT alarm is written: the text of the note is no statement to check.
func TestSignalCriticalNoteIsNotChecked(t *testing.T) {
	w := newDraftWorld(t)
	calls := 0
	code := createWithDraftCheck(w.store, "", options{cmd: "new", id: "red", signal: "red", prio: "CRIT", by: "watcher", text: "repair"}, io.Discard, io.Discard,
		func(options) (string, int) { calls++; return "", 0 })
	if code != 0 || calls != 1 {
		t.Errorf("code %d after %d calls", code, calls)
	}
	w.wantCalls(0)
}

// Two tickets of one minute: the later name of the class is the later ticket.
func TestSignalTicketOfOneMinute(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	of := func(slugs ...string) []task {
		var tasks []task
		for _, slug := range slugs {
			tasks = append(tasks, task{slug: slug, status: "закрыт", created: at})
		}
		return tasks
	}
	for want, tasks := range map[string][]task{"red-2": of("red-2", "red"), "red-10": of("red", "red-10", "red-2", "red-9")} {
		if got := signalTicket(tasks, "red"); got == nil || got.slug != want {
			t.Errorf("%+v, want %s", got, want)
		}
	}
}

// Several watchers at once: one ticket, and nobody's note is lost.
func TestSignalsAtOnce(t *testing.T) {
	root, dir := testRunMainRoot(t)
	text := filepath.Join(root, "text.md")
	writeTestFile(t, text, "## Что сделать\nПочинить.\n\n## Приёмка\n- Да.\n")
	const watchers = 12
	lines := make([]string, watchers)
	var wg sync.WaitGroup
	for i := range watchers {
		wg.Go(func() {
			var out, errout bytes.Buffer
			note := fmt.Sprintf("сбой-%02d", i)
			if code := runMain([]string{"signal", "red", "--note", note, "--by", "w", "--text", text}, time.Now(), &out, &errout); code != 0 {
				t.Errorf("%s: code %d: %s", note, code, errout.String())
			}
			lines[i] = out.String()
		})
	}
	wg.Wait()
	if names := strings.Fields(ticketNames(t, dir)); len(names) != 1 {
		t.Fatalf("tickets: %q", names)
	}
	all := strings.Join(lines, "")
	if strings.Count(all, "created red ") != 1 || strings.Count(all, "noted red ") != watchers-1 {
		t.Errorf("outcomes:\n%s", all)
	}
}
