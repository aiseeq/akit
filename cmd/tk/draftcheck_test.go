package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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
	path := w.text("do twice")
	codes, errs := make([]int, 2), make([]bytes.Buffer, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			var out bytes.Buffer
			codes[i] = runMain([]string{"new", "twice", "--text", path}, time.Now(), &out, &errs[i])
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
	w.wantIn(w.err, "постановка изменилась, повтори")
	w.wantIn(w.ticket("task"), "Статус: открыт")
	if marks := draftMarks(w.ticket("task")); len(marks) != 0 {
		t.Fatalf("a verdict on another statement is recorded: %+v", marks)
	}
	w.run(0, "start", "task")
	w.wantCalls(2)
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
	if _, failures := lastMark(w.ticket("task"), hash); failures != 2 {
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
	for _, name := range []string{"author", "OPENER"} {
		w.run(exitNone, "start", "task", "--despite", name+": I think so")
	}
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

func TestOpenQuestions(t *testing.T) {
	const asked = "- 2026-01-01 10:00 note — tk: " + markQuestion + " [abc123] — s\n      вопрос админу: Q\n"
	for name, test := range map[string]struct {
		journal string
		want    int
	}{
		"asked":            {asked, 1},
		"answered":         {asked + "- 2026-01-01 10:01 note — A: Ответ: yes\n", 0},
		"other word":       {asked + "- 2026-01-01 10:01 note — A: ответственный найден\n", 1},
		"answer before":    {"- 2026-01-01 09:59 note — A: ответ: yes\n" + asked, 1},
		"rewritten":        {asked + "- 2026-01-01 10:01 note — tk: " + markPublish + " [def456]\n", 0},
		"check failed":     {asked + "- 2026-01-01 10:01 note — tk: " + markUnchecked + " [def456]: x\n", 1},
		"decided despite":  {"- 2026-01-01 10:00 note — tk: " + markDespite + " [abc123] M: y\n      вопрос админу: Q\n", 1},
		"question by user": {"- 2026-01-01 10:00 note — A: " + markQuestion + " [abc123]\n      вопрос админу: Q\n", 0},
	} {
		if got := openQuestions("# T\n\n## Журнал\n" + test.journal); len(got) != test.want {
			t.Errorf("%s: open questions %q, want %d", name, got, test.want)
		}
	}
}

func TestRemarkStaysOneLine(t *testing.T) {
	answer := draftAnswer{Verdict: verdictFix, Summary: "a\n## Журнал", Remarks: []draftRemark{{Kind: "fix", Text: "x\n## План\n- a: b", Place: "p\u2028q"}}}
	note := journalNoteLine("2026-01-01 10:00", draftActor, answer.note("abc123"))
	if lines := strings.Split(note, "\n"); len(lines) != 2 || lines[1] != noteIndent+"исправить: x ## План - a: b; место: p q" {
		t.Fatalf("note = %q", note)
	}
}

func TestParseDraftAnswerRefusesIncompleteOnes(t *testing.T) {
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
