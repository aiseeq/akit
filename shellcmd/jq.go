package shellcmd

import (
	"regexp"
	"slices"
	"strings"
)

// Jq is what the arguments of a jq call tell of the data it reads.
type Jq struct {
	Filter     string   // the program, or its file with -f; empty when there is none
	Files      []string // the files of its input, "-" among them; empty: stdin
	ReadsInput bool     // false with -n, unless the program asks for the input itself
	ReadsAside bool     // files given to --slurpfile and the like are read whatever the input
}

// jqValues are the options of jq that take the arguments after them, with their number; -1 — all operands but the program.
var jqValues = map[string]int{"L": 1, "library-path": 1, "indent": 1, "arg": 2, "argjson": 2, "slurpfile": 2, "rawfile": 2,
	"argfile": 2, "args": -1, "jsonargs": -1}

var jqInputPattern = regexp.MustCompile(`\binputs?\b`)

// ParseJq reads the arguments after the name jq. What a program from a file (-f) asks for is not known: it is taken to read the input.
func ParseJq(args []string) Jq {
	options, operands := SplitOptions(args, jqValues)
	has := func(names ...string) bool {
		return slices.ContainsFunc(options, func(o string) bool { return slices.Contains(names, o) })
	}
	jq := Jq{ReadsAside: has("slurpfile", "rawfile", "argfile")}
	if len(operands) > 0 {
		jq.Filter, jq.Files = operands[0], operands[1:]
	}
	jq.ReadsInput = !has("n", "null-input") || has("f", "from-file") || jqInputPattern.MatchString(jq.Filter)
	return jq
}

// SplitOptions tells the options of a call, without dashes and values, from its operands; a group of short options is
// one by one. values has the options that take the arguments after them, with their number; -1 — all the
// operands after it, but the first of the call: that one is the program wherever it stands.
// A dash before anything but a letter begins an operand, as jq reads -1 and -(.a), unless values has that character.
func SplitOptions(args []string, values map[string]int) (options, operands []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return options, append(operands, args[i+1:]...)
		case strings.HasPrefix(arg, "--"):
			name, _, attached := strings.Cut(arg[2:], "=")
			options = append(options, name)
			if values[name] < 0 {
				rest, taken := SplitOptions(args[i+1:], values)
				if len(operands) == 0 && len(taken) > 0 {
					operands = taken[:1]
				}
				return append(options, rest...), operands
			}
			if !attached {
				i += values[name]
			}
		case len(arg) > 1 && arg[0] == '-' && shortOption(arg[1], values):
			names, next := shortOptions(arg[1:], values)
			options = append(options, names...)
			i += next
		default:
			operands = append(operands, arg)
		}
	}
	return options, operands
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
