package shellcmd

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// maxOperandProcSubstEnds bounds the closing parentheses tried as the end of
// one process substitution in a parameter operand.
const maxOperandProcSubstEnds = 64

// operandHasProcSubstText reports <( or >( in a literal part of the operand
// of ${X:-word}, ${X#pattern} and the like, in which bash runs process
// substitutions while the parser keeps them as text.
func operandHasProcSubstText(param *syntax.ParamExp) bool {
	if param.Exp == nil || param.Exp.Word == nil {
		return false
	}
	for _, part := range param.Exp.Word.Parts {
		if lit, ok := part.(*syntax.Lit); ok && (strings.Contains(lit.Value, "<(") || strings.Contains(lit.Value, ">(")) {
			return true
		}
	}
	return false
}

// operandProcSubsts returns the source spans of the process substitutions
// bash runs in the operand of param, in source order. The operand is read
// from the source text as a whole: a substitution may hold quotes, ${…} and
// $(…) that the parser splits into parts of their own, so its end is the
// first closing parenthesis after which the text parses as one process
// substitution. Quoted or escaped <( is text.
func operandProcSubsts(param *syntax.ParamExp, src string) ([][2]int, *operandError) {
	if !operandHasProcSubstText(param) {
		return nil, nil
	}
	parts := param.Exp.Word.Parts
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
			if !strings.HasPrefix(src[j:end], "<(") && !strings.HasPrefix(src[j:end], ">(") {
				continue
			}
			close, next, err := procSubstEnd(parts, i, j, src)
			if err != nil {
				return nil, &operandError{offset: j, err: err}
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
// open in the literal part parts[from]: the offset after its closing
// parenthesis and the index of the part that holds it.
func procSubstEnd(parts []syntax.WordPart, from, open int, src string) (int, int, error) {
	tried := 0
	for i := from; i < len(parts); i++ {
		lit, ok := parts[i].(*syntax.Lit)
		if !ok {
			continue
		}
		start, end := max(int(lit.Pos().Offset()), open+2), int(lit.End().Offset())
		for j := start; j < end; j++ {
			if src[j] != ')' {
				continue
			}
			if tried == maxOperandProcSubstEnds {
				return 0, 0, fmt.Errorf("process substitution in a parameter operand: more than %d candidate ends", maxOperandProcSubstEnds)
			}
			tried++
			if wholeProcSubst(src[open : j+1]) {
				return j + 1, i, nil
			}
		}
	}
	return 0, 0, fmt.Errorf("process substitution in a parameter operand is not closed")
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

// operandSteps orders the work on an operand by source: a process
// substitution span, or a part outside every span, which still needs its own
// walk.
func operandSteps(word *syntax.Word, spans [][2]int, span func([2]int), part func(syntax.WordPart)) {
	k := 0
	for _, p := range word.Parts {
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

// operandContext is where an unquoted parameter expansion whose operand holds
// process substitution text runs.
type operandContext struct {
	quoted, loop, background bool
}

// collectOperandContexts records the parameter expansions bash expands outside
// double quotes, a heredoc body and arithmetic whose operand holds <( or >(,
// and whether they stand in a loop body or a background job, as loopCalls and
// backgroundCalls mark calls.
func collectOperandContexts(node syntax.Node, ctx operandContext, out map[*syntax.ParamExp]operandContext) {
	switch n := node.(type) {
	case *syntax.DblQuoted, *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.CStyleLoop:
		ctx.quoted = true
	case *syntax.CmdSubst:
		ctx.quoted = false
	case *syntax.Stmt:
		ctx.background = ctx.background || n.Background
	case *syntax.Redirect:
		collectOperandContexts(n.Word, ctx, out)
		if n.Hdoc != nil {
			body := ctx
			body.quoted = true
			collectOperandContexts(n.Hdoc, body, out)
		}
		return
	case *syntax.WhileClause:
		for _, stmt := range n.Cond {
			collectOperandContexts(stmt, ctx, out)
		}
		ctx.loop = true
		for _, stmt := range n.Do {
			collectOperandContexts(stmt, ctx, out)
		}
		return
	case *syntax.ForClause:
		collectOperandContexts(n.Loop, ctx, out)
		ctx.loop = true
		for _, stmt := range n.Do {
			collectOperandContexts(stmt, ctx, out)
		}
		return
	case *syntax.ParamExp:
		if !ctx.quoted && operandHasProcSubstText(n) {
			out[n] = ctx
		}
	}
	syntax.Walk(node, func(child syntax.Node) bool {
		if child == node || child == nil {
			return child != nil
		}
		collectOperandContexts(child, ctx, out)
		return false
	})
}

// operandContexts finds, on first need, the parameter expansions of the
// walked file whose operand may hold process substitutions bash runs.
func (w *callWalker) operandContexts() map[*syntax.ParamExp]operandContext {
	if w.operands == nil {
		w.operands = make(map[*syntax.ParamExp]operandContext)
		collectOperandContexts(w.file, operandContext{}, w.operands)
	}
	return w.operands
}

// visitParamOperand walks the operand of an unquoted ${X:-word} and the like
// whose text holds a process substitution, and reports whether it did. The
// parser keeps <(…) there as text, so each substitution is parsed from the
// source as the script of a subshell, with the loop and background job of
// the expansion; the parts outside the substitutions are walked as usual,
// those inside are left to that parse. A substitution the outer shell already
// ran while expanding a here-string or a heredoc body is not run again here.
func (w *callWalker) visitParamOperand(param *syntax.ParamExp) bool {
	if !operandHasProcSubstText(param) {
		return false
	}
	ctx, ok := w.operandContexts()[param]
	if !ok {
		return false
	}
	start := int(param.Pos().Offset())
	spans, err := operandProcSubsts(param, w.src)
	if err != nil {
		// The operand is then walked as the parser gives it, and the error tells that calls may be missing;
		// those found elsewhere stay, as with a nested script that does not parse.
		line := int(param.Pos().Line()) + strings.Count(w.src[start:err.offset], "\n") + w.lineBase
		column := err.offset - strings.LastIndexByte(w.src[:err.offset], '\n')
		script := w.src[err.offset:int(param.Exp.Word.End().Offset())]
		w.nestedErrs = append(w.nestedErrs, &NestedError{Script: script, Err: fmt.Errorf("shellcmd: %d:%d: %w", line, column, err.err)})
	}
	if param.Index != nil {
		syntax.Walk(param.Index, w.visitFn)
	}
	operandSteps(param.Exp.Word, spans, func(span [2]int) {
		if w.outerSubstitutionAt(span[0]) {
			return
		}
		from, to := span[0]+2, span[1]-1
		pos := make([]int, to-from)
		for i := range pos {
			pos[i] = from + i
		}
		lineBase := int(param.Pos().Line()) + strings.Count(w.src[start:from], "\n") + w.lineBase - 1
		if err := parseNestedWithBudget(w.src[from:to], pos, lineBase, w.inherited, ctx.loop, ctx.background, w.vars, w.calls, w.budget); err != nil {
			w.nestedErrs = append(w.nestedErrs, err)
		}
	}, func(part syntax.WordPart) {
		syntax.Walk(part, w.visitFn)
	})
	return true
}

// recordSubst records in subst the source spans of the substitutions the
// outer shell runs in node of an unquoted here-string word, as keepExpansion
// does, and those of the process substitutions in the operand of a parameter
// expansion, which the parser keeps as text. Parts nested in a recorded span
// are left out. One the outer shell leaves as text, in double quotes or
// arithmetic, may be recorded too: the inner shell reads it in the same
// quotes, so its walk finds no call there either way.
func (m *mapped) recordSubst(node syntax.Node, src string) {
	switch n := node.(type) {
	case *syntax.CmdSubst, *syntax.ProcSubst:
		m.subst = append(m.subst, [2]int{int(node.Pos().Offset()), int(node.End().Offset())})
		return
	case *syntax.ParamExp:
		// An operand whose substitution has no end found is walked as the parser gives it.
		spans, _ := operandProcSubsts(n, src)
		if len(spans) == 0 {
			break
		}
		if n.Index != nil {
			m.recordSubst(n.Index, src)
		}
		operandSteps(n.Exp.Word, spans, func(span [2]int) {
			m.subst = append(m.subst, span)
		}, func(part syntax.WordPart) {
			m.recordSubst(part, src)
		})
		return
	}
	syntax.Walk(node, func(child syntax.Node) bool {
		if child == node || child == nil {
			return child != nil
		}
		m.recordSubst(child, src)
		return false
	})
}
