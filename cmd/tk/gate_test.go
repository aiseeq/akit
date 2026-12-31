package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// gateRepo — проект в git с .graft.yaml и тикетом на проверке; graft в PATH — заглушка, которая пишет каталог,
// аргументы в calls и затем исполняет script, а на запрос журнала отдаёт journalPath.
type gateRepo struct {
	root, dir, path, calls string
}

const gateTicket = "# Change\n\nСтатус: на проверке\nИсполнитель: worker\n\n## Приёмка\ncheck\n\n## Журнал\n- 2020-01-01 12:00 открыт — worker\n"

func newGateRepo(t *testing.T, ticket, script string) gateRepo {
	t.Helper()
	base := t.TempDir()
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(base, "gitconfig"))
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(base, "cache"))
	writeTestFile(t, filepath.Join(base, "gitconfig"), "[user]\n\tname = test\n\temail = test@example.com\n[init]\n\tdefaultBranch = main\n")
	r := gateRepo{root: filepath.Join(base, "proj")}
	r.dir = filepath.Join(r.root, "docs", "tasks")
	r.path = filepath.Join(r.dir, "20200101-1200-MEDIUM-change.md")
	r.calls = filepath.Join(base, "calls")
	writeTestFile(t, r.path, ticket)
	writeTestFile(t, filepath.Join(r.root, ".graft.yaml"), "schema: 1\n")
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n")
	gitTest(t, r.root, "init", "-q")
	gitTest(t, r.root, "add", "-A")
	// The project predates the ticket (opened 2020-01-01 12:00): its first commit is not the ticket's work.
	gitBefore(t, r.root, "commit", "-qm", "synthetic project")
	bin := filepath.Join(base, "bin")
	writeTestFile(t, filepath.Join(bin, "graft"), "#!/bin/sh\n"+
		"case \"$*\" in 'stats --journal stats --since '*) cat '"+r.journalPath()+"' 2>/dev/null; exit 0;; esac\n"+
		"echo \"$PWD $*\" >>'"+r.calls+"'\n"+script)
	if err := os.Chmod(filepath.Join(bin, "graft"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return r
}

// gitBefore runs git with author and committer dates before the synthetic ticket was opened.
func gitBefore(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=2019-12-31T12:00:00Z", "GIT_COMMITTER_DATE=2019-12-31T12:00:00Z")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s: %v", args, b, err)
	}
}

func (r gateRepo) done(t *testing.T, o options) (int, string, string) {
	t.Helper()
	ticket, err := find(r.dir, "change")
	if err != nil {
		t.Fatal(err)
	}
	o.cmd, o.by, o.check, o.baseRoot = "done", "reviewer", "synthetic check", r.root
	var out, errOut bytes.Buffer
	code := transition(ticket, o, &out, &errOut)
	return code, errOut.String(), read(t, r.path)
}

func (r gateRepo) gateCalls(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(r.calls)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDoneGreenGateClosesTicket(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	code, stderr, body := r.done(t, options{})
	if code != 0 || !strings.Contains(body, "Статус: готово") {
		t.Fatalf("green gate: code=%d stderr=%q body=%q", code, stderr, body)
	}
	if calls := r.gateCalls(t); calls != r.root+" gate\n" {
		t.Fatalf("graft calls = %q, want one gate in %s", calls, r.root)
	}
	if !strings.Contains(body, "готово — reviewer: synthetic check; graft gate: ok, ") {
		t.Fatalf("done line lacks the gate result: %s", body)
	}
}

func TestDoneRedGateKeepsTicketOpen(t *testing.T) {
	r := newGateRepo(t, gateTicket, "echo 'ok   example/a' ; echo '--- FAIL: TestSynthetic' ; echo 'graft: gate failed: task test' >&2\nexit 3\n")
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	code, stderr, body := r.done(t, options{})
	if code == 0 || strings.Contains(body, "Статус: готово") {
		t.Fatalf("red gate closed the ticket: code=%d stderr=%q body=%q", code, stderr, body)
	}
	if !strings.Contains(stderr, "graft gate failed (exit 3)") || !strings.Contains(stderr, "graft: gate failed: task test") || strings.Contains(stderr, "ok   example/a") {
		t.Fatalf("red gate stderr should be a short summary: %q", stderr)
	}
	// The log name carries the project: the same slug in two projects (or two worktrees) does not share it.
	sum := sha256.Sum256([]byte(r.root))
	logPath := filepath.Join(filepath.Dir(r.root), "state", "tk", "gate", fmt.Sprintf("proj-%x-change.log", sum[:4]))
	if !strings.Contains(stderr, "graft gate output: "+logPath+";") || !strings.Contains(read(t, logPath), "--- FAIL: TestSynthetic") {
		t.Fatalf("red gate output not kept in the tk state directory %s: %q", logPath, stderr)
	}
	if !strings.Contains(body, "note — reviewer: graft gate: fail, ") || !strings.Contains(body, "Статус: на проверке") {
		t.Fatalf("red gate not journaled: %s", body)
	}
}

func TestDoneGateQueueWaitIsReportedAndAwaited(t *testing.T) {
	old := planTimeout
	planTimeout = 80 * time.Millisecond
	t.Cleanup(func() { planTimeout = old })
	r := newGateRepo(t, gateTicket, "echo 'graft: waiting in the heavy queue behind go test (pid 1)' >&2\nsleep 0.3\necho finished >\"$PWD/../gate-finished\"\nexit 0\n")
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	code, stderr, body := r.done(t, options{})
	if code != 0 || !strings.Contains(body, "Статус: готово") {
		t.Fatalf("waiting gate: code=%d stderr=%q body=%q", code, stderr, body)
	}
	if !strings.Contains(stderr, "tk: graft gate waits: graft: waiting in the heavy queue behind go test") {
		t.Fatalf("queue wait not reported: %q", stderr)
	}
	if !strings.Contains(stderr, "graft gate is still running after 80ms; waiting") {
		t.Fatalf("long gate not reported as a wait: %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.root), "gate-finished")); err != nil {
		t.Fatalf("done did not wait for the gate to finish: %v", err)
	}
}

// Queue lines repeat as the queue moves; done shows each kind of wait once and briefly, and "not waiting" is no wait.
func TestDoneGateWaitLinesAreShortAndShownOnChange(t *testing.T) {
	tail := strings.Repeat("graft exec (starting a heavy task), pid 7, queued since 2026-01-01T10:00:00+01:00; ", 6)
	script := "echo 'graft: waiting in the load.lock queue behind graft exec (starting a heavy task), pid 11, queued since 2026-01-01T10:00:00+01:00; " + tail + "' >&2\n" +
		"echo 'graft: waiting in the load.lock queue behind graft gate (starting a heavy task), pid 12, queued since 2026-01-01T10:01:00+01:00; " + tail + "' >&2\n" +
		"echo 'graft: exec: runnable 36 is at or above 12 (pressure.yaml runnable), waiting' >&2\n" +
		"echo 'graft: exec: runnable 6 is at or above 12 (pressure.yaml runnable), waiting' >&2\n" +
		"echo 'graft: exec: not waiting: quiet mode is off' >&2\nexit 0\n"
	r := newGateRepo(t, gateTicket, script)
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	code, stderr, _ := r.done(t, options{})
	if code != 0 {
		t.Fatalf("done: code=%d stderr=%q", code, stderr)
	}
	var waits []string
	for line := range strings.SplitSeq(stderr, "\n") {
		if strings.HasPrefix(line, "tk: graft gate waits: ") {
			waits = append(waits, line)
		}
	}
	if len(waits) != 2 || !strings.Contains(waits[0], "waiting in the load.lock queue behind") || !strings.Contains(waits[1], "runnable 36") {
		t.Fatalf("want the queue wait and the load wait once each: %q", waits)
	}
	for _, line := range waits {
		if n := utf8.RuneCountInString(strings.TrimPrefix(line, "tk: graft gate waits: ")); n > 200 {
			t.Fatalf("wait line has %d characters, want at most 200: %q", n, line)
		}
	}
}

// A signal to tk done reaches graft gate's whole process group: nothing is left waiting in the queue.
func TestDoneGateSignalStopsGateGroup(t *testing.T) {
	old := gateStopGrace
	gateStopGrace = 200 * time.Millisecond
	t.Cleanup(func() { gateStopGrace = old })
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			r := newGateRepo(t, gateTicket, "sleep 30 &\necho $! >\"$PWD/../child.pid\"\necho $$ >\"$PWD/../graft.pid\"\ntouch \"$PWD/../started\"\nwait\n")
			writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
			base := filepath.Dir(r.root)
			type result struct {
				code         int
				stderr, body string
			}
			finished := make(chan result, 1)
			go func() {
				code, stderr, body := r.done(t, options{})
				finished <- result{code, stderr, body}
			}()
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(base, "started")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("graft stub did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			var got result
			select {
			case got = <-finished:
			case <-time.After(10 * time.Second):
				t.Fatal("tk done did not return after the signal")
			}
			if got.code == 0 || strings.Contains(got.body, "Статус: готово") || !strings.Contains(got.stderr, "graft gate stopped by") {
				t.Fatalf("interrupted gate: code=%d stderr=%q", got.code, got.stderr)
			}
			for _, name := range []string{"graft.pid", "child.pid"} {
				pid := strings.TrimSpace(read(t, filepath.Join(base, name)))
				if gateProcessAlive(pid) {
					t.Fatalf("%s %s survived the signal", name, pid)
				}
			}
		})
	}
}

// gateProcessAlive reports a live process: a zombie or a missing /proc entry is gone.
func gateProcessAlive(pid string) bool {
	stat, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	if err != nil {
		return false
	}
	_, rest, _ := strings.Cut(string(stat), ") ")
	return !strings.HasPrefix(rest, "Z") && !strings.HasPrefix(rest, "X")
}

func TestDoneGateOnlyWithGraftConfig(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	writeTestFile(t, filepath.Join(r.dir, "20200101-1300-MEDIUM-other.md"), strings.Replace(gateTicket, "# Change", "# Other", 1))
	if code, stderr, _ := r.done(t, options{}); code != 0 || r.gateCalls(t) == "" {
		t.Fatalf("with .graft.yaml the gate must run: code=%d stderr=%q calls=%q", code, stderr, r.gateCalls(t))
	}
	if err := os.Remove(filepath.Join(r.root, ".graft.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(r.calls); err != nil {
		t.Fatal(err)
	}
	other, err := find(r.dir, "other")
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := transition(other, options{cmd: "done", by: "reviewer", check: "synthetic check", baseRoot: r.root}, &out, &errOut)
	body := read(t, other.path)
	if code != 0 || r.gateCalls(t) != "" || strings.Contains(body, "graft gate") || strings.Contains(body, "гейт") {
		t.Fatalf("without .graft.yaml there is no gate: code=%d stderr=%q calls=%q body=%q", code, errOut.String(), r.gateCalls(t), body)
	}
}

// Without a passed check the gate runs on a clean tree too: nothing guesses whether the ticket touched code.
func TestDoneGateRunsWithoutPassedCheck(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	// The tree is clean and every commit predates the ticket; only docs/ changed since it opened.
	writeTestFile(t, filepath.Join(r.root, "docs", "analysis.md"), "analysis\n")
	gitTest(t, r.root, "add", "-A")
	gitTest(t, r.root, "commit", "-qm", "analysis")
	code, stderr, body := r.done(t, options{})
	if code != 0 || r.gateCalls(t) == "" || !strings.Contains(body, "graft gate: ok, ") {
		t.Fatalf("gate must run on a clean tree too: code=%d stderr=%q calls=%q body=%q", code, stderr, r.gateCalls(t), body)
	}
}

// --no-gate TEXT skips the gate explicitly, for a ticket without code edits, and journals the reason.
func TestDoneNoGateSkipsWithReason(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 1\n")
	o, err := parseArgs([]string{"done", "change", "--by", "reviewer", "--check", "synthetic check", "--no-gate", "question only, no code"})
	if err != nil {
		t.Fatalf("parse --no-gate: %v", err)
	}
	ticket, err := find(r.dir, "change")
	if err != nil {
		t.Fatal(err)
	}
	o.baseRoot = r.root
	var out, errOut bytes.Buffer
	code := transition(ticket, o, &out, &errOut)
	body := read(t, r.path)
	if code != 0 || r.gateCalls(t) != "" || !strings.Contains(body, "готово — reviewer: synthetic check; гейт пропущен: question only, no code") {
		t.Fatalf("--no-gate: code=%d stderr=%q calls=%q body=%q", code, errOut.String(), r.gateCalls(t), body)
	}
}

func TestNoGateNeedsReasonAndDone(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"done", "change", "--check", "c", "--no-gate", ""},
		{"done", "change", "--check", "c", "--no-gate", "  "},
		{"done", "change", "--check", "c", "--no-gate"},
		{"review", "change", "--no-gate", "reason"},
	} {
		_, err := parseArgs(args)
		if err == nil || !strings.Contains(err.Error(), "--no-gate needs a reason") {
			t.Errorf("parseArgs(%q) error = %v, want a --no-gate reason error", args, err)
		}
	}
}

func TestDoneRunsPlanThenGateThenGlint(t *testing.T) {
	order := filepath.Join(t.TempDir(), "order")
	ticket := strings.Replace(gateTicket, "## Журнал", "## План\n- plan: echo plan >>'"+order+"'\n\n## Журнал", 1)
	r := newGateRepo(t, ticket, "echo gate >>'"+order+"'\nexit 0\n")
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	writeTestFile(t, filepath.Join(r.root, ".glint.yaml"), "rules: {}\n")
	glint := filepath.Join(filepath.Dir(r.calls), "bin", "glint")
	writeTestFile(t, glint, "#!/bin/sh\necho glint >>'"+order+"'\nprintf '%s' '{\"summary\":{\"total\":0},\"issues\":[]}'\n")
	if err := os.Chmod(glint, 0o755); err != nil {
		t.Fatal(err)
	}
	code, stderr, body := r.done(t, options{})
	if code != 0 || !strings.Contains(body, "Статус: готово") {
		t.Fatalf("done: code=%d stderr=%q body=%q", code, stderr, body)
	}
	if got := read(t, order); got != "plan\ngate\nglint\n" {
		t.Fatalf("done order = %q, want plan, gate, glint", got)
	}
}

func TestHelpAndGuideDescribeDoneGate(t *testing.T) {
	t.Parallel()
	var help, guide, errOut bytes.Buffer
	if code := runMain([]string{"-h"}, time.Now(), &help, &errOut); code != 0 {
		t.Fatalf("tk -h code=%d stderr=%q", code, errOut.String())
	}
	if code := runMain([]string{"guide"}, time.Now(), &guide, &errOut); code != 0 {
		t.Fatalf("tk guide code=%d stderr=%q", code, errOut.String())
	}
	if !strings.Contains(help.String(), "run again for code that has passed") || !strings.Contains(guide.String(), "засчитывает любой зелёный гейт graft") {
		t.Errorf("tk -h and tk guide should both say that code already checked does not go through the gate again")
	}
	for _, want := range []string{"graft gate", ".graft.yaml", "$XDG_STATE_HOME/tk/gate/", "SIGTERM", "--no-gate TEXT"} {
		if !strings.Contains(help.String(), want) || !strings.Contains(guide.String(), want) {
			t.Errorf("tk -h and tk guide should both mention %q", want)
		}
	}
	for _, want := range []string{"then graft gate", "then glint", ".glint-baseline reports new findings"} {
		if !strings.Contains(help.String(), want) {
			t.Errorf("tk -h lacks the done order %q", want)
		}
	}
	if !strings.Contains(guide.String(), "после плана запускает graft gate") || !strings.Contains(guide.String(), "затем glint") {
		t.Errorf("tk guide lacks the done order")
	}
}

func TestDoneRedGateStopsBeforeGlint(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 1\n")
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	writeTestFile(t, filepath.Join(r.root, ".glint.yaml"), "rules: {}\n")
	ran := filepath.Join(filepath.Dir(r.calls), "glint-ran")
	glint := filepath.Join(filepath.Dir(r.calls), "bin", "glint")
	writeTestFile(t, glint, "#!/bin/sh\ntouch '"+ran+"'\nprintf '%s' '{\"summary\":{\"total\":0},\"issues\":[]}'\n")
	if err := os.Chmod(glint, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, stderr, _ := r.done(t, options{}); code == 0 || !strings.Contains(stderr, "graft gate failed") {
		t.Fatalf("red gate: code=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Fatalf("glint ran after a red gate: %v", err)
	}
}

func TestTailParsesThroughOwnParsers(t *testing.T) {
	t.Parallel()
	o, err := parseArgs([]string{"show", "change", "--tail", "3"})
	if err != nil || !o.tailSet || o.tail != 3 {
		t.Fatalf("parseArgs(show change --tail 3) = tail %d set %v, error %v; want tail 3", o.tail, o.tailSet, err)
	}
}

func TestNoGateRejectsFlagAsReason(t *testing.T) {
	t.Parallel()
	args := []string{"done", "change", "--no-gate", "--check", "y"}
	o, err := parseArgs(args)
	if err == nil || !strings.Contains(err.Error(), "--no-gate needs a reason") {
		t.Fatalf("parseArgs(%q) = no-gate %q, error %v; want a --no-gate reason error", args, o.noGate, err)
	}
}

// A full reference to the caller's own project closes the ticket there, but the gate checks the caller's worktree,
// in a repository with a main tree and in a bare one.
func TestDoneByFullReferenceGatesCallerWorktree(t *testing.T) {
	for _, bare := range []bool{false, true} {
		t.Run(fmt.Sprintf("bare=%t", bare), func(t *testing.T) {
			r := newGateRepo(t, gateTicket, "test ! -e broken\n")
			base := filepath.Dir(r.root)
			t.Setenv("HOME", base) // git/proj/change names ~/git/proj
			project, wt := filepath.Join(base, "git", "proj"), filepath.Join(base, "wt")
			repo := project
			if bare {
				repo = filepath.Join(base, "bare.git")
				gitTest(t, r.root, "clone", "-q", "--bare", r.root, repo)
				gitTest(t, repo, "worktree", "add", "-q", project, "main")
			} else {
				gitTest(t, r.root, "clone", "-q", r.root, project)
			}
			gitTest(t, repo, "worktree", "add", "-q", wt, "-b", "feature")
			writeTestFile(t, filepath.Join(wt, "broken"), "x\n")
			ticket := filepath.Join(project, "docs", "tasks", filepath.Base(r.path))
			done := func(from string) (int, string) {
				t.Helper()
				t.Chdir(from)
				var out, errOut bytes.Buffer
				code := runMain([]string{"done", "git/proj/change", "--by", "reviewer", "--check", "synthetic check"}, time.Now(), &out, &errOut)
				return code, errOut.String()
			}
			if code, stderr := done(filepath.Join(wt, "docs")); code == 0 || strings.Contains(read(t, ticket), "Статус: готово") {
				t.Fatalf("closed past a red gate of the worktree: code %d, %s", code, stderr)
			}
			if calls := read(t, r.calls); calls != wt+" gate\n" {
				t.Fatalf("graft calls = %q, want one gate in the worktree %s", calls, wt)
			}
			// outside the repository the reference names the project's own tree
			if code, stderr := done(base); code != 0 || !strings.Contains(read(t, ticket), "Статус: готово") {
				t.Fatalf("not closed from outside the repository: code %d, %s", code, stderr)
			}
			if calls := read(t, r.calls); calls != wt+" gate\n"+project+" gate\n" {
				t.Fatalf("graft calls = %q, want the second gate in %s", calls, project)
			}
		})
	}
}
