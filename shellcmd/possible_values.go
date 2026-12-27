package shellcmd

import (
	"maps"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The walk gives each variable one value, the last one assigned. An assignment in a part of the script that may not
// run leaves the earlier value possible: after `D=kill; test && D=echo` a command $D is either. Such a value stays as
// another value of the name, and a call that takes a program or a script from the name is read once more with it. A
// further read only adds calls: what the first read does not know, the answer still shows as unknown.

const (
	// maxOtherValues bounds the other values kept for one name; past it the name may also have an unknown value.
	maxOtherValues = 8
	// maxOtherBytes bounds the text further reads take in one command line. Each call they add counts as
	// otherCallCost and a share of the command line: a consumer may look through all of it for every call. A read
	// past the bound is left out, and one call of an unknown program stands for all of them.
	maxOtherBytes  = 2 << 10
	otherCallCost  = 32
	otherCallShare = 64
	// unknownValue stands among the other values for one the walk does not know.
	unknownValue = "\x00"
)

// possibleValues is what is kept of the variables of the shell being walked beside the value of each.
type possibleValues struct {
	others map[string][]string
	// regions are the parts being walked that may not run, or run in a subshell, with what each name had before
	// the part changed it.
	regions []map[string]replacedValue
	times   valueTimes
}

type replacedValue struct {
	value  string
	set    bool
	others []string
}

func (w *callWalker) enterRegion() {
	w.budget.possible.regions = append(w.budget.possible.regions, nil)
}

// leaveRegion ends a part that may not have run: what it replaced stays possible.
func (w *callWalker) leaveRegion() {
	possible := &w.budget.possible
	last := len(possible.regions) - 1
	region := possible.regions[last]
	possible.regions = possible.regions[:last]
	for name, old := range region {
		possible.replace(name, old)
		if old.set || !slices.Contains(old.others, unknownValue) {
			w.addOther(name, old.value) // "" for a name with no value
		}
		for _, value := range old.others {
			w.addOther(name, value)
		}
	}
}

// replace notes what a name had before the innermost region first changed it.
func (p *possibleValues) replace(name string, old replacedValue) {
	last := len(p.regions) - 1
	if last < 0 {
		return
	}
	if p.regions[last] == nil {
		p.regions[last] = make(map[string]replacedValue)
	}
	if _, noted := p.regions[last][name]; !noted {
		p.regions[last][name] = old
	}
}

func (p *possibleValues) setOthers(name string, others []string) {
	if len(others) == 0 {
		delete(p.others, name)
		return
	}
	if p.others == nil {
		p.others = make(map[string][]string)
	}
	p.others[name] = others
}

// noteReplaced is called before a change of a value of name.
func (w *callWalker) noteReplaced(name string) {
	value, set := w.vars[name]
	w.budget.possible.replace(name, replacedValue{value, set, w.budget.possible.others[name]})
}

// addOther adds a value the name may have beside its own. A name with no known value has no others, only the mark
// that the script gave it a value.
func (w *callWalker) addOther(name, value string) {
	now, known := w.vars[name]
	others := w.budget.possible.others[name]
	if len(others) >= maxOtherValues {
		value = unknownValue
	}
	if known && now == value || !known && value != unknownValue || slices.Contains(others, value) {
		return
	}
	w.noteReplaced(name)
	w.budget.possible.setOthers(name, append(slices.Clip(others), value))
}

// setValue records an assignment: the value takes the place of all the values of name.
func (w *callWalker) setValue(name, value string) {
	w.noteReplaced(name)
	w.budget.possible.setOthers(name, nil)
	w.vars[name] = value
	w.budget.possible.times.change(true, name)
}

// assign records an assignment of a command made only of them. An array keeps the value its name had.
func (w *callWalker) assign(assign *syntax.Assign) {
	name := assign.Name.Value
	now, known := w.vars[name]
	others := w.budget.possible.others[name]
	switch {
	case assign.Array != nil:
	case assign.Value == nil:
		w.setValue(name, "")
		if !known {
			w.addOther(name, unknownValue)
		}
	case assign.Append && assign.Index == nil:
		if !known { // what is added to an unknown value stays unknown
			return
		}
		value := assignValue(assign, w.src)
		w.setValue(name, now+value)
		for _, other := range others {
			if other == unknownValue {
				w.addOther(name, unknownValue)
			} else {
				w.addOther(name, other+value)
			}
		}
	default:
		value := assignValue(assign, w.src)
		w.setValue(name, value)
		if _, literal := WordValue(assign.Value); !literal && (strings.Contains(value, "(") || strings.Contains(value, "`")) {
			if w.budget.printed == nil {
				w.budget.printed = make(map[string]bool)
			}
			w.budget.printed[value] = true
		}
	}
}

// walkRegions walks a clause some parts of which may not run, and reports whether node is one.
func (w *callWalker) walkRegions(node syntax.Node) bool {
	walk := func(node syntax.Node) { syntax.Walk(node, w.visitFn) }
	walkAll := func(stmts []*syntax.Stmt) {
		for _, stmt := range stmts {
			walk(stmt)
		}
	}
	switch n := node.(type) {
	case *syntax.IfClause:
		walkAll(n.Cond)
		w.enterRegion()
		walkAll(n.Then)
		w.leaveRegion()
		if n.Else != nil {
			w.enterRegion()
			walk(n.Else)
			w.leaveRegion()
		}
	case *syntax.WhileClause:
		walkAll(n.Cond)
		w.enterRegion()
		walkAll(n.Do)
		w.leaveRegion()
	case *syntax.ForClause:
		walk(n.Loop)
		w.enterRegion()
		walkAll(n.Do)
		w.leaveRegion()
	case *syntax.CaseClause:
		walk(n.Word)
		for _, item := range n.Items {
			w.enterRegion()
			walk(item)
			w.leaveRegion()
		}
	case *syntax.BinaryCmd:
		if n.Op != syntax.AndStmt && n.Op != syntax.OrStmt {
			return false
		}
		// The last part of a && b && c runs after b did, so the region of b lasts until the end of the list.
		inList, before := w.andList == n, len(w.budget.possible.regions)
		if inner, ok := n.X.Cmd.(*syntax.BinaryCmd); ok && n.Op == syntax.AndStmt && inner.Op == syntax.AndStmt && !n.X.Negated {
			w.andList = inner
		}
		walk(n.X)
		w.enterRegion()
		walk(n.Y)
		for !inList && len(w.budget.possible.regions) > before {
			w.leaveRegion()
		}
	default:
		return false
	}
	return true
}

// otherValue is a name and another value it may have.
type otherValue struct{ name, value string }

// otherValues are the other values of the names a call takes its program or scripts from.
func (w *callWalker) otherValues(call *syntax.CallExpr, needsScripts bool) (values []otherValue) {
	if len(w.budget.possible.others) == 0 {
		return nil
	}
	end := call.Args[0].End()
	if needsScripts {
		end = call.Args[len(call.Args)-1].End()
	}
	taken := make(map[string]bool)
	var take func(text string)
	take = func(text string) {
		nameWords(text, func(name string, bare bool) {
			if value, known := w.vars[name]; known && !bare && !taken[name] {
				taken[name] = true
				take(value) // it may name others, as after y="$x 1"
			}
		})
	}
	take(w.src[call.Args[0].Pos().Offset():end.Offset()])
	for _, name := range slices.Sorted(maps.Keys(taken)) {
		for _, value := range w.budget.possible.others[name] {
			values = append(values, otherValue{name, value})
		}
	}
	return values
}

// visitOthers reads a call again: with scripts, the values its scripts take from known names, and with each other
// value. The calls of the first read, recorded from first on, stay the last ones: its values were assigned last.
// A script past the bound needs no mark, the first read has it as an unknown word.
func (w *callWalker) visitOthers(call *syntax.CallExpr, scripts map[string]string, others []otherValue, first int) {
	if w.parseErr != nil {
		return
	}
	end, stale := len(*w.calls), w.staleNames(scripts)
	if len(scripts) > 0 {
		size := 0
		for _, value := range scripts {
			size += len(value)
		}
		w.visitAgain(call, otherValue{}, size)
	}
	unknown := ""
	for _, other := range others { // sorted by name
		if other.name != unknown && (other.value == unknownValue || !w.visitAgain(call, other, len(other.value))) {
			unknown = other.name
			w.visitUnknown(call, unknown)
		}
	}
	if len(*w.calls) == end {
		return
	}
	known := newCallSet()
	markCalls(known, (*w.calls)[first:end])
	var added []Call
	for i := end; i < len(*w.calls); i++ {
		call := (*w.calls)[i]
		if call.Name != "" && !known.hasExact(call) && !staleCopy(call, (*w.calls)[first:end], stale) { // an empty value alone is no program
			call.again = true
			added = append(added, call)
		}
	}
	*w.calls = slices.Insert((*w.calls)[:end], first, added...)
}

// visitUnknown records the calls a command makes when the value of name is not known; past the bound, once for the
// command line, a call of an unknown program.
func (w *callWalker) visitUnknown(call *syntax.CallExpr, name string) {
	if w.budget.otherBytes <= maxOtherBytes {
		w.visitAgain(call, otherValue{name, unknownValue}, 0)
		return
	}
	if w.budget.otherLeftOut {
		return
	}
	w.budget.otherLeftOut = true
	start, end := int(call.Pos().Offset()), int(call.End().Offset())
	*w.calls = append(*w.calls, Call{Name: "$" + name, Raw: w.src[start:end], Line: int(call.Pos().Line()) + w.lineBase, Via: slices.Clone(w.inherited), Offset: start})
}

// visitAgain records the calls a command makes with another value of a variable, size being the text the values add,
// and reports whether it was read to its end. What the command writes, spends and fails with is taken from its first read.
func (w *callWalker) visitAgain(call *syntax.CallExpr, other otherValue, size int) bool {
	budget := w.budget
	if budget.otherBytes+size > maxOtherBytes {
		return false
	}
	calls, vars, saved, possible, spent, readonly, errs := len(*w.calls), w.vars, len(w.saved), budget.possible, budget.parseSpent, budget.readonlyState(), len(w.nestedErrs)
	w.vars, w.again, budget.possible = maps.Clone(vars), true, possibleValues{}
	switch {
	case other.value == unknownValue:
		w.vars[other.name] = "$" + other.name
	case other.name != "":
		w.vars[other.name] = other.value
	}
	w.visitCall(call)
	read := w.parseErr == nil && len(w.nestedErrs) == errs
	budget.otherBytes += int(call.End().Offset()-call.Pos().Offset()) + len(vars) + budget.used - spent.used
	budget.otherBytes += (len(*w.calls) - calls) * (otherCallCost + len(budget.rootSource)/otherCallShare)
	w.vars, w.again, w.saved, w.parseErr, w.nestedErrs = vars, false, w.saved[:saved], nil, w.nestedErrs[:errs]
	budget.possible, budget.parseSpent = possible, spent
	budget.setReadonlyState(readonly)
	return read
}
