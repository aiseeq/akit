package shellcmd

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// functionCommand is a command in the body of a function that takes arguments of the call as whole words: `"$@"`,
// `sudo "$@"`, `rm "$1"`. shifts is the most arguments the body may have shifted off before it.
type functionCommand struct {
	words  []functionWord
	shifts int
}

// functionWord is a word of such a command: the arguments of the call from from to to, counted from 1, or a text.
type functionWord struct {
	text     string
	from, to int
}

// maxFunctionCalls bounds how deep calls of functions are followed, maxFunctionOwn those of one function in its own:
// functions that call each other with more and more arguments have no end.
const maxFunctionCalls, maxFunctionOwn = 4, 2

// anyShifts are the shifts of a body that shifts an unknown number of arguments off.
const anyShifts = math.MaxInt32

// readFunctionCommands adds to the budget the commands of the functions of a script that take the arguments of the
// call. All definitions of a name count: which of them the call runs is not known here.
func readFunctionCommands(file *syntax.File, src string, budget *nestedParseBudget) {
	if !strings.Contains(src, "$") || !strings.Contains(src, "(") && !strings.Contains(src, "function") {
		return
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		fn, ok := node.(*syntax.FuncDecl)
		if !ok {
			return true
		}
		commands := functionCommands(fn, src)
		for _, name := range funcDeclNames(fn) {
			if len(commands) == 0 {
				continue
			}
			if budget.functionCommands == nil {
				budget.functionCommands = make(map[string][]functionCommand)
			}
			budget.functionCommands[name.Value] = append(budget.functionCommands[name.Value], commands...)
		}
		return true
	})
}

func functionCommands(fn *syntax.FuncDecl, src string) (commands []functionCommand) {
	shifts := 0
	syntax.Walk(fn.Body, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.FuncDecl:
			return false
		case *syntax.ForClause, *syntax.WhileClause:
			syntax.Walk(node, func(inner syntax.Node) bool {
				if isShift(inner) {
					shifts = anyShifts
				}
				return true
			})
		case *syntax.CallExpr:
			if isShift(node) {
				n, err := 1, error(nil)
				if len(node.Args) > 1 {
					n, err = strconv.Atoi(node.Args[1].Lit())
				}
				if shifts += n; err != nil || n < 0 {
					shifts = anyShifts
				}
				return true
			}
			command, takes := functionCommand{shifts: shifts}, false
			for _, word := range node.Args {
				from, to := argumentWord(word)
				takes = takes || from > 0
				command.words = append(command.words, functionWord{nodeText(word, src), from, to})
			}
			if takes {
				commands = append(commands, command)
			}
		}
		return true
	})
	return commands
}

func isShift(node syntax.Node) bool {
	call, ok := node.(*syntax.CallExpr)
	return ok && len(call.Args) > 0 && call.Args[0].Lit() == "shift"
}

// argumentWord is the arguments a word that is only `$1`, `$@`, `${@:2}` or the like stands for, quoted or not; 0 for
// another word.
func argumentWord(word *syntax.Word) (from, to int) {
	parts := word.Parts
	if quoted, ok := parts[0].(*syntax.DblQuoted); ok {
		parts = quoted.Parts
	}
	if len(word.Parts) != 1 || len(parts) != 1 {
		return 0, 0
	}
	param, ok := parts[0].(*syntax.ParamExp)
	if !ok {
		return 0, 0
	}
	simple, first := *param, 1
	if param.Slice != nil && param.Slice.Length == nil {
		if offset, ok := param.Slice.Offset.(*syntax.Word); ok {
			if n, err := strconv.Atoi(offset.Lit()); err == nil && n >= 0 {
				simple.Slice, first = nil, max(n, 1)
			}
		}
	}
	if !simpleParamExp(&simple) {
		return 0, 0
	}
	name := param.Param.Value
	if name == "@" || name == "*" {
		return first, math.MaxInt
	}
	n, err := strconv.Atoi(name)
	if err != nil || param.Slice != nil {
		return 0, 0
	}
	return n, n
}

// visitFunction reads the commands a called function runs with the arguments of the call.
func (w *callWalker) visitFunction(call *syntax.CallExpr, name string, via []string) {
	commands, outer := w.budget.functionCommands[name], w.budget.functions
	own := 0
	for _, caller := range outer {
		if caller == name {
			own++
		}
	}
	if len(commands) == 0 || len(outer) >= maxFunctionCalls || own >= maxFunctionOwn || w.budget.depth >= maxNestedScripts-maxFunctionCalls {
		return
	}
	used := w.budget.used
	if len(outer) == 0 {
		w.budget.used = 0
	}
	w.budget.functions = append(outer, name)
	defer func() {
		w.budget.functions = outer
		if len(outer) == 0 {
			w.budget.used = used
		}
	}()
	via = append(slices.Clip(via), name)
	line := int(call.Pos().Line()) + w.lineBase - 1
	var read []string
	for _, command := range commands {
		for shift := range min(command.shifts, max(len(call.Args)-2, 0)) + 1 {
			var script mapped
			for i, word := range command.words {
				if i > 0 {
					script.add(" ", -1)
				}
				word.add(&script, call.Args[1:], w.src, shift)
			}
			if slices.Contains(read, script.String()) {
				continue
			}
			read = append(read, script.String())
			// The words are no script of the caller: one that does not parse, with a keyword for a program, runs nothing,
			// and the budget of the scripts is not for them.
			if w.budget.functionBytes += len(script.text); w.budget.functionBytes > w.budget.limit/2 {
				return
			}
			if _, _, _, err := w.budget.parseShell(script.String()); err != nil {
				continue
			}
			err := parseNestedWithBudget(script.String(), script.pos, line, via, w.info.loopCalls[call], w.info.backgroundCalls[call], w.vars, w.calls, w.budget)
			var nested *NestedError
			if errors.As(err, &nested) {
				w.nestedErrs = append(w.nestedErrs, err)
			} else if err != nil {
				w.parseErr = err
				return
			}
		}
	}
}

// add writes the word as the call gives it. The commands of a substitution run before the function: they are read as
// part of the call, and the word stays as the body has it, unknown.
func (f functionWord) add(script *mapped, args []*syntax.Word, src string, shift int) {
	if f.from == 0 {
		script.add(f.text, -1)
		return
	}
	for n := f.from + shift; n <= len(args) && n-shift <= f.to; n++ {
		if n > f.from+shift {
			script.add(" ", -1)
		}
		if arg := args[n-1]; substitutes(arg) {
			script.add(f.text, -1)
		} else {
			script.add(nodeText(arg, src), int(arg.Pos().Offset()))
		}
	}
}

func substitutes(word *syntax.Word) (found bool) {
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			found = true
		}
		return !found
	})
	return found
}
