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
	runsNothing := shellNoExec(shell, args) || slices.ContainsFunc(args[:index], func(arg string) bool {
		return arg == "--version" || arg == "--help"
	})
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
