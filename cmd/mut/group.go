package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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

// maxGroupText keeps the group below the kernel's limit of 128 KiB on one argument.
const maxGroupText = 100_000

// Lines of the inner mut that are not for the user start with groupMark.
const (
	groupMark    = "#mut-group "
	groupStarted = groupMark + "started"
	groupMutant  = groupMark + "mutant " // with the number of the mutant about to go into its file
	groupDone    = groupMark + "done "
)

// group is what the inner mut is to do.
type group struct {
	Edits []edit.Edit
	// Many: the caller gave several mutants, so each verdict names its place, even in a group of one.
	Many bool
	// Baseline is the run without a mutant, if a group before this one needed it.
	Baseline *verdict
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
	Done     int
	Code     int // the exit code mut would have after these mutants
	Stopped  bool
	Baseline *verdict
	RedNamed bool
}

// runInner judges the mutants of the group. Its own exit code is 0 whatever the verdicts are: for graft the group
// has run, and the result is in groupEnd.
func runInner(o opts, graft graftCall, sigc <-chan os.Signal, stdout io.Writer) int {
	g, err := decodeGroup(o.group)
	if err != nil {
		fmt.Fprintf(stdout, "error: %v\n", err)
		return 2
	}
	fmt.Fprintln(stdout, groupStarted)
	start := time.Now()
	r := runner{graft: graft, args: o.testArgs, sigc: sigc, stdout: stdout, many: g.Many, baseline: g.Baseline, redNamed: g.RedNamed}
	done := r.judge(g.Edits, func(done int) bool {
		if done > 0 && time.Since(start) >= groupTime {
			return false
		}
		fmt.Fprintf(stdout, "%s%d\n", groupMutant, done)
		return true
	})
	end, err := json.Marshal(groupEnd{Done: done, Code: r.exitCode(), Stopped: r.stopped, Baseline: r.baseline, RedNamed: r.redNamed})
	if err != nil {
		fmt.Fprintf(stdout, "error: %v\n", err)
		return 2
	}
	fmt.Fprintf(stdout, "%s%s\n", groupDone, end)
	return 0
}

// queueGroups runs the mutants in groups, one admission each. It returns the mutants left to run one by one: all
// that remain when the inner mut did not start, as when the machine has an older mut.
func (r *runner) queueGroups(o opts, graftPath string, edits []edit.Edit) []edit.Edit {
	noGroup := func(why string) []edit.Edit {
		fmt.Fprintf(os.Stderr, "mut: no group run (%s), the mutants queue one by one\n", why)
		return edits
	}
	inner, err := self()
	if err != nil {
		return noGroup(err.Error())
	}
	cwd, err := os.Getwd()
	if err != nil {
		return noGroup(err.Error())
	}
	for len(edits) > 0 && !r.stopped {
		named := make([]edit.Edit, len(edits))
		for i, e := range edits {
			named[i] = e.Relative(cwd)
		}
		text, err := group{Edits: named, Many: r.many, Baseline: r.baseline, RedNamed: r.redNamed}.encode()
		if err != nil {
			return noGroup(err.Error())
		}
		if len(text) > maxGroupText {
			return noGroup("the mutants are too long for one command")
		}
		files := originals(edits)
		if !slices.ContainsFunc(files, func(f *mutation) bool { return f != nil }) { // such mutants run no test
			return edits
		}
		argv := slices.Concat(o.groupArgs(), []string{"--", inner}, o.innerArgs(), []string{groupFlag, text, "--"}, o.testArgs)
		cmd := exec.Command(graftPath, argv...)
		cmd.Env = withoutAdmitted(os.Environ())
		done, repeated, why := r.runGroup(cmd, edits, files)
		if why != "" {
			return noGroup(why)
		}
		// Tests that write into the tree run on the other machine in vain, and so would the next group.
		o.local = o.local || repeated
		edits = edits[min(done, len(edits)):]
	}
	return nil
}

// originals gives the file of each edit as it is now, nil for an edit that does not fit its file. The edits of one
// file share its first mutation: the bytes of each would take as many copies of the file.
func originals(edits []edit.Edit) []*mutation {
	files := make([]*mutation, len(edits))
	byPath := map[string]*mutation{}
	for i, e := range edits {
		if m, err := prepare(e); err == nil { // judge tells the error of such an edit
			if byPath[m.path] == nil {
				byPath[m.path] = m
			}
			files[i] = byPath[m.path]
		}
	}
	return files
}

// self is the command that starts this mut. A bare name is looked up on the machine graft chooses.
func self() (string, error) {
	if !strings.ContainsRune(os.Args[0], filepath.Separator) {
		return os.Args[0], nil
	}
	return os.Executable()
}

// runGroup passes on what the inner mut prints and returns how many mutants it judged, or why it did not start.
// repeated: the tests wrote into the tree on the other machine, and graft ran the group once more on this one.
// It puts back a file the inner mut had no time to restore: graft may have killed it together with the tests. An
// inner mut that came to its end has restored its files or told why not.
func (r *runner) runGroup(cmd *exec.Cmd, edits []edit.Edit, files []*mutation) (done int, repeated bool, notStarted string) {
	started, ended := false, false
	current := -1
	reason := "" // what the inner mut printed last before it started: its own error goes to stdout
	var end groupEnd
	run := runRelayed(cmd, r.sigc, func(line []byte) {
		text := string(line)
		switch {
		case text == groupStarted:
			if started {
				repeated = true
				fmt.Fprintln(r.stdout, "graft repeats the group on this machine, its verdicts count")
			}
			started, ended, current, end = true, false, -1, groupEnd{} // what the first run said does not hold for the second
		case strings.HasPrefix(text, groupMutant):
			if n, err := strconv.Atoi(strings.TrimPrefix(text, groupMutant)); err == nil && n < len(edits) {
				current = n
			}
		case strings.HasPrefix(text, groupDone):
			ended = json.Unmarshal([]byte(strings.TrimPrefix(text, groupDone)), &end) == nil
		case started:
			fmt.Fprintln(r.stdout, text)
		case strings.TrimSpace(text) != "":
			reason = text
		}
	})
	if !ended && current >= 0 {
		r.putBack(files[current], edits[current])
	}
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
		r.baseline, r.redNamed, r.stopped = end.Baseline, end.RedNamed, r.stopped || end.Stopped
	case started:
		fmt.Fprintf(r.stdout, "error: the group run broke off, %s\n", exit)
		r.hadError, r.stopped = true, true
	case !r.stopped:
		return 0, repeated, exit
	}
	return end.Done, repeated, ""
}

// putBack restores the file of the mutant the group broke off at; a file that stays as it is ends the run.
func (r *runner) putBack(f *mutation, e edit.Edit) {
	if f == nil {
		return
	}
	if err := restoreMutant(f, e); err != nil {
		fmt.Fprintf(r.stdout, "error: %v\n", err)
		r.hadError, r.stopped = true, true
	}
}

// restoreMutant restores the file if it holds the mutant, and tells of a file that someone else has changed.
func restoreMutant(f *mutation, e edit.Edit) error {
	current, err := os.ReadFile(f.path)
	if err != nil {
		return fmt.Errorf("read %s after the group: %w", f.path, err)
	}
	if bytes.Equal(current, f.original) {
		return nil
	}
	if !bytes.Equal(current, e.Apply(f.original)) {
		return errors.New(notRestored(f.path, sourceCopy(f.original)))
	}
	if err := restore(f.path, f.original, f.mode, f.mtime); err != nil {
		return fmt.Errorf("restore %s: %w", f.path, err)
	}
	return nil
}
