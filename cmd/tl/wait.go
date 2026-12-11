package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/shellcmd"
	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
	transcriptwaits "github.com/aiseeq/akit/transcript/waits"
)

var waitWrappers = map[string]bool{
	"head": true, "tail": true, "cut": true, "grep": true, "sed": true, "jq": true,
	"wc": true, "sort": true, "uniq": true, "cd": true, "echo": true, "true": true,
	"cat": true, "printf": true, "tr": true, "column": true, "date": true,
}

// wrapper reports whether a call is beside the program of a command: the time of the command is not its own.
func (call cachedShellCall) wrapper() bool {
	return waitWrappers[call.Name] && !call.Reads
}

// jqValues and grepValues are the options that take the arguments after them, with their number; -1 — all operands.
var (
	jqValues = map[string]int{"L": 1, "library-path": 1, "indent": 1, "arg": 2, "argjson": 2, "slurpfile": 2, "rawfile": 2,
		"args": -1, "jsonargs": -1}
	grepValues = map[string]int{"e": 1, "f": 1, "m": 1, "d": 1, "D": 1, "A": 1, "B": 1, "C": 1, "regexp": 1, "file": 1,
		"max-count": 1, "directories": 1, "devices": 1, "after-context": 1, "before-context": 1, "context": 1, "label": 1,
		"binary-files": 1, "include": 1, "exclude": 1, "exclude-from": 1, "exclude-dir": 1, "group-separator": 1}
)

// readsFiles reports whether jq or grep goes through files itself: what the other wrappers do with a file is quick,
// these may take more time than the program beside them.
func readsFiles(call *shellcmd.Call) bool {
	switch call.Name {
	case "jq":
		return jqReadsFiles(call.Args)
	case "grep":
		options, _ := splitOptions(call.Args, grepValues)
		return slices.ContainsFunc(options, func(o string) bool {
			return o == "r" || o == "R" || o == "recursive" || o == "dereference-recursive"
		})
	}
	return false
}

func jqReadsFiles(args []string) bool {
	options, operands := splitOptions(args, jqValues)
	has := func(names ...string) bool {
		return slices.ContainsFunc(options, func(o string) bool { return slices.Contains(names, o) })
	}
	if has("slurpfile", "rawfile") {
		return true
	}
	if len(operands) == 0 || !slices.ContainsFunc(operands[1:], func(o string) bool { return o != "-" }) {
		return false // the first is the program
	}
	return !has("n", "null-input") || has("f", "from-file") || strings.Contains(operands[0], "input")
}

// splitOptions tells the options of a call, without dashes and values, from its operands; a group of short options is
// one by one.
func splitOptions(args []string, values map[string]int) (options, operands []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return options, append(operands, args[i+1:]...)
		case strings.HasPrefix(arg, "--"):
			name, _, attached := strings.Cut(arg[2:], "=")
			options = append(options, name)
			if values[name] < 0 {
				rest, _ := splitOptions(args[i+1:], values)
				return append(options, rest...), operands
			}
			if !attached {
				i += values[name]
			}
		case strings.HasPrefix(arg, "-") && arg != "-":
			names, next := shortOptions(arg[1:], values)
			options = append(options, names...)
			i += next
		default:
			operands = append(operands, arg)
		}
	}
	return options, operands
}

// shortOptions tells the options of a group of short ones, and how many of the next arguments are its values.
func shortOptions(group string, values map[string]int) (options []string, next int) {
	for j, letter := range group {
		name := string(letter)
		options = append(options, name)
		if values[name] <= 0 {
			continue
		}
		if j+1 == len(group) {
			next = values[name]
		}
		break
	}
	return options, next
}

type waitCall struct {
	command   string
	at        time.Time
	line      int // порядок вызова в файле (seq трекера)
	message   string
	sidechain bool
	bg        bool
	done      bool
	result    time.Time
	refused   bool
	count     int
	calls     []cachedShellCall
	invalid   bool
	parsed    bool
	text      string // what to parse for the calls when it is not the command: the command its completion ran
	poll      bool
	codex     bool // вызов codex: только его вывод называет запущенную сессию
	session   string
}

type waitSample struct {
	At           time.Time
	Program, Sub string
	Duration     time.Duration
	Excluded     bool
}

// waitTracker сводит вызов команды с его выводом по ходу чтения одного файла: в памяти только вызовы, ждущие
// вывода, и найденные ожидания.
type waitTracker struct {
	prog, sub string
	calls     map[string]*waitCall   // CallID → вызов
	messages  map[string][]*waitCall // вызовы текущего сообщения: предшественники для начала соседей
	current   string                 // id текущего сообщения
	seq       int                    // порядок вызовов: номер строки у нескольких вызовов одной строки совпал бы
	waits     []time.Duration
	waitAll   bool
	waitRows  []waitSample
	sessions  map[string]*waitCall
	parse     func(string) ([]cachedShellCall, bool) // parseWaitCalls when nil
}

func newWaitTracker(opts options) *waitTracker {
	return &waitTracker{prog: opts.waitProg, sub: opts.waitSub, waitAll: opts.waitAll, calls: map[string]*waitCall{}, messages: map[string][]*waitCall{}, sessions: map[string]*waitCall{}}
}

func (t *waitTracker) event(ev transcript.Event) {
	record := waitrec.FromEvent(ev)
	if waitrec.Keep(record) {
		t.eventCall(cachedWaitEvent{Record: record})
	}
}

func (t *waitTracker) eventCall(event cachedWaitEvent) {
	if event.Role == transcript.Cmd {
		t.trackCall(event)
	} else if event.Role == transcript.Out {
		t.trackResult(event)
	}
}

func (t *waitTracker) trackCall(event cachedWaitEvent) {
	if event.Poll {
		call := &waitCall{poll: true, session: event.Session, at: event.Time}
		t.calls[event.CallID] = call
		return
	}
	if event.MessageID != "" && !event.Sidechain && event.MessageID != t.current {
		// Следующее сообщение модель пишет, получив все результаты прошлого: его вызовы больше ничьё начало не
		// сдвинут, и в памяти остаётся одно сообщение.
		clear(t.messages)
		t.current = event.MessageID
	}
	if !waitrec.Keep(event.Record) {
		return
	}
	call := t.calls[event.CallID]
	if call == nil {
		call = &waitCall{}
	}
	if call.count == 0 {
		t.seq++
		call.command, call.at, call.line = event.Command, event.Time, t.seq
		call.message, call.sidechain = event.MessageID, event.Sidechain
		call.codex = transcriptwaits.CodexShell(event.Who)
	}
	call.count++
	call.bg = call.bg || event.BG
	if call.count == 1 && event.MessageID != "" && !event.Sidechain && waitrec.Serial(event.Who) {
		t.messages[event.MessageID] = append(t.messages[event.MessageID], call)
	}
	t.calls[event.CallID] = call
}

func (t *waitTracker) trackResult(event cachedWaitEvent) {
	call := t.calls[event.CallID]
	if call == nil || call.done {
		return
	}
	if call.poll {
		delete(t.calls, event.CallID)
		if event.Running {
			return
		}
		wait := t.sessions[call.session]
		delete(t.sessions, call.session)
		if wait != nil {
			t.addWait(wait, event.Time)
		}
		return
	}
	call.done, call.result = true, event.Time
	call.refused = event.ErrText != "" && permissionRefusal([]byte(event.ErrText))
	delete(t.calls, event.CallID)
	if session, running := event.Session, event.Running; running && call.codex {
		// Сессию с тем же номером получила новая команда: брошенное ожидание прежней не кончится её опросом.
		delete(t.sessions, session)
		if call.command == "" || call.count != 1 || call.bg || call.refused {
			return
		}
		if t.matches(call) {
			call.session = session
			t.sessions[session] = call
		} else {
			t.recordLoopExclusion(call)
		}
		return
	}
	if call.command == "" || call.count != 1 || call.bg || call.refused {
		return
	}
	if !t.matches(call) {
		t.recordLoopExclusion(call)
		return
	}
	t.addWait(call, event.Time)
}

func (t *waitTracker) recordLoopExclusion(call *waitCall) {
	calls, invalid := t.callsOf(call)
	if invalid || len(calls) == 0 {
		return
	}
	if t.waitAll {
		if selectAnyWaitProgram(calls).Name != "" {
			return
		}
		// A command of wrappers alone is counted under "-", so its wrappers decide the ambiguity.
		if sameCallInAndOutOfLoop(calls, onlyWaitWrappers(calls)) {
			t.waitRows = append(t.waitRows, waitSample{At: call.at, Excluded: true})
		}
		return
	}
	var outside, inside bool
	for _, candidate := range calls {
		if !isRequestedWaitProgram(candidate, t.prog, t.sub) {
			continue
		}
		if candidate.Loop {
			inside = true
		} else {
			outside = true
		}
	}
	if inside && outside {
		t.waitRows = append(t.waitRows, waitSample{At: call.at, Excluded: true})
	}
}

// sameCallInAndOutOfLoop reports whether one call (name and first argument) runs both inside and outside a loop;
// wrappers count only when withWrappers is set.
func sameCallInAndOutOfLoop(calls []cachedShellCall, withWrappers bool) bool {
	loopCalls := make(map[waitProgramCallKey]bool, len(calls))
	for _, candidate := range calls {
		if candidate.Loop && !candidate.Background {
			loopCalls[waitProgramCallKeyOf(candidate)] = true
		}
	}
	for _, candidate := range calls {
		if candidate.Loop || candidate.Background || !withWrappers && candidate.wrapper() {
			continue
		}
		if loopCalls[waitProgramCallKeyOf(candidate)] {
			return true
		}
	}
	return false
}

func onlyWaitWrappers(calls []cachedShellCall) bool {
	for _, command := range calls {
		if !command.wrapper() {
			return false
		}
	}
	return true
}

type waitProgramCallKey struct {
	name   string
	arg0   string
	hasArg bool
}

func waitProgramCallKeyOf(call cachedShellCall) waitProgramCallKey {
	return waitProgramCallKey{name: call.Name, arg0: call.Arg0, hasArg: call.HasArg}
}

func sameWaitProgramCall(a, b cachedShellCall) bool {
	return waitProgramCallKeyOf(a) == waitProgramCallKeyOf(b)
}

func (t *waitTracker) matches(call *waitCall) bool {
	calls, invalid := t.callsOf(call)
	if matchedWaitCallData(calls, invalid, t.prog, t.sub) {
		return true
	}
	if !t.waitAll {
		return false
	}
	if invalid || len(calls) == 0 {
		return false
	}
	return onlyWaitWrappers(calls) && !sameCallInAndOutOfLoop(calls, true)
}

func (t *waitTracker) addWait(call *waitCall, end time.Time) {
	start := call.start(t.messages[call.message], end)
	if duration := end.Sub(start); duration >= 0 {
		if t.waitAll {
			calls, invalid := t.callsOf(call)
			program, sub, ok := waitCallDataIdentity(calls, invalid, "", "")
			if !ok {
				program, sub = "-", "-"
			}
			t.waitRows = append(t.waitRows, waitSample{At: call.at, Program: program, Sub: sub, Duration: duration})
		} else {
			t.waits = append(t.waits, duration)
		}
	}
}

// callsOf are the calls of the command of call, parsed once: when the call needs them, not when it comes.
func (t *waitTracker) callsOf(call *waitCall) ([]cachedShellCall, bool) {
	if !call.parsed {
		parse, text := t.parse, call.text
		if parse == nil {
			parse = parseWaitCalls
		}
		if text == "" {
			text = call.command
		}
		call.calls, call.invalid = parse(text)
		call.parsed = true
	}
	return call.calls, call.invalid
}

func (call *waitCall) start(priorCalls []*waitCall, result time.Time) time.Time {
	start := call.at
	if call.message == "" || call.sidechain {
		return start
	}
	for _, prior := range priorCalls {
		if prior.line < call.line && prior.done && !prior.refused && !prior.result.After(result) && prior.result.After(start) {
			start = prior.result
		}
	}
	return start
}

func (t *waitTracker) cachedEvent(event cachedWaitEvent) {
	call := t.calls[event.CallID]
	first := event.Role == transcript.Cmd && (call == nil || call.count == 0)
	t.eventCall(event)
	if call := t.calls[event.CallID]; first && call != nil && event.Command != "" {
		if event.unparsed != "" {
			call.text = event.unparsed
		} else {
			call.calls, call.invalid, call.parsed = event.Calls, event.Invalid, true
		}
	}
}

func permissionRefusal(raw []byte) bool {
	text := strings.ToLower(string(raw))
	for _, phrase := range []string{
		"doesn't want to proceed", "does not want to proceed", "rejected by user", "user rejected permission",
		"permission denied by user", "request interrupted by user", "blocked by a hook", "blocked by hook",
		"hook denied", "denied by permission hook", "denied by a permission hook",
		"pretooluse:bash hook error",
	} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// minWaitEvents — сколько событий нужно перцентилю: хвост (q выше 50) по меньшему числу событий не перцентиль,
// а медиане хватает трёх.
func minWaitEvents(q int) int {
	if q <= 50 {
		return 3
	}
	return 20
}

func reportWait(res result, opts options, stdout, stderr io.Writer) int {
	waits := res.waits
	if need := minWaitEvents(opts.q); len(waits) < need {
		fmt.Fprintf(stderr, "tl: %d wait event(s); --q %d needs at least %d\n", len(waits), opts.q, need)
		return exitFew
	}
	fmt.Fprintf(stderr, "tl: %d wait event(s)\n", len(waits))
	fmt.Fprintln(stdout, nearestWaitRank(waits, opts.q).Milliseconds())
	return 0
}

func nearestWaitRank(waits []time.Duration, q int) time.Duration {
	slices.Sort(waits)
	index := int(math.Ceil(float64(q)*float64(len(waits))/100)) - 1
	return waits[index]
}

// waitAllProgramTotal is the subcommand of the --wait-all row over all calls of a program.
const waitAllProgramTotal = "*"

func reportWaitAll(res result, stdout io.Writer) int {
	type key struct{ day, program, sub string }
	groups := map[key][]time.Duration{}
	for _, sample := range res.waitRows {
		if sample.Excluded {
			continue
		}
		local := sample.At.In(time.Local)
		k := key{local.Format(time.DateOnly), sample.Program, sample.Sub}
		groups[k] = append(groups[k], sample.Duration)
		// "*" sums every call of the program that day: a positional argument
		// (a session id, a query word) otherwise splits one program into many rows.
		total := key{k.day, k.program, waitAllProgramTotal}
		groups[total] = append(groups[total], sample.Duration)
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		if a.day != b.day {
			return strings.Compare(a.day, b.day)
		}
		if a.program != b.program {
			return strings.Compare(a.program, b.program)
		}
		return strings.Compare(a.sub, b.sub)
	})
	for _, k := range keys {
		waits := groups[k]
		p95 := nearestWaitRank(append([]time.Duration(nil), waits...), 95)
		max := slices.Max(waits)
		var sum time.Duration
		for _, wait := range waits {
			sum += wait
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%d\t%d\t%d\t%d\n", k.day, k.program, k.sub, len(waits), sum.Milliseconds(), p95.Milliseconds(), max.Milliseconds())
	}
	return 0
}

func waitSampleCount(samples []waitSample) int {
	count := 0
	for _, sample := range samples {
		if !sample.Excluded {
			count++
		}
	}
	return count
}

func matchedWaitCommand(command, prog, sub string) bool {
	calls, invalid := parseWaitCalls(command)
	return matchedWaitCallData(calls, invalid, prog, sub)
}

func parseWaitCalls(command string) ([]cachedShellCall, bool) {
	found, err := shellcmd.Calls(command)
	var nested *shellcmd.NestedError
	invalid := err != nil && !errors.As(err, &nested)
	calls := make([]cachedShellCall, 0, len(found))
	for i := range found {
		call := &found[i]
		c := cachedShellCall{Name: call.Name, Background: call.Background, Loop: call.Loop, Reads: readsFiles(call)}
		if len(call.Args) > 0 {
			c.Arg0, c.HasArg = call.Args[0], true
		}
		calls = append(calls, c)
	}
	return calls, invalid
}

func matchedWaitCallData(found []cachedShellCall, invalid bool, prog, sub string) bool {
	_, _, ok := waitCallDataIdentity(found, invalid, prog, sub)
	return ok
}

var waitSubPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)

func waitCallDataIdentity(found []cachedShellCall, invalid bool, requestedProgram, requestedSub string) (string, string, bool) {
	if invalid {
		return "", "", false
	}
	program := selectWaitProgram(found, requestedProgram, requestedSub)
	if program.Name == "" || program.Loop {
		return "", "", false
	}
	sub := "-"
	if program.HasArg && waitSubPattern.MatchString(program.Arg0) {
		sub = program.Arg0
	}
	return program.Name, sub, true
}

func selectWaitProgram(found []cachedShellCall, requestedProgram, requestedSub string) cachedShellCall {
	if requestedProgram != "" {
		return selectNamedWaitProgram(found, requestedProgram, requestedSub)
	}
	return selectAnyWaitProgram(found)
}

func selectNamedWaitProgram(found []cachedShellCall, requestedProgram, requestedSub string) cachedShellCall {
	var program cachedShellCall
	count := 0
	for _, call := range found {
		if call.Loop && !isRequestedWaitProgram(call, requestedProgram, requestedSub) {
			continue
		}
		if isRequestedWaitProgram(call, requestedProgram, requestedSub) {
			count++
			program = call
			continue
		}
		if !call.wrapper() {
			return cachedShellCall{}
		}
	}
	if count != 1 {
		return cachedShellCall{}
	}
	return program
}

func selectAnyWaitProgram(found []cachedShellCall) cachedShellCall {
	var program cachedShellCall
	for _, call := range found {
		if call.Loop || call.wrapper() {
			continue
		}
		if call.Background || program.Name != "" {
			return cachedShellCall{}
		}
		program = call
	}
	if program.Name != "" {
		if selected := selectWaitProgramCall(found, program); selected.Name != "" {
			return selected
		}
	}
	var first cachedShellCall
	for _, call := range found {
		if !call.Background && !call.Loop {
			first = call
			break
		}
	}
	if first.Name != "" {
		return selectWaitProgramCall(found, first)
	}
	return cachedShellCall{}
}

func selectWaitProgramCall(found []cachedShellCall, requested cachedShellCall) cachedShellCall {
	var program cachedShellCall
	count := 0
	for _, call := range found {
		if sameWaitProgramCall(call, requested) {
			if call.Background {
				continue
			}
			count++
			program = call
			continue
		}
		if call.Loop || call.wrapper() {
			continue
		}
		return cachedShellCall{}
	}
	if count != 1 {
		return cachedShellCall{}
	}
	return program
}

func isRequestedWaitProgram(call cachedShellCall, requestedProgram, requestedSub string) bool {
	return call.Name == requestedProgram &&
		(requestedSub == "" || call.HasArg && call.Arg0 == requestedSub) && !call.Background
}
