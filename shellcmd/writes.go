package shellcmd

import (
	"slices"
	"strings"
)

// FileWrite is a file a call writes.
type FileWrite struct {
	// Path is the literal value of the word, or its source text when it has an expansion.
	Path  string
	Tilde Tilde
}

// Writes returns the files c writes by its redirections, then those it edits in
// place (InPlaceFiles). Files a program writes by its nature, as tee, cp or the
// w command of sed do, are not among them, and neither is the target of <>.
func (c Call) Writes() []FileWrite {
	var writes []FileWrite
	for i := range c.Redirs {
		if redir := &c.Redirs[i]; RedirWrites(redir.Op, redir.N, redir.Target, true) {
			writes = append(writes, FileWrite{Path: redir.Target, Tilde: redir.Tilde})
		}
	}
	files, _ := InPlaceFiles(c.Name, c.Args)
	for _, i := range files {
		writes = append(writes, FileWrite{Path: c.Args[i], Tilde: c.ArgTilde(i)})
	}
	return writes
}

// RedirWrites reports whether a redirection writes the file target names: op is
// the operator, n the descriptor before it, empty by default, as in Redir. The
// word of >& is a file only for standard output and when it is no descriptor
// (1, 1-) and no -; literal is false for a word with an expansion, whose value
// may be a file. Quotes, which make a file of "2-", are not seen in target.
// <> opens a file for both and is not reported.
func RedirWrites(op, n, target string, literal bool) bool {
	if op == ">&" {
		return (n == "" || strings.TrimLeft(n, "0") == "1") && (!literal || !descriptorWord(target))
	}
	return strings.HasPrefix(op, ">") || strings.HasPrefix(op, "&>")
}

// descriptorWord reports a word that names a descriptor after >&: 1, 1- (moved) or - (closed). An empty one is an error of
// the shell and names no file either.
func descriptorWord(word string) bool {
	return strings.Trim(strings.TrimSuffix(word, "-"), "0123456789") == ""
}

// optionTable tells how a program that takes a script reads its options.
type optionTable struct {
	values      string   // letters with a value: the rest of the word or the next word
	attached    string   // letters whose value, if any, is the rest of the word
	single      string   // letters whose value is the one character after them
	program     string   // letters whose value is the program, else the first operand is it
	long        []string // long options with a value
	longProgram []string // long options whose value is the program
	// maybeProgram are options after which the next word, if it is no option, is the program.
	maybeProgram []string
	noStdin      []string // options with which the program, when no word names it, is not standard input
	noScript     []string // options with which no program of the arguments or standard input runs
	noDash       bool     // a value in the next word does not begin with -
	permuted     bool     // as in getopt_long, options may follow operands and long ones may be abbreviated
}

// : stands for the value of perl -d:MOD and ruby -W:CATEGORY.
var inPlaceEditors = map[string]optionTable{
	"sed": {
		values: "efl", attached: "i", program: "ef", permuted: true,
		long: []string{"--expression", "--file", "--line-length"}, longProgram: []string{"--expression", "--file"},
	},
	"perl": {values: "eEI", attached: "iCDFMVmx:", program: "eE"},
	"ruby": {values: "eCEIXr", attached: "iFTx:", single: "K", program: "e", long: []string{
		"--backtrace-limit", "--crash-report", "--disable", "--dump", "--enable", "--encoding", "--external-encoding",
		"--internal-encoding", "--parser",
	}},
}

// InPlaceFiles reports whether the options in args, the arguments of sed, perl
// or ruby, ask to edit files in place, and the indexes in args of the files. In
// sed -Ei and perl -pi.bak they do; in sed -es/i/x/ and perl -Ei the i belongs
// to a program. For another name it returns nil and false.
func InPlaceFiles(name string, args []string) (files []int, inPlace bool) {
	editor, ok := inPlaceEditors[name]
	if !ok {
		return nil, false
	}
	program, ended := false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if ended || len(arg) < 2 || arg[0] != '-' {
			files = append(files, i)
			ended = ended || !editor.permuted
			continue
		}
		if arg == "--" {
			ended = true
			continue
		}
		option := editor.read(arg)
		inPlace = inPlace || option.inPlace
		program = program || option.program
		if option.takesNext {
			i++
		}
	}
	if !inPlace {
		return nil, false
	}
	if !program {
		files = files[min(1, len(files)):]
	}
	return files, true
}

// optionWord is what a word of options says. value is the rest of the word, when it is the value of its last option.
type optionWord struct {
	inPlace, program, takesNext bool
	value                       string
}

// read reads one word of options.
func (e *optionTable) read(arg string) optionWord {
	var option optionWord
	if key, value, attached := strings.Cut(arg, "="); strings.HasPrefix(arg, "--") {
		named := func(long string) bool { return long == key || e.permuted && strings.HasPrefix(long, key) }
		option.inPlace = e.permuted && named("--in-place") // ruby and perl have no long one
		option.program = slices.ContainsFunc(e.longProgram, named)
		option.takesNext = !attached && slices.ContainsFunc(e.long, named)
		option.value = value
		return option
	}
	for j := 1; j < len(arg); j++ {
		letter := arg[j : j+1]
		option.inPlace = option.inPlace || letter == "i"
		option.program = option.program || strings.Contains(e.program, letter)
		if strings.Contains(e.values, letter) {
			option.takesNext = j == len(arg)-1
			option.value = arg[j+1:]
			break
		}
		if strings.Contains(e.single, letter) {
			j++
		}
		if strings.Contains(e.attached, letter) {
			break
		}
	}
	return option
}
