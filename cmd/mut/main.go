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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/clihelp"
	"github.com/aiseeq/akit/v2/internal/cliout"
	"github.com/aiseeq/akit/v2/proc"

	"github.com/aiseeq/akit/v2/edit"
)

const usage = `mut — run Go tests against one or more temporary source mutations.

Usage:
  mut OLD NEW FILE -- <go test arguments>
  mut [-F SPEC] -- <go test arguments>

Each SEARCH/REPLACE block is an independent mutant based on the original file.
The baseline run and each mutant test run go under graft exec --heavy, so mut itself needs no outer graft exec.
With --local or --test-db all mutants of a call run one after another under one admission of the heavy queue;
mutants not started within 10 minutes of the admission queue again.
Output: killed (the mutant fails a test), survived (tests pass; skipped ones are
named, and a survivor whose only passes were parents of skipped subtests says so),
or error (also when every test that ran was skipped, with the reason).
Tests that fail without the mutant do not count for it and are named once, after the first killed mutant.
Exit: 0 all killed, 1 at least one survived, 2 an error, also in writing the answer; 130/143/129 on
SIGINT/SIGTERM/SIGHUP. Build errors are included in the verdict, up to 5 lines.
The tests run without go test's own time limit unless -timeout is given, here or in GOFLAGS;
a package stopped at the limit, with the mutant or without it, is an error, not a killed mutant.
The mutated file is restored with its original bytes, mode, and modification time.
If it changed during the run, mut reverts its change when that is unambiguous.
Vet errors are reported as build failed (exit 2); a mutant outside the test packages survives.

  -F SPEC       read blocks from SPEC; "-" or no -F reads stdin when it is not a terminal
  --test-db     tests need the project's test database: run them as graft exec --heavy --test-db,
                which raises the database of the graft test_db section and passes its DSN
  --env NAME    pass the caller's variable NAME to the tests (repeatable): graft exec --heavy --env NAME,
                since a run moved to another machine gets only the variables named this way
  --local       tests need this machine (its files, sockets, services): graft exec --heavy --local
                keeps the runs here where remote_heavy would move them
  --past-load REASON
                pass the CPU load limits of the heavy queue: graft exec --heavy --past-load REASON;
                for the baseline and every mutant; REASON names the authorization, it must not be blank or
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
}
type failure struct {
	PackageName string
	TestName    string
	Output      string
}

func verdictOf(text string, code int, killed bool) verdict {
	return verdict{Text: text, Code: code, Killed: killed}
}

func main() { cliout.Run("mut", 2, runMain) }

func runMain(stdout io.Writer) int {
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
var errFileChanged = errors.New("file content differs")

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
	r := runner{graft: graft, args: o.testArgs, sigc: sigc, stdout: stdout, many: len(edits) > 1}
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
		v, line := mutant(r.graft, e, r.args, &r.baseline, r.sigc)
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
		if strings.Contains(v.Text, "changed during the run") || strings.HasPrefix(v.Text, "error: restore ") {
			r.hadError, r.stopped = true, true
		}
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

type mutation struct {
	path              string
	original, changed []byte
	mode              os.FileMode
	mtime             time.Time
	line              int
}

func prepare(e edit.Edit) (*mutation, error) {
	plan, err := edit.Build([]edit.Edit{e})
	if err != nil {
		return nil, err
	}
	if !plan.OK() {
		return nil, errors.New(strings.Join(plan.Mismatches(), "; "))
	}
	line := 1
	if len(plan.Results) > 0 && len(plan.Results[0].Hits) > 0 && len(plan.Results[0].Hits[0].Lines) > 0 {
		line = plan.Results[0].Hits[0].Lines[0]
	}
	path, err := filepath.EvalSymlinks(e.Files[0])
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", e.Files[0], err)
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return &mutation{path, original, e.Apply(original), st.Mode(), st.ModTime(), line}, nil
}

func mutant(graft graftCall, e edit.Edit, args []string, baseline **verdict, sigc <-chan os.Signal) (result verdict, resultLine int) {
	m, err := prepare(e)
	if err != nil {
		return verdictOf("error: "+err.Error(), 2, false), 1
	}
	resultLine = m.line
	restored, runStarted := false, false
	defer func() {
		if !restored {
			if restoreErr := emergencyRestore(m, runStarted); restoreErr != nil {
				if errors.Is(restoreErr, errFileChanged) {
					return
				}
				result = verdictOf("error: restore "+e.Files[0]+": "+restoreErr.Error(), 2, false)
			}
		}
	}()
	if err = writeMutation(m); err != nil {
		return verdictOf("error: write "+e.Files[0]+": "+err.Error(), 2, false), resultLine
	}
	runStarted = true
	result = runTests(graft, args, sigc)
	if err = verifyMutation(m); err != nil {
		copyPath := sourceCopy(m.original)
		if reverted, revertErr := revertInPlace(m, e); reverted && revertErr == nil {
			return verdictOf(fmt.Sprintf("error: %s changed during the run; mutant reverted in place, other changes kept (source copy: %s)", e.Files[0], copyPath), 2, false), resultLine
		}
		if !errors.Is(err, errFileChanged) {
			return verdictOf(fmt.Sprintf("error: check %s after the run: %v; the mutant may still be in the file (source copy: %s)", e.Files[0], err, copyPath), 2, false), resultLine
		}
		return verdictOf("error: "+notRestored(e.Files[0], copyPath), 2, false), resultLine
	}
	if err = restore(m.path, m.original, m.mode, m.mtime); err != nil {
		return verdictOf("error: restore "+e.Files[0]+": "+err.Error(), 2, false), resultLine
	}
	restored = true
	if result.Code == exitInterrupt || result.Code == exitTerminate || result.Code == exitHangup {
		return verdictOf(fmt.Sprintf("error: interrupted, %s restored", e.Files[0]), result.Code, false), resultLine
	}
	return baselineCheck(result, graft, args, baseline, sigc), resultLine
}

func revertInPlace(m *mutation, e edit.Edit) (bool, error) {
	if e.New == "" {
		return false, nil
	}
	current, err := os.ReadFile(m.path)
	if err != nil {
		return false, fmt.Errorf("read changed file: %w", err)
	}
	if bytes.Count(current, []byte(e.New)) != e.Want {
		return false, nil
	}
	st, err := os.Stat(m.path)
	if err != nil {
		return false, fmt.Errorf("stat changed file: %w", err)
	}
	reverted := bytes.Replace(current, []byte(e.New), []byte(e.Old), e.Want)
	if err := restore(m.path, reverted, st.Mode(), st.ModTime()); err != nil {
		return false, err
	}
	return true, nil
}

func writeMutation(m *mutation) error {
	if err := os.WriteFile(m.path, m.changed, m.mode.Perm()); err != nil {
		return fmt.Errorf("write mutated file: %w", err)
	}
	if err := os.Chmod(m.path, m.mode); err != nil {
		return fmt.Errorf("set mutated file mode: %w", err)
	}
	return nil
}
func verifyMutation(m *mutation) error {
	current, err := os.ReadFile(m.path)
	if err != nil {
		return fmt.Errorf("read current file: %w", err)
	}
	if !bytes.Equal(current, m.changed) {
		return errFileChanged
	}
	return nil
}
func emergencyRestore(m *mutation, runStarted bool) error {
	if runStarted {
		if err := verifyMutation(m); err != nil {
			return err
		}
	}
	return restore(m.path, m.original, m.mode, m.mtime)
}
func baselineCheck(result verdict, graft graftCall, args []string, baseline **verdict, sigc <-chan os.Signal) verdict {
	if !result.Killed {
		return result
	}
	if *baseline == nil {
		b := runTests(graft, args, sigc)
		*baseline = &b
	}
	b := **baseline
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
		if !hasFailure(b.Failures, candidate) {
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

func hasFailure(failures []failure, want failure) bool {
	for _, have := range failures {
		if have.PackageName == want.PackageName && have.TestName == want.TestName {
			return true
		}
	}
	return false
}

func restore(path string, data []byte, mode os.FileMode, modTime time.Time) error {
	if err := os.WriteFile(path, data, mode.Perm()); err != nil {
		return fmt.Errorf("write original bytes: %w", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("restore mode: %w", err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		return fmt.Errorf("restore modification time: %w", err)
	}
	return nil
}

func notRestored(file, copyPath string) string {
	return fmt.Sprintf("%s changed during the run, not restored: %s; the mutant may still be in the file", file, copyPath)
}

// sourceCopy saves the original and returns the path of the copy, or why there is none.
func sourceCopy(data []byte) string {
	path, err := saveOriginal(data)
	if err != nil {
		return "(could not save source copy: " + err.Error() + ")"
	}
	return path
}

func saveOriginal(data []byte) (string, error) {
	f, err := os.CreateTemp(os.TempDir(), "mut-source-*")
	if err != nil {
		return "", fmt.Errorf("create source copy: %w", err)
	}
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write source copy: %w", err)
	}
	if err = f.Close(); err != nil {
		return "", fmt.Errorf("close source copy: %w", err)
	}
	return f.Name(), nil
}

// graftCall is the graft path with its exec arguments before "--".
type graftCall struct {
	argv     []string
	admitted bool // the queue admitted this mut, and graft lets its test runs past the queue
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
	})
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
	err       error     // the command did not start
}

func (r relayed) interrupted() string {
	text := fmt.Sprintf("error: interrupted (%v)", r.sig)
	if r.signalErr != nil {
		text += ": child signal: " + r.signalErr.Error()
	}
	return text
}

// runRelayed runs cmd, gives take each line of its stdout, and passes the signals of sigc on to it. After a signal
// it still waits for the command: the caller restores the file only when nothing reads it.
func runRelayed(cmd *exec.Cmd, sigc <-chan os.Signal, take func([]byte)) relayed {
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
		waitErr := cmd.Wait()
		if scanErr != nil {
			done <- scanErr
		} else {
			done <- waitErr
		}
	}()
	select {
	case <-done: // the outcome is in the lines and the exit code
		return relayed{stderr: stderr.String()}
	case sig := <-sigc:
		var signalErr error
		if sig != os.Interrupt { // the terminal has sent Ctrl-C to the whole process group
			signalErr = relaySignal(cmd.Process.Pid, sig)
		}
		timer := time.NewTimer(24 * time.Hour)
		defer timer.Stop()
		for waiting := true; waiting; {
			select {
			case <-done:
				waiting = false
			case next := <-sigc:
				signalErr = errors.Join(signalErr, relaySignal(cmd.Process.Pid, next))
			case <-timer.C:
				if _, stopErr := proc.StopChild(cmd.Process.Pid, 0, nil); stopErr != nil {
					signalErr = errors.Join(signalErr, fmt.Errorf("kill graft tree after timeout: %w", stopErr))
				}
			}
		}
		return relayed{stderr: stderr.String(), sig: sig, signalErr: signalErr}
	}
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

func classify(events []event, stderr string, exit int) verdict {
	s := summarize(events)
	if v, ok := s.timedOut(); ok {
		return v
	}
	for line := range strings.SplitSeq(stderr, "\n") {
		clean := strings.TrimPrefix(line, "graft: ")
		// Только сообщения graft об убитых процессах: строку о размере потолка он пишет на каждом прогоне.
		if strings.Contains(line, "hit its memory ceiling") || strings.Contains(line, "the kernel killed") {
			return verdict{Text: "killed: memory ceiling (" + strings.TrimSpace(clean) + ")", Killed: true, Memory: true}
		}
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
		return verdict{Text: text, Killed: true, Failures: failures}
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

func collectFailures(s testSummary) []failure {
	var failures []failure
	seen := map[string]bool{}
	for _, e := range s.failedTests {
		p := e.Package
		if p == "" {
			p = e.ImportPath
		}
		name := strings.SplitN(e.Test, "/", 2)[0]
		key := p + "\x00" + name
		if !seen[key] {
			seen[key] = true
			failures = append(failures, failure{PackageName: p, TestName: name})
		}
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
		message := ""
		if lines := s.outputs[p]; len(lines) > 0 {
			message = lines[0]
		}
		failures = append(failures, failure{PackageName: p, Output: message})
	}
	return failures
}
func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
