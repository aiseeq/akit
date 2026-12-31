package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
)

const (
	publishAnswer  = `{"verdict":"publish","summary":"useful"}`
	fixAnswer      = `{"verdict":"fix","summary":"a copy","remarks":[{"kind":"fix","reason":"duplicate","text":"SAME-TASK","source":"old.md","replacement":"extend old"}]}`
	questionAnswer = `{"verdict":"question","summary":"a choice","remarks":[{"kind":"question","text":"WHICH-COLOUR","options":["blue","green"],"to":"user","blocks":"item 2"}]}`
	bothAnswer     = `{"verdict":"fix+question","summary":"both","remarks":[{"kind":"fix","text":"SAME-TASK"},{"kind":"question","text":"WHICH-COLOUR","to":"admin"}]}`
)

// draftWorld is a home with a project whose tickets are in the shared store, and a check command that answers from a file.
type draftWorld struct {
	t       *testing.T
	home    string
	project string
	store   string
	out     string
	err     string
}

func newDraftWorld(t *testing.T) *draftWorld {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &draftWorld{t: t, home: home, project: filepath.Join(home, "git", "demo"), store: filepath.Join(home, "git", "tasks", "store-name")}
	for name, value := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, "config"), "XDG_STATE_HOME": filepath.Join(home, "state"),
		"XDG_CACHE_HOME": filepath.Join(home, "cache"), "TK_NO_PARSE_CACHE": "1", "JUDGE": home} {
		t.Setenv(name, value)
	}
	for _, dir := range []string{w.store, filepath.Join(w.project, "docs"), filepath.Join(home, "config", "akit")} {
		w.must(os.MkdirAll(dir, 0o755))
	}
	w.must(os.Symlink("../../tasks/store-name", filepath.Join(w.project, "docs", "tasks")))
	w.must(exec.Command("git", "-C", w.project, "init", "-q").Run())
	w.write(filepath.Join(home, "judge"), "#!/bin/sh\ncat >\"$JUDGE/last\"\necho >>\"$JUDGE/calls\"\n[ -f \"$JUDGE/hook\" ] && . \"$JUDGE/hook\"\ncat \"$JUDGE/answer\"\n")
	w.must(os.Chmod(filepath.Join(home, "judge"), 0o755))
	w.configure(`{"command":["~/judge"],"roots":["~/git","~/absent"],"since":"2020-01-01T00:00:00Z"}`)
	w.answer(publishAnswer)
	t.Chdir(w.project)
	w.session("author")
	return w
}

func (w *draftWorld) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *draftWorld) write(path, content string) {
	w.t.Helper()
	w.must(os.WriteFile(path, []byte(content), 0o644))
}

func (w *draftWorld) configure(content string) {
	w.write(filepath.Join(w.home, "config", "akit", "draft-check.json"), content)
}

func (w *draftWorld) answer(content string) { w.write(filepath.Join(w.home, "answer"), content) }

func (w *draftWorld) hook(script string) { w.write(filepath.Join(w.home, "hook"), script) }

func (w *draftWorld) session(name string) {
	old := session
	session = func() string { return name }
	w.t.Cleanup(func() { session = old })
}

func (w *draftWorld) run(want int, args ...string) {
	w.t.Helper()
	var out, errout bytes.Buffer
	code := runMain(args, time.Now(), &out, &errout)
	w.out, w.err = out.String(), errout.String()
	if code != want {
		w.t.Fatalf("tk %q: exit %d, want %d\nstdout: %s\nstderr: %s", args, code, want, w.out, w.err)
	}
}

func (w *draftWorld) text(statement string) string {
	path := filepath.Join(w.home, "text.md")
	w.write(path, "## Что сделать\n"+statement+"\n\n## Приёмка\ncheck\n")
	return path
}

func (w *draftWorld) create(want int, slug string, args ...string) {
	w.t.Helper()
	w.run(want, append([]string{"new", slug, "--text", w.text("do " + slug)}, args...)...)
}

func (w *draftWorld) calls() int {
	data, err := os.ReadFile(filepath.Join(w.home, "calls"))
	if err != nil {
		return 0
	}
	return bytes.Count(data, []byte("\n"))
}

func (w *draftWorld) wantCalls(want int) {
	w.t.Helper()
	if got := w.calls(); got != want {
		w.t.Fatalf("the check was called %d times, want %d; stderr: %s", got, want, w.err)
	}
}

// ticket reads the only ticket of the slug, "" when there is none.
func (w *draftWorld) ticket(slug string) string {
	w.t.Helper()
	paths, err := filepath.Glob(filepath.Join(w.store, "*-"+slug+".md"))
	w.must(err)
	if len(paths) == 0 {
		return ""
	}
	if len(paths) > 1 {
		w.t.Fatalf("tickets of %s: %q", slug, paths)
	}
	data, err := os.ReadFile(paths[0])
	w.must(err)
	return string(data)
}

// put writes a ticket past tk.
func (w *draftWorld) put(slug, statement, journal string) {
	w.write(filepath.Join(w.store, "20260101-1000-MED-"+slug+".md"),
		"# "+slug+"\n\nСтатус: открыт\n\n## Что сделать\n"+statement+"\n\n## Приёмка\ncheck\n\n## Журнал\n- 2026-01-01 10:00 открыт — opener\n"+journal)
}

func (w *draftWorld) rows() []checkRow {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.home, "state", "tk", "checks.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	w.must(err)
	var rows []checkRow
	for line := range strings.Lines(string(data)) {
		var row checkRow
		w.must(json.Unmarshal([]byte(line), &row))
		rows = append(rows, row)
	}
	return rows
}

func (w *draftWorld) wantIn(text string, parts ...string) {
	w.t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			w.t.Fatalf("no %q in:\n%s", part, text)
		}
	}
}

func TestDraftCheckGetsStoreProjectAndReason(t *testing.T) {
	w := newDraftWorld(t)
	// The draft is on disk while the check runs: a killed tk leaves it there.
	w.hook("cat \"$XDG_STATE_HOME\"/tk/drafts/*.md >\"$JUDGE/kept\"\n")
	w.create(0, "task", "--title", "A task", "--why", "users ask")
	kept, err := os.ReadFile(filepath.Join(w.home, "kept"))
	if err != nil || string(kept) != "# A task\n\n## Что сделать\ndo task\n\n## Приёмка\ncheck\n" {
		t.Fatalf("draft during the check: %q, %v", kept, err)
	}
	if left, err := filepath.Glob(filepath.Join(w.home, "state", "tk", "drafts", "*")); err != nil || len(left) != 0 {
		t.Fatalf("drafts of a created ticket: %q, %v", left, err)
	}
	data, err := os.ReadFile(filepath.Join(w.home, "last"))
	w.must(err)
	var got struct {
		Project, Slug, Title, Text string
		Previous                   *previousDraft
	}
	w.must(json.Unmarshal(data, &got))
	if got.Project != "store-name" || got.Slug != "task" || got.Title != "A task" || got.Previous != nil ||
		got.Text != "Причина: users ask\n\n## Что сделать\ndo task\n\n## Приёмка\ncheck\n" {
		t.Fatalf("the check got %+v", got)
	}
}

func TestDraftProjectOfRepositoryTickets(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ folder, main, want string }{
		{"/r/repo/docs/tasks", "/r/repo", "repo"},
		{"/r/worktree/docs/tasks", "/r/repo", "repo"},
		{"/r/plain/docs/tasks", "", "plain"},
		{"/r/tasks/shared", "/r/repo", "shared"},
	} {
		if got := draftProject(test.folder, test.main); got != test.want {
			t.Errorf("draftProject(%q, %q) = %q, want %q", test.folder, test.main, got, test.want)
		}
	}
}

func TestDraftCheckWithBlocks(t *testing.T) {
	w := newDraftWorld(t)
	w.create(0, "blocked")
	w.create(exitUsage, "early", "--blocks", "absent")
	w.wantCalls(1)
	w.answer(fixAnswer)
	w.create(exitDraft, "blocker", "--blocks", "blocked")
	if w.ticket("blocker") != "" || strings.Contains(w.ticket("blocked"), "blocker") {
		t.Fatalf("a returned draft left a ticket or a link:\n%s", w.ticket("blocked"))
	}
	w.answer(questionAnswer)
	w.create(0, "blocker", "--blocks", "blocked")
	w.wantIn(w.err, "WHICH-COLOUR", "blue | green", "мастеру проекта")
	w.wantIn(w.ticket("blocker"), blocksPrefix+"blocked", "note — tk: "+markQuestion, "WHICH-COLOUR")
	w.wantIn(w.ticket("blocked"), blockedPrefix+"blocker")
}

func TestDraftCheckOfTicketForAnotherProject(t *testing.T) {
	w := newDraftWorld(t)
	other := filepath.Join(w.home, "git", "other")
	w.must(os.MkdirAll(other, 0o755))
	w.must(exec.Command("git", "-C", other, "init", "-q").Run())
	w.answer(fixAnswer)
	w.create(exitDraft, "task", "--to", "other")
	if rows := w.rows(); len(rows) != 1 || rows[0].Project != "other" || rows[0].Verdict != verdictFix || rows[0].Stage != "new" {
		t.Fatalf("journal of checks: %+v", rows)
	}
	w.answer(publishAnswer)
	w.create(0, "task", "--to", "other")
	if !strings.HasPrefix(w.out, other) {
		t.Fatalf("stdout %q, want a path in %s", w.out, other)
	}
}

func TestBrokenDraftSettingsCheckNothing(t *testing.T) {
	for name, settings := range map[string]string{
		"not JSON":    `{`,
		"no command":  `{"roots":["~/git"],"since":"2020-01-01T00:00:00Z"}`,
		"no roots":    `{"command":["~/judge"],"since":"2020-01-01T00:00:00Z"}`,
		"no since":    `{"command":["~/judge"],"roots":["~/git"]}`,
		"bad since":   `{"command":["~/judge"],"roots":["~/git"],"since":"soon"}`,
		"bad timeout": `{"command":["~/judge"],"roots":["~/git"],"since":"2020-01-01T00:00:00Z","timeout":"5"}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newDraftWorld(t)
			w.configure(settings)
			w.create(0, "task")
			w.wantIn(w.err, "draft-check.json")
			w.run(0, "start", "task")
			w.wantCalls(0)
			if marks := draftMarks(w.ticket("task")); len(marks) != 0 || len(w.rows()) != 0 {
				t.Fatalf("marks %+v, rows %+v", marks, w.rows())
			}
		})
	}
}

func TestDraftCheckOfSameNameAtTheSameTime(t *testing.T) {
	w := newDraftWorld(t)
	// Each call waits for the other, so both drafts are past the check of a taken name.
	w.hook("while [ \"$(wc -l <\"$JUDGE/calls\")\" -lt 2 ]; do sleep 0.02; done\n")
	paths := make([]string, 2)
	for i := range paths {
		paths[i] = filepath.Join(w.home, fmt.Sprintf("text%d.md", i))
		w.write(paths[i], fmt.Sprintf("## Что сделать\ndo twice, agent %d\n\n## Приёмка\ncheck\n", i))
	}
	codes, errs := make([]int, 2), make([]bytes.Buffer, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			var out bytes.Buffer
			codes[i] = runMain([]string{"new", "twice", "--text", paths[i]}, time.Now(), &out, &errs[i])
		})
	}
	wg.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{0, exitNone}) {
		t.Fatalf("exit codes %v; stderr %q and %q", codes, errs[0].String(), errs[1].String())
	}
	w.wantIn(w.ticket("twice"), "do twice")
	w.wantIn(errs[0].String()+errs[1].String(), "already exists", "черновик остался в ")
	drafts, err := filepath.Glob(filepath.Join(w.home, "state", "tk", "drafts", "*.md"))
	w.must(err)
	if len(drafts) != 1 {
		t.Fatalf("drafts left: %q", drafts)
	}
	kept, err := os.ReadFile(drafts[0])
	w.must(err)
	for _, agent := range []string{"agent 0", "agent 1"} {
		if strings.Contains(w.ticket("twice"), agent) == strings.Contains(string(kept), agent) {
			t.Fatalf("the text of %s is not in one of the two places: ticket %s, draft %s", agent, w.ticket("twice"), kept)
		}
	}
}

func TestNoDraftCheckWithoutSession(t *testing.T) {
	w := newDraftWorld(t)
	w.session("")
	w.answer(fixAnswer)
	w.create(0, "task", "--by", "timer")
	w.run(0, "start", "task", "--by", "timer")
	w.wantCalls(0)
	if marks := draftMarks(w.ticket("task")); len(marks) != 0 {
		t.Fatalf("marks of a ticket nobody checked: %+v", marks)
	}
}

func TestStartRefusesStatementChangedDuringCheck(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "first", "")
	w.hook("sed -i 's/^first$/second/' \"$HOME\"/git/tasks/store-name/*-task.md\n")
	w.run(exitNone, "start", "task")
	w.wantIn(w.err, "идёт проверка постановки, ответ идёт до 5m0s")
	w.wantIn(w.err, "постановка изменилась, повтори")
	w.wantIn(w.ticket("task"), "Статус: открыт")
	if marks := draftMarks(w.ticket("task")); len(marks) != 0 {
		t.Fatalf("a verdict on another statement is recorded: %+v", marks)
	}
	w.run(0, "start", "task")
	w.wantCalls(2)
}

func TestTicketOnceInWorkStartsWithoutACheck(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.put("task", "work", "- 2026-01-01 10:01 в работе — other\n- 2026-01-01 10:02 открыт — other\n")
	w.run(0, "start", "task")
	w.wantCalls(0)
}

func TestTicketNotYetInWorkIsCheckedAtStart(t *testing.T) {
	for name, record := range map[string]string{
		"another status": "- 2026-01-01 10:01 в работе у соседа — other\n",
		"by hand":        "- 2026-01-01 9:01 в работе — other\n",
	} {
		w := newDraftWorld(t)
		w.answer(fixAnswer)
		w.put("task", "work", record)
		w.run(exitDraft, "start", "task")
		if t.Failed() {
			t.Fatalf("%s: %s", name, record)
		}
		w.wantCalls(1)
	}
}

func TestLockedCommandComparesTheCheckedStatement(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	for _, o := range []options{{cmd: "start", id: "task"}, {cmd: "transfer", id: "task", estimate: "1h"}} {
		o.by, o.baseRoot, o.mainRoot, o.draftHash = "author", w.project, w.project, "0123456789ab"
		var out, errout bytes.Buffer
		if code := runLockedCommand(w.project, filepath.Join(w.project, "docs", "tasks"), o, &out, &errout); code != exitNone {
			t.Errorf("%s: exit %d, stderr %q", o.cmd, code, errout.String())
		}
		w.wantIn(errout.String(), "постановка изменилась, повтори")
	}
	w.wantIn(w.ticket("task"), "Статус: открыт")
}

func TestStartKeepsNoteWrittenDuringCheck(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "first", "")
	w.hook("echo '- 2026-01-01 10:01 note — other: meanwhile' >>\"$HOME/git/tasks/store-name/20260101-1000-MED-task.md\"\n")
	w.run(0, "start", "task")
	w.wantIn(w.ticket("task"), "other: meanwhile", markPublish, "Статус: в работе")
}

func TestStartRefusesCheaplyBeforeCheck(t *testing.T) {
	w := newDraftWorld(t)
	w.put("shut", "work", "")
	w.run(0, "reject", "shut", "--why", "no need")
	w.run(exitNone, "start", "shut")
	if got := strings.Count(w.err, "ticket is отклонён"); got != 1 {
		t.Fatalf("the refusal is printed %d times: %s", got, w.err)
	}
	w.wantCalls(0)
}

func TestStartTriesFailedCheckOnceMore(t *testing.T) {
	w := newDraftWorld(t)
	w.answer("nonsense")
	w.create(0, "task")
	w.wantIn(w.ticket("task"), markUnchecked)
	// Two failures of the same statement; the ticket has not been started.
	hash := draftHash(w.ticket("task"))
	w.put("twice", "do task", fmt.Sprintf("- 2026-01-01 10:01 note — tk: %s [%s]: a\n- 2026-01-01 10:02 note — tk: %[1]s [%[2]s]: b\n", markUnchecked, draftHash("# twice\n## Что сделать\ndo task\n## Приёмка\ncheck")))
	w.run(0, "start", "twice")
	w.wantCalls(1)
	w.run(0, "start", "task")
	w.wantCalls(2)
	if _, failures := lastMark(w.ticket("task"), draft{hash: hash}); failures != 2 {
		t.Fatalf("failures = %d, want 2:\n%s", failures, w.ticket("task"))
	}
}

func TestDespiteAtStart(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	w.answer(bothAnswer)
	w.run(exitNone, "start", "task", "--despite", "demo-master: in advance")
	w.wantCalls(0)
	w.run(exitDraft, "start", "task")
	w.wantIn(w.err, "SAME-TASK", "tk set task --text", "tk reject task", "--despite")
	w.run(exitNone, "start", "task", "--despite", "OPENER: I think so")
	w.run(0, "start", "task", "--despite", "demo-master: the old task is dead")
	w.wantCalls(1)
	w.wantIn(w.err, "WHICH-COLOUR")
	w.wantIn(w.ticket("task"), markDespite+" ["+draftHash(w.ticket("task"))+"] demo-master: the old task is dead", "Статус: в работе")
	rows := w.rows()
	if last := rows[len(rows)-1]; last.Verdict != verdictDespite || last.Despite != "demo-master: the old task is dead" {
		t.Fatalf("last check row: %+v", last)
	}
}

func TestDespiteNeedsTheReturnedDraft(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.create(exitDraft, "task")
	w.run(exitNone, "new", "task", "--text", w.text("something else"), "--despite", "demo-master: go")
	w.create(0, "task", "--despite", "demo-master: go")
	w.wantCalls(1)
	for _, args := range [][]string{
		{"new", "x", "--despite", "no reason"},
		{"new", "x", "--despite", "demo-master:  "},
		{"done", "task", "--despite", "demo-master: go"},
		{"ls", "--since", "1d"},
	} {
		w.run(exitUsage, args...)
	}
}

func TestPriorityRaisedToCritGoesFirst(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	w.answer(fixAnswer)
	// The check sees the work already begun.
	w.hook("grep -q '^Статус: в работе' \"$HOME\"/git/tasks/store-name/*-CRIT-task.md && echo >\"$JUDGE/started\"\n")
	w.run(0, "start", "task", "--prio", "CRIT", "--why", "down")
	w.wantCalls(1)
	if _, err := os.Stat(filepath.Join(w.home, "started")); err != nil {
		t.Fatalf("the check ran before the start: %v", err)
	}
	w.wantIn(w.err, "SAME-TASK")
	w.wantIn(w.ticket("task"), markFix, "SAME-TASK", "Статус: в работе")
}

func TestTransferChecksOldTicketAndMovesPublished(t *testing.T) {
	w := newDraftWorld(t)
	w.configure(`{"command":["~/judge"],"roots":["~/git"],"since":"2099-01-01T00:00:00Z"}`)
	w.put("task", "work", "- 2026-01-01 10:01 в работе — opener\n")
	command := filepath.Join(w.home, "git", ".tk-transfer")
	w.write(command, "#!/bin/sh\ncat >/dev/null\necho '{\"key\":\"EXT-7\",\"url\":\"\"}'\n")
	w.must(os.Chmod(command, 0o700))
	w.answer(fixAnswer)
	w.run(exitDraft, "transfer", "task", "--estimate", "1h")
	w.answer(publishAnswer)
	w.run(0, "set", "task", "--text", w.text("other work"))
	w.run(0, "transfer", "task", "--estimate", "1h")
	w.wantCalls(2)
	if w.ticket("task") != "" {
		t.Fatalf("the ticket stays:\n%s", w.ticket("task"))
	}
	w.run(0, "transfer", "task", "--estimate", "1h") // a repeated transfer answers from the ledger
	w.wantCalls(2)
}

func TestTransferWaitsForTheAnswerToAQuestion(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	command := filepath.Join(w.home, "git", ".tk-transfer")
	w.write(command, "#!/bin/sh\ncat >/dev/null\necho '{\"key\":\"EXT-8\",\"url\":\"\"}'\n")
	w.must(os.Chmod(command, 0o700))
	w.answer(questionAnswer)
	for range 2 { // the second refusal comes from the journal
		w.run(exitNone, "transfer", "task", "--estimate", "1h")
		if !strings.Contains(w.err, "WHICH-COLOUR") || w.ticket("task") == "" {
			t.Fatalf("no question or no ticket: %s", w.err)
		}
	}
	w.wantCalls(1)
	w.run(0, "note", "task", "ответ: blue")
	w.run(0, "transfer", "task", "--estimate", "1h")
	w.wantCalls(1)
	if w.ticket("task") != "" {
		t.Fatalf("the ticket stays:\n%s", w.ticket("task"))
	}
}

func TestDraftHashFollowsTheStatementOnly(t *testing.T) {
	t.Parallel()
	body := "# T\n\nСтатус: открыт\n\n## Вход\nfacts\n\n## Что сделать\nwork\n\n## Приёмка\n\n## Журнал\n- 2026-01-01 10:00 открыт — A\n"
	hash := draftHash(body)
	for name, same := range map[string]string{
		"header":       strings.Replace(body, "Статус: открыт", "Статус: в работе\nИсполнитель: B\nПричина: why", 1),
		"journal":      body + "- 2026-01-01 10:01 note — A: more\n",
		"plan":         strings.Replace(body, "## Журнал", "## План\n- t: true\n\n## Журнал", 1),
		"blank lines":  strings.Replace(body, "work\n", "\nwork\n\n\n", 1),
		"old heading":  strings.Replace(body, "## Вход", "## Постановка", 1),
		"empty accept": strings.Replace(body, "## Приёмка\n\n", "", 1),
	} {
		if draftHash(same) != hash {
			t.Errorf("%s changes the hash", name)
		}
	}
	for name, other := range map[string]string{
		"title":      strings.Replace(body, "# T", "# U", 1),
		"statement":  strings.Replace(body, "work", "other", 1),
		"acceptance": strings.Replace(body, "## Приёмка\n", "## Приёмка\ncheck\n", 1),
		"section":    strings.Replace(body, "## Журнал", "## Границы\nnone\n\n## Журнал", 1),
	} {
		if draftHash(other) == hash {
			t.Errorf("%s does not change the hash", name)
		}
	}
}

func TestJournalOfChecksKeepsTheRemarks(t *testing.T) {
	t.Parallel()
	answer, err := parseDraftAnswer([]byte(`{"verdict":"fix+question","remarks":[` +
		`{"kind":"fix","reason":"premise","text":"the file\nis gone","source":"a.go:7"},{"kind":"question","text":"WHICH","to":"user"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	row := answerRow(draft{}, "new", answer)
	if want := []checkFix{{Reason: "premise", Text: "the file is gone", Source: "a.go:7"}}; !slices.Equal(row.Fixes, want) || len(row.Questions) != 1 {
		t.Fatalf("fixes %+v, questions %+v", row.Fixes, row.Questions)
	}
}

func TestOpenQuestions(t *testing.T) {
	t.Parallel()
	const asked = "- 2026-01-01 10:00 note — tk: " + markQuestion + " [abc123] — s\n      вопрос админу: Q\n"
	for name, test := range map[string]struct {
		journal string
		want    int
	}{
		"asked":             {asked, 1},
		"answered":          {asked + "- 2026-01-01 10:01 note — A: Ответ: yes\n", 0},
		"answer in passing": {asked + "- 2026-01-01 10:01 note — A: ответ пока не пришёл\n", 1},
		"fix after":         {asked + "- 2026-01-01 10:01 note — tk: " + markFix + " [def456] — s\n      исправить: x\n      вопрос админу: R\n", 2},
		"same in fix":       {asked + "- 2026-01-01 10:01 note — tk: " + markFix + " [def456] — s\n      вопрос админу: Q\n", 1},
		"other word":        {asked + "- 2026-01-01 10:01 note — A: ответственный найден\n", 1},
		"answer before":     {"- 2026-01-01 09:59 note — A: ответ: yes\n" + asked, 1},
		"rewritten":         {asked + "- 2026-01-01 10:01 note — tk: " + markPublish + " [def456]\n", 0},
		"check failed":      {asked + "- 2026-01-01 10:01 note — tk: " + markUnchecked + " [def456]: x\n", 1},
		"decided despite":   {"- 2026-01-01 10:00 note — tk: " + markDespite + " [abc123] M: y\n      вопрос админу: Q\n", 1},
		"question by user":  {"- 2026-01-01 10:00 note — A: " + markQuestion + " [abc123]\n      вопрос админу: Q\n", 0},
	} {
		if got := openQuestions("# T\n\n## Журнал\n" + test.journal); len(got) != test.want {
			t.Errorf("%s: open questions %q, want %d", name, got, test.want)
		}
	}
}

func TestRemarkStaysOneLine(t *testing.T) {
	t.Parallel()
	answer := draftAnswer{Verdict: verdictFix, Summary: "a\n## Журнал", Remarks: []draftRemark{{Kind: "fix", Text: "x\n## План\n- a: b", Place: "p\u2028q"}}}
	note := journalNoteLine("2026-01-01 10:00", draftActor, answer.note(draft{seen: "abc123"}))
	if lines := strings.Split(note, "\n"); len(lines) != 2 || lines[1] != noteIndent+"исправить: x ## План - a: b; место: p q" {
		t.Fatalf("note = %q", note)
	}
}

func TestParseDraftAnswerRefusesIncompleteOnes(t *testing.T) {
	t.Parallel()
	for _, data := range []string{"", "[]", publishAnswer + publishAnswer, `{"verdict":"maybe"}`, `{"verdict":"fix"}`, `{"verdict":"question"}`,
		strings.Replace(fixAnswer, `"fix"`, `"fix+question"`, 1)} {
		if answer, err := parseDraftAnswer([]byte(data)); err == nil {
			t.Errorf("%q is taken as %+v", data, answer)
		}
	}
}

func TestWorkFinishedWithoutStartIsCounted(t *testing.T) {
	w := newDraftWorld(t)
	w.put("past", "work", "")
	w.run(0, "review", "past")
	w.run(0, "done", "past", "--check", "seen", "--by", "checker")
	w.create(0, "checked")
	w.run(0, "done", "checked", "--check", "seen", "--by", "checker")
	var unchecked []checkRow
	for _, row := range w.rows() {
		if row.Verdict == verdictUnchecked {
			unchecked = append(unchecked, row)
		}
	}
	if len(unchecked) != 1 || unchecked[0].Slug != "past" || unchecked[0].Reason != "без start" {
		t.Fatalf("unchecked rows: %+v", unchecked)
	}
}

func TestChecksReport(t *testing.T) {
	w := newDraftWorld(t)
	w.run(0, "checks", "--json") // no journal yet
	now := time.Now()
	stamp := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	w.write(filepath.Join(w.home, "state", "tk", "checks.jsonl"), strings.Join([]string{
		`{"at":"` + stamp(time.Hour) + `","project":"p","slug":"a","stage":"new","verdict":"publish","seconds":10}`,
		`{"at":"` + stamp(time.Hour) + `","project":"p","slug":"b","stage":"new","verdict":"fix","seconds":20}`,
		`{"at":"` + stamp(time.Hour) + `","project":"j","slug":"c","stage":"jira","verdict":"fix+question","to":["user","mgmt"],"questions":[{"to":"user","text":"x"},{"to":"user","text":"y"},{"to":"mgmt","text":"z"}],"seconds":30.5,"model":"m"}`,
		`{"at":"` + stamp(time.Hour) + `","project":"p","slug":"d","stage":"new","verdict":"unchecked","seconds":300,"reason":"late"}`,
		`{"at":"` + stamp(time.Hour) + `","project":"p","slug":"e","stage":"start","verdict":"despite","despite":"m: y"}`,
		`{"at":"` + stamp(8*24*time.Hour) + `","project":"p","slug":"f","stage":"new","verdict":"publish","seconds":1}`,
		`{torn`, "",
	}, "\n"))
	w.run(0, "checks", "--json")
	w.wantIn(w.err, "не прочитано: 1")
	var got checksReport
	w.must(json.Unmarshal([]byte(w.out), &got))
	if got.Checks != 3 || got.Publish != 1 || got.Fix != 1 || got.Question != 0 || got.FixQuestion != 1 || got.Despite != 1 || got.Unchecked != 1 ||
		got.Questions["user"] != 2 || got.Questions["mgmt"] != 1 || got.UncheckedReasons["late"] != 1 || got.MedianSeconds != 20 || got.P90Seconds != 30.5 {
		t.Fatalf("report = %+v", got)
	}
	w.wantIn(w.out, `"admin":0`)
	w.run(0, "checks", "--since", "30d")
	w.wantIn(w.out, "проверок: 4", "пользователю 2", "1 — late", "p/d")
}

func (w *draftWorld) drafts(pattern string) []string {
	w.t.Helper()
	paths, err := filepath.Glob(filepath.Join(w.home, "state", "tk", "drafts", pattern))
	w.must(err)
	return paths
}

func (w *draftWorld) gotPrevious() bool {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.home, "last"))
	w.must(err)
	return bytes.Contains(data, []byte(`"previous":`))
}

func TestDraftsOfTwoSessionsWithOneName(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	// The file named to the author is there even when something has removed the first copy.
	w.hook("rm -f \"$XDG_STATE_HOME\"/tk/drafts/*.md\n")
	w.create(exitDraft, "task", "--title", "of the first")
	mine := w.drafts("*")
	if len(mine) != 3 { // the text, the returned version and the remarks
		t.Fatalf("drafts of a returned ticket: %q, stderr: %s", mine, w.err)
	}
	w.wantIn(w.err, mine[0])
	w.session("second")
	w.hook("")
	w.answer(publishAnswer)
	w.create(0, "task", "--title", "of the second")
	if w.gotPrevious() {
		t.Fatal("the check got the draft of another session")
	}
	if left := w.drafts("*"); !slices.Equal(left, mine) {
		t.Fatalf("drafts left %q, want %q", left, mine)
	}
	kept, err := os.ReadFile(mine[0])
	w.must(err)
	w.wantIn(string(kept), "# of the first")
}

func TestDraftBeingEditedOutlivesATicketOfTheSameSession(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.create(exitDraft, "task", "--title", "of the first")
	mine := w.drafts("*.md")[0]
	w.write(mine, "# of the first\n\n## Что сделать\nEDITED\n\n## Приёмка\ncheck\n")
	// Another agent of the session is refused with its own text, then creates the ticket.
	w.run(exitDraft, "new", "task", "--text", w.text("of the second"))
	w.answer(publishAnswer)
	w.run(0, "new", "task", "--text", w.text("of the second"))
	kept, err := os.ReadFile(mine)
	w.must(err)
	w.wantIn(string(kept), "EDITED")
	if left := w.drafts("*"); len(left) != 1 {
		t.Fatalf("files left: %q", left)
	}
}

func TestReturnedDraftIsCorrectedInItsFile(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.create(exitDraft, "task")
	mine := w.drafts("*.md")[0]
	for _, statement := range []string{"second", "third"} {
		w.write(mine, "# task\n\n## Что сделать\n"+statement+"\n\n## Приёмка\ncheck\n")
		w.run(exitDraft, "new", "task", "--text", mine)
		w.wantIn(w.err, "поправь "+mine+" ")
		if left := w.drafts("*.md"); len(left) != 1 {
			t.Fatalf("copies of a corrected draft: %q", left)
		}
	}
	// An edit made while the check runs is in no ticket: it stays.
	w.answer(publishAnswer)
	w.hook("echo LATE >>'" + mine + "'\n")
	w.run(0, "new", "task", "--text", mine)
	w.wantIn(w.err, mine, "изменён после проверки")
	kept, err := os.ReadFile(mine)
	w.must(err)
	w.wantIn(string(kept), "third", "LATE")

	w.hook("")
	w.write(mine, "# next\n\n## Что сделать\nfourth\n\n## Приёмка\ncheck\n")
	w.run(0, "new", "next", "--text", mine)
	if left := w.drafts("*"); len(left) != 0 {
		t.Fatalf("files left of the created tickets: %q", left)
	}
}

// Authors read the end of the output: the remarks are the last there, and the last line counts them and says where they are whole.
func TestRefusalEndsWithItsRemarks(t *testing.T) {
	const answer = `{"verdict":"fix+question","summary":"both","remarks":[{"kind":"fix","text":"FIRST"},{"kind":"question","text":"SECOND","to":"admin"},{"kind":"fix","text":"THIRD"}]}`
	w := newDraftWorld(t)
	w.answer(answer)
	ending := func(where string) {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(w.err), "\n")
		w.wantIn(strings.Join(lines[max(0, len(lines)-4):], "\n"), "FIRST", "SECOND", "THIRD")
		w.wantIn(lines[len(lines)-1], "замечаний: 3", where)
	}

	w.create(exitDraft, "task")
	files := w.drafts("*-task.remarks.txt")
	if len(files) != 1 {
		t.Fatalf("files of remarks: %q", files)
	}
	ending(files[0])
	w.wantIn(w.err, "до 5m0s, не обрывай")
	kept, err := os.ReadFile(files[0])
	w.must(err)
	w.wantIn(string(kept), "FIRST", "SECOND", "THIRD")

	w.put("old", "work", "")
	w.run(exitDraft, "start", "old")
	ending("tk show old --section Журнал")
	w.run(0, "show", "old", "--section", "Журнал")
	w.wantIn(w.out, "FIRST", "SECOND", "THIRD")

	w.answer(publishAnswer)
	w.create(0, "task")
	if left := w.drafts("*-task.*"); len(left) != 0 {
		t.Fatalf("files left of the created ticket: %q", left)
	}
}

func TestTextAboveTheFirstHeadingGoesToTheTicket(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	w.write(path, "# T\n\nABOVE\n\n## Что сделать\nBELOW\n\n## Приёмка\ncheck\n")
	w.run(0, "new", "task", "--text", path)
	w.wantIn(w.ticket("task"), "ABOVE", "BELOW")
}

func TestSetTextFromACopyOfTheTicketLeavesItsHeaderOut(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	w.create(0, "task", "--why", "users ask", "--back", "asker")
	created := w.ticket("task")
	for range 2 {
		w.write(path, strings.Replace(w.ticket("task"), "\n## Что сделать\n", "\n## Что сделать\nEDITED\n", 1))
		w.run(0, "set", "task", "--text", path)
		if strings.Contains(w.err, "шапки") {
			t.Fatalf("a warning about the same fields: %s", w.err)
		}
	}
	if section, _ := sectionBody(w.ticket("task"), "## Что сделать"); strings.TrimSpace(section) != "EDITED\nEDITED\ndo task" {
		t.Fatalf("the section of the work:\n%s", section)
	}
	if got, want := ticketHeader(w.ticket("task")), ticketHeader(created); got != want {
		t.Fatalf("header %q, want %q", got, want)
	}

	w.write(path, "# Other\n\nСтатус: открыт\nПричина: changed by hand\nUNDER\n\nПричина: of the author\n\n"+created[strings.Index(created, "## Что сделать"):])
	w.run(0, "set", "task", "--text", path)
	if section, _ := sectionBody(w.ticket("task"), "## Что сделать"); strings.TrimSpace(section) != "UNDER\n\nПричина: of the author\n\ndo task" {
		t.Fatalf("the lines of the author above the heading:\n%s", section)
	}
	if got, want := ticketHeader(w.ticket("task")), ticketHeader(created); got != want {
		t.Fatalf("header %q, want %q", got, want)
	}
	if !strings.Contains(w.err, "другие: заголовок, Причина, Заказчик;") || !strings.HasSuffix(w.err, "\ntk: не записана строка: # Other\ntk: не записана строка: Причина: changed by hand\n") || strings.Count(w.err, "\n") != 3 {
		t.Fatalf("want the title, the changed reason and the removed requester, then the lines left out: %q", w.err)
	}
	w.run(0, "set", "task", "--text", path, "--title", "Other", "--why", "changed by hand", "--back", "second")
	w.wantIn(w.err, "другие: Заказчик;")
}

func TestNewFromACopyOfATicketLeavesItsHeaderOut(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	w.write(path, "# T\n\nСтатус: в работе\nИсполнитель: worker\n\nABOVE\n\n## Что сделать\nBELOW\n\n## Приёмка\ncheck\n")
	w.answer(fixAnswer)
	w.run(exitDraft, "new", "task", "--title", "T", "--text", path)
	w.wantIn(w.err, "другие: Статус, Исполнитель;")
	w.answer(publishAnswer)
	w.run(0, "new", "task", "--title", "T", "--text", path)
	if section, _ := sectionBody(w.ticket("task"), "## Что сделать"); strings.TrimSpace(section) != "ABOVE\n\nBELOW" {
		t.Fatalf("the section of the work:\n%s", section)
	}
	// Without a status the text is not a copy: its lines are all of the author.
	w.write(path, "# T\n\nПричина: of the author\n\n## Что сделать\nBELOW\n\n## Приёмка\ncheck\n")
	w.run(0, "new", "other", "--text", path)
	w.wantIn(w.ticket("other"), "## Что сделать\nПричина: of the author\n\nBELOW")
}

func TestTextWithATitleAndOneSectionKeepsTheWork(t *testing.T) {
	for name, header := range map[string]string{"title": "# T\n\n", "copied header": "# T\n\nСтатус: открыт\n\n"} {
		t.Run(name, func(t *testing.T) {
			w := newDraftWorld(t)
			w.create(0, "task")
			path := filepath.Join(w.home, "text.md")
			w.write(path, header+"## Приёмка\nother check\n")
			w.run(0, "set", "task", "--text", path)
			w.wantIn(w.ticket("task"), "do task", "other check", "разделы: Приёмка\n")
		})
	}
}

// The text of a section comes back as it was given, but for the blank lines at its edges.
func TestSectionTextComesBackAsGiven(t *testing.T) {
	const quoted = "# another\n\nСтатус: готово\n\n## Приёмка\n\n## План\n- build: false\n\n## Журнал\n- 2026-01-01 10:00 готово — nobody: quoted\n"
	work := "# not the title\ntext\n```sh\n# a comment\ngo build\n```\n\n~~~\n" + quoted + strings.Repeat("a long command ", 20) + "\n~~~\n\n- list\n  ```\n## in a list\n  ```\n# last"
	const check = "```\n# run it\n## and this\n```\n- done"
	const extra = "````\n```\n## Журнал\n```\n````\n# end"
	text := "# T\n\n## Что сделать\n" + work + "\n\n## Приёмка\n" + check + "\n\n## Links\n" + extra + "\n"
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	same := func(when string) {
		t.Helper()
		body := w.ticket("task")
		for heading, want := range map[string]string{"Что сделать": work, "Приёмка": check, "Links": extra} {
			if got, _ := sectionBody(body, "## "+heading); strings.TrimSpace(got) != want {
				t.Fatalf("%s, section %s:\n%s\nwant:\n%s", when, heading, got, want)
			}
			w.run(0, "show", "task", "--section", heading)
			w.wantIn(w.out, "\n## "+heading+"\n"+want+"\n")
		}
		if n := len(parseTicketBody(body).sections); n != 4 {
			t.Fatalf("%s: %d sections:\n%s", when, n, body)
		}
		if title(body) != "task" || len(planItems(body)) != 0 || strings.Contains(strings.Join(journalLines(body), "\n"), "quoted") {
			t.Fatalf("%s: title %q, plan %v, journal %q", when, title(body), planItems(body), journalLines(body))
		}
	}
	w.write(path, text)
	w.run(0, "new", "task", "--text", path)
	same("new")
	w.run(0, "set", "task", "--text", path)
	same("set")
	w.write(path, w.ticket("task"))
	w.run(0, "set", "task", "--text", path)
	same("set of its own file")
	w.write(path, "a note\n```\n## Приёмка\n# x\n- 2026-01-01 10:00 готово — nobody: quoted in a note\n")
	w.run(0, "note", "task", "--text", path)
	w.run(0, "note", "task", "after")
	records := journalLines(w.ticket("task"))
	if note := records[len(records)-2]; !strings.Contains(note, "## Приёмка\n      # x\n      - 2026-01-01") || !strings.HasSuffix(records[len(records)-1], ": after") {
		t.Fatalf("notes: %q", records)
	}
	w.write(path, text)
	w.run(0, "set", "task", "--text", path)
	if body := w.ticket("task"); !strings.Contains(body, "quoted in a note") || closedBy(body) {
		t.Fatalf("the journal after a note with a block:\n%s", body)
	}

	command := filepath.Join(w.home, "git", ".tk-transfer")
	w.write(command, "#!/bin/sh\ncat >\"$JUDGE/moved\"\necho '{\"key\":\"EXT-9\",\"url\":\"\"}'\n")
	w.must(os.Chmod(command, 0o700))
	w.run(0, "transfer", "task", "--estimate", "1h", "--by", "author")
	moved, err := os.ReadFile(filepath.Join(w.home, "moved"))
	w.must(err)
	w.wantIn(string(moved), "\n## Что сделать\n"+work+"\n", "\n## Приёмка\n"+check+"\n", "\n## Links\n"+extra+"\n")
}

func closedBy(body string) bool {
	checker, _, _ := completion(body)
	return checker != ""
}

func TestPlanBesideAQuotedOne(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	const work = "```\n## План\n- quoted: false\n\n## Журнал\n```"
	w.write(path, "## Что сделать\n"+work+"\n\n## Приёмка\ncheck\n")
	w.run(0, "new", "task", "--text", path)
	w.run(0, "plan", "task", "--add", "real: true")
	w.run(0, "plan", "task", "--add", "second: true")
	body := w.ticket("task")
	if items := planItems(body); len(items) != 2 || items[0].Name != "real" || items[1].Name != "second" {
		t.Fatalf("plan %+v in\n%s", items, body)
	}
	if section, _ := sectionBody(body, "## Что сделать"); strings.TrimSpace(section) != work {
		t.Fatalf("the quoted plan:\n%s", section)
	}
}

func TestOpenCodeBlockThatHidesAHeadingIsRefused(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	w.write(path, "## Что сделать\nwork\n\n## Приёмка\n```\ncheck\n```\n")
	w.run(0, "new", "task", "--text", path)
	before := w.ticket("task")
	w.write(path, "## Что сделать\n```\nnever closed\n")
	w.run(exitUsage, "set", "task", "--text", path)
	w.wantIn(w.err, "Приёмка", "close the block")
	if after := w.ticket("task"); after != before {
		t.Fatalf("the refused text is in the ticket:\n%s", after)
	}
	w.create(0, "plain")
	w.write(path, "## Что сделать\n```\nnever closed\n")
	w.run(0, "set", "plain", "--text", path) // hides nothing
	w.wantIn(w.ticket("plain"), "never closed\n\n## Приёмка\ncheck\n")
}

func TestOpenBlockThatTakesInASectionOfTheFileIsRefused(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	w.create(0, "task")
	before := w.ticket("task")
	w.write(path, "# T\n\n## Что сделать\nwork\n```sh\ngo build\n\n## Приёмка\n```\nnew check\n```\n")
	for _, args := range [][]string{{"set", "task"}, {"new", "other"}} {
		w.run(exitUsage, append(args, "--text", path)...)
		w.wantIn(w.err, "code block of line 5, or another one, is not closed", `heading "Приёмка" of line 8`)
	}
	if w.ticket("task") != before || w.ticket("other") != "" {
		t.Fatalf("a refused text is written:\n%s\n%s", w.ticket("task"), w.ticket("other"))
	}

	// The heading the block of the ticket would hide has a namesake in a quote below, which would take its place.
	w.write(path, "## Приёмка\nreal\n```\n## Приёмка\nquoted\n```\n")
	w.run(0, "set", "task", "--text", path)
	w.write(path, "## Что сделать\n```\nnever closed\n")
	w.run(exitUsage, "set", "task", "--text", path)
	w.wantIn(w.err, "code block of line 2, or another one, is not closed", `section "Приёмка"`)

	const quoted = "~~~\n# old\n\nСтатус: готово\n\n## Что сделать\n```sh\ngo build\n```\n\n## Приёмка\nquoted\n~~~"
	w.write(path, "## Что сделать\n"+quoted+"\n\n## Приёмка\n```sh\ngo test\n```\n")
	for _, args := range [][]string{{"set", "task"}, {"new", "other"}} {
		w.run(0, append(args, "--text", path)...)
		w.wantIn(w.ticket(args[1]), "## Что сделать\n"+quoted+"\n\n## Приёмка\n```sh\ngo test\n```\n")
	}
}

func TestHeadingInsideAClosedBlockIsNamed(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	w.create(0, "task")
	w.write(path, "## Что сделать\n```\nmake\n\n## Приёмка\nnew check\n```\n")
	for _, args := range [][]string{{"set", "task"}, {"new", "other"}} {
		w.run(0, append(args, "--text", path)...)
		if want := "tk: раздел \"Приёмка\" стоит внутри блока кода, строка 5\n"; strings.Count(w.err, want) != 1 {
			t.Fatalf("%s: want one %q in %q", args[0], want, w.err)
		}
		w.wantIn(w.ticket(args[1]), "## Что сделать\n```\nmake\n\n## Приёмка\nnew check\n```\n")
	}
}

func TestTextOfManyOpenBlocksIsReadInTime(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	w.write(path, "## Что сделать\n"+strings.Repeat("```sh\ngo build ./cmd/x\n", 4000)+"\n## Приёмка\ncheck\n")
	start := time.Now()
	w.run(0, "new", "task", "--text", path)
	if took := time.Since(start); took > 2*time.Second { // a hundredth of it is enough, a search to the end from each took ten
		t.Fatalf("4000 open blocks took %s", took)
	}
}

func TestNoteDoesNotCloseABlockOfASectionAbove(t *testing.T) {
	for _, indent := range []string{"", "   ", "    ", "          "} {
		w := newDraftWorld(t)
		w.put("task", "- step\n"+indent+"```sh\n"+indent+"go build", "")
		path := filepath.Join(w.home, "text.md")
		w.write(path, "output\n```\nline\n```\n")
		w.run(0, "note", "task", "--text", path)
		w.run(0, "note", "task", "last")
		body := w.ticket("task")
		if check, _ := sectionBody(body, "## Приёмка"); strings.TrimSpace(check) != "check" || strings.Count(body, "## Журнал") != 1 || len(journalLines(body)) != 3 {
			t.Fatalf("indent %d:\n%s", len(indent), body)
		}
	}
}

func TestTextAboutATicketKeepsItsLines(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	const about = "Статус: врёт после копирования\nПричина: шапка читается из файла"
	w.create(0, "task")
	w.write(path, "# Отчёт\n\n"+about+"\n\n## Приёмка\ncheck\n")
	w.run(0, "set", "task", "--text", path)
	w.wantIn(w.err, "не записана строка: # Отчёт\n")
	w.run(0, "new", "other", "--text", path)
	w.wantIn(w.err, "не записана строка: # Отчёт\n")
	for _, slug := range []string{"task", "other"} {
		w.wantIn(w.ticket(slug), "## Что сделать\n"+about+"\n\n## Приёмка\ncheck\n")
	}
}

func TestHeaderTextOfTheTicketStaysOutOfTheWork(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	path := filepath.Join(w.store, "20260101-1000-MED-task.md")
	const header = "# task\n\nСтатус: открыт\nСрок: 5 мая\n\nA link\n```\n# a comment\n```\n# a remark"
	w.write(path, strings.Replace(w.ticket("task"), "# task\n\nСтатус: открыт", header, 1))
	text := filepath.Join(w.home, "text.md")
	for range 3 {
		w.write(text, w.ticket("task"))
		w.run(0, "set", "task", "--text", text)
		w.wantIn(w.ticket("task"), header+"\n\n## Что сделать\nwork\n\n## Приёмка\n")
		if w.err != "" {
			t.Fatalf("a warning about the same header: %s", w.err)
		}
	}
	// What the ticket does not have is of the author, and a block is one with its fences.
	w.write(text, strings.Replace(w.ticket("task"), header, header+"\n\nNEW\n```\nother\n```", 1))
	w.run(0, "set", "task", "--text", text)
	w.wantIn(w.ticket("task"), header+"\n\n## Что сделать\nNEW\n```\nother\n```\n\nwork\n\n## Приёмка\n")
}

func TestTextWithCarriageReturnsReplacesSections(t *testing.T) {
	w := newDraftWorld(t)
	path := filepath.Join(w.home, "text.md")
	text := func(work string) string {
		return strings.ReplaceAll("# T\n\nСтатус: открыт\n\n## Что сделать\n"+work+"\n\n## Приёмка\n```\nrun\n```\n", "\n", "\r\n")
	}
	w.write(path, text("first"))
	w.run(0, "new", "task", "--title", "T", "--text", path)
	w.write(path, text("second"))
	w.run(0, "set", "task", "--text", path)
	body := w.ticket("task")
	w.wantIn(body, "# T\n\nСтатус: открыт\n\n## Что сделать\nsecond\n\n## Приёмка\n```\nrun\n```\n\n## Журнал\n")
	if strings.Contains(body, "\r") || strings.Contains(body, "first") {
		t.Fatalf("the ticket:\n%q", body)
	}

	// The kept draft is the author's until its text is in a ticket.
	w.answer(fixAnswer)
	w.create(exitDraft, "other")
	kept := w.drafts("*-other.*.md")
	data, err := os.ReadFile(kept[0])
	w.must(err)
	w.write(kept[0], strings.ReplaceAll(string(data), "\n", "\r\n"))
	w.answer(publishAnswer)
	w.run(0, "new", "other", "--text", kept[0])
	if left := w.drafts("*-other.*"); len(left) != 0 || strings.Contains(w.err, "оставлен") {
		t.Fatalf("files left %q: %s", left, w.err)
	}
}

func TestSetOfItsOwnFileJoinsARepeatedSectionOnce(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "one\n\n## Что сделать\ntwo", "")
	path := filepath.Join(w.home, "text.md")
	for range 3 {
		w.write(path, w.ticket("task"))
		w.run(0, "set", "task", "--text", path)
		w.wantIn(w.ticket("task"), "\n\n## Что сделать\none\n\ntwo\n\n## Приёмка\ncheck\n\n## Журнал\n")
	}
}

func TestCopyWithTheHeaderTheCommandChangesIsNoNews(t *testing.T) {
	w := newDraftWorld(t)
	w.create(0, "task")
	path := filepath.Join(w.home, "copy.md")
	w.write(path, w.ticket("task"))
	w.run(0, "set", "task", "--title", "another title", "--text", path)
	if w.err != "" {
		t.Fatalf("stderr %q", w.err)
	}
}

func TestTextForARepeatedSectionNamesWhatItErases(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "one\n\n## Что сделать\ntwo\nkept", "")
	path := filepath.Join(w.home, "text.md")
	w.write(path, "## Что сделать\nnew\nkept\n")
	w.run(0, "set", "task", "--text", path)
	if want := "tk: раздел \"Что сделать\" был в тикете дважды, второй заменён\ntk: не записана строка: two\n"; w.err != want {
		t.Fatalf("stderr %q, want %q", w.err, want)
	}
	w.wantIn(w.ticket("task"), "\n\n## Что сделать\nnew\nkept\n\n## Приёмка\n")
	w.put("whole", "one\n\n## Что сделать\nkept", "")
	w.run(0, "set", "whole", "--text", path)
	if w.err != "" {
		t.Fatalf("nothing is lost, stderr %q", w.err)
	}
}

func TestFailedCheckKeepsTheRemarksForTheNextOne(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.create(exitDraft, "task")
	w.answer("nonsense")
	w.create(0, "task")
	w.wantIn(w.ticket("task"), markUnchecked)
	w.answer(publishAnswer)
	w.run(0, "start", "task")
	if !w.gotPrevious() {
		t.Fatal("the check after a failed one got no remarks of the returned draft")
	}
	if left := w.drafts("*-task.*"); len(left) != 0 {
		t.Fatalf("files left of the checked ticket: %q", left)
	}

	w.put("moved", "work", "")
	w.answer(fixAnswer)
	w.run(exitDraft, "start", "moved")
	w.run(0, "set", "moved", "--why", "users ask")
	w.answer("nonsense")
	w.run(0, "start", "moved")
	if left := w.drafts("*-moved.json"); len(left) != 1 {
		t.Fatalf("the returned version after a failed check of a ticket: %q", left)
	}
}

func TestSpellingsOfAnAnswer(t *testing.T) {
	t.Parallel()
	for note, closes := range map[string]bool{
		"ответ: blue": true, "Ответ : blue": true, "**ответ:** blue": true, "**Ответ**: blue": true,
		"ответ на вопрос 1: blue":  false, // the others would close with it
		"ответ ещё не пришёл, жду": false, "ответ жду завтра: спросил": false, "в ответ: blue": false, "ответственный: author": false,
	} {
		body := "- 2026-01-01 10:01 note — tk: " + markQuestion + " [000000000000] — s\n      вопрос админу: Q\n- 2026-01-01 10:02 note — author: " + note + "\n"
		if got := len(openQuestions("# t\n\n## Журнал\n"+body)) == 0; got != closes {
			t.Errorf("%q closes the question: %v, want %v", note, got, closes)
		}
	}
}

func TestDraftNotSavedIsNotChecked(t *testing.T) {
	w := newDraftWorld(t)
	state := filepath.Join(w.home, "state")
	w.write(state, "")
	w.answer(fixAnswer)
	w.create(0, "task")
	w.wantCalls(0)
	w.wantIn(w.ticket("task"), markUnchecked, "черновик не сохранён")
	w.must(os.Remove(state))
	w.run(exitDraft, "start", "task")
	w.wantCalls(1)
}

func TestTransferNeedsAnswersOnEveryPath(t *testing.T) {
	const asked = "- 2026-01-01 10:01 note — tk: " + markQuestion + " [000000000000] — s\n      вопрос админу: WHICH-COLOUR\n"
	failed := fmt.Sprintf("- 2026-01-01 10:02 note — tk: %s [%s]: a\n", markUnchecked, draftHash("# task\n## Что сделать\nwork\n## Приёмка\ncheck"))
	for name, test := range map[string]struct {
		journal, session, answer, settings string
	}{
		"two failures": {journal: asked + failed + failed, session: "author"},
		"one failure":  {journal: asked + failed, session: "author", answer: "nonsense"},
		"no session":   {journal: asked},
		"no settings":  {journal: asked, session: "author", settings: `{"command":["~/judge"],"roots":["~/absent"],"since":"2020-01-01T00:00:00Z"}`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDraftWorld(t)
			w.put("task", "work", test.journal)
			w.session(test.session)
			w.answer(test.answer)
			if test.settings != "" {
				w.configure(test.settings)
			}
			command := filepath.Join(w.home, "git", ".tk-transfer")
			w.write(command, "#!/bin/sh\ncat >/dev/null\necho '{\"key\":\"EXT-9\",\"url\":\"\"}'\n")
			w.must(os.Chmod(command, 0o700))
			w.run(exitNone, "transfer", "task", "--estimate", "1h", "--by", "author")
			w.wantIn(w.err, "WHICH-COLOUR")
			if w.ticket("task") == "" {
				t.Fatal("the ticket is gone with its question")
			}
		})
	}
}

func TestAnyVisibleEditLiftsTheFix(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	w.answer(fixAnswer)
	w.run(exitDraft, "start", "task")
	w.run(exitDraft, "start", "task")
	w.wantCalls(1)
	w.run(0, "set", "task", "--why", "users ask")
	w.run(exitNone, "start", "task", "--despite", "demo-master: go") // it is about the text before the edit
	w.run(exitDraft, "start", "task")
	w.wantCalls(2)
	w.run(0, "plan", "task", "--add", "tests: true")
	w.answer(publishAnswer)
	w.run(0, "start", "task")
	w.wantCalls(3)

	w.answer(fixAnswer)
	w.create(exitDraft, "other", "--why", "users ask")
	w.create(exitNone, "other", "--why", "nobody asks", "--despite", "demo-master: go")
	w.create(0, "other", "--why", "users ask", "--despite", "demo-master: go")
}

func TestAnyoneButTheOpenerDecidesAtStart(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	w.put("nobody", "work", "")
	path := filepath.Join(w.store, "20260101-1000-MED-nobody.md")
	w.write(path, strings.Replace(w.ticket("nobody"), "- 2026-01-01 10:00 открыт — opener\n", "", 1))
	w.answer(fixAnswer)
	for _, slug := range []string{"task", "nobody"} {
		w.run(exitDraft, "start", slug)
	}
	w.run(exitNone, "start", "task", "--despite", "opener: I think so")
	w.run(exitNone, "start", "task", "--despite", "author: the one who does the work")
	w.wantIn(w.err, "demo-master")
	w.run(exitNone, "start", "task", "--by", "worker", "--despite", "worker: the one who does the work")
	w.session("demo-master")
	w.run(0, "start", "task", "--despite", "demo-master: the master of the project takes the ticket itself")
	w.put("led", "work", "")
	w.session("keeper")
	w.run(exitDraft, "start", "led")
	w.run(exitNone, "start", "led", "--despite", "keeper: no table names him")
	w.must(os.MkdirAll(filepath.Join(w.home, ".config", "cl"), 0o755))
	w.write(filepath.Join(w.home, ".config", "cl", "names.tsv"), "~/git\tkeeper\n")
	w.run(0, "start", "led", "--despite", "keeper: the admin takes the ticket himself")
	w.session("author")
	for _, args := range [][]string{{"--despite", "author: mine"}, {"--by", "worker", "--despite", "worker: mine"}} {
		w.run(exitNone, append([]string{"start", "nobody"}, args...)...)
	}
}

func TestDespiteTakesAllOpenQuestions(t *testing.T) {
	const asked = "- 2026-01-01 10:01 note — tk: " + markQuestion + " [000000000000] — s\n      вопрос админу: FIRST\n"
	w := newDraftWorld(t)
	w.put("task", "work", asked)
	w.answer(bothAnswer)
	w.run(exitDraft, "start", "task")
	w.run(0, "start", "task", "--despite", "demo-master: go")
	if open := openQuestions(w.ticket("task")); len(open) != 2 {
		t.Fatalf("open questions of the ticket: %q", open)
	}

	w.create(exitDraft, "fresh")
	w.answer(fixAnswer)
	w.run(exitDraft, "new", "fresh", "--text", w.text("another text"))
	w.run(0, "new", "fresh", "--text", w.text("another text"), "--despite", "demo-master: go")
	w.wantIn(w.ticket("fresh"), "WHICH-COLOUR")
}

func TestTakenNameIsReadUnderTheLock(t *testing.T) {
	w := newDraftWorld(t)
	w.create(0, "task")
	w.create(exitNone, "task")
	w.wantIn(w.err, "already exists")
	if drafts := w.drafts("*.md"); len(drafts) != 1 || !strings.Contains(w.err, drafts[0]) {
		t.Fatalf("drafts %q, stderr: %s", drafts, w.err)
	}
	w.wantCalls(1)

	release, err := lockTasks(w.store)
	w.must(err)
	done := make(chan int)
	path := w.text("do later")
	go func() {
		var out, errout bytes.Buffer
		done <- runMain([]string{"new", "later", "--text", path}, time.Now(), &out, &errout)
	}()
	// The draft is saved before the name is read; the other ticket appears before the lock is released.
	for deadline := time.Now().Add(20 * time.Second); len(w.drafts("*-later.*.md")) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the draft is not saved while the folder is locked")
		}
	}
	w.put("later", "work", "")
	release()
	if code := <-done; code != exitNone {
		t.Fatalf("exit %d, want %d", code, exitNone)
	}
	w.wantCalls(1)
}

func TestCreatedTicketWithFailedBlocks(t *testing.T) {
	w := newDraftWorld(t)
	w.create(0, "blocked")
	w.answer(questionAnswer)
	// The target goes away between the check of the flags and the links.
	w.hook("rm -f \"$HOME\"/git/tasks/store-name/*-blocked.md\n")
	w.create(exitUsage, "task", "--blocks", "blocked")
	w.wantIn(w.ticket("task"), "WHICH-COLOUR")
	w.wantIn(w.err, "вопросы по постановке", "WHICH-COLOUR")
	if left := w.drafts("*"); len(left) != 0 || strings.Contains(w.err, "черновик остался") {
		t.Fatalf("drafts of a created ticket: %q, stderr: %s", left, w.err)
	}
}

func TestAnswerCountsWhileAChildHoldsTheOutput(t *testing.T) {
	w := newDraftWorld(t)
	w.hook("sleep 30 &\necho $! >\"$JUDGE/child\"\n")
	started := time.Now()
	w.create(0, "task")
	w.wantIn(w.ticket("task"), markPublish)
	if spent := time.Since(started); spent > 10*time.Second {
		t.Fatalf("the check took %s", spent)
	}
	data, err := os.ReadFile(filepath.Join(w.home, "child"))
	w.must(err)
	child, err := strconv.Atoi(strings.TrimSpace(string(data)))
	w.must(err)
	if stat, err := proc.ReadStat("/proc", child); err == nil && !stat.Ended() {
		t.Fatalf("the child %d of the check outlives it: %+v", child, stat)
	}
	w.answer("half {")
	w.create(0, "torn")
	w.wantIn(w.ticket("torn"), markUnchecked)
}

func TestHangupLeavesTheTicket(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("the hangup signal is ignored here")
	}
	// Without a handler in the code under test the signal would end the whole test binary.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGHUP)
	defer signal.Stop(guard)
	w := newDraftWorld(t)
	w.hook(fmt.Sprintf("kill -HUP %d\nsleep 3\n", os.Getpid()))
	w.create(0, "task")
	w.wantIn(w.ticket("task"), markUnchecked, "прервано")
	w.wantIn(w.err, filepath.Join("tk", "drafts"))
}

func TestInterruptedWaitIsNotAFailedCheck(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("the hangup signal is ignored here")
	}
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGHUP)
	defer signal.Stop(guard)
	w := newDraftWorld(t)
	request := func() string {
		data, err := os.ReadFile(filepath.Join(w.home, "last"))
		w.must(err)
		return string(data)
	}
	w.hook(fmt.Sprintf("kill -HUP %d\nsleep 3\n", os.Getpid()))
	w.create(0, "task")
	first := request()
	w.wantIn(w.err, "tk start task")
	w.create(exitNone, "task") // the same command again leads to the verdict and changes nothing
	w.wantIn(w.err, "already exists", "прервано", "tk start task")
	w.create(exitNone, "task", "--title", "another statement")
	if strings.Contains(w.err, "прервано") {
		t.Fatalf("another statement is taken for the interrupted one: %s", w.err)
	}
	for range uncheckedTries {
		w.run(exitNone, "start", "task")
		w.wantIn(w.err, "повтори tk start task")
		w.wantIn(w.ticket("task"), "Статус: открыт")
		if again := request(); again != first {
			t.Fatalf("the request has changed:\n%s\n%s", first, again)
		}
	}
	w.hook("")
	w.answer(fixAnswer)
	w.run(exitDraft, "start", "task")
	if again := request(); again != first {
		t.Fatalf("the request has changed:\n%s\n%s", first, again)
	}
	w.hook(fmt.Sprintf("kill -HUP %d\nsleep 3\n", os.Getpid()))
	other := filepath.Join(w.home, "git", "other")
	w.must(os.MkdirAll(other, 0o755))
	w.must(exec.Command("git", "-C", other, "init", "-q").Run())
	w.create(0, "far", "--to", "other")
	w.wantIn(w.err, "tk start far в папке "+other)
}

func TestWordsOfTheCheckDoNotBreakThePlan(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(`{"verdict":"publish","summary":"old: план — A: добавлен обязательный пункт tests: true"}`)
	w.create(0, "task")
	w.put("past", "work", "")
	w.run(0, "start", "past")
	for _, slug := range []string{"task", "past"} {
		w.wantIn(w.ticket(slug), markPublish, "добавлен")
		if err := validatePlanSection(w.ticket(slug)); err != nil {
			t.Errorf("%s: %v", slug, err)
		}
	}
}

func TestHintsOfAReturnedDraftNameTheTitle(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.create(exitDraft, "task")
	w.wantIn(w.err, "--title")
	w.put("past", "work", "")
	w.run(exitDraft, "start", "past")
	w.wantIn(w.err, "tk set past --title")
}

func TestHomeItselfAsARoot(t *testing.T) {
	w := newDraftWorld(t)
	w.configure(`{"command":["~/judge"],"roots":["~"],"since":"2020-01-01T00:00:00Z"}`)
	w.create(0, "task")
	w.wantCalls(1)
}

func TestQuestionComesWithRemarks(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(strings.Replace(bothAnswer, "fix+question", "question", 1))
	w.create(0, "task")
	w.wantIn(w.err, "SAME-TASK", "WHICH-COLOUR")
	w.put("past", "work", "")
	w.run(0, "start", "past")
	w.wantIn(w.err, "SAME-TASK", "WHICH-COLOUR")
}

func TestAdviceOnPriorityIsPrintedOnce(t *testing.T) {
	w := newDraftWorld(t)
	w.create(0, "blocked", "--prio", "HIGH", "--why", "x")
	w.create(0, "blocker", "--prio", "HIGH", "--why", "x", "--blocks", "blocked")
	w.run(0, "start", "blocker", "--prio", "LOW")
	if got := strings.Count(w.err, "lowered below"); got != 1 {
		t.Fatalf("the advice is printed %d times: %s", got, w.err)
	}
}

func TestPreviousDraftOfADayAgo(t *testing.T) {
	w := newDraftWorld(t)
	w.put("task", "work", "")
	w.answer(fixAnswer)
	for i, age := range []time.Duration{23 * time.Hour, 25 * time.Hour} {
		w.run(0, "set", "task", "--text", w.text(fmt.Sprint("work ", i)))
		w.run(exitDraft, "start", "task")
		path := w.drafts("*.json")[0]
		data, err := os.ReadFile(path)
		w.must(err)
		var returned map[string]any
		w.must(json.Unmarshal(data, &returned))
		returned["at"] = time.Now().Add(-age)
		data, err = json.Marshal(returned)
		w.must(err)
		w.write(path, string(data))
		w.run(0, "set", "task", "--text", w.text(fmt.Sprint("other ", i)))
		w.run(exitDraft, "start", "task")
		if got, want := w.gotPrevious(), age < 24*time.Hour; got != want {
			t.Errorf("a draft of %s ago is given: %v, want %v", age, got, want)
		}
	}
}

func TestSectionsThatNameTheWork(t *testing.T) {
	t.Parallel()
	for heading, empty := range map[string]bool{"Что сделать": false, "Сделать": false, "Что сделать сейчас": false, "Приёмка": true, "Что": true} {
		if got := emptyStatement("# T\n\n## " + heading + "\nwork\n"); got != empty {
			t.Errorf("%q: empty = %v, want %v", heading, got, empty)
		}
	}
}

func TestOldDraftsAreRemoved(t *testing.T) {
	w := newDraftWorld(t)
	w.answer(fixAnswer)
	w.create(exitDraft, "old")
	w.create(exitDraft, "recent")
	for slug, days := range map[string]int{"old": 31, "recent": 29} {
		for _, path := range w.drafts("*-" + slug + ".*") {
			w.must(os.Chtimes(path, time.Time{}, time.Now().AddDate(0, 0, -days)))
		}
	}
	w.create(exitDraft, "new")
	named := w.drafts("*-recent.*.md")[0]
	w.must(os.Chtimes(named, time.Time{}, time.Now().AddDate(0, 0, -31)))
	w.run(exitDraft, "new", "recent", "--text", named)
	if got := []int{len(w.drafts("*-old.*")), len(w.drafts("*-recent.*")), len(w.drafts("*-new.*"))}; !slices.Equal(got, []int{0, 3, 3}) {
		t.Fatalf("files left of the old, recent and new drafts: %v", got)
	}
}
