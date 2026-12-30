package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/proc"
)

// noGateUsage is the error for a bad --no-gate.
const noGateUsage = "--no-gate needs a reason (--no-gate TEXT) and is only valid for done, for a ticket without code edits"

// gateWaitRE matches graft lines about what it waits for (machine queue, lock, load); done repeats them.
var gateWaitRE = regexp.MustCompile(`\bwait(s|ing)\b`)

// gateNotWaitRE matches lines that say graft does not wait.
var gateNotWaitRE = regexp.MustCompile(`\b(not|no longer) waiting\b`)

// gateWaitVaryRE matches the parts of a wait line that change as the queue moves: numbers and times.
var gateWaitVaryRE = regexp.MustCompile(`[0-9][0-9.:T+-]*`)

// gateWaitWidth is the most characters of a wait line done repeats.
const gateWaitWidth = 200

// gateWaitDelay bounds the wait for graft's output to close after graft exits: a background child does not hold done.
const gateWaitDelay = 5 * time.Second

// gateStopGrace is how long graft gate's process group has to exit after a forwarded signal before SIGKILL.
var gateStopGrace = 10 * time.Second

// doneChecks holds the results of done's checks for the journal line.
type doneChecks struct {
	glintFindings int
	glintNew      int
	glintIssues   []glintFinding
	glintOwn      []string // the tickets of the high and critical ones
	gate          string
	notes         string // the notes the journal got while the checks ran
}

// graftGate runs the project's full check before a ticket closes: graft gate in the code tree when its root has
// .graft.yaml, unless everything in the tree has already passed one (passedCheck). Nothing guesses whether the ticket
// touched code: only an explicit --no-gate TEXT skips the check of a tree that has not passed. It returns the text for the done line; a red or interrupted gate returns a nonzero code and a short summary.
func graftGate(root string, t *task, o options, errout io.Writer) (string, int) {
	if root == "" {
		return "", 0
	}
	if _, err := os.Stat(filepath.Join(root, ".graft.yaml")); errors.Is(err, os.ErrNotExist) {
		return "", 0
	} else if err != nil {
		return "", fail(errout, fmt.Errorf("inspect .graft.yaml: %w", err))
	}
	if o.noGateSet {
		return "гейт пропущен: " + markedJournalTextFor(o, "--no-gate", o.noGate), 0
	}
	passed, err := passedCheck(root)
	if err != nil {
		fmt.Fprintf(errout, "tk: cannot tell whether this code has already passed a check, running graft gate: %v\n", err)
	} else if passed != "" {
		return passed, 0
	}
	path, err := exec.LookPath("graft")
	if err != nil {
		return "", fail(errout, fmt.Errorf("find graft in PATH: %w", err))
	}
	by, timeout := o.by, o.planLimit()
	logPath, err := gateLogPath(root, t.slug)
	if err != nil {
		return "", fail(errout, err)
	}
	log, err := os.Create(logPath)
	if err != nil {
		return "", fail(errout, fmt.Errorf("create graft gate output: %w", err))
	}
	defer log.Close()
	out := &gateOutput{log: log, errout: errout}
	head, headErr := cleanHead(root)
	started := time.Now()
	stopped, err := runGraftGate(path, root, out, timeout)
	elapsed := time.Since(started).Round(time.Second)
	out.flush()
	if stopped != nil {
		fmt.Fprintf(errout, "tk: graft gate stopped by %s after %s; the ticket stays open; output: %s\n", stopped, elapsed, logPath)
		return "", exitNone
	}
	if err == nil {
		if err := errors.Join(headErr, writeGatePass(root, head)); err != nil {
			fmt.Fprintf(errout, "tk: this green graft gate will not count for the next tickets: %v\n", err)
		}
		return fmt.Sprintf("graft gate: ok, %s", elapsed), 0
	}
	code := 1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	summary := out.last
	if summary == "" {
		summary = firstLine(err.Error())
	}
	fmt.Fprintf(errout, "tk: graft gate failed (exit %d) after %s: %s\n", code, elapsed, summary)
	fmt.Fprintf(errout, "tk: graft gate output: %s; the ticket stays open\n", logPath)
	gateFailNote(t, by, fmt.Sprintf("graft gate: fail, %s; тикет не закрыт, вывод: %s", elapsed, logPath), errout)
	return "", exitNone
}

// runGraftGate runs graft gate in its own process group, like a plan item. SIGINT and SIGTERM sent to tk go to the
// whole group, so graft does not stay in the machine queue without tk; stopped names the signal then.
func runGraftGate(path, root string, out *gateOutput, timeout time.Duration) (os.Signal, error) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stopped os.Signal
	stopSignal := syscall.SIGTERM
	cmd := exec.CommandContext(ctx, path, "gate")
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = gateWaitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		_, err := proc.StopChildGroup(cmd, gateStopGrace, stopSignal)
		return err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start graft gate: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case err := <-done:
			return stopped, err
		case <-timer.C:
			out.warn(fmt.Sprintf("tk: graft gate is still running after %s; waiting. If it is stuck, press Ctrl+C to stop it and tk done.\n", timeout))
		case sig := <-signals:
			if stopped == nil {
				stopped = sig
				if s, ok := sig.(syscall.Signal); ok {
					stopSignal = s
				}
				cancel()
			}
		}
	}
}

// gateLogPath is where graft gate's output for a ticket stays: $XDG_STATE_HOME/tk/gate/<project>-<hash>-<slug>.log
// (by default under ~/.local/state), overwritten by the next gate of that ticket in that tree. The project name and
// a hash of the tree root keep the same slug in two projects or worktrees apart.
func gateLogPath(root, slug string) (string, error) {
	dir, err := stateDir("gate")
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(dir, fmt.Sprintf("%s-%x-%s.log", filepath.Base(root), sum[:4], slug)), nil
}

// stateDir is a folder of tk under $XDG_STATE_HOME (by default ~/.local/state), created when absent.
func stateDir(name string) (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find the state directory: %w", err)
		}
		dir = filepath.Join(home, ".local", "state")
	}
	dir = filepath.Join(dir, "tk", name)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return "", fmt.Errorf("create the state directory: %w", err)
	}
	return dir, nil
}

// gateFailNote journals a red gate under the folder lock: the ticket stays open, the check is still visible.
func gateFailNote(t *task, by, text string, errout io.Writer) {
	release, err := lockTasks(filepath.Dir(t.path))
	if err != nil {
		fmt.Fprintf(errout, "tk: graft gate result not journaled: %v\n", err)
		return
	}
	defer release()
	current, err := os.ReadFile(t.path)
	if err == nil {
		err = writeTask(t.path, journal(string(current), journalNoteLine(time.Now().Format("2006-01-02 15:04"), by, text)))
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: graft gate result not journaled: %v\n", err)
	}
}

// gateOutput writes all of graft gate's output to its log; wait lines also go to done's stderr, shortened and
// only when the kind of wait changes, not on every move of the queue.
type gateOutput struct {
	mu       sync.Mutex
	log      io.Writer
	errout   io.Writer
	partial  []byte
	last     string
	lastWait string
}

func (g *gateOutput) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, err := g.log.Write(p); err != nil {
		return 0, err
	}
	g.partial = append(g.partial, p...)
	for {
		i := bytes.IndexByte(g.partial, '\n')
		if i < 0 {
			break
		}
		g.line(string(g.partial[:i]))
		g.partial = g.partial[i+1:]
	}
	return len(p), nil
}

func (g *gateOutput) line(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	g.last = line
	if !gateWaitRE.MatchString(line) || gateNotWaitRE.MatchString(line) {
		return
	}
	kind := gateWaitKind(line)
	if kind == g.lastWait {
		return
	}
	g.lastWait = kind
	fmt.Fprintf(g.errout, "tk: graft gate waits: %s\n", shortLine(line, gateWaitWidth))
}

// gateWaitKind is a wait line without what changes as the queue moves: who is ahead and the numbers.
func gateWaitKind(line string) string {
	if head, _, found := strings.Cut(line, " behind "); found {
		line = head
	}
	return gateWaitVaryRE.ReplaceAllString(line, "#")
}

// shortLine cuts line to at most width characters, marking the cut with an ellipsis.
func shortLine(line string, width int) string {
	if utf8.RuneCountInString(line) <= width {
		return line
	}
	runes := []rune(line)
	return string(runes[:width-1]) + "…"
}

func (g *gateOutput) warn(text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fmt.Fprint(g.errout, text)
}

func (g *gateOutput) flush() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.partial) > 0 {
		g.line(string(g.partial))
		g.partial = nil
	}
}
