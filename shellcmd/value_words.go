package shellcmd

import (
	"maps"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// expandScriptWords gives each word of a command that runs scripts the text the shell passes on, with the values of
// known variables in it: after `x='a; b'` the script of bash -c "$x" is two commands. Every argument of eval is a
// script; a word of another command without a known value keeps the script its own text makes.
func (w *callWalker) expandScriptWords(call *syntax.CallExpr, words []word, literals []bool, vars map[string]string, eval bool) error {
	for i := 1; i < len(call.Args); i++ {
		if literals[i] || !eval && !hasKnownValue(call.Args[i].Parts, vars) {
			continue
		}
		var text mapped
		if err := text.expandParts(call.Args[i].Parts, w.src, vars, partUnquoted); err != nil {
			return err
		}
		words[i].script, words[i].pos, words[i].subst = text.String(), text.pos, text.subst
	}
	return nil
}

// textVars are the values without those a substitution gives: this shell runs it, and what it prints is not known.
func (w *callWalker) textVars(call *syntax.CallExpr, text string) map[string]string {
	vars := w.vars
	if len(vars) == 0 || !strings.Contains(text, "$") {
		return vars
	}
	syntax.Walk(call, func(node syntax.Node) bool {
		if param, ok := node.(*syntax.ParamExp); ok {
			if value, known := knownParam(param, vars); known && strings.ContainsAny(value, "$`<>") && w.substituted(value) {
				vars = maps.Clone(vars)
				delete(vars, param.Param.Value)
			}
		}
		return true
	})
	return vars
}

// substituted reports whether value is the text of an assignment of this script with a substitution in it.
func (w *callWalker) substituted(value string) bool {
	if w.substTexts == nil {
		w.substTexts = make(map[string]bool)
		syntax.Walk(w.file, func(node syntax.Node) bool {
			if assign, ok := node.(*syntax.Assign); ok && assign.Value != nil && hasSubstitution(assign.Value) {
				w.substTexts[assignValue(assign, w.src)] = true
			}
			return true
		})
	}
	return w.substTexts[value]
}

func hasSubstitution(word *syntax.Word) (found bool) {
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			found = true
		}
		return !found
	})
	return found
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

// splitKnownWords puts the words an unquoted $x with a known value makes in its place where they decide what runs:
// up to the program of a wrapper, and in all the arguments of a command that takes scripts, where texts are the values.
func (c *cmd) splitKnownWords(vars, texts map[string]string) {
	if len(vars) == 0 || !slices.ContainsFunc(c.words[1:], func(w word) bool { return strings.HasPrefix(w.sourceText, "$") }) {
		return
	}
	name, start := c.call.Name, 0
	for wrapperSet[name] && name != "parallel" && !wrapperRunsScript(name, c.call.Args[start:]) {
		target, ok := unwrapOnce(name, c.call.Args[start:])
		i := len(c.call.Args) - len(target)
		split := false
		for j := start; j <= i && j < len(c.call.Args) && !split; j++ {
			split = c.splitKnownWord(j, vars, name == "command")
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
		c.splitKnownWord(i, texts, false)
	}
}

// splitKnownWord replaces argument i by the words of its value, and reports whether it did: one word stays the text
// of the source unless it is an option or single is set.
func (c *cmd) splitKnownWord(i int, vars map[string]string, single bool) bool {
	name, ok := strings.CutPrefix(c.words[i+1].sourceText, "$")
	if inner, braced := strings.CutPrefix(name, "{"); braced {
		name = strings.TrimSuffix(inner, "}")
	}
	value, known := vars[name]
	if !ok || !known {
		return false
	}
	fields := splitFields(value)
	if len(fields) == 1 && !single && !strings.HasPrefix(fields[0], "-") {
		return false
	}
	words := make([]word, len(fields))
	for j, field := range fields {
		words[j].offset = -1
		var text mapped
		text.add(field, -1)
		words[j].script, words[j].pos = text.String(), text.pos
	}
	c.call.Args = slices.Concat(c.call.Args[:i], fields, c.call.Args[i+1:])
	c.words = slices.Concat(c.words[:i+1], words, c.words[i+2:])
	if len(c.call.tildeArgs) > i {
		c.call.tildeArgs = slices.Concat(c.call.tildeArgs[:i], make([]Tilde, len(fields)), c.call.tildeArgs[i+1:])
	}
	c.call.literalArgs = 0
	return true
}
