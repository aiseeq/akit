package shellcmd

import (
	"slices"
	"strings"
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
// --. An option may come more than once: for env -C and sudo -D the last one
// counts. An unknown option is taken for a flag. The options of env end after
// -S, whose text goes before the words that follow. An option of xargs and
// parallel whose value may be left out, as -i, comes without the value and
// without the letters after it.
func WrapperOptions(name string, args []string) (options []WrapperOption, end int) {
	initShellTables()
	for end < len(args) && wrapperOptionWord(name, args[end]) {
		i := end
		if args[i] == "--" {
			return options, i + 1
		}
		end = optionNext(name, args, i)
		options = appendWrapperOptions(options, name, args, i, end)
		if last := options[len(options)-1].Name; name == "env" && (last == "-S" || last == "--split-string") {
			break
		}
	}
	return options, end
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
	// Signal is the signal as written, without the dash or the option: 9, KILL,
	// SIGKILL, $S. It is empty when none is given, and kill sends TERM.
	Signal string
	// SignalIndex is the word that holds Signal, -1 when none is given.
	SignalIndex int
	// Targets is the index of the first target, the number of arguments when there is none.
	Targets int
	// Lists tells that kill only prints signals: -l, -L, --list, --table.
	Lists bool
}

// ParseKill reads the arguments of kill as the builtin of bash does: -s, -n and
// --signal may be repeated and the last one counts, -9 is a signal only when
// none is given before it and a process group after that, -- ends the options.
// It also knows what only other versions of kill accept: a value attached to
// -s and -n, --signal=9, and --verbose, --all, --queue and --timeout.
func ParseKill(args []string) KillArgs {
	kill := KillArgs{SignalIndex: -1, Targets: len(args)}
	for i := 0; i < len(args); {
		arg := args[i]
		switch {
		case arg == "--":
			kill.Targets = i + 1
			return kill
		case arg == "-l" || arg == "-L" || arg == "--list" || arg == "--table" || strings.HasPrefix(arg, "--list="):
			return KillArgs{SignalIndex: -1, Targets: len(args), Lists: true}
		}
		if words := killPlainOption(arg); words > 0 {
			i += words
			continue
		}
		value, at, next, option := killSignalOption(args, i)
		if !option || arg == "-" || at == i && kill.SignalIndex >= 0 && value == arg[1:] {
			kill.Targets = i
			return kill
		}
		if at == len(args) {
			return KillArgs{SignalIndex: -1, Targets: len(args)}
		}
		kill.Signal, kill.SignalIndex = value, at
		i = next
	}
	return kill
}

// killPlainOption is the number of words of an option of kill that sets no signal, 0 for another word.
func killPlainOption(arg string) int {
	switch arg {
	case "--verbose", "-v", "-a", "--all":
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

// pgrepLongOptions are the long options of pgrep, pkill and pidwait; true for one with a value.
var pgrepLongOptions = map[string]bool{
	"--signal": true, "--ignore-ancestors": false, "--require-handler": false, "--count": false, "--cgroup": true,
	"--delimiter": true, "--list-name": false, "--list-full": false, "--full": false, "--pgroup": true, "--group": true,
	"--ignore-case": false, "--newest": false, "--oldest": false, "--older": true, "--pid": true, "--parent": true,
	"--session": true, "--terminal": true, "--euid": true, "--uid": true, "--inverse": false, "--lightweight": false,
	"--exact": false, "--pidfile": true, "--logpidfile": false, "--echo": false, "--ns": true, "--nslist": true,
	"--queue": true, "--quiet": false, "--runstates": true, "--env": true, "--shell-quote": false, "--mrelease": false,
	"--help": false, "--version": false,
}

// pgrepValueLetters are the short options of pgrep, pkill and pidwait with a value.
const pgrepValueLetters = "dFgGOPpqrstuU"

// PgrepPattern reads the arguments of pgrep, pkill or pidwait: index is the
// word of the pattern, the number of arguments when there is none, full tells
// of -f, which matches the whole command line, and ignoreAncestors of -A, which
// leaves out the processes above pgrep. Options may follow the pattern.
func PgrepPattern(name string, args []string) (index int, full, ignoreAncestors bool) {
	index = len(args)
	signal := -1
	if name == "pkill" {
		// pkill takes the first word such as -9 or -INT out before it reads the options.
		signal = slices.IndexFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-") && signalName(arg[1:]) })
	}
	ended, value := false, false
	for i, arg := range args {
		switch {
		case i == signal:
		case value:
			value = false
		case ended || len(arg) < 2 || arg[0] != '-':
			index = min(index, i)
		case arg == "--":
			ended = true
		default:
			var f, a bool
			f, a, value = pgrepOption(arg)
			full, ignoreAncestors = full || f, ignoreAncestors || a
		}
	}
	return index, full, ignoreAncestors
}

// pgrepOption reads one word of options; value tells that the next word is a value.
func pgrepOption(arg string) (full, ignoreAncestors, value bool) {
	if strings.HasPrefix(arg, "--") {
		key, _, attached := strings.Cut(arg, "=")
		option := pgrepLongOption(key)
		return option == "--full", option == "--ignore-ancestors", pgrepLongOptions[option] && !attached
	}
	for j := 1; j < len(arg); j++ {
		if strings.IndexByte(pgrepValueLetters, arg[j]) >= 0 {
			return full, ignoreAncestors, j == len(arg)-1
		}
		full = full || arg[j] == 'f'
		ignoreAncestors = ignoreAncestors || arg[j] == 'A'
	}
	return full, ignoreAncestors, false
}

// pgrepLongOption is the option key names in full or by the only prefix, else key itself.
func pgrepLongOption(key string) string {
	if _, ok := pgrepLongOptions[key]; ok {
		return key
	}
	found := key
	for option := range pgrepLongOptions {
		if strings.HasPrefix(option, key) {
			if found != key {
				return key
			}
			found = option
		}
	}
	return found
}
