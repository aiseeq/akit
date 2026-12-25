// mut — проверить тесты одним мутантом, затем вернуть файл к исходному виду.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aiseeq/akit/v2/clihelp"
	"github.com/aiseeq/akit/v2/edit"
	"github.com/aiseeq/akit/v2/internal/cliout"
	"github.com/aiseeq/akit/v2/proc"
)

const usage = `mut — run Go tests against one or more temporary source mutations.

Usage:
  mut OLD NEW FILE -- <go test arguments>
  mut [-F SPEC] -- <go test arguments>

Each SEARCH/REPLACE block is an independent mutant based on the original file.
The baseline run and each mutant test run go under graft exec --heavy, so mut itself needs no outer graft exec.
All mutants of a call run one after another under one admission of the heavy queue, on the machine graft chooses;
mutants not started within 10 minutes of the admission queue again.
Two muts in one Git tree (or Go module) take turns: the later one says so on stderr and waits, or is an error under
an outer graft exec --heavy.
Output: killed (the mutant fails a test), survived (tests pass; skipped ones are
named, and a survivor whose only passes were parents of skipped subtests says so),
or error (also when every test that ran was skipped, with the reason, and when the run was stopped from outside).
Tests that fail without the mutant do not count for it and are named once, after the first killed mutant.
Exit: 0 all killed, 1 at least one survived, 2 an error, also in writing the answer; 130/143/129 on
SIGINT/SIGTERM/SIGHUP. Build errors are included in the verdict, up to 5 lines.
The tests run without go test's own time limit unless -timeout is given, here or in GOFLAGS;
a package stopped at the limit, with the mutant or without it, is an error, not a killed mutant.
The mutated file is restored with its original bytes, mode, and modification time: after the run, at once on a
signal, and soon after a SIGKILL of mut.
If it changed during the run, mut reverts its change when that is unambiguous, and runs no more mutants.
Vet errors are reported as build failed (exit 2); a mutant outside the test packages survives.

  -F SPEC       read blocks from SPEC; "-" or no -F reads stdin when it is not a terminal
  --test-db     tests need the project's test database: run them as graft exec --heavy --test-db,
                which raises the database of the graft test_db section and passes its DSN
  --env NAME    pass the caller's variable NAME to the tests (repeatable): graft exec --heavy --env NAME,
                since a run moved to another machine gets only the variables named this way
  --local       only for tests that need this machine (its files, sockets, services): graft exec --heavy --local
                keeps the runs here where remote_heavy would move them; the queue is no shorter with it
  --past-load REASON
                pass the CPU load limits of the heavy queue: graft exec --heavy --past-load REASON;
                for the whole group; REASON names the authorization, it must not be blank or
                start with "-"; no effect on a run remote_heavy moved to another machine: add --local
  -h            show this help
  --help-json   print machine-readable help

` + edit.SpecHelp

const (
	exitInterrupt = 130
	exitTerminate = 143
	exitHangup    = 129
)

type opts struct {
	spec       string
	positional []string
	testArgs   []string
	testDB     bool
	local      bool
	pastLoad   string
	env        []string
	group      string // the inner mut's work, see groupFlag
}

// graftArgs — аргументы graft для базы и каждого мутанта, до "--".
func (o *opts) graftArgs() []string {
	args := o.placeArgs(o.local)
	if o.testDB {
		args = append(args, "--test-db")
	}
	return o.withEnv(args)
}

// groupArgs is graftArgs for a whole group. Its test runs raise a database each, on this machine.
func (o *opts) groupArgs() []string {
	return o.withEnv(o.placeArgs(o.local || o.testDB))
}

func (o *opts) placeArgs(local bool) []string {
	args := []string{"exec", "--heavy"}
	if o.pastLoad != "" {
		args = append(args, "--past-load", o.pastLoad)
	}
	if local {
		args = append(args, "--local")
	}
	return args
}

// innerArgs are the caller's flags the inner mut needs for its test runs.
func (o *opts) innerArgs() []string {
	var args []string
	if o.local {
		args = append(args, "--local")
	}
	if o.testDB {
		args = append(args, "--test-db")
	}
	return o.withEnv(args)
}

func (o *opts) withEnv(args []string) []string {
	for _, name := range o.env {
		args = append(args, "--env", name)
	}
	return args
}

type event struct{ Action, Package, ImportPath, Test, Output, FailedBuild string }
type verdict struct {
	Text     string
	Code     int
	Killed   bool
	Memory   bool
	Failures []failure
	// Passed names the tests and subtests that passed in the packages that failed, each as testKey gives it.
	Passed []string
	// Stop: the file is not as it was or someone else works on it, so no more mutants are to run.
	Stop bool
}
type failure struct {
	PackageName string
	TestName    string
	Output      string
	// Failed names what failed in this test: itself and its subtests.
	Failed []string
}

func testKey(pkg, test string) string { return pkg + "\x00" + test }

func verdictOf(text string, code int, killed bool) verdict {
	return verdict{Text: text, Code: code, Killed: killed}
}

func main() { cliout.Run("mut", 2, runMain) }

func runMain(stdout io.Writer) int {
	if len(os.Args) == 2 && os.Args[1] == keeperFlag {
		return keep(os.Stdin)
	}
	o, err := parseArgs(os.Args[1:])
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if errors.Is(err, errHelpJSON) {
		if err := clihelp.Print(stdout, machineHelp); err != nil {
			fmt.Fprintf(os.Stderr, "mut: write help: %v\n", err)
			return 2
		}
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mut: %v\n(mut -h for usage)\n", err)
		return 2
	}
	return run(o, os.Stdin, stdout)
}

var errHelp = errors.New("help")
var errHelpJSON = errors.New("help json")
var machineHelp = func() clihelp.Help {
	help := clihelp.NewRoot("mut", []string{"-h", "--help", "--help-json", "-F", "--test-db", "--env", "--local", "--past-load"}, []string{"-F", "--env", "--past-load"}, "args", "run Go tests against source mutations")
	return help
}()

func mutHelpError(arg string) error {
	if arg == "--help-json" {
		return errHelpJSON
	}
	return errHelp
}

func parseArgs(args []string) (opts, error) {
	var o opts
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			o.testArgs = args[i+1:]
			break
		}
		switch a {
		case "-h", "--help", "--help-json":
			return o, mutHelpError(a)
		case "--test-db":
			o.testDB = true
		case "--local":
			o.local = true
		default:
			if !strings.HasPrefix(a, "-") {
				o.positional = append(o.positional, a)
				continue
			}
			name, value, inline := strings.Cut(a, "=")
			if !inline && i+1 < len(args) {
				value = args[i+1]
			}
			if err := o.setValue(a, name, value, inline || i+1 < len(args)); err != nil {
				return o, err
			}
			if !inline {
				i++
			}
		}
	}
	if len(o.testArgs) == 0 {
		return o, errors.New("missing -- <go test arguments>")
	}
	if o.spec != "" && len(o.positional) != 0 {
		return o, errors.New("-F and OLD NEW FILE together; pick one")
	}
	if o.spec == "" && len(o.positional) != 0 && len(o.positional) != 3 {
		return o, errors.New("need OLD NEW FILE")
	}
	return o, nil
}

// setValue принимает флаг со значением, записанный в arg как "name value" или "name=value".
func (o *opts) setValue(arg, name, value string, has bool) error {
	var what string
	var set func(string) error
	switch name {
	case groupFlag:
		what, set = "a group", func(value string) error { o.group = value; return nil }
	case "-F":
		what, set = "a value", o.setSpec
	case "--env":
		what, set = "a variable name", o.addEnv
	case "--past-load":
		what, set = "a reason", o.setPastLoad
	default:
		return fmt.Errorf("unknown flag %s", arg)
	}
	if !has {
		return fmt.Errorf("%s needs %s", name, what)
	}
	return set(value)
}

func (o *opts) setSpec(spec string) error {
	o.spec = spec
	return nil
}

// setPastLoad отвергает то же, что graft: его отказ пришёл бы уже после правки файла.
func (o *opts) setPastLoad(reason string) error {
	if strings.TrimSpace(reason) == "" || strings.HasPrefix(reason, "-") {
		return fmt.Errorf("--past-load %q: want a reason, not blank and not starting with -", reason)
	}
	o.pastLoad = reason
	return nil
}

// addEnv принимает имя переменной вызывающего; значение берёт graft, а заданная
// здесь NAME=VALUE разошлась бы с тем, что видит graft.
func (o *opts) addEnv(name string) error {
	if !validEnvName(name) {
		return fmt.Errorf("--env %q: want a variable name like FOO_BAR", name)
	}
	o.env = append(o.env, name)
	return nil
}

func validEnvName(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for _, c := range name {
		if c != '_' && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// loadEdits — мутанты из OLD NEW FILE или из спеки (файл, "-" или stdin не с терминала).
func loadEdits(o opts, stdin io.Reader) ([]edit.Edit, error) {
	if len(o.positional) == 3 {
		if o.positional[0] == "" {
			return nil, errors.New("OLD is empty")
		}
		return []edit.Edit{{Old: o.positional[0], New: o.positional[1], Files: []string{o.positional[2]}, Want: 1, Origin: "OLD"}}, nil
	}
	r := stdin
	if o.spec != "" && o.spec != "-" {
		f, err := os.Open(o.spec)
		if err != nil {
			return nil, fmt.Errorf("read spec: %w", err)
		}
		defer f.Close()
		r = f
	}
	if o.spec == "" {
		if f, ok := stdin.(*os.File); ok {
			if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
				return nil, errors.New("no spec on stdin")
			}
		}
	}
	return edit.ParseSpec(r)
}

func run(o opts, stdin io.Reader, stdout io.Writer) int {
	var edits []edit.Edit
	var err error
	if o.group == "" {
		if edits, err = loadEdits(o, stdin); err != nil {
			fmt.Fprintf(stdout, "error: %v\n", err)
			return 2
		}
	}
	graftPath, err := exec.LookPath("graft")
	if err != nil {
		fmt.Fprintf(stdout, "error: graft not found: %v\n", err)
		return 2
	}
	if o.group == "" { // the inner mut gets them ready
		goFlags, err := exec.Command("go", "env", "GOFLAGS").Output()
		if err != nil {
			fmt.Fprintf(stdout, "error: go env GOFLAGS: %v\n", err)
			return 2
		}
		o.testArgs = testArgs(o.testArgs, string(goFlags))
	}
	// Сигналы ловятся на весь вызов: пришедший между правкой и прогоном не должен убить mut до отката.
	sigc := make(chan os.Signal, 2)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigc)
	graft := graftCall{argv: append([]string{graftPath}, o.graftArgs()...)}
	if o.group != "" {
		graft.admitted = true
		return runInner(o, graft, sigc, stdout)
	}
	// graft treats only a non-empty value as admitted (tasks.AdmittedEnv).
	if os.Getenv("GRAFT_ADMITTED") != "" {
		fmt.Fprintln(os.Stderr, "mut: outer graft exec --heavy is unnecessary; mut queues by itself")
	}
	locks, err := lockTrees(edits, sigc)
	if err != nil {
		fmt.Fprintf(stdout, "error: %v\n", err)
		if stopped, ok := errors.AsType[signalError](err); ok {
			return signalStatus(stopped.sig)
		}
		return 2
	}
	defer closeAll(locks)
	r := runner{graft: graft, args: o.testArgs, sigc: sigc, stdout: stdout, many: len(edits) > 1, keeper: keeper{locks: locks}}
	defer r.keeper.end()
	r.judge(r.queueGroups(o, graftPath, edits), nil)
	return r.exitCode()
}

// runner judges mutants and keeps what the exit code depends on.
type runner struct {
	graft    graftCall
	args     []string
	sigc     <-chan os.Signal
	stdout   io.Writer
	many     bool // each verdict names its place
	baseline *verdict
	redNamed bool // the tests that fail without the mutant are named
	keeper   keeper

	survived, hadError bool
	signal             int  // the exit code of the signal that ended the run
	stopped            bool // no more mutants are to run
}

// judge runs the mutants one after another while more, if given, allows the next one, and returns how many it ran.
func (r *runner) judge(edits []edit.Edit, more func(done int) bool) int {
	for i, e := range edits {
		if r.stopped || more != nil && !more(i) {
			return i
		}
		v, line := r.mutant(e)
		if r.many {
			fmt.Fprintf(r.stdout, "%s:%d %s\n", e.Files[0], line, v.Text)
		} else {
			fmt.Fprintln(r.stdout, v.Text)
		}
		if v.Killed && r.baseline != nil && len(r.baseline.Failures) > 0 && !r.redNamed {
			fmt.Fprintf(r.stdout, "fail without the mutant too: %s\n", failureNames(r.baseline.Failures))
			r.redNamed = true
		}
		r.count(v.Code)
		r.survived = r.survived || strings.HasPrefix(v.Text, "survived:")
		r.stopped = r.stopped || v.Stop
	}
	return len(edits)
}

// count adds the exit code of a mutant or of a group to the run's.
func (r *runner) count(code int) {
	switch code {
	case 0:
	case 1:
		r.survived = true
	case exitInterrupt, exitTerminate, exitHangup:
		r.signal, r.stopped = code, true
	default:
		r.hadError = true
	}
}

func (r *runner) exitCode() int {
	switch {
	case r.signal != 0:
		return r.signal
	case r.hadError:
		return 2
	case r.survived:
		return 1
	}
	return 0
}

// testArgs adds what mut needs to the caller's go test arguments. The time limit of go test is off unless the
// caller set one: in goFlags, which a run moved to another machine would not see, or in args, whose value go
// takes as the last one. A leading -C stays first: go takes it nowhere else.
func testArgs(args []string, goFlags string) []string {
	chdir := chdirArgs(args)
	out := slices.Clone(args[chdir:])
	hasJSON, hasCount := false, false
	timeout := "-timeout=0"
	for f := range strings.FieldsSeq(goFlags) {
		f = strings.Trim(f, `"'`)
		name, value, _ := strings.Cut(strings.TrimLeft(f, "-"), "=")
		if strings.HasPrefix(f, "-") && strings.TrimPrefix(name, "test.") == "timeout" {
			timeout = "-timeout=" + value
		}
	}
	for _, a := range out {
		if a == "-args" || a == "--args" { // what follows is for the test binary
			break
		}
		if a == "-json" {
			hasJSON = true
		}
		if a == "-count" || strings.HasPrefix(a, "-count=") {
			hasCount = true
		}
	}
	if !hasJSON {
		out = append([]string{"-json"}, out...)
	}
	if !hasCount {
		out = append([]string{"-count=1"}, out...)
	}
	return slices.Concat(args[:chdir], []string{timeout}, out)
}

// chdirArgs is how many of the first arguments are go's -C flag with its folder.
func chdirArgs(args []string) int {
	if len(args) == 0 {
		return 0
	}
	name, _, hasValue := strings.Cut(args[0], "=")
	switch {
	case name != "-C" && name != "--C":
		return 0
	case hasValue:
		return 1
	}
	return min(2, len(args))
}

// baselineCheck tells a mutant killed by the tests from tests that fail without it as well.
func (r *runner) baselineCheck(result verdict) verdict {
	if !result.Killed {
		return result
	}
	if r.baseline == nil {
		b := runTests(r.graft, r.args, r.sigc)
		r.baseline = &b
	}
	b := *r.baseline
	if b.Code == exitInterrupt || b.Code == exitTerminate || b.Code == exitHangup {
		return verdictOf(fmt.Sprintf("error: interrupted, source restored (%s)", signalName(b.Code)), b.Code, false)
	}
	if b.Code == 2 || b.Memory || result.Memory && b.Killed {
		return verdictOf("error: fails without the mutant: "+b.Text, 2, false)
	}
	if result.Memory {
		if b.Code == 1 {
			return result
		}
		return verdictOf("error: fails without the mutant: "+b.Text, 2, false)
	}
	var novel []failure
	for _, candidate := range result.Failures {
		if b.passes(candidate) {
			novel = append(novel, candidate)
		}
	}
	if len(novel) > 0 {
		first := novel[0]
		var text string
		if first.TestName != "" {
			text = fmt.Sprintf("killed: FAIL %s (%s)", first.TestName, first.PackageName)
		} else {
			message := first.Output
			if message == "" {
				message = "test process failed"
			}
			text = fmt.Sprintf("killed: FAIL %s: %s", first.PackageName, message)
		}
		if len(novel) > 1 {
			text += fmt.Sprintf(" +%d more", len(novel)-1)
		}
		return verdict{Text: text, Killed: true, Failures: novel}
	}
	return verdictOf("error: fails without the mutant: "+b.Text, 2, false)
}

// failureNames lists the failed tests with their packages; a package without a failed test goes by its name.
func failureNames(failures []failure) string {
	tested := map[string]bool{}
	for _, f := range failures {
		tested[f.PackageName] = tested[f.PackageName] || f.TestName != ""
	}
	var names []string
	for _, f := range failures {
		switch {
		case f.TestName != "":
			names = append(names, fmt.Sprintf("%s (%s)", f.TestName, f.PackageName))
		case !tested[f.PackageName]:
			names = append(names, f.PackageName)
		}
	}
	return strings.Join(names, ", ")
}

// passes reports whether what f names passed in the run v. In a package that failed only a test seen to pass did: the
// others failed too or never ran, as after a panic. A test with one red subtest may have another that passed.
func (v verdict) passes(f failure) bool {
	if !slices.ContainsFunc(v.Failures, func(have failure) bool { return have.PackageName == f.PackageName }) {
		return true
	}
	return slices.ContainsFunc(f.Failed, func(name string) bool {
		return slices.Contains(v.Passed, testKey(f.PackageName, name))
	})
}

// graftCall is the graft path with its exec arguments before "--".
type graftCall struct {
	argv     []string
	admitted bool // the queue admitted this mut, and graft lets its test runs past the queue
	// onSignal is called at the first signal, while the tests may still run.
	onSignal func()
}

// runTests runs go test under graft.
func runTests(graft graftCall, args []string, sigc <-chan os.Signal) verdict {
	argv := slices.Concat(graft.argv[1:], []string{"--", "go", "test"}, args)
	cmd := exec.Command(graft.argv[0], argv...)
	if !graft.admitted {
		cmd.Env = withoutAdmitted(os.Environ())
	}
	var events []event
	run := runRelayed(cmd, sigc, func(line []byte) {
		var ev event
		if json.Unmarshal(line, &ev) == nil {
			events = append(events, ev)
		}
	}, graft.onSignal)
	if run.sig != nil {
		return verdictOf(run.interrupted(), signalStatus(run.sig), false)
	}
	if run.err != nil {
		return verdictOf("error: "+run.err.Error(), 2, false)
	}
	return classify(events, run.stderr, cmd.ProcessState.ExitCode())
}

// relayed is how a command run by runRelayed ended.
type relayed struct {
	stderr    string
	sig       os.Signal // the first signal mut got meanwhile
	signalErr error     // why a signal did not reach the command
	err       error     // the command did not start or its output was not read whole
}

func (r relayed) interrupted() string {
	text := fmt.Sprintf("error: interrupted (%v)", r.sig)
	if r.signalErr != nil {
		text += ": child signal: " + r.signalErr.Error()
	}
	return text
}

// runRelayed runs cmd, gives take each line of its stdout, and passes the signals of sigc on to it. After a signal
// it still waits for the command, which cleans up after itself; onSignal, if given, is called first: mut itself may
// be killed before the command ends.
func runRelayed(cmd *exec.Cmd, sigc <-chan os.Signal, take func([]byte), onSignal func()) relayed {
	select {
	case sig := <-sigc:
		return relayed{sig: sig}
	default:
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return relayed{err: err}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return relayed{err: fmt.Errorf("start graft: %w", err)}
	}
	done := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 4096), 16*1024*1024)
		for sc.Scan() {
			take(sc.Bytes())
		}
		scanErr := sc.Err()
		if scanErr != nil { // the command must not wait for a reader of the rest
			_, copyErr := io.Copy(io.Discard, out)
			scanErr = errors.Join(fmt.Errorf("read the output of graft: %w", scanErr), copyErr)
		}
		waitErr := cmd.Wait()
		if _, exited := errors.AsType[*exec.ExitError](waitErr); exited { // the caller looks at the exit code
			waitErr = nil
		}
		done <- errors.Join(scanErr, waitErr)
	}()
	select {
	case err := <-done:
		run := relayed{stderr: stderr.String(), err: err}
		// A signal to the whole process group may end graft before mut has got its own.
		if code := cmd.ProcessState.ExitCode(); code < 0 || code >= 125 {
			select {
			case run.sig = <-sigc:
			case <-time.After(signalLag):
			}
		}
		return run
	case sig := <-sigc:
		if onSignal != nil {
			onSignal()
		}
		var signalErr error
		var late <-chan time.Time
		if sig != os.Interrupt {
			signalErr = relaySignal(cmd.Process.Pid, sig)
		} else if !onTerminal() { // from the terminal Ctrl-C goes to the whole process group
			late = time.After(interruptGrace)
		}
		timer := time.NewTimer(24 * time.Hour)
		defer timer.Stop()
		for waiting := true; waiting; {
			select {
			case <-done:
				waiting = false
			case next := <-sigc:
				late = nil
				signalErr = errors.Join(signalErr, relaySignal(cmd.Process.Pid, next))
			case <-late:
				signalErr = errors.Join(signalErr, relaySignal(cmd.Process.Pid, sig))
			case <-timer.C:
				if _, stopErr := proc.StopChild(cmd.Process.Pid, 0, nil); stopErr != nil {
					signalErr = errors.Join(signalErr, fmt.Errorf("kill graft tree after timeout: %w", stopErr))
				}
			}
		}
		return relayed{stderr: stderr.String(), sig: sig, signalErr: signalErr}
	}
}

// signalLag is how long after the command a signal that ended it may reach mut.
const signalLag = 300 * time.Millisecond

// interruptGrace is how long graft has to end by itself after SIGINT: a sender that signals the whole process group,
// as timeout -s INT does, has reached it too, and a second SIGINT cuts its cleanup short.
const interruptGrace = time.Second

// onTerminal reports whether mut is in the foreground of its terminal, so that Ctrl-C reaches graft as well.
func onTerminal() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false //nolint:error-masked-as-false-bool // a process without a terminal cannot open it
	}
	defer tty.Close()
	foreground, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && foreground == unix.Getpgrp()
}

// relaySignal sends sig to the child; a child that has already ended is not an error.
func relaySignal(pid int, sig os.Signal) error {
	number, ok := sig.(syscall.Signal)
	if !ok {
		return fmt.Errorf("unsupported signal %v", sig)
	}
	if err := proc.SignalChild(pid, number); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func withoutAdmitted(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(value string) bool {
		return strings.HasPrefix(value, "GRAFT_ADMITTED=")
	})
}

func signalStatus(sig os.Signal) int {
	switch sig {
	case os.Interrupt:
		return exitInterrupt
	case syscall.SIGTERM:
		return exitTerminate
	case syscall.SIGHUP:
		return exitHangup
	default:
		return 2
	}
}

func signalName(code int) string {
	switch code {
	case exitInterrupt:
		return "SIGINT"
	case exitTerminate:
		return "SIGTERM"
	case exitHangup:
		return "SIGHUP"
	default:
		return "signal"
	}
}

type testSummary struct {
	failedTests, packageFails []event
	packages, runs            []string
	skipped                   []string
	skipReason                string
	passed, skippedKeys       []string
	outputs, build            map[string][]string
	// raw is all output of a package as printed: go test may split one line between events.
	raw         map[string]*strings.Builder
	testOutputs map[string][]string
	buildOrder  []string
}

func summarize(events []event) testSummary {
	s := testSummary{raw: map[string]*strings.Builder{}, outputs: map[string][]string{}, build: map[string][]string{}, testOutputs: map[string][]string{}}
	for _, e := range events {
		pkg := e.Package
		if pkg == "" {
			pkg = e.ImportPath
		}
		if e.Action == "run" && e.Test != "" {
			s.runs = append(s.runs, e.Test)
			if !slices.Contains(s.packages, pkg) {
				s.packages = append(s.packages, pkg)
			}
		}
		if e.Action == "output" {
			s.addOutput(pkg, e)
			if s.raw[pkg] == nil {
				s.raw[pkg] = &strings.Builder{}
			}
			s.raw[pkg].WriteString(e.Output)
			if line := strings.TrimSpace(e.Output); e.Test != "" && line != "" {
				s.testOutputs[pkg+"\x00"+e.Test] = append(s.testOutputs[pkg+"\x00"+e.Test], line)
			}
		}
		if e.Test != "" {
			switch e.Action {
			case "pass":
				s.passed = append(s.passed, pkg+"\x00"+e.Test)
			case "skip":
				s.skipped = append(s.skipped, e.Test)
				s.skippedKeys = append(s.skippedKeys, pkg+"\x00"+e.Test)
				if len(s.skipped) == 1 {
					s.skipReason = skipReason(s.testOutputs[pkg+"\x00"+e.Test])
				}
			}
		}
		if e.FailedBuild != "" || e.Action == "build-fail" || e.Action == "build-output" {
			s.addBuild(pkg, e.Output)
		}
		if e.Action == "fail" {
			if e.Test == "" {
				s.packageFails = append(s.packageFails, e)
			} else {
				s.failedTests = append(s.failedTests, e)
			}
		}
	}
	return s
}

func (s *testSummary) addOutput(pkg string, e event) {
	output := e.Output
	// A test may print these words too: go says them of a package, with no test named.
	if e.Test == "" && (strings.Contains(output, "[build failed]") || strings.Contains(output, "[setup failed]")) {
		s.addBuild(pkg, output)
		return
	}
	if strings.TrimSpace(output) != "" {
		s.outputs[pkg] = append(s.outputs[pkg], strings.TrimSpace(output))
	}
}
func (s *testSummary) addBuild(pkg, output string) {
	if _, exists := s.build[pkg]; !exists {
		s.buildOrder = append(s.buildOrder, pkg)
		s.build[pkg] = nil
	}
	// Заголовок «# пакет» и пустые строки go печатает перед ошибками: в причину идут сами ошибки.
	if line := strings.TrimSpace(output); line != "" && !strings.HasPrefix(line, "# ") {
		s.build[pkg] = append(s.build[pkg], line)
	}
}

// timedOut is what go test ends a line with when it stopped a package at the time limit; the line may begin
// with output of a test that has no newline of its own.
var timedOut = regexp.MustCompile(`(panic: test timed out after [0-9a-zµ.]+|\*\*\* Test killed.*ran too long \([0-9a-zµ.]+\)\.?)$`)

// timedOut is the error of a run in which go test stopped a failed package at its time limit.
func (s testSummary) timedOut() (verdict, bool) {
	for _, e := range s.packageFails {
		raw := s.raw[e.Package]
		if raw == nil {
			continue
		}
		for line := range strings.Lines(raw.String()) {
			if line = strings.TrimSpace(line); timedOut.MatchString(line) {
				return verdictOf(fmt.Sprintf("error: go test stopped %s at its time limit, the tests did not finish: %s", e.Package, line), 2, false), true
			}
		}
	}
	return verdict{}, false
}

// lastRun leaves the events of the run that counts: graft repeats here a run whose tests wrote files on the other
// machine, and the output holds both. go starts a package once in a run.
func lastRun(events []event) []event {
	started := map[string]bool{}
	from := 0
	for i, e := range events {
		if e.Action != "start" {
			continue
		}
		if started[e.Package] {
			from = i
			clear(started)
		}
		started[e.Package] = true
	}
	for from > 0 && strings.HasPrefix(events[from-1].Action, "build-") { // a build tells of itself before the start
		from--
	}
	return events[from:]
}

// outOfMemory finds what graft says of killed processes. It also tells the size of the ceiling, at every run.
func outOfMemory(stderr string) (verdict, bool) {
	for line := range strings.SplitSeq(stderr, "\n") {
		clean := strings.TrimSpace(strings.TrimPrefix(line, "graft: "))
		if strings.Contains(line, "hit its memory ceiling") {
			return verdict{Text: "killed: memory ceiling (" + clean + ")", Killed: true, Memory: true}, true
		}
		// Below the ceiling of the run the memory went to other work of the machine.
		if strings.Contains(line, "the kernel killed") {
			return verdictOf("error: the machine ran out of memory: "+clean, 2, false), true
		}
	}
	return verdict{}, false
}

func classify(events []event, stderr string, exit int) verdict {
	s := summarize(lastRun(events))
	if v, ok := s.timedOut(); ok {
		return v
	}
	if v, ok := outOfMemory(stderr); ok {
		return v
	}
	if len(s.buildOrder) > 0 {
		p := s.buildOrder[0]
		lines := s.build[p]
		if len(lines) == 0 {
			lines = s.outputs[p]
		}
		return verdictOf(fmt.Sprintf("error: build failed (%s): %s", p, strings.Join(firstN(lines, 5), " | ")), 2, false)
	}
	if len(s.failedTests) > 0 || len(s.packageFails) > 0 {
		failures := collectFailures(s)
		// go test exits 1 when tests fail. Any other code is of a run that was stopped, and its tests may have failed
		// for that.
		if exit != 1 {
			return verdictOf(fmt.Sprintf("error: the test run broke off, exit %d: %s; failed by then: %s", exit, refusal(stderr), failureNames(failures)), 2, false)
		}
		first := failures[0]
		var text string
		if first.TestName != "" {
			text = fmt.Sprintf("killed: FAIL %s (%s)", first.TestName, first.PackageName)
		} else {
			message := first.Output
			if message == "" {
				message = "test process failed"
			}
			text = fmt.Sprintf("killed: FAIL %s: %s", first.PackageName, message)
		}
		if len(failures) > 1 {
			text += fmt.Sprintf(" +%d more", len(failures)-1)
		}
		return verdict{Text: text, Killed: true, Failures: failures, Passed: s.passedInFailed()}
	}
	if exit == 125 || exit == 126 || exit == 127 {
		last := ""
		if lines := strings.Split(strings.TrimSpace(stderr), "\n"); len(lines) > 0 {
			last = lines[len(lines)-1]
		}
		return verdictOf(fmt.Sprintf("error: graft exit %d: %s", exit, last), 2, false)
	}
	if len(s.runs) == 0 && exit != 0 {
		return verdictOf(fmt.Sprintf("error: no test ran, exit %d: %s", exit, refusal(stderr)), 2, false)
	}
	if len(s.runs) == 0 {
		return verdictOf("error: no test ran (check -run and packages)", 2, false)
	}
	if exit != 0 {
		return verdictOf(fmt.Sprintf("error: go test exit %d: %s", exit, strings.TrimSpace(stderr)), 2, false)
	}
	return survivedOrSkipped(s)
}

// refusal is why a run started no test: what go printed or, when it printed nothing, the last line of graft.
func refusal(stderr string) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	said := slices.DeleteFunc(slices.Clone(lines), func(l string) bool {
		return strings.TrimSpace(l) == "" || strings.HasPrefix(l, "graft: ")
	})
	if len(said) == 0 {
		return lines[len(lines)-1]
	}
	return strings.Join(said, " | ")
}

// survivedOrSkipped judges a run that passed: every test skipped is an error,
// otherwise the mutant survived, and the answer names what was skipped.
func survivedOrSkipped(s testSummary) verdict {
	if len(s.passed) == 0 && len(s.skipped) > 0 {
		return verdictOf(fmt.Sprintf("error: every test skipped (%s: %s)", s.skipped[0], s.skipReason), 2, false)
	}
	text := "survived: ok " + strings.Join(s.packages, " ")
	if len(s.skipped) > 0 {
		// A parent passes when its subtests are all skipped; whether its own code checked anything
		// the events do not tell, so such a survivor says so instead of becoming an error.
		only := ""
		if s.leafPasses() == 0 {
			only = "only parent tests passed, "
		}
		text += fmt.Sprintf(" (%s%d skipped: %s)", only, len(s.skipped), strings.Join(firstN(s.skipped, 3), " "))
	}
	return verdictOf(text, 1, false)
}

// leafPasses counts passed tests that ran no subtests.
func (s testSummary) leafPasses() int {
	parents := map[string]bool{}
	for _, name := range slices.Concat(s.passed, s.skippedKeys) {
		for i := strings.LastIndexByte(name, '/'); i > 0; i = strings.LastIndexByte(name[:i], '/') {
			parents[name[:i]] = true
		}
	}
	leaves := 0
	for _, name := range s.passed {
		if !parents[name] {
			leaves++
		}
	}
	return leaves
}

// skipReason is what a skipped test printed, without go test's own lines.
func skipReason(lines []string) string {
	var said []string
	for _, l := range lines {
		if !strings.HasPrefix(l, "=== ") && !strings.HasPrefix(l, "--- SKIP") {
			said = append(said, l)
		}
	}
	if len(said) == 0 {
		return "no reason printed"
	}
	return strings.Join(firstN(said, 2), " | ")
}

// passedInFailed lists the tests that passed in the packages that failed.
func (s testSummary) passedInFailed() []string {
	failed := map[string]bool{}
	for _, e := range s.packageFails {
		failed[e.Package] = true
	}
	var passed []string
	for _, key := range s.passed {
		if pkg, _, _ := strings.Cut(key, "\x00"); failed[pkg] {
			passed = append(passed, key)
		}
	}
	return passed
}

func collectFailures(s testSummary) []failure {
	var failures []failure
	seen := map[string]bool{}
	at := map[string]int{}
	for _, e := range s.failedTests {
		p := e.Package
		if p == "" {
			p = e.ImportPath
		}
		name := strings.SplitN(e.Test, "/", 2)[0]
		key := p + "\x00" + name
		if !seen[key] {
			seen[key] = true
			at[key] = len(failures)
			failures = append(failures, failure{PackageName: p, TestName: name})
		}
		f := &failures[at[key]]
		f.Failed = append(f.Failed, e.Test)
	}
	for _, e := range s.packageFails {
		p := e.Package
		if p == "" {
			p = e.ImportPath
		}
		key := p + "\x00"
		if seen[key] {
			continue
		}
		seen[key] = true
		failures = append(failures, failure{PackageName: p, Output: packageReason(s.outputs[p])})
	}
	return failures
}

// packageReason is what a package that failed without a failed test printed first, go test's own lines aside, or
// else the test it came to.
func packageReason(lines []string) string {
	last := ""
	for _, l := range lines {
		if name, ok := strings.CutPrefix(l, "=== RUN "); ok {
			last = "test process failed, last started " + strings.TrimSpace(name)
		}
		if !strings.HasPrefix(l, "=== ") && !strings.HasPrefix(l, "--- ") && !strings.HasPrefix(l, "FAIL\t") && l != "PASS" {
			return l
		}
	}
	return last
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
