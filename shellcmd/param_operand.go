package shellcmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// maxOperandProcSubstEnds bounds the closing parentheses tried one by one as
// the end of one process substitution in a parameter operand. Past it the end
// the parser itself closes the substitution at is taken, if the text up to it
// parses; if not, the operand is walked as the parser gives it.
const maxOperandProcSubstEnds = 64

// operandWords returns the words of the operand of param: the word of
// ${X:-word} and the like, or the pattern and the string of
// ${X/pattern/string}. always reports an operand bash expands outside double
// quotes wherever the expansion stands: a pattern, a replacement string and
// the message of ${X:?word}. The word of ${X:-word}, ${X:=word} and
// ${X:+word} is expanded in the quotes of the expansion.
func operandWords(param *syntax.ParamExp) (words [2]*syntax.Word, always bool) {
	switch {
	case param.Repl != nil:
		return [2]*syntax.Word{param.Repl.Orig, param.Repl.With}, true
	case param.Exp != nil:
		return [2]*syntax.Word{param.Exp.Word}, !valueOperand(param.Exp.Op)
	}
	return words, false
}

// wordSubscript reports a parameter expansion whose subscript bash expands as
// a word, not as arithmetic.
type wordSubscript func(*syntax.ParamExp) bool

// anySubscriptWord takes the subscript of an array for a word whatever the
// array is, but in ${#a[…]}, whose subscript bash reads as arithmetic: for an
// outer shell whose arrays are not known.
func anySubscriptWord(param *syntax.ParamExp) bool {
	return !param.Length
}

// operandShell is what decides, besides the state of an expansion, which
// process substitutions its operand runs: whether zsh runs the script, which
// runs =(…) too and reads every subscript as arithmetic or a key it does not
// expand again, and the names the script makes indexed arrays.
type operandShell struct {
	zsh     bool
	indexed map[string]bool
}

// subscriptWord reports ${a[…]} of an array the script does not make indexed,
// which may be associative: then bash expands the subscript as a string, and
// the operands of ${X:-word} in it run their <(…) even in double quotes.
func (sh *operandShell) subscriptWord(param *syntax.ParamExp) bool {
	return !sh.zsh && anySubscriptWord(param) && param.Param != nil && !sh.indexed[param.Param.Value]
}

// indexedArrays returns the names nodes, the scripts one shell runs, make
// indexed arrays, by declare -a, local -a, typeset -a, readonly -a, a=(…),
// a+=(…), a[i]=…, declare a[i], read -a, readarray or mapfile, and nowhere may
// make associative: neither by declare -A and the like nor in a way the text
// does not show, after which no name is taken for indexed. That is a
// declaration whose words are not literal or that makes a nameref, a command
// whose name is not literal, and source, ., eval, trap and a declaration run
// by builtin or command.
func indexedArrays(nodes ...syntax.Node) map[string]bool {
	indexed := make(map[string]bool)
	assoc := make(map[string]bool)
	dynamic := false
	for _, node := range nodes {
		syntax.Walk(node, func(node syntax.Node) bool {
			switch n := node.(type) {
			case *syntax.DeclClause:
				dynamic = declaredArrays(n, indexed, assoc) || dynamic
			case *syntax.CallExpr:
				dynamic = calledArrays(n, indexed) || dynamic
			case *syntax.Assign:
				if n.Name != nil && (n.Array != nil || n.Index != nil) {
					indexed[n.Name.Value] = true
				}
			}
			return true
		})
	}
	if dynamic {
		return nil
	}
	for name := range assoc {
		delete(indexed, name)
	}
	return indexed
}

// declaredArrays marks in indexed and assoc the names that decl, a declare,
// local, typeset or readonly, makes indexed or associative arrays, and reports
// a word of it that is not literal or a nameref it makes, which may stand for
// any array.
func declaredArrays(decl *syntax.DeclClause, indexed, assoc map[string]bool) (dynamic bool) {
	if decl.Variant == nil {
		return false
	}
	switch decl.Variant.Value {
	case "declare", "local", "typeset", "readonly":
	default:
		return false
	}
	var assocOption, indexedOption bool
	var names []string
	for _, arg := range decl.Args {
		switch {
		case arg.Name != nil:
			names = append(names, arg.Name.Value)
		case arg.Value != nil:
			word, literal := WordValue(arg.Value)
			dynamic = dynamic || !literal
			if !strings.HasPrefix(word, "-") {
				// A quoted name, such as "a" or "a=()", is a name all the same.
				name, _, _ := strings.Cut(word, "=")
				name, _, _ = strings.Cut(name, "[")
				names = append(names, name)
				continue
			}
			assocOption = assocOption || strings.Contains(word, "A")
			indexedOption = indexedOption || strings.Contains(word, "a")
			dynamic = dynamic || strings.Contains(word, "n")
		}
	}
	marked := indexed
	switch {
	case assocOption:
		marked = assoc
	case !indexedOption:
		return dynamic
	}
	for _, name := range names {
		marked[name] = true
	}
	return dynamic
}

// hiddenDeclarations are the commands that, run by builtin or command, or
// with a name the parser does not take for a declaration, such as \declare,
// may declare a name as the text does not show.
var hiddenDeclarations = map[string]bool{
	"declare": true, "local": true, "typeset": true, "readonly": true,
	"source": true, ".": true, "eval": true, "trap": true,
}

// calledArrays marks in indexed the array call fills by read -a, readarray or
// mapfile, and reports a call that may declare a name as the text does not
// show: a command whose name is not literal, source, ., eval, trap and a
// declaration run by builtin or command.
func calledArrays(call *syntax.CallExpr, indexed map[string]bool) (dynamic bool) {
	if len(call.Args) == 0 {
		return false
	}
	name, literal := WordValue(call.Args[0])
	switch {
	case !literal || hiddenDeclarations[name]:
		return true
	case name == "builtin" || name == "command":
		for _, arg := range call.Args[1:] {
			word, literal := WordValue(arg)
			if !literal || hiddenDeclarations[word] {
				return true
			}
		}
	case name == "read" || name == "readarray" || name == "mapfile":
		if array, ok := filledArray(name, call.Args[1:]); ok {
			indexed[array] = true
		}
	}
	return false
}

// filledArray returns the indexed array that read, readarray or mapfile fills
// given args: the argument of -a for read, the first operand or MAPFILE for
// the others. ok is false if there is none. A word that is not literal gives
// the empty name, which names no array: as an option it ends them.
func filledArray(command string, args []*syntax.Word) (array string, ok bool) {
	// The options that take an argument; the one of read -a is the array.
	withArgument := "dnOsuCc"
	if command == "read" {
		withArgument = "adinNptu"
	}
	for i := 0; i < len(args); i++ {
		// -- takes no letter for an option and so ends them as any operand does.
		word, _ := WordValue(args[i])
		if !strings.HasPrefix(word, "-") {
			if command == "read" {
				return "", false
			}
			return WordValue(args[i])
		}
		for j := 1; j < len(word); j++ {
			if !strings.ContainsRune(withArgument, rune(word[j])) {
				continue
			}
			value := word[j+1:]
			if value == "" {
				i++
				if i == len(args) {
					return "", false
				}
				value, _ = WordValue(args[i])
			}
			if word[j] == 'a' {
				return value, true
			}
			break
		}
	}
	return "MAPFILE", command != "read"
}

// valueOperand reports an operator whose word may become the value of the
// expansion.
func valueOperand(op syntax.ParExpOperator) bool {
	switch op {
	case syntax.AlternateUnset, syntax.AlternateUnsetOrNull, syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull:
		return true
	}
	return false
}

// operandParts returns the parts of the operand of param in source order. The
// pattern and the string of ${X/pattern/string} make one list: a process
// substitution in the pattern may hold the slash the parser split them at.
func operandParts(param *syntax.ParamExp) []syntax.WordPart {
	words, _ := operandWords(param)
	var parts []syntax.WordPart
	for _, word := range words {
		if word == nil {
			continue
		}
		if parts == nil {
			parts = word.Parts
			continue
		}
		parts = append(parts[:len(parts):len(parts)], word.Parts...)
	}
	return parts
}

// operandHasProcSubstText reports <(, >( or the =( of zsh in a literal part of
// the operand of ${X:-word}, ${X#pattern}, ${X/pattern/string} and the like,
// in which the shell runs process substitutions while the parser keeps them
// as text.
func operandHasProcSubstText(param *syntax.ParamExp) bool {
	if param.Exp == nil && param.Repl == nil {
		return false
	}
	words, _ := operandWords(param)
	for _, word := range words {
		if word == nil {
			continue
		}
		for _, part := range word.Parts {
			if lit, ok := part.(*syntax.Lit); ok && (strings.Contains(lit.Value, "<(") || strings.Contains(lit.Value, ">(") || strings.Contains(lit.Value, "=(")) {
				return true
			}
		}
	}
	return false
}

// procSubstParen returns the offset of the parenthesis of a process
// substitution that opens at offset i of src: < or >, or with equals the = of
// zsh, and then (, with line continuations between them.
func procSubstParen(src string, i, end int, equals bool) (int, bool) {
	if src[i] != '<' && src[i] != '>' && (!equals || src[i] != '=') {
		return 0, false
	}
	j := i + 1
	for j+1 < end && src[j] == '\\' && src[j+1] == '\n' {
		j += 2
	}
	return j, j < end && src[j] == '('
}

// operandProcSubsts returns the source spans of the process substitutions
// bash runs in the operand of param, in source order. The operand is read
// from the source text as a whole: a substitution may hold quotes, ${…} and
// $(…) that the parser splits into parts of their own, so its end is the
// first closing parenthesis after which the text parses as one process
// substitution. Quoted or escaped <( is text. With equals the =(…) of zsh,
// which runs its list as <(…) does, is one too, wherever it stands: zsh runs
// one after a space or another IFS character of the operand when it splits
// words as sh does, which a script may set at any point.
func operandProcSubsts(param *syntax.ParamExp, src string, equals bool) ([][2]int, *operandError) {
	if !operandHasProcSubstText(param) {
		return nil, nil
	}
	parts := operandParts(param)
	var spans [][2]int
	for i := 0; i < len(parts); i++ {
		lit, ok := parts[i].(*syntax.Lit)
		if !ok {
			continue
		}
		start, end := int(lit.Pos().Offset()), int(lit.End().Offset())
		for j := start; j < end; j++ {
			if src[j] == '\\' {
				j++
				continue
			}
			paren, ok := procSubstParen(src, j, end, equals)
			if !ok {
				continue
			}
			close, next, err := procSubstEnd(parts, i, j, paren, src)
			if err != nil {
				return nil, &operandError{offset: j, err: err}
			}
			if close < 0 {
				// Past the bound on its ends: the operand is walked as the parser gives it.
				return nil, nil
			}
			spans = append(spans, [2]int{j, close})
			// The substitution may end in a later literal part: go on from its end.
			i, end = next, int(parts[next].End().Offset())
			j = close - 1
		}
	}
	return spans, nil
}

// operandError is a process substitution in a parameter operand whose end is
// not found, at offset of the walked source.
type operandError struct {
	offset int
	err    error
}

// procSubstEnd finds the end of the process substitution opened at offset
// open, with its parenthesis at paren, in the literal part parts[from]: the
// offset after its closing parenthesis and the index of the part that holds
// it. An escaped parenthesis does not end it. Past maxOperandProcSubstEnds
// tries the end is the one the parser closes the substitution at, or -1 if
// that one does not parse.
func procSubstEnd(parts []syntax.WordPart, from, open, paren int, src string) (int, int, error) {
	tried := 0
	for i := from; i < len(parts); i++ {
		lit, ok := parts[i].(*syntax.Lit)
		if !ok {
			continue
		}
		start, end := max(int(lit.Pos().Offset()), paren+1), int(lit.End().Offset())
		for j := start; j < end; j++ {
			if src[j] == '\\' {
				j++
				continue
			}
			if src[j] != ')' {
				continue
			}
			if tried == maxOperandProcSubstEnds {
				return parsedProcSubstEnd(parts, from, open, paren, src)
			}
			tried++
			if wholeProcSubst(procSubstText(src, open, paren, j+1)) {
				return j + 1, i, nil
			}
		}
	}
	return 0, 0, errOperandNotClosed
}

var errOperandNotClosed = errors.New("process substitution in a parameter operand is not closed")

// parsedProcSubstEnd returns the end the parser closes the process
// substitution opened at offset open at, reading the rest of the operand as
// one word, and the index of the literal part that holds it; -1 if that end
// is not a parenthesis of a literal part or the text up to it does not parse,
// and an error if the parser finds the substitution not closed.
func parsedProcSubstEnd(parts []syntax.WordPart, from, open, paren int, src string) (int, int, error) {
	text := procSubstText(src, open, paren, int(parts[len(parts)-1].End().Offset()))
	close := -1
	var err error
	for word, wordErr := range syntax.NewParser(syntax.Variant(syntax.LangBash)).WordsSeq(strings.NewReader(text)) {
		if wordErr != nil {
			err = wordErr
		} else if len(word.Parts) > 0 {
			if proc, ok := word.Parts[0].(*syntax.ProcSubst); ok {
				close = paren - 1 + int(proc.End().Offset())
			}
		}
		break
	}
	if close < 0 && syntax.IsIncomplete(err) {
		return 0, 0, errOperandNotClosed
	}
	if close < 0 {
		return -1, 0, nil
	}
	for i := from; i < len(parts); i++ {
		if _, ok := parts[i].(*syntax.Lit); ok && int(parts[i].Pos().Offset()) < close && close <= int(parts[i].End().Offset()) {
			if wholeProcSubst(procSubstText(src, open, paren, close)) {
				return close, i, nil
			}
			break
		}
	}
	return -1, 0, nil
}

// procSubstText returns the source text from the process substitution opened
// at offset open, with its parenthesis at paren, to offset end, without the
// line continuations between < or > and the parenthesis, which the parser
// does not join there. The =( of zsh is given as <(, which the parser reads
// the same way.
func procSubstText(src string, open, paren, end int) string {
	opener := src[open : open+1]
	if opener == "=" {
		opener = "<"
	}
	if paren == open+1 && opener == src[open:open+1] {
		return src[open:end]
	}
	return opener + src[paren:end]
}

// wholeProcSubst reports whether text, which starts with <( or >( and ends
// with a closing parenthesis, parses: then that parenthesis closes the
// substitution, since every earlier one was tried first. A parse error only
// means the substitution goes on past it. The text is parsed as the script of
// the substitution will be, so that the end found is the one its parse agrees
// with.
func wholeProcSubst(text string) bool {
	_, _, err := parseShell(text)
	return err == nil
}

// operandSteps orders the work on the operand parts by source: a process
// substitution span, or a part outside every span, which still needs its own
// walk.
func operandSteps(parts []syntax.WordPart, spans [][2]int, span func([2]int), part func(syntax.WordPart)) {
	k := 0
	for _, p := range parts {
		start, end := int(p.Pos().Offset()), int(p.End().Offset())
		for k < len(spans) && spans[k][0] < start {
			span(spans[k])
			k++
		}
		if k > 0 && end <= spans[k-1][1] {
			continue
		}
		part(p)
	}
	for ; k < len(spans); k++ {
		span(spans[k])
	}
}

// expansionState is how bash expands a part of a word. In double quotes, a
// heredoc body and arithmetic the word of ${X:-word} is text; in arithmetic
// the subscript of an array named without $ is expanded once more, as a word
// outside quotes.
type expansionState struct {
	quoted, arith bool
}

// operandState returns the state the operand of param is expanded in, and
// whether bash runs the process substitutions in it.
func operandState(param *syntax.ParamExp, st expansionState) (expansionState, bool) {
	if _, always := operandWords(param); always {
		return expansionState{}, true
	}
	return expansionState{quoted: st.quoted}, !st.quoted
}

// paramChildren calls fn with the parts of param other than its name and
// operand, each with the state bash expands it in: the subscript, and the
// offset and length of ${X:offset:length}, which are arithmetic. The
// subscript of an array that may be associative, as subscript tells, is a
// string, which bash expands as a word outside double quotes wherever the
// expansion stands.
func paramChildren(param *syntax.ParamExp, st expansionState, subscript wordSubscript, fn func(syntax.Node, expansionState)) {
	if param.NestedParam != nil {
		fn(param.NestedParam, st)
	}
	if param.Index != nil {
		index := st
		if st.arith && !param.Dollar.IsValid() {
			index.quoted = false
		}
		index.arith = true
		if subscript != nil && subscript(param) {
			index = expansionState{}
		}
		fn(param.Index, index)
	}
	for _, sub := range param.Subscripts {
		fn(sub, expansionState{quoted: st.quoted, arith: true})
	}
	if param.Slice != nil {
		arith := expansionState{quoted: true, arith: true}
		if param.Slice.Offset != nil {
			fn(param.Slice.Offset, arith)
		}
		if param.Slice.Length != nil {
			fn(param.Slice.Length, arith)
		}
	}
}

// walkParam calls fn with the parts of param other than its name, each with
// the state bash expands it in.
func walkParam(param *syntax.ParamExp, st expansionState, subscript wordSubscript, fn func(syntax.Node, expansionState)) {
	paramChildren(param, st, subscript, fn)
	operand, _ := operandState(param, st)
	words, _ := operandWords(param)
	for _, word := range words {
		if word != nil {
			fn(word, operand)
		}
	}
}

// operandContext is where a parameter expansion whose operand holds process
// substitutions bash runs stands: in a loop body or a background job, as
// loopCalls and backgroundCalls mark calls. equals is set where zsh may run
// the =(…) of the operand: outside double quotes.
type operandContext struct {
	loop, background, equals bool
}

// collectOperandContexts records the parameter expansions whose operand
// holds process substitutions the shell sh runs where they stand, and the loop
// body or background job they stand in.
func collectOperandContexts(node syntax.Node, st expansionState, ctx operandContext, sh *operandShell, out map[*syntax.ParamExp]operandContext) {
	switch n := node.(type) {
	case *syntax.DblQuoted:
		st.quoted = true
	case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.CStyleLoop:
		st = expansionState{quoted: true, arith: true}
	case *syntax.CmdSubst, *syntax.ProcSubst:
		st = expansionState{}
	case *syntax.Stmt:
		ctx.background = ctx.background || n.Background
	case *syntax.Redirect:
		collectOperandContexts(n.Word, st, ctx, sh, out)
		if n.Hdoc != nil {
			collectOperandContexts(n.Hdoc, expansionState{quoted: true}, ctx, sh, out)
		}
		return
	case *syntax.WhileClause:
		for _, stmt := range n.Cond {
			collectOperandContexts(stmt, st, ctx, sh, out)
		}
		ctx.loop = true
		for _, stmt := range n.Do {
			collectOperandContexts(stmt, st, ctx, sh, out)
		}
		return
	case *syntax.ForClause:
		collectOperandContexts(n.Loop, st, ctx, sh, out)
		ctx.loop = true
		for _, stmt := range n.Do {
			collectOperandContexts(stmt, st, ctx, sh, out)
		}
		return
	case *syntax.ParamExp:
		equals := sh.zsh && !st.quoted
		if _, runs := operandState(n, st); runs && operandHasProcSubstText(n) {
			here := ctx
			here.equals = equals
			out[n] = here
		}
		walkParam(n, st, sh.subscriptWord, func(child syntax.Node, st expansionState) {
			collectOperandContexts(child, st, ctx, sh, out)
		})
		return
	}
	syntax.Walk(node, func(child syntax.Node) bool {
		if child == node || child == nil {
			return child != nil
		}
		collectOperandContexts(child, st, ctx, sh, out)
		return false
	})
}

// operandContexts finds, on first need, the parameter expansions of the
// walked file whose operand holds process substitutions its shell runs.
func (w *callWalker) operandContexts() map[*syntax.ParamExp]operandContext {
	if w.operands == nil {
		w.operands = make(map[*syntax.ParamExp]operandContext)
		sh := operandShell{zsh: viaShell(w.inherited) == "zsh", indexed: indexedArrays(w.shellFiles()...)}
		collectOperandContexts(w.file, expansionState{}, operandContext{}, &sh, w.operands)
	}
	return w.operands
}

// shellFiles returns the walked script and those that run it in the same
// shell process, an eval or a subshell, whose arrays it shares.
func (w *callWalker) shellFiles() []syntax.Node {
	files := []syntax.Node{w.file}
	for script := w.script.runBy; script != nil && script.shell == w.script.shell; script = script.runBy {
		files = append(files, script.file)
	}
	return files
}

// visitParamOperand walks the operand of a ${X:-word}, ${X#pattern},
// ${X/pattern/string} and the like whose text holds a process substitution
// bash runs, and reports whether it did. The parser keeps <(…) there as text,
// so each substitution is parsed from the source as the script of a
// subshell, with the loop and background job of the expansion; the parts
// outside the substitutions are walked as usual, those inside are left to
// that parse. A substitution the outer shell already ran while expanding a
// here-string or a heredoc body is not run again here. Past the depth of
// nested scripts a substitution is not parsed and the error tells so, as for
// any nested script.
func (w *callWalker) visitParamOperand(param *syntax.ParamExp) bool {
	if !operandHasProcSubstText(param) {
		return false
	}
	ctx, ok := w.operandContexts()[param]
	if !ok {
		return false
	}
	start := int(param.Pos().Offset())
	spans, err := operandProcSubsts(param, w.src, ctx.equals)
	if err != nil {
		// The operand is then walked as the parser gives it, and the error tells that calls may be missing;
		// those found elsewhere stay, as with a nested script that does not parse.
		line := int(param.Pos().Line()) + strings.Count(w.src[start:err.offset], "\n") + w.lineBase
		column := err.offset - strings.LastIndexByte(w.src[:err.offset], '\n')
		script := w.src[err.offset:int(operandEnd(param))]
		w.nestedErrs = append(w.nestedErrs, &NestedError{Script: script, Err: fmt.Errorf("shellcmd: %d:%d: %w", line, column, err.err)})
	}
	if len(spans) == 0 {
		return false
	}
	paramChildren(param, expansionState{}, nil, func(child syntax.Node, _ expansionState) {
		syntax.Walk(child, w.visitFn)
	})
	operandSteps(operandParts(param), spans, func(span [2]int) {
		if w.outerSubstitutionAt(span[0]) {
			return
		}
		paren, _ := procSubstParen(w.src, span[0], span[1], ctx.equals)
		from, to := paren+1, span[1]-1
		pos := make([]int, to-from)
		for i := range pos {
			pos[i] = from + i
		}
		lineBase := int(param.Pos().Line()) + strings.Count(w.src[start:from], "\n") + w.lineBase - 1
		first := len(*w.calls)
		if err := parseNestedWithBudget(w.src[from:to], pos, lineBase, w.inherited, ctx.loop, ctx.background, w.vars, w.calls, w.budget); err != nil {
			w.nestedErrs = append(w.nestedErrs, err)
		}
		w.adoptStatic(first, from)
	}, func(part syntax.WordPart) {
		syntax.Walk(part, w.visitFn)
	})
	return true
}

// adoptStatic gives the calls from index first on, found in a process
// substitution of a parameter operand that was parsed on its own from offset
// from of this script, the static state of this script, as a substitution
// the parser reads has: a word of theirs is static only if it is so in both
// scripts. The state of the substitution is read now, so the calls do not
// keep its parse.
func (w *callWalker) adoptStatic(first, from int) {
	for i := first; i < len(*w.calls); i++ {
		call := &(*w.calls)[i]
		if call.staticState == nil || call.staticState == w.info {
			continue
		}
		if call.staticDirect {
			offset := call.Offset
			if offset >= from {
				offset -= from
			}
			call.staticDirect = call.staticState.argStaticSafe(offset)
		}
		call.staticState = w.info
	}
}

// operandEnd is the source offset after the last part of the operand of param.
func operandEnd(param *syntax.ParamExp) int {
	parts := operandParts(param)
	return int(parts[len(parts)-1].End().Offset())
}

// recordSubst records in subst the source spans of the substitutions the
// outer shell runs in node, a part of a here-string word, a heredoc body or a
// word that is a script, expanded in state st: command and process
// substitutions, and the process substitutions in the operand of a parameter
// expansion, which the parser keeps as text. Parts nested in a recorded span
// are left out: the outer walk reports the outermost one with all it holds.
func (m *mapped) recordSubst(node syntax.Node, src string, st expansionState) {
	switch n := node.(type) {
	case *syntax.CmdSubst, *syntax.ProcSubst:
		m.subst = append(m.subst, [2]int{int(node.Pos().Offset()), int(node.End().Offset())})
		return
	case *syntax.DblQuoted:
		st.quoted = true
	case *syntax.ArithmExp:
		st = expansionState{quoted: true, arith: true}
	case *syntax.ParamExp:
		var spans [][2]int
		if _, runs := operandState(n, st); runs {
			// An operand whose substitution has no end found is walked as the parser gives it.
			spans, _ = operandProcSubsts(n, src, false)
		}
		if len(spans) == 0 {
			walkParam(n, st, anySubscriptWord, func(child syntax.Node, st expansionState) {
				m.recordSubst(child, src, st)
			})
			return
		}
		paramChildren(n, st, anySubscriptWord, func(child syntax.Node, st expansionState) {
			m.recordSubst(child, src, st)
		})
		operand, _ := operandState(n, st)
		operandSteps(operandParts(n), spans, func(span [2]int) {
			m.subst = append(m.subst, span)
		}, func(part syntax.WordPart) {
			m.recordSubst(part, src, operand)
		})
		return
	}
	syntax.Walk(node, func(child syntax.Node) bool {
		if child == node || child == nil {
			return child != nil
		}
		m.recordSubst(child, src, st)
		return false
	})
}

// valueWord returns the word of param that may become text of its value: the
// word of ${X:-word} and the like, and the string of ${X/pattern/string}.
func valueWord(param *syntax.ParamExp) *syntax.Word {
	switch {
	case param.Repl != nil:
		return param.Repl.With
	case param.Exp != nil && valueOperand(param.Exp.Op):
		return param.Exp.Word
	}
	return nil
}

// valueQuotesProcSubst reports <( or >( in a quoted part of the value word of
// param, or of a parameter expansion in it: outside double quotes the outer
// shell removes those quotes, and a shell that reads the value as a script
// runs the substitution.
func valueQuotesProcSubst(param *syntax.ParamExp, src string) bool {
	word := valueWord(param)
	if word == nil {
		return false
	}
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			start, end := int(part.Pos().Offset()), int(part.End().Offset())
			if validSpan(src, start, end) && (strings.Contains(src[start:end], "<(") || strings.Contains(src[start:end], ">(")) {
				return true
			}
		case *syntax.ParamExp:
			if valueQuotesProcSubst(p, src) {
				return true
			}
		}
	}
	return false
}

// expandValueWord appends the text the outer shell makes of the value word of
// param outside double quotes, for a value word whose quotes hold a process
// substitution: quotes are removed, and the substitutions the outer shell runs
// are kept as source and recorded.
func (m *mapped) expandValueWord(param *syntax.ParamExp, src string, vars map[string]string) error {
	from := int(valueWord(param).Pos().Offset())
	spans, _ := operandProcSubsts(param, src, false)
	var err error
	operandSteps(operandParts(param), spans, func(span [2]int) {
		if span[0] < from {
			return
		}
		m.subst = append(m.subst, span)
		for i := span[0]; i < span[1]; i++ {
			m.pushSpan(src[i], i, i, i+1)
		}
	}, func(part syntax.WordPart) {
		if err == nil && int(part.Pos().Offset()) >= from {
			err = m.expandParts([]syntax.WordPart{part}, src, vars, partUnquoted)
		}
	})
	return err
}

// valueProcSubstText reports a parameter expansion whose value word holds <(,
// >( or =( as text, at any depth of ${X:-word}: in double quotes it is the
// text of the value, which a shell that reads it as a script runs.
func valueProcSubstText(part syntax.WordPart) bool {
	param, ok := part.(*syntax.ParamExp)
	if !ok || param.Exp == nil || !valueOperand(param.Exp.Op) || param.Exp.Word == nil {
		return false
	}
	return operandHasProcSubstText(param) || slices.ContainsFunc(param.Exp.Word.Parts, valueProcSubstText)
}
