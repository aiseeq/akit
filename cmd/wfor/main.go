// wfor — ждать одним вызовом с таймаутом: файл, конец процесса, строку в логе, время, успех команды, разгрузку
// машины. Вместо циклов `while … sleep`, которые агенты пишут каждый раз заново. Ответ — что выполнилось и за
// сколько, а по таймауту — чего ещё ждём и что видно сейчас.
//
// Коды выхода: 0 — дождались, 1 — таймаут, 2 — ошибка вызова или проверки.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/clihelp"
	"github.com/aiseeq/akit/v2/internal/cliout"
	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/timearg"
	"golang.org/x/sys/unix"
)

const usage = `wfor — wait for conditions in one call, with a timeout.

Usage:
  wfor [flags] COND [COND...]     all CONDs (with --any: one of them)

Conditions:
  file PATH       PATH exists and is not empty (a directory: has entries)
  gone PATH       PATH does not exist
  line RE FILE    a line of FILE matches RE (Go regexp); FILE may not exist yet
  exit PID...     the processes have exited (any processes, not only children)
  time T          local time T: 14:45, "26.10 09:00", 2026-10-26T09:00:00Z; a clock
                  time already past today is tomorrow's when that is nearer
                  (00:03 at 23:56), otherwise refused
  ok CMD          bash -c CMD exits 0 (one string; run every 10s, or --every);
                  its process group is killed when it exits and on timeout;
                  a process that leaves the group (setsid, a daemon) keeps running
  idle            the machine is calm by graft's rule (graft exec --heavy --local);
                  for a heavy command after the wait run graft exec --heavy -- CMD
                  instead: it waits the same way and keeps its place in the queue

Flags:
  --timeout D     stop after D (default 30m) and say what is still missing;
                  to wait longer run the same wfor again; if the end of a background
                  task wakes you, run it as one (not with &) and end your turn;
                  in the foreground keep D below the limit of your call
  --every D       check interval (default 1s; ok commands 10s)
  --any           done when one condition is met
  --new           line: only lines appended after the start count (not one begun before it;
                  of a file changed in place, only the changed lines)
  --after N       line: only lines after line N count (to continue a wait); a file
                  with fewer lines is a new one and counts whole
  --help-json     print machine-readable help

Exit: 0 done, 1 not yet (timeout), 2 usage error, a check failed (no access, bad file)
or the answer not written.
`

const (
	exitTimeout = 1
	exitUsage   = 2
)

const (
	defaultTimeout = 30 * time.Minute // wfor ждёт в фоне; за это время кэш промптов, живущий час, не истекает
	defaultEvery   = time.Second
	defaultOkEvery = 10 * time.Second
)

type options struct {
	timeout time.Duration
	every   time.Duration
	any     bool
	conds   []cond
}

var errHelp = errors.New("help")
var errHelpJSON = errors.New("help json")
var machineHelp = clihelp.NewRoot("wfor", []string{"-h", "--help", "--help-json", "--timeout", "--every", "--any", "--new", "--after"}, []string{"--timeout", "--every", "--after"}, "args", "wait for positional conditions; all conditions are required unless --any is set")

func init() { machineHelp.Commands[0].NoEquals = true; machineHelp.Commands[0].NoDashdash = true }

func main() { cliout.Run("wfor", exitUsage, program) }

func program(stdout io.Writer) int {
	if err := proc.BecomeChildSubreaper(); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		fmt.Fprintf(os.Stderr, "wfor: enable child subreaper: %v\n", err)
		return exitUsage
	}
	opts, err := parseArgs(os.Args[1:], time.Now)
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if errors.Is(err, errHelpJSON) {
		if err := clihelp.Print(stdout, machineHelp); err != nil {
			fmt.Fprintf(os.Stderr, "wfor: write help: %v\n", err)
			return exitUsage
		}
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "wfor: %v\n(wfor -h for usage)\n", err)
		return exitUsage
	}
	return runUntilSignal(opts, stdout, os.Stderr)
}

// runUntilSignal is run that a signal ends as it would end any program, after the commands of the conditions: they have
// process groups of their own, and the signal does not reach them.
func runUntilSignal(opts options, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{unix.SIGTERM, unix.SIGINT, unix.SIGHUP} {
		if !signal.Ignored(sig) { // nohup and & of a script
			signal.Notify(signals, sig)
		}
	}
	got := make(chan os.Signal, 1)
	go func() {
		sig := <-signals
		signal.Reset() // the second one ends the process at once
		got <- sig
		cancel()
	}()
	code := run(ctx, opts, stdout, stderr)
	select {
	case sig := <-got:
		self, err := os.FindProcess(os.Getpid())
		if code == exitTimeout && err == nil && self.Signal(sig) == nil {
			time.Sleep(time.Second) // the signal comes
		}
	default:
	}
	return code
}

// parsed — аргументы до сборки условий: ok и line зависят от флагов, которые могут стоять после них.
type parsed struct {
	opts     options
	everySet bool
	onlyNew  bool
	after    int
	specs    [][]string
}

func parseArgs(args []string, now func() time.Time) (options, error) {
	p := parsed{opts: options{timeout: defaultTimeout, every: defaultEvery}}
	for i := 0; i < len(args); i++ {
		n, err := p.arg(args, i)
		if err != nil {
			return options{}, err
		}
		i += n
	}
	if len(p.specs) == 0 {
		return options{}, errors.New("no condition to wait for")
	}
	if p.onlyNew && p.after > 0 {
		return options{}, errors.New("--new and --after together; pick one")
	}
	for _, s := range p.specs {
		c, err := p.build(s, now)
		if err != nil {
			return options{}, err
		}
		p.opts.conds = append(p.opts.conds, c)
	}
	return p.opts, nil
}

func helpError(arg string) error {
	if arg == "--help-json" {
		return errHelpJSON
	}
	return errHelp
}

// arg разбирает аргумент i и возвращает, сколько следующих аргументов он съел.
func (p *parsed) arg(args []string, i int) (int, error) {
	a := args[i]
	value := func() (string, error) {
		if i+1 >= len(args) {
			return "", fmt.Errorf("%s needs a value", a)
		}
		return args[i+1], nil
	}
	switch a {
	case "-h", "--help", "--help-json":
		return 0, helpError(a)
	case "--any":
		p.opts.any = true
		return 0, nil
	case "--new":
		p.onlyNew = true
		return 0, nil
	case "--after":
		v, err := value()
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("--after %q: want a line number", v)
		}
		p.after = n
		return 1, nil
	case "--timeout", "--every":
		v, err := value()
		if err != nil {
			return 0, err
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("%s %q: want a duration like 30s, 5m, 1h", a, v)
		}
		if a == "--timeout" {
			p.opts.timeout = d
		} else {
			p.opts.every, p.everySet = d, true
		}
		return 1, nil
	}
	arity := map[string]int{"file": 1, "gone": 1, "line": 2, "time": 1, "ok": 1, "idle": 0}
	if a == "exit" {
		n := 0
		for i+1+n < len(args) && isPID(args[i+1+n]) {
			n++
		}
		if n == 0 {
			return 0, errors.New("exit needs one or more PIDs")
		}
		p.specs = append(p.specs, args[i:i+1+n])
		return n, nil
	}
	n, ok := arity[a]
	if !ok {
		return 0, fmt.Errorf("unknown condition or flag %q", a)
	}
	if i+n >= len(args) {
		return 0, fmt.Errorf("%s needs %d argument(s)", a, n)
	}
	p.specs = append(p.specs, args[i:i+1+n])
	return n, nil
}

func isPID(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0
}

func (p *parsed) build(s []string, now func() time.Time) (cond, error) {
	switch s[0] {
	case "file":
		return &fileCond{path: s[1]}, nil
	case "gone":
		return &goneCond{path: s[1]}, nil
	case "line":
		return newLineCond(s[1], s[2], p.onlyNew, p.after)
	case "exit":
		pids := make([]int, 0, len(s)-1)
		for _, a := range s[1:] {
			pid, err := strconv.Atoi(a)
			if err != nil {
				return nil, fmt.Errorf("exit %q: %w", a, err)
			}
			pids = append(pids, pid)
		}
		return newExitCond(pids)
	case "time":
		at, err := waitUntil(s[1], now())
		if err != nil {
			return nil, err
		}
		return &timeCond{at: at, now: now}, nil
	case "ok":
		every := defaultOkEvery
		if p.everySet {
			every = p.opts.every
		}
		return &okCond{cmd: s[1], every: every, now: now}, nil
	}
	graft, err := exec.LookPath("graft")
	if err != nil {
		return nil, fmt.Errorf("idle needs graft: %w", err)
	}
	return &idleCond{graft: graft}, nil
}

// run waits until the conditions are met or ctx ends. The commands of the conditions end before the answer: a reader of
// the answer that has gone ends this process on the first write.
func run(ctx context.Context, opts options, stdout, stderr io.Writer) int {
	start := time.Now()
	stopped := ctx
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	commands, endCommands := context.WithCancel(context.WithoutCancel(ctx))
	defer endCommands()
	wake := make(chan struct{}, 1)
	var withCommands []background
	for _, c := range opts.conds {
		if b, ok := c.(background); ok {
			b.attach(commands, wake)
			withCommands = append(withCommands, b)
		}
	}
	met := make([]bool, len(opts.conds))
	tick := time.NewTicker(opts.every)
	defer tick.Stop()
	for {
		over := ctx.Err() != nil // what has come since the last check counts too
		err := checkConditions(ctx, opts.conds, met, false)
		if !over && err == nil && !done(met, opts.any) {
			select {
			case <-ctx.Done():
			case <-tick.C:
			case <-wake:
			}
			continue
		}
		endCommands()
		for _, b := range withCommands {
			b.settle()
		}
		if err == nil && !done(met, opts.any) { // a command may have ended by the deadline with its result still on the way
			err = checkConditions(ctx, opts.conds, met, true)
		}
		switch {
		case done(met, opts.any):
			fmt.Fprintf(stdout, "wfor: done in %s: %s\n", since(start), describe(opts.conds, met, true))
			return 0
		case err != nil:
			fmt.Fprintf(stderr, "wfor: %v\n", err)
			return exitUsage
		case stopped.Err() == nil:
			fmt.Fprintln(stdout, timeoutReport(opts.conds, met, start))
		}
		return exitTimeout
	}
}

// checkConditions checks what is not met yet. An error of one condition does not hide that another is met.
func checkConditions(ctx context.Context, conds []cond, met []bool, commandsOnly bool) (failed error) {
	for i, c := range conds {
		if _, command := c.(background); met[i] || commandsOnly && !command {
			continue
		}
		ok, err := c.check(ctx)
		if err != nil && failed == nil {
			failed = err
		}
		met[i] = ok && err == nil
	}
	return failed
}

// timeoutReport — чего ещё ждём и что видно сейчас; выполненное — следом; как ждать дальше:
// тем же вызовом, а где конец фоновой задачи будит агента — фоновой задачей.
func timeoutReport(conds []cond, met []bool, start time.Time) string {
	msg := fmt.Sprintf("wfor: not yet after %s; still waiting: %s", since(start), describe(conds, met, false))
	if m := describe(conds, met, true); m != "" {
		msg += "; met: " + m
	}
	var skipped []*lineCond
	for i, c := range conds {
		if lc, ok := c.(*lineCond); ok && lc.skipped && !met[i] {
			skipped = append(skipped, lc)
		}
	}
	switch len(skipped) {
	case 0:
		return msg + "; to keep waiting run the same wfor again" + orInBackground
	case 1:
		return msg + fmt.Sprintf("; to keep waiting run it again with --after %d in place of --new/--after%s",
			skipped[0].resume(), orInBackground)
	}
	return msg + "; to keep waiting run each line condition again with its own --after (lines read: " +
		linesRead(skipped) + ")" + orInBackground
}

// orInBackground is for the clients that wake an agent when its background task ends; the others repeat the wait.
const orInBackground = "; if the end of a background task wakes you, run it as one (not with &) and end your turn"

func linesRead(conds []*lineCond) string {
	parts := make([]string, len(conds))
	for i, c := range conds {
		parts[i] = fmt.Sprintf("%s %d", c.path, c.resume())
	}
	return strings.Join(parts, ", ")
}

func done(met []bool, any bool) bool {
	n := 0
	for _, m := range met {
		if m {
			n++
		}
	}
	if any {
		return n > 0
	}
	return n == len(met)
}

// describe — условия с выполненностью want: «условие (что видно)» через «; ».
func describe(conds []cond, met []bool, want bool) string {
	var parts []string
	for i, c := range conds {
		if met[i] == want {
			parts = append(parts, fmt.Sprintf("%s (%s)", c, c.state()))
		}
	}
	return strings.Join(parts, "; ")
}

func since(start time.Time) string {
	d := time.Since(start)
	if d < 10*time.Second {
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

// clockArg is a clock time without a date (00:03, 12:05:30, 12:05:30.5); agoArg is
// timearg's "N units ago" form, which a wait for a moment never takes.
var (
	clockArg = regexp.MustCompile(`^[0-9]{1,2}:[0-9]{2}(:[0-9]{2}([.,][0-9]+)?)?$`)
	agoArg   = regexp.MustCompile(`^[0-9]+(mo|[smhd])$`)
)

// waitUntil reads the time a time condition waits for. A clock time without a date
// is today's, or tomorrow's when today's has passed and tomorrow's is nearer: 00:03
// at 23:56 is tomorrow, 12:00 at 12:05 is five minutes ago and refused. Anything not
// after now is refused.
func waitUntil(arg string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(arg)
	if agoArg.MatchString(s) {
		return time.Time{}, fmt.Errorf("time %q reads as %s ago; time takes a clock time or a date, such as 00:03 or \"03.11 00:03\"", arg, s)
	}
	var at time.Time
	if clockArg.MatchString(s) {
		var err error
		if at, err = nextClock(s, now); err != nil {
			return time.Time{}, err
		}
	} else {
		var err error
		if at, err = timearg.Parse(s, now); err != nil {
			return time.Time{}, fmt.Errorf("time %q: use 14:45, 26.10, \"26.10 09:00\", 2026-10-26T09:00:00Z or 2026-10-26T09:00:00+01:00", arg)
		}
	}
	at = at.In(now.Location())
	if !at.After(now) {
		return time.Time{}, fmt.Errorf("time %q is already past (%s); time takes a clock time or a date in the future", arg, at.Format("02.01 15:04:05"))
	}
	return at, nil
}

// nextClock builds today's and tomorrow's wall-clock time from the clock fields, so a
// time that does not exist today (the clocks go forward) does not move tomorrow's.
func nextClock(s string, now time.Time) (time.Time, error) {
	layout := "15:04"
	if strings.Count(s, ":") == 2 {
		layout = "15:04:05"
	}
	c, err := time.Parse(layout, strings.Replace(s, ",", ".", 1))
	if err != nil {
		return time.Time{}, fmt.Errorf("time %q: %w", s, err)
	}
	y, mo, d := now.Date()
	at := func(day int) time.Time {
		return time.Date(y, mo, day, c.Hour(), c.Minute(), c.Second(), c.Nanosecond(), now.Location())
	}
	today, tomorrow := at(d), at(d+1)
	if !today.After(now) && tomorrow.Sub(now) < now.Sub(today) {
		return tomorrow, nil
	}
	return today, nil
}
