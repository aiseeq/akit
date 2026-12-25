package shellcmd

import (
	"errors"
	"maps"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// defineAliases records the aliases a call of the alias builtin gives literal text. Whether the shell expands aliases
// is not followed: a script that defines one is taken to use it.
func (w *callWalker) defineAliases(call *syntax.CallExpr) {
	for _, word := range call.Args[1:] {
		if definition, literal := wordValue(word); literal {
			if name, text, ok := strings.Cut(definition, "="); ok && name != "" {
				w.setAlias(name, text)
			}
		}
	}
}

func (w *callWalker) setAlias(name, text string) {
	if w.budget.aliases == nil {
		w.budget.aliases = make(map[string]string)
	}
	w.budget.aliases[name] = text
}

// visitAlias records the calls of a command whose name is an alias: the text of the alias takes the place of the name
// before the shell parses the command, so it is read as an eval of the whole.
func (w *callWalker) visitAlias(c cmd, call *syntax.CallExpr) {
	name := nodeText(call.Args[0], w.src)
	text, ok := w.budget.aliases[name]
	if !ok {
		return
	}
	start, end := int(call.Args[0].End().Offset()), int(call.Args[len(call.Args)-1].End().Offset())
	var script mapped
	script.add(text, -1)
	// After an alias that ends in a blank the next word may be one too.
	for _, word := range call.Args[1:] {
		next, ok := w.budget.aliases[nodeText(word, w.src)]
		if !ok || !strings.HasSuffix(text, " ") && !strings.HasSuffix(text, "\t") {
			break
		}
		script.add(" "+next, -1)
		text, start = next, int(word.End().Offset())
	}
	script.add(w.src[start:end], start)
	c.call.Name, c.call.Args = "eval", []string{script.String()}
	c.words = []word{{offset: -1}, {offset: -1, script: script.String(), pos: script.pos}}
	// The shell does not expand an alias in its own text.
	aliases, others := w.budget.aliases, w.budget.otherValues
	w.budget.aliases, w.budget.otherValues = maps.Clone(aliases), maps.Clone(others)
	delete(w.budget.aliases, name)
	err := expandScriptInvocation(c, maps.Clone(w.vars), w.calls)
	w.budget.aliases, w.budget.otherValues = aliases, others
	if nested := (*NestedError)(nil); errors.As(err, &nested) {
		w.nestedErrs = append(w.nestedErrs, err)
	} else if err != nil {
		w.parseErr = err
	}
}
