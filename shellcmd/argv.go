package shellcmd

import (
	"slices"
	"strings"
)

// Unwrap finds the program argv runs behind wrappers such as env, sudo, nohup,
// systemd-run and xargs: argv[start] is its word, via names the wrappers before
// it in order, without directories. A wrapper that runs no program of argv is
// the program itself: env alone, command -v x, sudo -l x, a wrapper with an
// option Unwrap does not know, and one that takes its command as a script
// (env -S, su -c, flock -c), whose calls Calls reads. The command word of
// parallel may be a script too. A word that is not a literal stays in argv as
// its source text or "". start is len(argv) only for an empty argv. Versions of
// sudo differ in the assignments they take before the program: this is the one
// 1.9 runs, X=1 of sudo -u -- X=1 kill, while Calls gives those of all.
func Unwrap(argv []string) (start int, via []string) {
	initShellTables()
	for start < len(argv) {
		name, args := baseName(argv[start]), argv[start+1:]
		if !wrapperSet[name] || !wrapperOptionsKnown(name, args) || wrapperRunsScript(name, args) {
			break
		}
		next, ok := wrappedIndex(name, args)
		if name == "sudo" {
			if i, found := sudoValueDashDash(args); found && !sudoRunsNothing(args[:i]) {
				next, ok = i, true
			}
		}
		if !ok {
			break
		}
		via = append(via, name)
		start += 1 + next
	}
	return start, via
}

// ScriptSource is where a shell takes its script from.
type ScriptSource int

const (
	// NoScript: the shell runs nothing: -n in bash, sh and zsh, --version,
	// --help, -c without a text, or options of fish that cannot be read.
	NoScript ScriptSource = iota
	// ScriptText: the text given to -c.
	ScriptText
	// ScriptFile: a script file.
	ScriptFile
	// ScriptStdin: standard input.
	ScriptStdin
	// ScriptModule: a module run with -m.
	ScriptModule
)

// ShellScript tells what the shell (IsShell) named without a directory runs
// with the arguments args. For ScriptText and ScriptFile script is the text or
// the path, args[index] is its word (fish --command=TEXT holds both), and the
// words after it are the parameters: from $0 for a text, from $1 for a file.
// For ScriptStdin the parameters start at args[index].
func ShellScript(shell string, args []string) (source ScriptSource, index int, script string) {
	offset := 0
	index, command, stdin := shellArgs(shell, args)
	if shell == "fish" {
		scripts, _, _, valid := fishInvocationOptions(args)
		if !valid {
			return NoScript, len(args), ""
		}
		for _, text := range scripts {
			if text.command {
				offset = text.offset
				break
			}
		}
	}
	index = min(index, len(args))
	runsNothing := shellNoExec(shell, args) || shellPrintsAndExits(shell, args)
	switch {
	case runsNothing || command && index == len(args):
		return NoScript, len(args), ""
	case command:
		return ScriptText, index, args[index][offset:]
	case stdin || index == len(args):
		return ScriptStdin, index, ""
	default:
		return ScriptFile, index, args[index]
	}
}

// gitValueOptions are the options of git itself whose value may be the next word.
var gitValueOptions = []string{
	"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source", "--shallow-file",
}

// GitValueOptions returns the options of git itself whose value may be the next word, for a caller that has to look for
// the subcommand where GitSubcommand cannot be called, as a shell script does.
func GitValueOptions() []string { return slices.Clone(gitValueOptions) }

// GitSubcommand returns the index in args, the arguments of git, of the
// subcommand after the options of git itself. It is len(args) when there is
// none, also for an option with which git prints and exits: --version, --help,
// --exec-path and the like. An unknown option is taken for a flag.
func GitSubcommand(args []string) int {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case slices.Contains(gitValueOptions, arg):
			i++
		case !strings.HasPrefix(arg, "-"):
			return i
		case strings.HasPrefix(arg, "--list-cmds="), slices.Contains([]string{
			"-v", "--version", "-h", "--help", "--exec-path", "--html-path", "--man-path", "--info-path",
		}, arg):
			return len(args)
		}
	}
	return len(args)
}

// The one-letter options of python that take no value, and those that take one: the rest of the word or the next one.
const (
	pythonSwitches = "bBdEiIOPqRsStuvx"
	pythonValues   = "WX"
)

// PythonProgram tells what python runs with the arguments args, in the terms of ShellScript. For ScriptText, ScriptFile
// and ScriptModule script is the text, the path or the name of the module, args[index] is its word (-cTEXT holds both),
// and the words after it are the parameters. For ScriptStdin the parameters start at args[index]. NoScript: python prints
// its help or version, or refuses an option.
func PythonProgram(args []string) (source ScriptSource, index int, script string) {
	for i := 0; i < len(args); i++ {
		arg, file := args[i], false
		if arg == "--" {
			if i++; i == len(args) {
				break
			}
			arg, file = args[i], true
		}
		if arg == "-" {
			return ScriptStdin, i + 1, ""
		}
		if file || !strings.HasPrefix(arg, "-") {
			return ScriptFile, i, arg
		}
		option, value := pythonOption(arg)
		if option == pythonStops {
			return NoScript, len(args), ""
		}
		if option == 0 {
			continue
		}
		if value == "" {
			if i++; i == len(args) {
				return NoScript, len(args), ""
			}
			value = args[i]
		}
		switch option {
		case 'c':
			return ScriptText, i, value
		case 'm':
			return ScriptModule, i, value
		case pythonPycs:
			if value != "default" && value != "always" && value != "never" {
				return NoScript, len(args), ""
			}
		}
	}
	return ScriptStdin, len(args), ""
}

// Answers of pythonOption that are no letter of an option with a value.
const (
	pythonStops = '?' // with this word python runs nothing
	pythonPycs  = '-' // --check-hash-based-pycs, the long option with a value
)

// pythonOption reads a word of options of python: the letter of the one in it that takes a value, with the rest of the
// word as the value, or 0 when none does.
func pythonOption(word string) (option rune, value string) {
	if word == "--check-hash-based-pycs" {
		return pythonPycs, ""
	}
	for i, letter := range word[1:] {
		switch {
		case letter == 'c' || letter == 'm' || strings.ContainsRune(pythonValues, letter):
			return letter, word[i+2:]
		case !strings.ContainsRune(pythonSwitches, letter):
			return pythonStops, ""
		}
	}
	return 0, ""
}

// nodeOptions are the options of node that say where its program is. The text after -p and --print may be left out, so
// they are not among those with a value: -pe is -p -e.
var nodeOptions = optionTable{
	values: "Cer", program: "ep", longProgram: []string{"--eval", "--print"},
	long: []string{
		"--conditions", "--env-file", "--eval", "--experimental-loader", "--import", "--input-type", "--loader", "--require", "--title",
	},
	checks: []string{"-c", "--check"},
}

// programOptions gives the options of node, ruby and perl; for another name it has none.
func programOptions(interpreter string) (options optionTable, ok bool) {
	switch interpreter {
	case "node":
		return nodeOptions, true
	case "ruby", "perl":
		return inPlaceEditors[interpreter], true
	}
	return optionTable{}, false
}

// InterpreterProgram tells what node, ruby or perl runs with the arguments args, in the terms of ShellScript. For
// ScriptText and ScriptFile script is the text or the path and args[index] is its word (--eval=TEXT holds both). The words
// after it are the parameters, but ruby and perl read options after a text too, and another -e adds to it: script is the
// first text. For ScriptStdin the parameters start at args[index]. NoScript: a value is missing, node -c has no file, for
// it only checks the syntax, or interpreter is another name. Options with which an interpreter only prints, as --version,
// are not told apart.
func InterpreterProgram(interpreter string, args []string) (source ScriptSource, index int, script string) {
	options, ok := programOptions(interpreter)
	if !ok {
		return NoScript, len(args), ""
	}
	checks := false
	for i := 0; i < len(args); i++ {
		arg, operand := args[i], false
		if arg == "--" {
			if i++; i == len(args) {
				break
			}
			arg, operand = args[i], true
		}
		if arg == "-" {
			if checks {
				break
			}
			return ScriptStdin, i + 1, ""
		}
		if operand || !strings.HasPrefix(arg, "-") {
			return ScriptFile, i, arg
		}
		checks = checks || slices.Contains(options.checks, arg)
		option := options.read(arg)
		if option.program && !option.takesNext {
			if option.value != "" {
				return ScriptText, i, option.value
			}
			// node -p
			option.takesNext = i+1 < len(args) && !strings.HasPrefix(args[i+1], "-")
			option.program = option.takesNext
		}
		if !option.takesNext {
			continue
		}
		if i++; i == len(args) {
			return NoScript, len(args), ""
		}
		if option.program {
			return ScriptText, i, args[i]
		}
	}
	if checks {
		return NoScript, len(args), ""
	}
	return ScriptStdin, len(args), ""
}
