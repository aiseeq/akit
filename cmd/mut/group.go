package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/edit"
)

// One admission of the heavy queue serves many mutants: mut asks graft to run mut itself with groupFlag, and that
// inner mut runs the mutants one after another through graft, which lets a command of admitted work past the queue.
// Each test run keeps its own graft exec: it raises a test database of its own and tells of processes killed for
// memory.

// groupFlag starts the inner mut; its value is a group in text form.
const groupFlag = "--group"

// groupTime is how long the inner mut starts new mutants under one admission; the rest queue again, so that other
// work of the queue gets its turn.
const groupTime = 10 * time.Minute

// sinceStart tells how long the group has run; tests replace it.
var sinceStart = time.Since

// maxGroupText keeps the group below the kernel's limit of 128 KiB on one argument.
const maxGroupText = 100_000

// Lines of the inner mut that are not for the user start with groupMark.
const (
	groupMark    = "#mut-group "
	groupStarted = groupMark + "started"
	groupDone    = groupMark + "done "
)

// group is what the inner mut is to do.
type group struct {
	Edits []edit.Edit
	// Many: the caller gave several mutants, so each verdict names its place, even in a group of one.
	Many bool
	// Baselines are those the groups before this one ran.
	Baselines map[string]verdict
	// RedNamed: the tests that fail without the mutant are named already.
	RedNamed bool
}

// encode gives the group as one argument. graft looks for paths and names of commands in the arguments when it
// chooses the machine, and the text of a mutant is none of them.
func (g group) encode() (string, error) {
	var out bytes.Buffer
	zip := gzip.NewWriter(&out)
	if err := errors.Join(gob.NewEncoder(zip).Encode(g), zip.Close()); err != nil {
		return "", fmt.Errorf("encode the group: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(out.Bytes()), nil
}

func decodeGroup(text string) (group, error) {
	var g group
	data, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return g, fmt.Errorf("%s: %w", groupFlag, err)
	}
	zip, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return g, fmt.Errorf("%s: %w", groupFlag, err)
	}
	if err := errors.Join(gob.NewDecoder(zip).Decode(&g), zip.Close()); err != nil {
		return g, fmt.Errorf("%s: %w", groupFlag, err)
	}
	return g, nil
}

// groupEnd is the inner mut's last line: how many mutants it judged and with what result.
type groupEnd struct {
	Done      int
	Code      int // the exit code mut would have after these mutants
	Stopped   bool
	Baselines map[string]verdict
	RedNamed  bool
}

// groupCanContinue reports whether the group starts one more mutant: the first one always, others within groupTime.
func groupCanContinue(done int, elapsed time.Duration) bool {
	return done == 0 || elapsed < groupTime
}

// runInner judges the mutants of the group. Its own exit code is 0 whatever the verdicts are: for graft the group
// has run, and the result is in groupEnd.
func (r *runner) runInner(text string) int {
	g, err := decodeGroup(text)
	if err != nil {
		fmt.Fprintf(r.stdout, "error: %v\n", err)
		return 2
	}
	fmt.Fprintln(r.stdout, groupStarted)
	start := time.Now()
	r.many, r.redNamed = g.Many, g.RedNamed
	maps.Copy(r.baselines, g.Baselines)
	done := r.judge(g.Edits, func(done int) bool { return groupCanContinue(done, sinceStart(start)) })
	end, err := json.Marshal(groupEnd{Done: done, Code: r.exitCode(), Stopped: r.stopped, Baselines: r.baselines, RedNamed: r.redNamed})
	if err != nil {
		fmt.Fprintf(r.stdout, "error: %v\n", err)
		return 2
	}
	fmt.Fprintf(r.stdout, "%s%s\n", groupDone, end)
	return 0
}

// queueGroups runs the mutants in groups, one admission each.
func (r *runner) queueGroups(o opts, graftPath string, edits []edit.Edit) error {
	if !slices.ContainsFunc(edits, func(e edit.Edit) bool { _, err := prepare(e); return err == nil }) {
		r.judge(edits, nil) // none fits its file, so no test is to run
		return nil
	}
	inner, err := self()
	if err != nil {
		return fmt.Errorf("find mut itself: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("find the current folder: %w", err)
	}
	named := make([]edit.Edit, len(edits))
	for i, e := range edits {
		named[i] = e.Relative(cwd) // the tree may lie elsewhere on the other machine
	}
	for len(named) > 0 && !r.stopped {
		g := group{Edits: named, Many: r.many, Baselines: r.baselines, RedNamed: r.redNamed}
		text, err := g.encode()
		for ; err == nil && len(text) > maxGroupText; text, err = g.encode() {
			switch {
			case len(g.Baselines) > 0: // the group runs them again
				g.Baselines = nil
			case len(g.Edits) > 1:
				g.Edits = g.Edits[:len(g.Edits)/2]
			default:
				return fmt.Errorf("%s: the mutant is too long for one command", g.Edits[0].Files[0])
			}
		}
		if err != nil {
			return err
		}
		argv := slices.Concat(o.groupArgs(), []string{"--", inner}, o.innerArgs(), []string{groupFlag, text, "--"}, o.testArgs)
		cmd := exec.Command(graftPath, argv...)
		cmd.Env = withoutAdmitted(os.Environ())
		done, wrote := r.runGroup(cmd)
		// Tests that write into the tree run on the other machine in vain, and so would the next group.
		o.local = o.local || wrote
		named = named[min(done, len(named)):]
	}
	return nil
}

// self is the command that starts this mut. A bare name is looked up on the machine graft chooses.
func self() (string, error) {
	if !strings.ContainsRune(os.Args[0], filepath.Separator) {
		return os.Args[0], nil
	}
	return os.Executable()
}

// runGroup passes on what the inner mut prints and returns how many mutants it judged.
// wrote: the tests wrote into the tree on the other machine, and graft ran the group once more on this one. A group
// that graft repeats for another reason, its use of Git, stays on the other machine.
func (r *runner) runGroup(cmd *exec.Cmd) (done int, wrote bool) {
	started, ended := false, false
	reason := "" // what the inner mut printed last before it started: its own error goes to stdout
	var end groupEnd
	run := runRelayed(cmd, r.sigc, func(line []byte) {
		text := string(line)
		switch {
		case text == groupStarted:
			if started {
				fmt.Fprintln(r.stdout, "graft repeats the group, only the verdicts below count")
			}
			started, ended, end = true, false, groupEnd{} // what the first run said does not hold for the second
		case strings.HasPrefix(text, groupDone):
			ended = json.Unmarshal([]byte(strings.TrimPrefix(text, groupDone)), &end) == nil
		case started:
			fmt.Fprintln(r.stdout, text)
		case strings.TrimSpace(text) != "":
			reason = text
		}
	}, r.stderr)
	exit := ""
	if run.err != nil {
		exit = run.err.Error()
	} else if run.sig == nil {
		exit = fmt.Sprintf("exit %d: %s", cmd.ProcessState.ExitCode(), refusal(run.stderr+"\n"+reason))
	}
	switch {
	case run.sig != nil:
		if end.Done == 0 {
			fmt.Fprintln(r.stdout, run.interrupted())
		}
		r.count(signalStatus(run.sig))
		r.stopped = true
	case ended && end.Done > 0:
		r.count(end.Code)
		maps.Copy(r.baselines, end.Baselines)
		r.redNamed, r.stopped = end.RedNamed, r.stopped || end.Stopped
	default:
		what := "did not start"
		if started {
			what = "broke off"
		}
		fmt.Fprintf(r.stdout, "error: the group run %s, %s\n", what, exit)
		r.hadError, r.stopped = true, true
	}
	return end.Done, strings.Contains(run.stderr, " wrote files there: ")
}
