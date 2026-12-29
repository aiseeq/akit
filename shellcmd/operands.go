package shellcmd

import (
	"slices"
	"strings"
	"sync"
)

// SourceFile returns the index in args, the arguments of source and of ., of
// the file they run: options end at --, and -p PATH (bash 5.3) names the search
// path, not the file. It returns false when nothing runs: there is no file, or
// another option, which is an error.
func SourceFile(args []string) (index int, ok bool) {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--":
			return i + 1, i+1 < len(args)
		case arg == "-p":
			i++
		case strings.HasPrefix(arg, "-p"):
		case len(arg) > 1 && arg[0] == '-':
			return len(args), false
		default:
			return i, true
		}
	}
	return len(args), false
}

// WrapperOption is an option a wrapper reads before its command.
type WrapperOption struct {
	// Name is the option with its dashes, a long one in full: -C, --chdir. It is
	// empty for an assignment, which sudo takes among its options.
	Name string
	// Value is the value of the option, or the whole assignment.
	Value string
	// Index is the word of the option, ValueIndex the word that holds the value:
	// the same one for -C/tmp and --chdir=/tmp, -1 without a value.
	Index, ValueIndex int
}

// WrapperOptions reads the options of the wrapper name, one that Unwrap knows,
// from its arguments; end is the index of the first word after them and after
// --, for sudo the one Unwrap gives. An option may come more than once: for env
// -C and sudo -D the last one counts. An unknown option is taken for a flag.
// The options in the text of env -S are given too, with the index of the word
// that holds the text; when the command is in the text, end is the word after
// it. An option of xargs and parallel whose value may be left out, as -i, comes
// without the value and without the letters after it.
func WrapperOptions(name string, args []string) (options []WrapperOption, end int) {
	initShellTables()
	for end < len(args) && wrapperOptionWord(name, args[end]) {
		i := end
		if args[i] == "--" {
			return options, i + 1
		}
		end = optionNext(name, args, i)
		options = appendWrapperOptions(options, name, args, i, end)
		if name == "sudo" && sudoValueEnds(args, end) {
			break
		}
		if last := options[len(options)-1]; name == "env" && (last.Name == "-S" || last.Name == "--split-string") && last.ValueIndex >= 0 {
			return envSplitOptions(options, args, end)
		}
	}
	return options, end
}

// envSplitOptions goes on after env -S, the last of options, whose words end before next: its text goes before the words
// that follow, and the options may go on in them.
func envSplitOptions(options []WrapperOption, args []string, next int) ([]WrapperOption, int) {
	text := options[len(options)-1]
	words := envSplitWords(text.Value)
	index := func(i int) int {
		if i < len(words) {
			return text.ValueIndex
		}
		return next + i - len(words)
	}
	more, end := WrapperOptions("env", slices.Concat(words, args[next:]))
	for _, option := range more {
		option.Index = index(option.Index)
		if option.ValueIndex >= 0 {
			option.ValueIndex = index(option.ValueIndex)
		}
		options = append(options, option)
	}
	return options, next + max(0, end-len(words))
}

// appendWrapperOptions adds the options of the word args[i]; next is the index of the word after them and their value.
func appendWrapperOptions(options []WrapperOption, name string, args []string, i, next int) []WrapperOption {
	arg := args[i]
	option := WrapperOption{Name: arg, Index: i, ValueIndex: -1}
	if next == i+2 {
		option.Value, option.ValueIndex = args[i+1], i+1
	}
	if sudoEnvWord(name, arg) {
		option.Name, option.Value, option.ValueIndex = "", arg, i
		return append(options, option)
	}
	if strings.HasPrefix(arg, "--") {
		key, value, attached := strings.Cut(arg, "=")
		option.Name = wrapperLongOption(name, key)
		if attached {
			option.Value, option.ValueIndex = value, i
		}
		return append(options, option)
	}
	if _, whole := dashWordOption(name, args, i); whole {
		return append(options, option)
	}
	for j := 1; j < len(arg); j++ {
		key, takesValue := shortOptionAt(name, arg, j)
		option.Name = key
		switch {
		case (name == "xargs" || name == "parallel") && strings.Contains("-i-e-l", key):
			return append(options, WrapperOption{Name: key, Index: i, ValueIndex: -1})
		case !takesValue && !optionalValueOptionSet[name][key]:
			options = append(options, WrapperOption{Name: key, Index: i, ValueIndex: -1})
			continue
		case j+1 < len(arg):
			option.Value, option.ValueIndex = arg[j+1:], i
		}
		return append(options, option)
	}
	return options
}

// KillArgs is what the arguments of kill ask for.
type KillArgs struct {
	// Signals are the signals given, in order; Signal tells which one is sent.
	Signals []KillSignal
	// Targets is the index of the first target, the number of arguments when there is none.
	Targets int
	// Lists tells that kill only prints: signals for -l, -L, --list and --table, PIDs for -p and --pid, which only /bin/kill
	// knows and the builtin refuses.
	Lists bool
}

// KillSignal is a signal in the arguments of kill.
type KillSignal struct {
	// Value is the signal as written, without the dash or the option: 9, KILL, SIGKILL, $S.
	Value string
	// Index is the word that holds it.
	Index int
	// Later marks a signal of --timeout, sent after the first one when the process is still there.
	Later bool
}

// Signal is the signal kill sends first: the last one that is not Later, empty for none, when kill sends TERM. A caller
// that lets a harmless signal through looks at all Signals: one may be sent later, and an expansion in one without
// quotes may bring targets.
func (k *KillArgs) Signal() string {
	for _, signal := range slices.Backward(k.Signals) {
		if !signal.Later {
			return signal.Value
		}
	}
	return ""
}

// ParseKill reads the arguments of kill as the builtin of bash does: -s, -n and
// --signal may be repeated and the last one counts, -9 is a signal only when
// none is given before it and a process group after that, -- ends the options.
// It also knows what only other versions of kill accept: a value attached to
// -s and -n, --signal=9, and --verbose, --all, --require-handler, --pid,
// --queue and --timeout.
func ParseKill(args []string) KillArgs {
	kill := KillArgs{Targets: len(args)}
	signal, value := false, false // a signal and another option with a value were given
	for i := 0; i < len(args); {
		arg := args[i]
		switch {
		case arg == "--":
			kill.Targets = i + 1
			return kill
		case arg == "-l" || arg == "-L" || arg == "--list" || arg == "--table" || strings.HasPrefix(arg, "--list="):
			return KillArgs{Targets: len(args), Lists: true}
		case !signal && (arg == "-p" || arg == "--pid"): // after a signal the builtin takes it for a target and goes on
			return KillArgs{Targets: len(args), Lists: true}
		}
		if words := killPlainOption(arg); words > 0 {
			if words == 3 && i+2 < len(args) {
				kill.Signals = append(kill.Signals, KillSignal{Value: args[i+2], Index: i + 2, Later: true})
			}
			value = value || words > 1
			i += words
			continue
		}
		text, at, next, option := killSignalOption(args, i)
		bare := at == i && text == arg[min(1, len(arg)):] // -9 or -KILL
		if !option || arg == "-" || bare && (signal || value && integerWord(text)) {
			kill.Targets = i
			return kill
		}
		if at == len(args) { // an option without its value: kill does nothing
			return KillArgs{Targets: len(args)}
		}
		kill.Signals = append(kill.Signals, KillSignal{Value: text, Index: at})
		signal = true
		i = next
	}
	return kill
}

// killPlainOption is the number of words of an option of kill that is not the signal to send, 0 for another word. The
// last word of --timeout is a signal to send later.
func killPlainOption(arg string) int {
	switch arg {
	case "--verbose", "-v", "-a", "--all", "-r", "--require-handler":
		return 1
	case "-q", "--queue":
		return 2
	case "--timeout":
		return 3
	}
	return 0
}

// killSignalOption reads the word args[i] of kill that gives a signal: its text, the word that holds it, which is
// len(args) when the value is missing, and the word after the option.
func killSignalOption(args []string, i int) (value string, at, next int, ok bool) {
	arg := args[i]
	if arg == "-s" || arg == "--signal" || arg == "-n" {
		if i+1 >= len(args) {
			return "", len(args), i + 2, true
		}
		return args[i+1], i + 1, i + 2, true
	}
	if value, ok := strings.CutPrefix(arg, "--signal="); ok {
		return value, i, i + 1, true
	}
	if !strings.HasPrefix(arg, "-") {
		return "", i, i, false
	}
	// -stop and -sigterm are names, not values of -s.
	if len(arg) > 2 && (arg[1] == 's' || arg[1] == 'n') && (strings.ContainsAny(arg, "$`") || !signalName(arg[1:])) {
		return arg[2:], i, i + 1, true
	}
	return arg[1:], i, i + 1, true
}

// pgrepValues and pgrepFlags are the long options of pgrep, pkill and pidwait with a value and without one.
var (
	pgrepValues = sync.OnceValue(func() map[string]bool {
		return set("--signal", "--cgroup", "--delimiter", "--pgroup", "--group", "--older", "--pid", "--parent", "--session",
			"--terminal", "--euid", "--uid", "--pidfile", "--ns", "--nslist", "--queue", "--runstates", "--env")
	})
	pgrepFlags = sync.OnceValue(func() map[string]bool {
		return set("--ignore-ancestors", "--require-handler", "--count", "--list-name", "--list-full", "--full", "--ignore-case",
			"--newest", "--oldest", "--inverse", "--lightweight", "--exact", "--logpidfile", "--echo", "--quiet", "--shell-quote",
			"--mrelease", "--help", "--version")
	})
)

// pgrepValueLetters are the short options of pgrep, pkill and pidwait with a value.
const pgrepValueLetters = "dFgGOPpqrstuU"

// PgrepArgs is what the arguments of pgrep, pkill or pidwait ask for.
type PgrepArgs struct {
	// Pattern is the index of the word of the pattern, the number of arguments when there is none.
	Pattern int
	// Full tells of -f, which matches the whole command line.
	Full bool
	// IgnoreAncestors tells of -A, which leaves out the processes above pgrep.
	IgnoreAncestors bool
	// Inverse tells of -v, which takes the processes that do not match. pkill has only --inverse and refuses the letter.
	Inverse bool
}

// ParsePgrep reads the arguments of pgrep, pkill or pidwait. Options may follow the pattern.
func ParsePgrep(name string, args []string) PgrepArgs {
	pgrep := PgrepArgs{Pattern: len(args)}
	signal := -1
	if name == "pkill" {
		signal = pkillSignal(args)
	}
	ended, value := false, false
	for i, arg := range args {
		switch {
		case i == signal:
		case value:
			value = false
		case ended || len(arg) < 2 || arg[0] != '-':
			pgrep.Pattern = min(pgrep.Pattern, i)
		case arg == "--":
			ended = true
		default:
			value = pgrep.option(arg)
		}
	}
	return pgrep
}

// PgrepPattern is Pattern, Full and IgnoreAncestors of ParsePgrep.
func PgrepPattern(name string, args []string) (index int, full, ignoreAncestors bool) {
	pgrep := ParsePgrep(name, args)
	return pgrep.Pattern, pgrep.Full, pgrep.IgnoreAncestors
}

// pkillSignal is the word such as -9 or -INT, wherever it stands, that pkill takes out before it reads the options, -1
// without one. Of the words with an expansion it is one like -$S, before --.
func pkillSignal(args []string) int {
	ended := false
	for i, arg := range args {
		ended = ended || arg == "--"
		name, dash := strings.CutPrefix(arg, "-")
		if dash && signalName(name) && (!strings.ContainsAny(name, "$`") || !ended && name[0] == '$') {
			return i
		}
	}
	return -1
}

// option reads one word of options; value tells that the next word is a value.
func (p *PgrepArgs) option(arg string) (value bool) {
	if strings.HasPrefix(arg, "--") {
		key, _, attached := strings.Cut(arg, "=")
		option, _ := optionByPrefix(key, pgrepValues(), pgrepFlags(), nil)
		p.Full = p.Full || option == "--full"
		p.IgnoreAncestors = p.IgnoreAncestors || option == "--ignore-ancestors"
		p.Inverse = p.Inverse || option == "--inverse"
		return pgrepValues()[option] && !attached
	}
	for j := 1; j < len(arg); j++ {
		if strings.IndexByte(pgrepValueLetters, arg[j]) >= 0 {
			return j == len(arg)-1
		}
		p.Full = p.Full || arg[j] == 'f'
		p.IgnoreAncestors = p.IgnoreAncestors || arg[j] == 'A'
		p.Inverse = p.Inverse || arg[j] == 'v'
	}
	return false
}
