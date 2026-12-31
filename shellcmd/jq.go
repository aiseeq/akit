package shellcmd

import (
	"regexp"
	"slices"
	"strings"
)

// Jq is what the arguments of a jq call tell of the data it reads. The places are indexes of the arguments.
type Jq struct {
	Filter     string    // the program, or its file with -f; empty when there is none
	FilterAt   int       // where Filter stands; -1 when there is none
	FromFile   bool      // Filter is a file, by -f
	Files      []string  // the files of its input, "-" among them; empty: stdin
	FilesAt    []int     // where each of Files stands
	Values     []JqValue // what --arg, --argjson, --slurpfile, --rawfile and --argfile give, in the order of the arguments
	ReadsInput bool      // false with -n, unless the program asks for the input itself
	ReadsAside bool      // files given to --slurpfile and the like are read whatever the input
}

// JqValue is a variable that an option gives to the program: a text, a JSON value or the file of one.
type JqValue struct {
	Option string // without dashes: "arg", "slurpfile"
	Name   string
	Value  string
	At     int // where Value stands
}

// jqValues are the options of jq that take the arguments after them, with their number; -1 — all operands but the program.
var jqValues = map[string]int{"L": 1, "library-path": 1, "indent": 1, "arg": 2, "argjson": 2, "slurpfile": 2, "rawfile": 2,
	"argfile": 2, "args": -1, "jsonargs": -1}

var jqInputPattern = regexp.MustCompile(`\binputs?\b`)

// ParseJq reads the arguments after the name jq. What a program from a file (-f) asks for is not known: it is taken to read the input.
func ParseJq(args []string) Jq {
	options, operands := splitOptions(args, jqValues)
	has := func(names ...string) bool {
		return slices.ContainsFunc(options, func(o splitOption) bool { return slices.Contains(names, o.name) })
	}
	jq := Jq{FilterAt: -1, FromFile: has("f", "from-file"), ReadsAside: has("slurpfile", "rawfile", "argfile")}
	if len(operands) > 0 {
		jq.FilterAt, jq.FilesAt = operands[0], operands[1:]
		jq.Filter, jq.Files = args[jq.FilterAt], append([]string{}, argsAt(args, jq.FilesAt)...)
	}
	for _, o := range options {
		if value := o.at + 2; jqValues[o.name] == 2 && !o.attached && value < len(args) {
			jq.Values = append(jq.Values, JqValue{Option: o.name, Name: args[o.at+1], Value: args[value], At: value})
		}
	}
	jq.ReadsInput = !has("n", "null-input") || jq.FromFile || jqInputPattern.MatchString(jq.Filter)
	return jq
}

// SplitOptions tells the options of a call, without dashes and values, from its operands; a group of short options is
// one by one. values has the options that take the arguments after them, with their number; -1 — all the
// operands after it, but the first of the call: that one is the program wherever it stands.
// A dash before anything but a letter begins an operand, as jq reads -1 and -(.a), unless values has that character.
func SplitOptions(args []string, values map[string]int) (options, operands []string) {
	split, at := splitOptions(args, values)
	for _, o := range split {
		options = append(options, o.name)
	}
	return options, argsAt(args, at)
}

// splitOption is an option of a call: its name without dashes, the argument it stands in, and whether its value is
// attached to it with "=".
type splitOption struct {
	name     string
	at       int
	attached bool
}

// splitOptions is SplitOptions with the places of the words instead of the words.
func splitOptions(args []string, values map[string]int) (options []splitOption, operands []int) {
	programOnly := false // after an option that takes all the operands
	operand := func(at int) {
		if !programOnly || len(operands) == 0 {
			operands = append(operands, at)
		}
	}
	ended := false // by "--"
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case ended:
			operand(i)
		case arg == "--":
			ended = true
		case strings.HasPrefix(arg, "--"):
			name, _, attached := strings.Cut(arg[2:], "=")
			options = append(options, splitOption{name: name, at: i, attached: attached})
			if values[name] < 0 {
				programOnly = true
			} else if !attached {
				i += values[name]
			}
		case len(arg) > 1 && arg[0] == '-' && shortOption(arg[1], values):
			names, next := shortOptions(arg[1:], values)
			for _, name := range names {
				options = append(options, splitOption{name: name, at: i})
			}
			i += next
		default:
			operand(i)
		}
	}
	return options, operands
}

// argsAt are the arguments at these places, nil for none.
func argsAt(args []string, at []int) []string {
	var words []string
	for _, i := range at {
		words = append(words, args[i])
	}
	return words
}

func shortOption(c byte, values map[string]int) bool {
	_, listed := values[string(c)]
	return listed || c|0x20 >= 'a' && c|0x20 <= 'z'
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
