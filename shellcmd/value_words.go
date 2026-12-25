package shellcmd

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// scriptValues are the values of the known names in the arguments of a call that change what its scripts or wrappers
// run when they take the place of the name: after `x='a; b'` the script of bash -c "$x" is two commands. A value that
// can only be a part of one word is left out unless it may be the whole script, and so is one that a substitution
// gives: this shell runs it, and what it prints is not known.
func (w *callWalker) scriptValues(call *syntax.CallExpr, needsScripts bool) (values map[string]string) {
	if !needsScripts || len(w.vars) == 0 {
		return nil
	}
	var find func(parts []syntax.WordPart, script bool)
	find = func(parts []syntax.WordPart, script bool) {
		script = script && len(parts) == 1
		for _, part := range parts {
			switch part := part.(type) {
			case *syntax.DblQuoted:
				find(part.Parts, script)
			case *syntax.ParamExp:
				if value, known := knownParam(part, w.vars); known && (script || !partOfWord(value)) && !w.budget.printed[value] {
					if values == nil {
						values = make(map[string]string)
					}
					values[part.Param.Value] = value
				}
			}
		}
	}
	for i, arg := range call.Args[1:] {
		before := call.Args[i].Lit()
		find(arg.Parts, i == len(call.Args)-2 || strings.HasPrefix(before, "-") || before == "trap")
	}
	return values
}

// partOfWord reports whether value is letters, digits and signs that mean nothing to a shell, and no option.
func partOfWord(value string) bool {
	return !strings.HasPrefix(value, "-") && !strings.ContainsFunc(value, func(r rune) bool {
		return !nameChar(byte(min(r, 0x7f))) && !strings.ContainsRune("/.,:@%+-", r)
	})
}

// expandScriptWords gives each word of a command that runs scripts the text the shell passes on, with values in it.
// Every argument of eval is a script; a word of another command without a value keeps the script its own text makes.
func (w *callWalker) expandScriptWords(call *syntax.CallExpr, words []word, literals []bool, values map[string]string, eval bool) error {
	for i := 1; i < len(call.Args); i++ {
		if literals[i] || !eval && !hasKnownValue(call.Args[i].Parts, values) {
			continue
		}
		var text mapped
		if err := text.expandParts(call.Args[i].Parts, w.src, values, partUnquoted); err != nil {
			return err
		}
		words[i].script, words[i].pos, words[i].subst = text.String(), text.pos, text.subst
	}
	return nil
}

func hasKnownValue(parts []syntax.WordPart, vars map[string]string) bool {
	return slices.ContainsFunc(parts, func(part syntax.WordPart) bool {
		switch part := part.(type) {
		case *syntax.DblQuoted:
			return hasKnownValue(part.Parts, vars)
		case *syntax.ParamExp:
			_, ok := knownParam(part, vars)
			return ok
		}
		return false
	})
}

// splitValues puts the words an unquoted $x with one of the values makes in its place where they decide what runs:
// up to the program of a wrapper, and in all the arguments of a command that takes scripts.
func (c *cmd) splitValues(values map[string]string) {
	name, start := c.call.Name, 0
	for wrapperSet[name] && name != "parallel" && !wrapperRunsScript(name, c.call.Args[start:]) {
		target, ok := unwrapOnce(name, c.call.Args[start:])
		i := len(c.call.Args) - len(target)
		split := false
		for j := start; j <= i && j < len(c.call.Args) && !split; j++ {
			split = c.splitValue(j, values)
		}
		switch {
		case split:
		case !ok:
			return
		default:
			name, start = commandWordName(c.call.Args[i], c.words[i+1]), i+1
		}
	}
	args := c.call.Args[start:]
	if name == "eval" || !isShell(name) && name != "ssh" && name != "find" && !scriptInvocation(name, args) {
		return
	}
	for i := len(c.call.Args) - 1; i >= start; i-- {
		c.splitValue(i, values)
	}
}

// splitValue replaces argument i by the words of its value, and reports whether it did.
func (c *cmd) splitValue(i int, values map[string]string) bool {
	name, ok := strings.CutPrefix(c.words[i+1].sourceText, "$")
	if inner, braced := strings.CutPrefix(name, "{"); braced {
		name = strings.TrimSuffix(inner, "}")
	}
	value, known := values[name]
	if !ok || !known || partOfWord(value) {
		return false
	}
	fields := splitFields(value)
	words := make([]word, len(fields))
	for j, field := range fields {
		var text mapped
		text.add(field, -1)
		words[j] = word{offset: -1, script: text.String(), pos: text.pos}
	}
	c.call.Args = slices.Concat(c.call.Args[:i], fields, c.call.Args[i+1:])
	c.words = slices.Concat(c.words[:i+1], words, c.words[i+2:])
	if len(c.call.tildeArgs) > i {
		c.call.tildeArgs = slices.Concat(c.call.tildeArgs[:i], make([]Tilde, len(fields)), c.call.tildeArgs[i+1:])
	}
	c.call.literalArgs = 0
	return true
}
