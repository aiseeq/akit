package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const debtTicket = "# Glint debt\n\nСтатус: открыт\nИсполнитель: worker\n\n## Приёмка\ncheck\n\n## Журнал\n"

func setupGlintDebt(t *testing.T, r gateRepo, findings int, exit int) string {
	t.Helper()
	writeTestFile(t, filepath.Join(r.root, ".glint.yaml"), "rules: {}\n")
	path := filepath.Join(filepath.Dir(r.calls), "bin", "glint")
	json := fmt.Sprintf(`{"summary":{"total":%d},"issues":[{"rule":"R-New","severity":"low","file":"main.go","line":17}]}`, findings)
	writeTestFile(t, path, "#!/bin/sh\nprintf '%s' '"+json+"'\nexit "+fmt.Sprint(exit)+"\n")
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func addDebtTicket(t *testing.T, r gateRepo) string {
	t.Helper()
	path := filepath.Join(r.dir, "20200101-1100-MEDIUM-glint-debt.md")
	writeTestFile(t, path, debtTicket)
	return path
}

func setGlintDebtLimit(t *testing.T, r gateRepo, count int) string {
	t.Helper()
	path := filepath.Join(r.dir, glintDebtLimitName)
	writeTestFile(t, path, fmt.Sprintf("%d\n", count))
	return path
}

func doneWithDebt(t *testing.T, r gateRepo, debt string) (int, string, string) {
	t.Helper()
	ticket, err := find(r.dir, "change")
	if err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	o := options{cmd: "done", by: "reviewer", check: "synthetic check", baseRoot: r.root, glintDebt: debt}
	code := transition(ticket, o, &out, &stderr)
	return code, stderr.String(), read(t, r.path)
}

func TestDoneGlintDebtRejectsIncrease(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 1)
	setupGlintDebt(t, r, 2, 0)
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	if code == 0 || strings.Contains(body, "Статус: готово") || !strings.Contains(stderr, "R-New") || !strings.Contains(stderr, "долг не растёт: исправь новые находки") {
		t.Fatalf("increased debt: code=%d stderr=%q body=%q", code, stderr, body)
	}
	if got := read(t, filepath.Join(r.dir, glintDebtLimitName)); got != "1\n" {
		t.Fatalf("debt counter changed on refusal: %q", got)
	}
}

func TestArchiveDoesNotResetGlintDebtLimit(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 1)
	writeTestFile(t, filepath.Join(r.dir, "20200101-1101-MEDIUM-old.md"), strings.Replace(gateTicket, "Статус: на проверке", "Статус: готово", 1))
	setupGlintDebt(t, r, 2, 0)
	var out, stderr bytes.Buffer
	if code := archive(r.root, "", options{older: 0}, &out, &stderr); code != 0 {
		t.Fatalf("archive failed: %s", stderr.String())
	}
	if got := read(t, filepath.Join(r.dir, glintDebtLimitName)); got != "1\n" {
		t.Fatalf("archive changed the limit: %q", got)
	}
	code, stderrText, body := doneWithDebt(t, r, "glint-debt")
	if code == 0 || strings.Contains(body, "Статус: готово") || !strings.Contains(stderrText, "долг не растёт: исправь новые находки") {
		t.Fatalf("archive reset limit: code=%d stderr=%q body=%q", code, stderrText, body)
	}
}

func TestDoneGlintDebtLowersAndJournals(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	debtPath := addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 3)
	setupGlintDebt(t, r, 1, 0)
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	debt := read(t, debtPath)
	if code != 0 || !strings.Contains(body, "Статус: готово") || read(t, filepath.Join(r.dir, glintDebtLimitName)) != "1\n" || !strings.Contains(debt, "долг glint 3→1 (тикет change)") {
		t.Fatalf("lower debt: code=%d stderr=%q done=%q debt=%q", code, stderr, body, debt)
	}
}

func TestDoneGlintDebtInitializesAndJournals(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	debtPath := addDebtTicket(t, r)
	setupGlintDebt(t, r, 2, 0)
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	debt := read(t, debtPath)
	if code != 0 || !strings.Contains(body, "Статус: готово") || read(t, filepath.Join(r.dir, glintDebtLimitName)) != "2\n" || !strings.Contains(debt, "долг glint 2→2 (тикет change)") {
		t.Fatalf("initialize debt: code=%d stderr=%q done=%q debt=%q", code, stderr, body, debt)
	}
}

func TestDoneGlintDebtEqualityDoesNotChangeLimit(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	debtPath := addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 1)
	setupGlintDebt(t, r, 1, 0)
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	debt := read(t, debtPath)
	if code != 0 || !strings.Contains(body, "Статус: готово") || read(t, filepath.Join(r.dir, glintDebtLimitName)) != "1\n" || strings.Contains(debt, "долг glint 1→1") {
		t.Fatalf("equal debt limit: code=%d stderr=%q done=%q debt=%q", code, stderr, body, debt)
	}
}

func TestFailedLimitWriteKeepsTicketOpen(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	addDebtTicket(t, r)
	limitPath := setGlintDebtLimit(t, r, 2)
	setupGlintDebt(t, r, 1, 0)
	if err := os.Link(limitPath, limitPath+".hardlink"); err != nil {
		t.Fatal(err)
	}
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	if code == 0 || strings.Contains(body, "Статус: готово") || !strings.Contains(stderr, "hard links") || read(t, limitPath) != "2\n" {
		t.Fatalf("failed limit write accepted: code=%d stderr=%q done=%q limit=%q", code, stderr, body, read(t, limitPath))
	}
}

func TestFailedCloseWriteKeepsLoweredGlintLimit(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	debtPath := addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 2)
	setupGlintDebt(t, r, 1, 0)
	if err := os.Link(r.path, r.path+".hardlink"); err != nil {
		t.Fatal(err)
	}
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	if code == 0 || strings.Contains(body, "Статус: готово") || !strings.Contains(stderr, "hard links") || read(t, filepath.Join(r.dir, glintDebtLimitName)) != "1\n" {
		t.Fatalf("failed close did not retain lower cap: code=%d stderr=%q done=%q debt=%q", code, stderr, body, read(t, filepath.Join(r.dir, glintDebtLimitName)))
	}
	if !strings.Contains(read(t, debtPath), "долг glint 2→1 (тикет change)") {
		t.Fatal("limit change was not journaled")
	}
}

func TestDoneWithoutGlintDebtKeepsOriginFindingBehavior(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	setupGlintDebt(t, r, 1, 2)
	code, stderr, body := r.done(t, options{})
	if code == 0 || !strings.Contains(stderr, "R-New") || !strings.Contains(body, "Статус: на проверке") {
		t.Fatalf("no-flag result changed: code=%d stderr=%q body=%q", code, stderr, body)
	}
}

func TestDoneWithGlintDebtRejectsExitCodeTwoJSON(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 2)
	setupGlintDebt(t, r, 1, 2)
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	if code == 0 || strings.Contains(body, "Статус: готово") || !strings.Contains(stderr, "glint check failed") {
		t.Fatalf("exit code 2 accepted: code=%d stderr=%q body=%q", code, stderr, body)
	}
}

func TestFailedDebtTicketJournalKeepsTicketOpenAndLimit(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	debtPath := addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 2)
	setupGlintDebt(t, r, 1, 0)
	if err := os.Link(debtPath, debtPath+".hardlink"); err != nil {
		t.Fatal(err)
	}
	code, stderr, body := doneWithDebt(t, r, "glint-debt")
	if code == 0 || strings.Contains(body, "Статус: готово") || !strings.Contains(stderr, "hard links") || read(t, filepath.Join(r.dir, glintDebtLimitName)) != "2\n" {
		t.Fatalf("failed debt journal write accepted: code=%d stderr=%q done=%q limit=%q", code, stderr, body, read(t, filepath.Join(r.dir, glintDebtLimitName)))
	}
}

func TestGlintDebtLimitIsSharedAcrossWorktrees(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	mainDebtDir := r.dir
	addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 1)
	setupGlintDebt(t, r, 3, 0)
	worktree := filepath.Join(filepath.Dir(r.root), "secondary-worktree")
	gitTest(t, r.root, "worktree", "add", "-q", "-b", "secondary", worktree)
	mainRoot, err := gitMainRoot(worktree)
	if err != nil || mainRoot != r.root {
		t.Fatalf("gitMainRoot(%s) = %q, %v; want %q", worktree, mainRoot, err, r.root)
	}
	worktreeDir := filepath.Join(worktree, "docs", "tasks")
	writeTestFile(t, filepath.Join(worktree, ".glint.yaml"), "rules: {}\n")
	writeTestFile(t, filepath.Join(worktreeDir, "20200101-1100-MEDIUM-glint-debt.md"), debtTicket)
	ticket, err := find(worktreeDir, "change")
	if err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	o := options{cmd: "done", by: "reviewer", check: "synthetic check", baseRoot: worktree, glintDebt: "glint-debt"}
	code := transition(ticket, o, &out, &stderr)
	if code == 0 || strings.Contains(read(t, ticket.path), "Статус: готово") || !strings.Contains(stderr.String(), "долг не растёт: исправь новые находки") {
		t.Fatalf("worktree did not use main checkout limit: code=%d stderr=%q body=%q", code, stderr.String(), read(t, ticket.path))
	}
	if got := read(t, filepath.Join(mainDebtDir, glintDebtLimitName)); got != "1\n" {
		t.Fatalf("main limit changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(worktreeDir, glintDebtLimitName)); !os.IsNotExist(err) {
		t.Fatalf("worktree created a private limit file: err=%v", err)
	}
}

func TestConcurrentDoneGlintDebtKeepsLowestCount(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	debtPath := addDebtTicket(t, r)
	setGlintDebtLimit(t, r, 3)
	writeTestFile(t, filepath.Join(r.dir, "20200101-1201-MEDIUM-second.md"), strings.Replace(gateTicket, "# Change", "# Second", 1))
	writeTestFile(t, filepath.Join(r.root, "a.go"), "package main\n")
	writeTestFile(t, filepath.Join(r.root, "b.go"), "package main\n")
	writeTestFile(t, filepath.Join(r.root, ".glint.yaml"), "rules: {}\n")
	bin := filepath.Join(filepath.Dir(r.calls), "bin")
	glint := `#!/bin/sh
while ! mkdir "$PWD/glint-counter.lock" 2>/dev/null; do sleep 0.01; done
n=$(cat "$PWD/glint-counter" 2>/dev/null || echo 0)
n=$((n+1))
echo $n >"$PWD/glint-counter"
rmdir "$PWD/glint-counter.lock"
if [ $n -eq 1 ]; then total=2; else total=1; fi
printf '{"summary":{"total":%s},"issues":[{"rule":"R-New","severity":"low","file":"main.go","line":1}]}' "$total"
`
	writeTestFile(t, filepath.Join(bin, "glint"), glint)
	if err := os.Chmod(filepath.Join(bin, "glint"), 0o755); err != nil {
		t.Fatal(err)
	}
	second, err := find(r.dir, "second")
	if err != nil {
		t.Fatal(err)
	}
	tickets := []task{}
	first, err := find(r.dir, "change")
	if err != nil {
		t.Fatal(err)
	}
	tickets = append(tickets, first, second)
	var wg sync.WaitGroup
	for _, ticket := range tickets {
		wg.Add(1)
		go func(ticket task) {
			defer wg.Done()
			var out, stderr bytes.Buffer
			transition(ticket, options{cmd: "done", by: "reviewer", check: "synthetic check", baseRoot: r.root, glintDebt: "glint-debt"}, &out, &stderr)
		}(ticket)
	}
	wg.Wait()
	debt := read(t, debtPath)
	journalReachedOne := strings.Contains(debt, "долг glint 3→1") || strings.Contains(debt, "долг glint 2→1")
	if read(t, filepath.Join(r.dir, glintDebtLimitName)) != "1\n" || !journalReachedOne {
		t.Fatalf("concurrent lower lost update: %s", debt)
	}
}

func TestHelpAndGuideDescribeGlintDebtRatchet(t *testing.T) {
	var help, guide, stderr bytes.Buffer
	if code := runMain([]string{"-h"}, time.Now(), &help, &stderr); code != 0 {
		t.Fatalf("tk -h: code=%d stderr=%q", code, stderr.String())
	}
	if code := runMain([]string{"guide"}, time.Now(), &guide, &stderr); code != 0 {
		t.Fatalf("tk guide: code=%d stderr=%q", code, stderr.String())
	}
	for _, out := range []string{help.String(), guide.String()} {
		if !strings.Contains(out, "docs/tasks/.tk-glint-debt") {
			t.Errorf("help/guide lacks debt cap: %q", out)
		}
	}
}
