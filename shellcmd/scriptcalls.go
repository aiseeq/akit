package shellcmd

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// scriptCalls is what the words of a script show of the commands it may run in its own shell.
type scriptCalls struct {
	// open: a command word may give a name the script does not spell out, or a command runs text as commands of
	// this shell or changes what a name runs. Then any function may be called and a builtin name may run a
	// function or another program.
	open bool
	// evaluates: the script may read a value as an array subscript, an arithmetic expression or a prompt, whose
	// command substitutions may call or define any function, the ${ …; } form in this shell.
	evaluates bool
	// names are the command names the words of the script may give.
	names map[string]bool
	// defined are the names the script defines functions of.
	defined map[string]bool
	// positional are the positional parameters outside function bodies from positionalFrom to positionalTo (to the
	// end when it is -1), when a top-level set -- with literal words sets them and no command before positionalTo
	// may change them; positionalKnown tells they are.
	positional      []string
	positionalFrom  int
	positionalTo    int
	positionalKnown bool
	// dynamicValues gives for a simple command whose command word is one variable of known values, by the offset
	// of the command, those values.
	dynamicValues map[int][]string
	depth         int
	// values are the values the script and the literal text it runs assign.
	values *variableValues
}

// openingCommands run text as commands of the shell that runs them, or change what a command name runs: the
// callbacks of mapfile and the completion builtins run in that shell too.
var openingCommands = map[string]bool{
	"eval": true, "source": true, ".": true, "trap": true, "alias": true, "enable": true, "hash": true,
	"mapfile": true, "readarray": true, "complete": true, "compgen": true, "bind": true,
}

// commandWrappers run their first operand as a command of the same shell.
var commandWrappers = map[string]bool{"command": true, "builtin": true}

// subscriptCommands may read an operand as a variable name with a subscript or as an arithmetic expression.
var subscriptCommands = map[string]bool{
	"unset": true, "getopts": true, "wait": true, "let": true, "read": true, "printf": true, "test": true,
	"[": true, "set": true,
}

// mayCall reports whether the script may run the command name.
func (c *scriptCalls) mayCall(name string) bool {
	return c.open || c.evaluates || c.names[name] || name == "command_not_found_handle"
}

// mayRedefine reports whether the script may make the command name run something else than its builtin.
func (c *scriptCalls) mayRedefine(name string) bool {
	return c.open || c.evaluates || c.defined[name]
}

// dynamicName is a command word that is one parameter expansion: the variable, where it stands, and whether its
// command is a top-level command of the script.
type dynamicName struct {
	name   string
	offset int
	top    bool
}

// positionalRisk is a command that may change the positional parameters, where it stands, whether it is a
// top-level command of the script, which runs once and after those before it, and whether it may run any command,
// so make set itself something else.
type positionalRisk struct {
	offset int
	top    bool
	runs   bool
}

// readScriptCalls reads the command words of a script. A command word that is one variable stays known when every
// value the script gives the variable is a literal set before the word, so the word gives one of them; a command
// word that is a positional parameter, when the script set it with set -- and no command may have changed it since.
func readScriptCalls(file *syntax.File, src string) *scriptCalls {
	return readScriptCallsAt(file, src, 0)
}

// maxScriptTextDepth bounds how deep readScriptCalls follows the literal text of eval and trap.
const maxScriptTextDepth = 8

func readScriptCallsAt(file *syntax.File, src string, depth int) *scriptCalls {
	c := &scriptCalls{names: make(map[string]bool), defined: make(map[string]bool), depth: depth,
		dynamicValues: make(map[int][]string), values: newVariableValues()}
	if file == nil {
		c.open = true
		return c
	}
	r := scriptReader{calls: c, top: make(map[*syntax.CallExpr]bool)}
	for _, stmt := range file.Stmts {
		if call, ok := stmt.Cmd.(*syntax.CallExpr); ok && !stmt.Background && !stmt.Coprocess {
			r.top[call] = true
		}
	}
	syntax.Walk(file, r.visit)
	c.values.read(file, src)
	// A changed IFS splits a value at other characters.
	splits := strings.Contains(src, "IFS")
	for _, word := range r.dynamic {
		known, ok := c.values.known(word)
		if !c.knownNames(known, ok && !splits) {
			r.risks = append(r.risks, positionalRisk{offset: word.offset, top: word.top, runs: true})
			continue
		}
		c.dynamicValues[word.offset] = known
	}
	c.readPositional(file, r.top, r.risks)
	slices.SortFunc(r.positional, func(a, b dynamicName) int { return a.offset - b.offset })
	for _, word := range r.positional {
		words, ok := c.positionalWords(word.name, word.offset)
		ok = ok && !r.inBody(word.offset) && !splits
		if !c.knownNames(words[:min(len(words), 1)], ok) {
			risk := positionalRisk{offset: word.offset, top: word.top}
			if ok {
				// The word itself still gives its value; what that runs may change them after it.
				risk.offset++
			}
			c.limitPositional(risk)
		}
	}
	return c
}

// scriptReader walks a script for readScriptCalls: top are its top-level simple commands, dynamic and positional
// the command words that are one variable or one positional parameter, risks the commands that may change the
// positional parameters, and bodies the function bodies.
type scriptReader struct {
	calls               *scriptCalls
	top                 map[*syntax.CallExpr]bool
	dynamic, positional []dynamicName
	risks               []positionalRisk
	bodies              []span
}

func (r *scriptReader) inBody(offset int) bool {
	return slices.ContainsFunc(r.bodies, func(body span) bool { return offset >= body.start && offset < body.end })
}

func (r *scriptReader) visit(node syntax.Node) bool {
	c := r.calls
	switch n := node.(type) {
	case *syntax.FuncDecl:
		for _, name := range funcDeclNames(n) {
			c.defined[name.Value] = true
		}
		r.bodies = append(r.bodies, nodeSpan(n.Body))
	case *syntax.Assign:
		c.values.assign(n)
		c.evaluates = c.evaluates || n.Index != nil
	case *syntax.ArrayElem:
		c.evaluates = c.evaluates || n.Index != nil
	case *syntax.DeclClause:
		if n.Variant != nil {
			c.names[n.Variant.Value] = true
		}
		c.declaration(n)
		c.values.declaration(n)
	case *syntax.CallExpr:
		r.call(n)
	default:
		c.evaluates = c.evaluates || evaluatesText(node)
	}
	return true
}

// evaluatesText reports whether a node reads a value as an arithmetic expression, an array subscript, a variable
// name or a prompt.
func evaluatesText(node syntax.Node) bool {
	switch n := node.(type) {
	case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause, *syntax.CStyleLoop:
		return true
	case *syntax.ParamExp:
		return !simpleParamExp(n) && (n.Excl || n.Index != nil || n.Slice != nil || n.Names != 0 ||
			n.Exp != nil && n.Exp.Op == syntax.OtherParamOps)
	case *syntax.UnaryTest:
		return n.Op == syntax.TsVarSet || n.Op == syntax.TsRefVar
	case *syntax.BinaryTest:
		return n.Op >= syntax.TsEql && n.Op <= syntax.TsGtr
	}
	return false
}

// call reads a simple command: its command word, and whether it may change the positional parameters.
func (r *scriptReader) call(n *syntax.CallExpr) {
	c := r.calls
	if len(n.Args) == 0 {
		return
	}
	offset := int(n.Pos().Offset())
	if positionalWord(n.Args[0]) {
		r.positional = append(r.positional, dynamicName{name: positionalName(n.Args[0]), offset: offset, top: r.top[n]})
		return
	}
	open, words := c.open, len(r.dynamic)
	c.open = false
	var text textRun
	r.dynamic, text = c.command(n.Args, r.dynamic)
	if len(r.dynamic) > words {
		r.dynamic[words].offset, r.dynamic[words].top = offset, r.top[n]
	}
	// set and shift in a function body change its own positional parameters; a trap runs at any point.
	changes := c.open || text != noText || !r.inBody(offset) && (c.calledName(n.Args, "set") || c.calledName(n.Args, "shift"))
	if changes {
		r.risks = append(r.risks, positionalRisk{offset: offset, top: r.top[n] && text != trapText, runs: c.open})
	}
	c.open = c.open || open
}

// calledName reports whether a simple command runs the command name, maybe under command or builtin.
func (c *scriptCalls) calledName(args []*syntax.Word, name string) bool {
	for _, word := range args {
		value, ok := declaredLiteral(word)
		if !ok {
			return false
		}
		if strings.HasPrefix(value, "-") {
			continue
		}
		if value == name {
			return true
		}
		if !commandWrappers[value] {
			return false
		}
	}
	return false
}

// knownNames adds to names the values a command word may give, when they are known and each is one plain command
// name; otherwise the script is open. A function, a command that may evaluate an operand, set among them, and shift
// may run other commands or change the positional parameters, so are not known.
func (c *scriptCalls) knownNames(values []string, ok bool) bool {
	for _, value := range values {
		ok = ok && plainCommandName(value) && !c.defined[value] && !subscriptCommands[value] && value != "shift"
	}
	if !ok {
		c.open = true
		return false
	}
	for _, value := range values {
		c.names[value] = true
	}
	return true
}

// plainCommandName reports whether a value is one command name that runs no text as commands of this shell. An
// empty value is none: the next word is the command.
func plainCommandName(value string) bool {
	return value != "" && !strings.ContainsAny(value, " \t\n*?[{") && !openingCommands[value] && !commandWrappers[value]
}

// readPositional finds the positional parameters the first top-level set -- with literal words sets, and how far
// they stay: up to the first top-level command after it that may change them. A command that may change them
// elsewhere may run at any point, so they stay unknown.
func (c *scriptCalls) readPositional(file *syntax.File, top map[*syntax.CallExpr]bool, risks []positionalRisk) {
	// An evaluated value may run any command at any point, and a function named set sets no parameters.
	if c.evaluates || c.defined["set"] {
		return
	}
	for _, stmt := range file.Stmts {
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || !top[call] || len(call.Args) < 2 || stmt.Negated || len(stmt.Redirs) > 0 {
			continue
		}
		words := make([]string, len(call.Args))
		literal := true
		for i, arg := range call.Args {
			words[i], ok = wordValue(arg)
			literal = literal && ok
		}
		if words[0] != "set" || words[1] != "--" {
			continue
		}
		if !literal {
			return
		}
		set := int(call.Pos().Offset())
		// A command before it that may run any command may make set something else.
		if slices.ContainsFunc(risks, func(risk positionalRisk) bool { return risk.runs && risk.offset < set }) {
			return
		}
		c.positional, c.positionalFrom, c.positionalTo, c.positionalKnown = words[2:], int(stmt.End().Offset()), -1, true
		for _, risk := range risks {
			if risk.offset != set && (!risk.top || risk.offset > set) {
				c.limitPositional(risk)
			}
		}
		return
	}
}

// limitPositional ends the known positional parameters where a command that may change them stands; one that is
// not a top-level command may run at any point.
func (c *scriptCalls) limitPositional(risk positionalRisk) {
	end := risk.offset
	if !risk.top {
		end = 0
	}
	if c.positionalTo < 0 || end < c.positionalTo {
		c.positionalTo = end
	}
}

// positionalWords gives the words a command word that is the positional parameter name gives at offset, when
// known: $@ and $* give all of them.
func (c *scriptCalls) positionalWords(name string, offset int) ([]string, bool) {
	if !c.positionalKnown || offset < c.positionalFrom || c.positionalTo >= 0 && offset >= c.positionalTo {
		return nil, false
	}
	if (name == "@" || name == "*") && len(c.positional) > 0 {
		return c.positional, true
	}
	for i, value := range c.positional {
		if strconv.Itoa(i+1) == name {
			return []string{value}, true
		}
	}
	return nil, false
}

// positionalName is the parameter a positional word expands.
func positionalName(word *syntax.Word) string {
	parts := word.Parts
	if quoted, ok := parts[0].(*syntax.DblQuoted); ok && len(parts) == 1 {
		parts = quoted.Parts
	}
	if param, ok := parts[0].(*syntax.ParamExp); ok && param.Param != nil {
		return param.Param.Value
	}
	return ""
}

// textRun tells whether a simple command runs literal text as commands of this shell: eval at once, a trap at
// any point.
type textRun uint8

const (
	noText textRun = iota
	evalText
	trapText
)

// command reads the command word of a simple command, and the operand of command or builtin, which runs as a
// command too. The literal text eval or trap runs is read as a script of its own, its commands taken as the
// script's.
func (c *scriptCalls) command(args []*syntax.Word, dynamic []dynamicName) ([]dynamicName, textRun) {
	wrapped := false
	for i, word := range args {
		value, ok := declaredLiteral(word)
		if !ok {
			name, param := paramName(word)
			if !param || !shellVarName.MatchString(name) {
				c.open = true
				return dynamic, noText
			}
			return append(dynamic, dynamicName{name: name, offset: int(word.Pos().Offset())}), noText
		}
		if wrapped && strings.HasPrefix(value, "-") {
			continue
		}
		c.names[value] = true
		switch {
		case value == "eval":
			c.readText(args[i+1:], false)
			return dynamic, evalText
		case value == "trap":
			c.readText(args[i+1:], true)
			return dynamic, trapText
		case openingCommands[value]:
			c.open = true
		}
		if subscriptCommands[value] && subscriptOperands(value, args[i+1:]) {
			c.evaluates = true
		}
		if !commandWrappers[value] {
			return dynamic, noText
		}
		wrapped = true
	}
	return dynamic, noText
}

// readText reads the text eval or trap runs, when its words are literal, as a script whose commands are the
// script's; text of another kind opens the script.
func (c *scriptCalls) readText(args []*syntax.Word, trap bool) {
	words := make([]string, 0, len(args))
	for _, arg := range args {
		value, ok := wordValue(arg)
		if !ok {
			c.open = true
			return
		}
		words = append(words, value)
	}
	if trap {
		// trap [-lp] [[action] signal...]: an action comes before at least one signal.
		if len(words) > 0 && words[0] == "--" {
			words = words[1:]
		}
		if len(words) > 0 && strings.HasPrefix(words[0], "-") && words[0] != "-" {
			return
		}
		if len(words) < 2 {
			return
		}
		words = words[:1]
	}
	text := strings.Join(words, " ")
	if text == "" {
		return
	}
	file, err := parseBash(text, false)
	if err != nil || c.depth >= maxScriptTextDepth {
		c.open = true
		return
	}
	inner := readScriptCallsAt(file, text, c.depth+1)
	c.open = c.open || inner.open
	c.evaluates = c.evaluates || inner.evaluates
	maps.Copy(c.names, inner.names)
	maps.Copy(c.defined, inner.defined)
	c.values.merge(inner.values)
}

// subscriptOperands reports whether the command name may read one of its operands as a variable name with a
// subscript or as an arithmetic expression.
func subscriptOperands(name string, args []*syntax.Word) bool {
	values := make([]string, len(args))
	literal := make([]bool, len(args))
	for i, arg := range args {
		values[i], literal[i] = wordValue(arg)
	}
	switch name {
	case "read":
		// Its operands are variable names.
		for i, value := range values {
			if !literal[i] || strings.Contains(value, "[") {
				return true
			}
		}
		return false
	case "printf":
		// printf -v names a variable.
		return len(args) > 0 && (!literal[0] || strings.HasPrefix(values[0], "-"))
	case "test", "[":
		return testSubscripts(name, values, literal)
	case "set":
		return setsXtrace(values, literal)
	}
	return true
}

// testSubscripts reports whether test or [ may read an operand as a variable name: -v and -R do, and an operand
// of unknown value may be either where test reads an operator.
func testSubscripts(name string, values []string, literal []bool) bool {
	if n := len(values); name == "[" && n > 0 && literal[n-1] && values[n-1] == "]" {
		values, literal = values[:n-1], literal[:n-1]
	}
	for i := range values {
		operator := len(values) > 3 || len(values) == 2 && i == 0 || len(values) == 3 && i < 2
		if operator && (!literal[i] || values[i] == "-v" || values[i] == "-R") {
			return true
		}
	}
	return false
}

// setsXtrace reports whether set may turn on xtrace, under which each command prints PS4, expanded with its
// command substitutions.
func setsXtrace(values []string, literal []bool) bool {
	for i, value := range values {
		switch {
		case !literal[i]:
			return true
		case value == "--" || value == "-":
			return false
		case value == "xtrace" || strings.HasPrefix(value, "-") && strings.Contains(value, "x"):
			return true
		}
	}
	return false
}

// declaration reads the options and names of a declaration: -f and -n may export functions or make a name refer
// to another one, -i makes later assignments arithmetic, and a name may carry a subscript.
func (c *scriptCalls) declaration(decl *syntax.DeclClause) {
	for _, arg := range decl.Args {
		if !arg.Naked || arg.Name != nil || arg.Value == nil {
			continue
		}
		value, ok := wordValue(arg.Value)
		if !ok {
			c.open = true
			return
		}
		option := strings.HasPrefix(value, "-") || strings.HasPrefix(value, "+")
		if option && strings.ContainsAny(value, "fn") {
			c.open = true
			return
		}
		if option && strings.Contains(value, "i") || !option && strings.Contains(value, "[") {
			c.evaluates = true
		}
	}
}

// variableValues are the values a script assigns its variables, read from its assignments.
type variableValues struct {
	// values are the literal values each variable is given; unknown are the variables also given another value.
	values  map[string][]string
	unknown map[string]bool
	assigns map[string]int
	// bare counts the words of the script that are a variable name other than in $name; braced are the names
	// expanded as ${name with an operator, which may assign.
	bare   map[string]int
	braced map[string]bool
	// first is where the script first sets a variable in a top-level assignment that always runs.
	first map[string]int
}

func newVariableValues() *variableValues {
	return &variableValues{values: make(map[string][]string), unknown: make(map[string]bool), assigns: make(map[string]int)}
}

func (v *variableValues) assign(assign *syntax.Assign) {
	if assign.Name == nil {
		return
	}
	name := assign.Name.Value
	v.assigns[name]++
	if assign.Naked {
		return
	}
	value := ""
	ok := true
	if assign.Value != nil {
		value, ok = declaredLiteral(assign.Value)
	}
	if !ok || assign.Append || assign.Index != nil || assign.Array != nil {
		v.unknown[name] = true
		return
	}
	v.values[name] = append(v.values[name], value)
}

// declaration marks unknown the names a declaration may make new variables of: in a function, local, declare and
// typeset make a name given without a value a new empty one.
func (v *variableValues) declaration(decl *syntax.DeclClause) {
	if decl.Variant == nil || decl.Variant.Value == "export" || decl.Variant.Value == "readonly" {
		return
	}
	for _, arg := range decl.Args {
		if arg.Naked && arg.Name != nil {
			v.unknown[arg.Name.Value] = true
		}
	}
}

// merge takes the assignments of text the script runs as its own: they may run, but not always, so they give no
// first assignment.
func (v *variableValues) merge(inner *variableValues) {
	for name, values := range inner.values {
		v.values[name] = append(v.values[name], values...)
	}
	for name, n := range inner.assigns {
		v.assigns[name] += n
	}
	maps.Copy(v.unknown, inner.unknown)
}

// read finds the words of src that name variables and the first top-level assignments of file.
func (v *variableValues) read(file *syntax.File, src string) {
	v.readNames(src)
	v.first = make(map[string]int)
	for _, stmt := range file.Stmts {
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) > 0 || stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) > 0 {
			continue
		}
		for _, assign := range call.Assigns {
			if assign.Name == nil {
				continue
			}
			if _, seen := v.first[assign.Name.Value]; !seen {
				v.first[assign.Name.Value] = int(assign.Pos().Offset())
			}
		}
	}
}

// readNames counts the words of src that name variables other than in an expansion, and finds the names expanded
// with an operator.
func (v *variableValues) readNames(src string) {
	v.bare, v.braced = make(map[string]int), make(map[string]bool)
	for i := 0; i < len(src); {
		if !nameChar(src[i]) {
			i++
			continue
		}
		start := i
		for i < len(src) && nameChar(src[i]) {
			i++
		}
		word := src[start:i]
		switch {
		case start > 1 && src[start-1] == '{' && src[start-2] == '$':
			v.braced[word] = v.braced[word] || i >= len(src) || src[i] != '}'
		case start > 0 && src[start-1] == '$':
		default:
			v.bare[word]++
		}
	}
}

// known gives the values a command word made of one variable may expand to, and whether they are all the script
// gives it: every word naming the variable is an assignment of a literal, and one of them always runs before.
func (v *variableValues) known(word dynamicName) ([]string, bool) {
	first, set := v.first[word.name]
	if !set || first >= word.offset || v.unknown[word.name] || v.braced[word.name] ||
		v.bare[word.name] != v.assigns[word.name] {
		return nil, false
	}
	return v.values[word.name], true
}
