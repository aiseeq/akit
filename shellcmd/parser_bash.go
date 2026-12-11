package shellcmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// parserErrorLimit bounds the reparses past the parser's own errors.
const parserErrorLimit = 16

// parserMaskLimit bounds the reparses with masked source: one here-document line can hide the next one.
const parserMaskLimit = 16

// parseBash parses src as Bash and gives every caller the tree and the errors the rest of the package is built on:
// an unclosed here-document is an error unless a closing backquote ends it, a declaration builtin after prefix
// assignments is an ordinary call unless an argument is an array, a coprocess is one command of its pipeline, `--`
// after the keyword time ends its options, and only a whole line closes a here-document.
func parseBash(src string, keepComments bool) (*syntax.File, error) {
	options := []syntax.ParserOption{syntax.Variant(syntax.LangBash)}
	if keepComments {
		options = append(options, syntax.KeepComments(true))
	}
	parser := syntax.NewParser(options...)
	var masks parserMasks
	plain := !strings.Contains(src, "<<") && !mayDeclare(src) && !(strings.Contains(src, "time") && strings.Contains(src, "--"))
	file, src, err := masks.parse(parser, src)
	if err != nil || plain {
		return file, err
	}
	for range parserMaskLimit {
		diff := parserDifferences(file, src)
		if len(diff.midLine) == 0 && len(diff.coprocs) == 0 && len(diff.timeDashes) == 0 {
			if unclosed := firstUnclosed(file, diff.unclosed); unclosed != nil {
				return nil, syntax.ParseError{Pos: unclosed.Pos(), Text: fmt.Sprintf("unclosed here-document %#q", heredocStop(unclosed.Word))}
			}
			if len(diff.declarations) == 0 {
				return file, masks.restore(file)
			}
		}
		if src, err = masks.apply(src, diff); err != nil {
			return nil, err
		}
		if file, src, err = masks.parse(parser, src); err != nil {
			return nil, fmt.Errorf("parse with masked source: %w", err)
		}
	}
	return nil, errors.New("shellcmd: too many here-document lines end in their closing word")
}

// parse parses src past two errors that Bash does not have, and returns the source it parsed. A `!` that only a
// comment ending in a backslash follows is blanked: Bash accepts a negation without a command, and the comment does
// not join the next line to it. A declaration builtin after a redirection is masked as a call.
func (m *parserMasks) parse(parser *syntax.Parser, src string) (*syntax.File, string, error) {
	for attempt := 0; ; attempt++ {
		file, err := parser.Parse(strings.NewReader(src), "")
		if err == nil || attempt == parserErrorLimit {
			return file, src, err
		}
		var pe syntax.ParseError
		var le syntax.LangError
		switch {
		case errors.As(err, &pe) && pe.Text == "`!` cannot form a statement alone" && negatesContinuedComment(src, int(pe.Pos.Offset())):
			offset := int(pe.Pos.Offset())
			src = src[:offset] + " " + src[offset+1:]
		case errors.As(err, &le) && le.Feature == "redirects before compound commands":
			// zsh accepts a redirection before a declaration.
			masked, maskErr := m.maskDeclarationAt(src, le.Pos, syntax.LangZsh)
			if errors.Is(maskErr, errNoDeclaration) {
				return file, src, err
			} else if maskErr != nil {
				return file, src, fmt.Errorf("%w; %w", err, maskErr)
			}
			src = masked
		case errors.As(err, &pe) && invalidDeclarationName(pe.Text):
			// POSIX shells parse a declaration builtin as a call, so its words need no valid names.
			masked, maskErr := m.maskDeclarationAt(src, pe.Pos, syntax.LangPOSIX)
			if errors.Is(maskErr, errNoDeclaration) {
				return file, src, err
			} else if maskErr != nil {
				return file, src, fmt.Errorf("%w; %w", err, maskErr)
			}
			src = masked
		default:
			return file, src, err
		}
	}
}

var errNoDeclaration = errors.New("shellcmd: no declaration to mask")

func invalidDeclarationName(text string) bool {
	return text == "invalid var name" || text == "`a[b]` must be followed by `=`" || text == "`[` must be followed by an expression"
}

// maskDeclarationAt masks the declaration builtin whose statement starts at pos or whose words hold it, found by a
// parse as lang.
func (m *parserMasks) maskDeclarationAt(src string, pos syntax.Pos, lang syntax.LangVariant) (string, error) {
	file, err := syntax.NewParser(syntax.Variant(lang)).Parse(strings.NewReader(src), "")
	if err != nil {
		return "", fmt.Errorf("%w: %w", errNoDeclaration, err)
	}
	var declarations []*syntax.DeclClause
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Stmt:
			if decl, ok := node.Cmd.(*syntax.DeclClause); ok && node.Pos() == pos {
				declarations = append(declarations, decl)
			}
		case *syntax.CallExpr:
			if len(node.Args) == 0 || len(node.Args[0].Parts) != 1 {
				break
			}
			name, ok := node.Args[0].Parts[0].(*syntax.Lit)
			if ok && declarationCommand(name.Value) && node.Pos().Offset() < pos.Offset() && pos.Offset() < node.End().Offset() {
				declarations = append(declarations, &syntax.DeclClause{Variant: name})
			}
		}
		return true
	})
	if len(declarations) == 0 {
		return "", errNoDeclaration
	}
	return m.apply(src, parserDifference{declarations: declarations[len(declarations)-1:]})
}

func negatesContinuedComment(src string, offset int) bool {
	if offset >= len(src) || src[offset] != '!' {
		return false
	}
	rest := strings.TrimLeft(src[offset+1:], " \t")
	for strings.HasPrefix(rest, "\\\n") {
		rest = strings.TrimLeft(rest[2:], " \t")
	}
	line, _, found := strings.Cut(rest, "\n")
	return found && strings.HasPrefix(line, "#") && strings.HasSuffix(strings.TrimSuffix(line, "\r"), `\`)
}

// mayDeclare reports whether src may name a declaration builtin or a coprocess, which a line continuation can split:
// most inputs have no such name and need no tree walk.
func mayDeclare(src string) bool {
	if hasBackslashLineEnding(src) {
		return true
	}
	for _, name := range declarationCommands {
		if strings.Contains(src, name) {
			return true
		}
	}
	return strings.Contains(src, "nameref") || strings.Contains(src, "coproc")
}

// parserDifference lists the places where the parser's tree is not the one Bash runs.
type parserDifference struct {
	unclosed     []*syntax.Redirect
	midLine      []*syntax.Redirect
	coprocs      []*syntax.CoprocClause
	declarations []*syntax.DeclClause
	timeDashes   []int
}

func parserDifferences(file *syntax.File, src string) parserDifference {
	var diff parserDifference
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Redirect:
			if node.Op != syntax.Hdoc && node.Op != syntax.DashHdoc {
				break
			}
			if !node.ClosePos.IsValid() {
				diff.unclosed = append(diff.unclosed, node)
			} else if start := closingLineStart(node, src); start > 0 && src[start-1] != '\n' {
				diff.midLine = append(diff.midLine, node)
			}
		case *syntax.CoprocClause:
			if coprocMisread(node) {
				diff.coprocs = append(diff.coprocs, node)
			}
		case *syntax.TimeClause:
			if offset := timeDashes(node); offset >= 0 && strings.HasPrefix(src[min(offset, len(src)):], "--") {
				diff.timeDashes = append(diff.timeDashes, offset)
			}
		case *syntax.DeclClause:
			if len(node.Assigns) > 0 && !slices.ContainsFunc(node.Args, func(arg *syntax.Assign) bool { return arg.Array != nil }) {
				diff.declarations = append(diff.declarations, node)
			}
		}
		return true
	})
	return diff
}

// firstUnclosed is the first here-document Bash reads to the end of the input: in a backquote substitution that is
// the closing backquote, where the parser stops too. Inside a here-document body the outer closing word comes first,
// and a word that goes on to the next line may be cut where Bash does not cut it.
func firstUnclosed(file *syntax.File, unclosed []*syntax.Redirect) *syntax.Redirect {
	if len(unclosed) == 0 {
		return nil
	}
	nodes := collectCommentNodes(file)
	var first *syntax.Redirect
	for _, redirect := range unclosed {
		offset := int(redirect.Pos().Offset())
		if offsetInSpans(offset, nodes.backquotes) && !offsetInSpans(offset, nodes.heredocs) && redirect.OpPos.Line() == redirect.Word.End().Line() {
			continue
		}
		if first == nil || redirect.Pos().Offset() < first.Pos().Offset() {
			first = redirect
		}
	}
	return first
}

// closingLineStart is where the text before a closing word starts; the parser also takes a word that ends a line
// after an expansion.
func closingLineStart(redirect *syntax.Redirect, src string) int {
	start := min(int(redirect.ClosePos.Offset()), len(src))
	for redirect.Op == syntax.DashHdoc && start > 0 && src[start-1] == '\t' {
		start--
	}
	return start
}

// coprocMisread reports whether the parser split a simple command after coproc: it takes the first word for a name
// and keeps it so before a pipe, a redirection or a keyword, it never reads the word as an assignment, and it never
// reads it as the descriptor of the redirection right after it.
func coprocMisread(clause *syntax.CoprocClause) bool {
	stmt := firstOfPipeline(clause.Stmt)
	switch cmd := stmt.Cmd.(type) {
	case nil, *syntax.DeclClause, *syntax.LetClause, *syntax.TimeClause:
		return clause.Name != nil
	case *syntax.CallExpr:
		if clause.Name != nil || len(cmd.Args) == 0 {
			return clause.Name != nil
		}
		return len(cmd.Assigns) > 0 && cmd.Args[0].Pos().Offset() < cmd.Assigns[0].Pos().Offset() ||
			slices.ContainsFunc(cmd.Args[0].Parts, func(part syntax.WordPart) bool {
				lit, ok := part.(*syntax.Lit)
				return ok && strings.Contains(lit.Value, "=")
			}) ||
			slices.ContainsFunc(stmt.Redirs, func(redirect *syntax.Redirect) bool {
				return redirect.OpPos.Offset() == cmd.Args[0].End().Offset()
			})
	}
	return false
}

// timeDashes is where the `--` right after time and its options is, which the parser takes for the timed command,
// or -1.
func timeDashes(clause *syntax.TimeClause) int {
	if clause.Stmt == nil {
		return -1
	}
	stmt := firstOfPipeline(clause.Stmt)
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || call.Args[0].Lit() != "--" {
		return -1
	}
	return int(stmt.Pos().Offset())
}

func firstOfPipeline(stmt *syntax.Stmt) *syntax.Stmt {
	for {
		binary, ok := stmt.Cmd.(*syntax.BinaryCmd)
		if !ok {
			return stmt
		}
		stmt = binary.X
	}
}

// heredocStop is the line the parser looks for to close a here-document.
func heredocStop(word *syntax.Word) string {
	var stop strings.Builder
	for _, part := range word.Parts {
		switch part := part.(type) {
		case *syntax.Lit:
			stop.WriteString(unescapeBare(part.Value))
		case *syntax.SglQuoted:
			stop.WriteString(part.Value)
		case *syntax.DblQuoted:
			for _, inner := range part.Parts {
				if lit, ok := inner.(*syntax.Lit); ok {
					stop.WriteString(unescapeDouble(lit.Value))
				}
			}
		}
	}
	return stop.String()
}

// parserMasks is the source text replaced for the parser, by the offset of the node that gets it back.
type parserMasks struct {
	declarations map[uint]string
	coprocs      map[uint]syntax.Pos
	lines        map[uint]string
}

// apply hides from the parser the first kind of difference found: the closing word that is not a whole line, then
// coproc before a simple command, then, by a capital letter, the name of a declaration builtin after assignments.
func (m *parserMasks) apply(src string, diff parserDifference) (string, error) {
	masked := []byte(src)
	switch {
	case len(diff.midLine) > 0:
		m.lines = setDefault(m.lines)
		for _, redirect := range diff.midLine {
			start, word := closingLineStart(redirect, src), int(redirect.ClosePos.Offset())
			stop := heredocStop(redirect.Word)
			if stop == "" || !strings.HasPrefix(src[min(word, len(src)):], stop) {
				return "", fmt.Errorf("shellcmd: cannot locate here-document word %#q in shell input", stop)
			}
			mask := byte('x')
			if stop[0] == mask {
				mask = 'y'
			}
			for i := start; i < word+len(stop); i++ {
				masked[i] = mask
			}
			m.lines[uint(start)] = src[start : word+len(stop)]
		}
	case len(diff.coprocs) > 0:
		m.coprocs = setDefault(m.coprocs)
		for _, clause := range diff.coprocs {
			if err := m.maskCoproc(masked, clause); err != nil {
				return "", err
			}
		}
	case len(diff.timeDashes) > 0:
		for _, offset := range diff.timeDashes {
			copy(masked[offset:], "  ")
		}
	default:
		m.declarations = setDefault(m.declarations)
		for _, decl := range diff.declarations {
			offset := decl.Variant.Pos().Offset()
			if int(offset) >= len(masked) || masked[offset] != decl.Variant.Value[0] {
				return "", fmt.Errorf("shellcmd: cannot locate %s in shell input", decl.Variant.Value)
			}
			masked[offset] -= 'a' - 'A'
			m.declarations[offset] = decl.Variant.Value
		}
	}
	return string(masked), nil
}

// maskCoproc blanks the coproc keyword, so that the first word after it starts the command, and remembers the
// keyword by where that command's statement starts.
func (m *parserMasks) maskCoproc(masked []byte, clause *syntax.CoprocClause) error {
	word := clause.Name
	// The parser gives a simple command its name back as the first word, and keeps it to one command.
	if call, ok := clause.Stmt.Cmd.(*syntax.CallExpr); ok {
		word = call.Args[0]
	}
	if word == nil {
		return errors.New("shellcmd: cannot locate coproc in shell input")
	}
	// Line continuations may split the keyword: they stay, the rest becomes blanks.
	offset, end := int(clause.Coproc.Offset()), min(int(word.Pos().Offset()), len(masked))
	keyword := strings.ReplaceAll(string(masked[min(offset, end):end]), "\\\n", "")
	if !strings.HasPrefix(keyword, "coproc") || strings.Trim(keyword[len("coproc"):], " \t") != "" {
		return errors.New("shellcmd: cannot locate coproc in shell input")
	}
	for i := offset; i < end; i++ {
		if masked[i] != '\\' && masked[i] != '\n' {
			masked[i] = ' '
		}
	}
	m.coprocs[word.Pos().Offset()] = clause.Coproc
	return nil
}

// restore puts the masked text and the coprocesses back into the tree of the masked source.
func (m *parserMasks) restore(file *syntax.File) error {
	if len(m.declarations)+len(m.coprocs)+len(m.lines) == 0 {
		return nil
	}
	declarations, coprocs, lines := m.declarations, m.coprocs, m.lines
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Stmt:
			restoreCoproc(node, coprocs)
		case *syntax.CallExpr:
			if len(node.Args) == 0 {
				break
			}
			if lit, ok := node.Args[0].Parts[0].(*syntax.Lit); ok && declarations[lit.Pos().Offset()] != "" {
				lit.Value = declarations[lit.Pos().Offset()]
				delete(declarations, lit.Pos().Offset())
			}
		case *syntax.Lit:
			// The masked letters are literal and follow an expansion, so the literal that starts there holds them all.
			if text := lines[node.Pos().Offset()]; text != "" {
				node.Value = text + node.Value[len(text):]
				delete(lines, node.Pos().Offset())
			}
		}
		return true
	})
	if len(declarations)+len(coprocs)+len(lines) > 0 {
		return errors.New("shellcmd: cannot restore masked shell input")
	}
	return nil
}

// restoreCoproc makes the first command of a pipeline a coprocess again; the pipelines that start with it start at
// the keyword. A negation stays in front of the keyword.
func restoreCoproc(stmt *syntax.Stmt, coprocs map[uint]syntax.Pos) {
	var first, coproc syntax.Pos
	var ok bool
	if len(stmt.Redirs) > 0 {
		first = stmt.Redirs[0].Pos()
		coproc, ok = coprocs[first.Offset()]
	}
	if !ok && stmt.Cmd != nil {
		first = stmt.Cmd.Pos()
		coproc, ok = coprocs[first.Offset()]
	}
	if !ok {
		return
	}
	if stmt.Position == first {
		stmt.Position = coproc
	}
	if _, binary := stmt.Cmd.(*syntax.BinaryCmd); binary {
		return
	}
	stmt.Cmd = &syntax.CoprocClause{Coproc: coproc, Stmt: &syntax.Stmt{Position: first, Cmd: stmt.Cmd, Redirs: stmt.Redirs}}
	stmt.Redirs = nil
	delete(coprocs, first.Offset())
}

func setDefault[V any](masks map[uint]V) map[uint]V {
	if masks == nil {
		return make(map[uint]V)
	}
	return masks
}
