package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/aiseeq/akit/v2/taskstate"
)

// The outcomes of tk signal, the first word of its line.
const (
	signalCreated = "created"
	signalNoted   = "noted"
	signalTracked = "tracked"
	signalNone    = "none"
)

// validateSignal reads tk signal as a tk new that first looks for an open ticket of the class.
func validateSignal(o *options, pos []string) error {
	if len(pos) != 1 {
		return errors.New("signal needs one CLASS, the beginning of the ticket names")
	}
	if len(o.blocks) > 0 || o.journal {
		return errors.New("signal takes no --blocks and no --journal")
	}
	if o.text == "" && o.title != "" {
		return errors.New("signal: --title is of a new ticket, and without --text none is created")
	}
	note, err := noteLines(o.note)
	if err != nil {
		return err
	}
	o.cmd, o.id, o.signal, o.signalNote, o.note = "new", pos[0], pos[0], note, ""
	if err := validateCommandFlags(o); err != nil {
		return err
	}
	return validateNew(o, pos)
}

// command is the word the caller has typed: inside, tk signal is a tk new.
func (o *options) command() string {
	if o.signal != "" {
		return "signal"
	}
	return o.cmd
}

// ofClass tells the tickets CLASS, CLASS-2 and, as scripts name them, CLASS-1224 or CLASS-20261126-0523 from those that
// only begin with the same words.
func ofClass(slug, class string) bool {
	rest, ok := strings.CutPrefix(slug, class)
	for ok && rest != "" {
		digits := strings.TrimLeft(strings.TrimPrefix(rest, "-"), "0123456789")
		ok = rest[0] == '-' && len(rest)-len(digits) > 1
		rest = digits
	}
	return ok
}

// signalTicket is the ticket of the class that is open, else the one created last; nil — the class has none. The time of
// a ticket is known to the minute, and in one minute CLASS-10 comes after CLASS-2 and CLASS.
func signalTicket(tasks []task, class string) *task {
	before := func(a, b *task) bool {
		return cmp.Or(a.created.Compare(b.created), cmp.Compare(len(a.slug), len(b.slug)), strings.Compare(a.slug, b.slug)) < 0
	}
	var last *task
	for i := range tasks {
		t := &tasks[i]
		if !ofClass(t.slug, class) {
			continue
		}
		if last != nil {
			lastOpen, open := !taskstate.ClosedStatus(last.status), !taskstate.ClosedStatus(t.status)
			if lastOpen != open && lastOpen || lastOpen == open && before(t, last) {
				continue
			}
		}
		last = t
	}
	return last
}

// answerSignal answers for a class that has an open ticket, and for any class when no ticket may be created; answered is false
// when a new one is due. The lock of the folder is held.
func answerSignal(dir string, o *options, out, errout io.Writer) (answered bool, code int) {
	tasks, err := load(dir)
	if err != nil {
		return true, fail(errout, err)
	}
	last := signalTicket(tasks, o.signal)
	if last != nil && !taskstate.ClosedStatus(last.status) {
		return true, noteSignal(*last, *o, out, errout)
	}
	if o.text == "" {
		return true, printSignal(out, errout, signalNone, last)
	}
	for n := 2; nameTaken(tasks, o.id); n++ {
		o.id = o.signal + "-" + strconv.Itoa(n)
	}
	return false, 0
}

// noteSignal leaves a ticket under git alone: a note would be an edit in the main tree that nobody commits.
func noteSignal(t task, o options, out, errout io.Writer) int {
	outcome := signalNoted
	tracked, err := fileTracked(t.path)
	if err != nil {
		return fail(errout, err)
	}
	if tracked {
		outcome = signalTracked
	} else {
		o.note = o.signalNote
		if code := addNote(t, o, io.Discard, errout); code != 0 {
			return code
		}
	}
	return printSignal(out, errout, outcome, &t)
}

func printSignal(out, errout io.Writer, outcome string, t *task) int {
	if t == nil {
		fmt.Fprintln(out, outcome)
		return 0
	}
	path, err := filepath.Abs(t.path)
	if err != nil {
		return fail(errout, err)
	}
	fmt.Fprintln(out, outcome, t.slug, path)
	return 0
}

// signalOpen is answerSignal before the draft of a new ticket is checked: a class with an open one needs no check. A
// command other than tk signal is never answered.
func signalOpen(dir string, o *options, out, errout io.Writer) (answered bool, code int) {
	if o.signal == "" {
		return false, 0
	}
	release, err := lockTasks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if o.text != "" {
			return false, 0
		}
		return true, printSignal(out, errout, signalNone, nil)
	}
	if err != nil {
		return true, fail(errout, err)
	}
	defer release()
	return answerSignal(dir, o, out, errout)
}

func fileTracked(path string) (bool, error) {
	dir, name := filepath.Split(path)
	cmd := exec.Command("git", "-C", dir, "ls-files", "--", ":(literal)"+name)
	// A hook of git names its own repository in GIT_DIR and the like. All GIT_* go and not only what
	// gitroot.CleanLocalEnv takes off: any output here means a tracked file, so GIT_TRACE would answer for git, and
	// GIT_LITERAL_PATHSPECS would turn :(literal) into a part of the name.
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") }), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err == nil {
		return len(out) > 0, nil
	}
	if strings.Contains(string(out), "not a git repository") {
		return false, nil
	}
	return false, fmt.Errorf("is %s under git: %w: %s", path, err, strings.TrimSpace(string(out)))
}
