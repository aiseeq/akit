package shellcmd

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The walk keeps one value for each variable, the last one assigned. An assignment that may not run leaves the
// earlier value possible: after `D=kill; test && D=echo` a command $D is either. Regions of the walk are the parts
// of a script that may not run, or run again or later; when one ends, the values it replaced stay as other values
// of their names, and a call that takes its program from such a name is read once more with each of them.

// maxOtherValues bounds the other values kept for one name. A name with more of them has an unknown value.
const maxOtherValues = 8

// region is a part of the script being walked that may not run. A command in it may also run after an assignment that
// stands after it in the text, up to later: a loop runs its body again, a function body runs when it is called. later
// is 0 for other regions.
type region struct {
	later    int
	function bool // a function body, which also sees what the functions that call it assign
	replaced []replacedValue
	index    map[string]int // where the entry of a name is in replaced, once there are many
}

// replacedValue is what a name had before the region first assigned it: its value and its other values. certain tells
// that an assignment of the region itself, not of one in it, took its place.
type replacedValue struct {
	name    string
	value   string
	set     bool
	others  []string
	certain bool
}

// replace notes that the region assigns a name with these values.
func (r *region) replace(old replacedValue) {
	if i := r.find(old.name); i >= 0 {
		r.replaced[i].certain = r.replaced[i].certain || old.certain
		return
	}
	r.replaced = append(r.replaced, old)
	if r.index != nil {
		r.index[old.name] = len(r.replaced) - 1
	}
}

func (r *region) find(name string) int {
	if len(r.replaced) <= 8 {
		return slices.IndexFunc(r.replaced, func(old replacedValue) bool { return old.name == name })
	}
	if r.index == nil {
		r.index = make(map[string]int)
		for i, old := range r.replaced {
			r.index[old.name] = i
		}
	}
	if i, ok := r.index[name]; ok {
		return i
	}
	return -1
}

// assignedText is a literal value a script assigns to a name, and where.
type assignedText struct {
	value  string
	offset int
}

// enterRegion begins the walk of a part that may not run, leaveRegion ends it.
func (w *callWalker) enterRegion(later int) {
	w.regions = append(w.regions, region{later: later})
}

func (w *callWalker) leaveRegion() {
	last := len(w.regions) - 1
	replaced := w.regions[last].replaced
	w.regions = w.regions[:last]
	for _, old := range replaced {
		if old.set || !slices.Contains(old.others, unknownValue) {
			w.addOther(old.name, old.value) // "" for a name with no value
		}
		for _, value := range old.others {
			w.addOther(old.name, value)
		}
		if last > 0 {
			old.certain = false
			w.regions[last-1].replace(old)
		}
	}
}

// unknownValue is the value of a name the script gave one the walk does not know.
const unknownValue = "\x00"

// addOther adds a value the name may have beside its own.
func (w *callWalker) addOther(name, value string) {
	now, ok := w.vars[name]
	others := w.budget.otherValues[name]
	if !ok && value != unknownValue || ok && now == value || slices.Contains(others, value) {
		return
	}
	if len(others) >= maxOtherValues {
		delete(w.vars, name)
		others, value = nil, unknownValue
	}
	if w.budget.otherValues == nil {
		w.budget.otherValues = make(map[string][]string)
	}
	w.budget.otherValues[name] = append(slices.Clip(others), value)
}

// assign records an assignment. $D is the first element of an array.
func (w *callWalker) assign(assign *syntax.Assign) {
	name, value, literal := assign.Name.Value, "", assign.Value == nil && assign.Array == nil
	if name == "BASH_ALIASES" && assign.Index != nil && assign.Value != nil {
		if text, ok := wordValue(assign.Value); ok {
			w.setAlias(nodeText(assign.Index, w.src), text)
		}
	}
	switch {
	case assign.Value != nil:
		value, literal = assignValue(assign, w.src), true
	case assign.Array != nil && assign.Append:
		return
	case assign.Array != nil && len(assign.Array.Elems) > 0 && assign.Array.Elems[0].Index == nil && assign.Array.Elems[0].Value != nil:
		value, literal = wordValue(assign.Array.Elems[0].Value)
	}
	_, set := w.vars[name]
	switch {
	case !literal:
		w.forgetName(name)
	case assign.Index != nil && set && nodeText(assign.Index, w.src) != "0":
		w.addOther(name, value)
	case assign.Append && assign.Index == nil:
		w.appendValue(name, value)
	default:
		w.setValue(name, value)
	}
}

// appendValue records an assignment with +=; what is added to an unknown value stays unknown.
func (w *callWalker) appendValue(name, value string) {
	now, ok := w.vars[name]
	others := w.budget.otherValues[name]
	w.replacing(name)
	if !ok {
		return
	}
	w.vars[name] = now + value
	for _, other := range others {
		if other != unknownValue {
			other += value
		}
		w.addOther(name, other)
	}
}

// functionAssigns adds the values a called function assigns as other values of their names.
func (w *callWalker) functionAssigns(name string) {
	if !w.assigns || len(w.scriptFunctions().functions) == 0 {
		return
	}
	if w.functionValues == nil {
		w.functionValues = make(map[string][]otherValue)
		for _, fn := range w.scriptFunctions().functions {
			values := w.bodyValues(nodeSpan(fn.stmt), fn.locals)
			for _, fnName := range fn.names {
				w.functionValues[fnName] = append(w.functionValues[fnName], values...)
			}
		}
	}
	for _, other := range w.functionValues[name] {
		w.addOther(other.name, other.value)
	}
}

// mayDefineFunction reports whether src has the word function or a ( with a ) after it.
func mayDefineFunction(src string) bool {
	if strings.Contains(src, "function") {
		return true
	}
	for {
		_, rest, ok := strings.Cut(src, "(")
		if !ok {
			return false
		}
		if src = rest; strings.HasPrefix(strings.TrimLeft(src, " \t\\\n"), ")") {
			return true
		}
	}
}

// bodyValues are the values the text of a function assigns, each once, without those of its locals.
func (w *callWalker) bodyValues(body span, locals map[string]bool) (values []otherValue) {
	seen := make(map[otherValue]bool)
	texts := w.assignedTexts()
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		if locals[name] {
			continue
		}
		first, _ := slices.BinarySearchFunc(texts[name], body.start, func(text assignedText, start int) int { return text.offset - start })
		for _, text := range texts[name][first:] {
			if text.offset >= body.end || len(values) > 1000 {
				break
			}
			if value := (otherValue{name, text.value}); !seen[value] {
				seen[value] = true
				values = append(values, value)
			}
		}
	}
	return values
}

// setValue records an assignment.
func (w *callWalker) setValue(name, value string) {
	w.replacing(name)
	w.vars[name] = value
}

// replacing notes that a new value takes the place of all the values of name.
func (w *callWalker) replacing(name string) {
	others := w.budget.otherValues[name]
	if last := len(w.regions) - 1; last >= 0 {
		value, set := w.vars[name]
		w.regions[last].replace(replacedValue{name: name, value: value, set: set, others: others, certain: true})
	}
	if len(others) > 0 {
		delete(w.budget.otherValues, name)
	}
}

// possibleOthers are the values name may have in a command at offset beside the one the walk gives it.
func (w *callWalker) possibleOthers(name string, offset, later int) []string {
	others, called := w.budget.otherValues[name], false
	for i := len(w.regions) - 1; i >= 0; i-- { // an assignment in the region that always ran hides what is outside
		r := &w.regions[i]
		if at := r.find(name); at >= 0 && r.replaced[at].certain {
			break
		}
		later = max(later, r.later)
		called = called || r.function
	}
	if later == 0 || !w.assigns {
		return others
	}
	for _, text := range w.assignedTexts()[name] {
		if text.value == w.vars[name] || slices.Contains(others, text.value) {
			continue
		}
		if text.offset > offset && text.offset < later || called && w.inFunctionAt(text.offset) {
			others = append(slices.Clip(others), text.value)
		}
	}
	return others
}

func (w *callWalker) assignedTexts() map[string][]assignedText {
	if w.assigned != nil {
		return w.assigned
	}
	w.assigned = make(map[string][]assignedText)
	syntax.Walk(w.file, func(node syntax.Node) bool {
		if assign, ok := node.(*syntax.Assign); ok && assign.Name != nil && assign.Value != nil && !assign.Append && assign.Index == nil {
			if value, literal := wordValue(assign.Value); literal && value != "" {
				name := assign.Name.Value
				w.assigned[name] = append(w.assigned[name], assignedText{value, int(assign.Pos().Offset())})
			}
		}
		return true
	})
	return w.assigned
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
		w.enterRegion(0)
		walkAll(n.Then)
		w.leaveRegion()
		if n.Else != nil {
			w.enterRegion(0)
			walk(n.Else)
			w.leaveRegion()
		}
	case *syntax.WhileClause:
		w.enterRegion(nodeSpan(n).end)
		walkAll(n.Cond)
		walkAll(n.Do)
		w.leaveRegion()
	case *syntax.ForClause:
		walk(n.Loop)
		w.enterRegion(nodeSpan(n).end)
		walkAll(n.Do)
		w.leaveRegion()
	case *syntax.CaseClause:
		walk(n.Word)
		for _, item := range n.Items {
			w.enterRegion(0)
			walk(item)
			w.leaveRegion()
		}
	case *syntax.CoprocClause:
		w.enterRegion(0)
		w.walkChildren(n)
		w.leaveRegion()
	case *syntax.BinaryCmd:
		if n.Op != syntax.AndStmt && n.Op != syntax.OrStmt {
			return false
		}
		// The last part of a && b && c runs after b did, so the region of b lasts until the end of the list.
		inList, before := w.andList == n, len(w.regions)
		if inner, ok := n.X.Cmd.(*syntax.BinaryCmd); ok && n.Op == syntax.AndStmt && inner.Op == syntax.AndStmt && !n.X.Negated {
			w.andList = inner
		}
		walk(n.X)
		w.enterRegion(0)
		walk(n.Y)
		for !inList && len(w.regions) > before {
			w.leaveRegion()
		}
	default:
		return false
	}
	return true
}

// otherValue is a name and another value it may have.
type otherValue struct{ name, value string }

// visitOthers reads a call once more with each other value; first is where its calls begin. They stay the last ones:
// the value the walk gives a name is the one assigned last.
func (w *callWalker) visitOthers(call *syntax.CallExpr, first int) {
	others := w.others
	if len(others) == 0 {
		return
	}
	w.others = nil
	end := len(*w.calls)
	for _, other := range others {
		if w.parseErr == nil {
			w.visitWith(call, other, first)
		}
	}
	calls := slices.Concat((*w.calls)[end:], (*w.calls)[first:end])
	copy((*w.calls)[first:], calls)
}

// callOtherValues are the other values of the names a call takes programs or scripts from, as the call begins.
func (w *callWalker) callOtherValues(call *syntax.CallExpr, command string, runsWords bool) (values []otherValue) {
	later := 0
	if command == "trap" {
		later = len(w.src) // the script runs when the signal comes
	}
	if later == 0 && len(w.budget.otherValues) == 0 && !slices.ContainsFunc(w.regions, func(r region) bool { return r.later > 0 }) {
		return nil
	}
	text := ""
	if name, ok := paramName(call.Args[0]); ok {
		text = "$" + name
	}
	if runsWords {
		text = w.src[call.Args[0].Pos().Offset():call.Args[len(call.Args)-1].End().Offset()]
	}
	if !strings.Contains(text, "$") {
		return nil
	}
	names := make(map[string]bool)
	nameWords(text, func(word string, bare bool) {
		if !bare {
			names[word] = true
		}
	})
	for _, name := range slices.Sorted(maps.Keys(names)) {
		others := w.possibleOthers(name, int(call.Pos().Offset()), later)
		if len(others) > maxOtherValues {
			others = []string{unknownValue}
		}
		for _, value := range others {
			if _, known := w.vars[name]; known && (value != "" || len(call.Args) > 1) || !known && value != unknownValue {
				values = append(values, otherValue{name, value})
			}
		}
	}
	return values
}

// maxOtherReads bounds the reads of calls with other values in one command line.
const maxOtherReads = 1000

var errTooManyValues = errors.New("shellcmd: too many possible values of variables")

// visitWith records the calls of a command with another value of a variable, but for those recorded
// from first on. What the command writes and spends is taken from its first read.
func (w *callWalker) visitWith(call *syntax.CallExpr, other otherValue, first int) {
	budget := w.budget
	if budget.otherReads++; budget.otherReads > maxOtherReads {
		if budget.otherReads == maxOtherReads+1 {
			w.nestedErrs = append(w.nestedErrs, &NestedError{Script: w.src, Err: errTooManyValues})
		}
		return
	}
	vars, saved, others, spent, readonly := w.vars, len(w.saved), budget.otherValues, budget.parseSpent, budget.readonlyState()
	w.readingOther = true
	w.vars = maps.Clone(vars)
	if w.vars[other.name] = other.value; other.value == unknownValue {
		delete(w.vars, other.name)
	}
	budget.otherValues = nil
	start := len(*w.calls)
	w.visitCall(call)
	w.readingOther = false
	known := (*w.calls)[first:start]
	*w.calls = append((*w.calls)[:start], slices.DeleteFunc((*w.calls)[start:], func(call Call) bool {
		return slices.ContainsFunc(known, func(k Call) bool {
			return k.Name == call.Name && k.Offset == call.Offset && k.Line == call.Line && sameCall(k, call)
		})
	})...)
	w.vars, w.saved = vars, w.saved[:saved]
	budget.otherValues, budget.parseSpent = others, spent
	budget.setReadonlyState(readonly)
}

// mayRun adds the values before a script that may have run as other values of the names it assigned.
func (w *callWalker) mayRun(before map[string]string, others map[string][]string) {
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if now, known := w.vars[name]; known && now == before[name] && len(others[name]) == 0 {
			continue
		}
		if last := len(w.regions) - 1; last >= 0 {
			w.regions[last].replace(replacedValue{name: name, value: before[name], set: true, others: others[name]})
		}
		w.addOther(name, before[name])
		for _, value := range others[name] {
			w.addOther(name, value)
		}
	}
}
