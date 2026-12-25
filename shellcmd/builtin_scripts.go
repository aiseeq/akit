package shellcmd

import "strings"

// builtinScript gives the text a builtin runs: the command mapfile and compgen take with -C, or the substitutions in
// the index of an array element, which the builtin expands once more, given as an assignment of that text.
func builtinScript(c cmd) (mapped, bool) {
	index, command := builtinScriptArg(c.call.Name, c.call.Args)
	if index < 0 || index+1 >= len(c.words) || c.words[index+1].offset < 0 {
		return mapped{}, false // not there, or not a literal
	}
	text, ok := mappedScriptWords(c, []scriptArg{{index: index}})
	if !ok || command {
		return text, ok
	}
	var script mapped
	script.add(`_="`, -1)
	script.text, script.pos = append(script.text, text.text...), append(script.pos, text.pos...)
	script.add(`"`, -1)
	return script, true
}

// builtinScriptArg is the index of the argument with the text, or -1; command tells that the text is a command.
func builtinScriptArg(name string, args []string) (index int, command bool) {
	option := ""
	switch name {
	case "mapfile", "readarray":
		return optionOperand(args, "C"), true
	case "compgen":
		if i := optionOperand(args, "C"); i >= 0 {
			return i, true
		}
		option = "W"
	case "printf", "test", "[":
		option = "v"
	case "unset", "read":
	default:
		return -1, false
	}
	if option != "" {
		if i := optionOperand(args, option); i >= 0 && (option == "W" || indexSubstitution(args[i])) && textSubstitutes(args[i]) {
			return i, false
		}
		return -1, false
	}
	for i, arg := range args {
		if indexSubstitution(arg) {
			return i, false
		}
	}
	return -1, false
}

func textSubstitutes(text string) bool {
	return strings.Contains(text, "$(") || strings.Contains(text, "`") || strings.Contains(text, "${ ")
}

// indexSubstitution reports whether text is an array element with a substitution in its index.
func indexSubstitution(text string) bool {
	name, index, ok := strings.Cut(text, "[")
	return ok && shellVarName.MatchString(name) && textSubstitutes(index)
}

// optionOperand is the index of the word after the first group of options that ends in option, or -1.
func optionOperand(args []string, option string) int {
	for i := range len(args) - 1 {
		if strings.HasPrefix(args[i], "-") && strings.HasSuffix(args[i], option) {
			return i + 1
		}
	}
	return -1
}
