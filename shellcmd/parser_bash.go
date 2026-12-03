package shellcmd

import (
	"errors"
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// loneNegationLimit bounds the reparses spent on negations without a command.
const loneNegationLimit = 16

// parseBash parses src as Bash and gives every caller the tree and the errors the rest of the package is built on:
// an unclosed here-document is an error, and a declaration builtin after prefix assignments is an ordinary call.
func parseBash(src string, keepComments bool) (*syntax.File, error) {
	options := []syntax.ParserOption{syntax.Variant(syntax.LangBash)}
	if keepComments {
		options = append(options, syntax.KeepComments(true))
	}
	parser := syntax.NewParser(options...)
	file, src, err := parseLoneNegations(parser, src)
	if err != nil {
		return file, err
	}
	if !strings.Contains(src, "<<") && !mayDeclare(src) {
		return file, nil
	}
	unclosed, declarations := parserDifferences(file)
	if unclosed != nil {
		return nil, syntax.ParseError{Pos: unclosed.Pos(), Text: fmt.Sprintf("unclosed here-document %#q", heredocStop(unclosed.Word))}
	}
	if len(declarations) == 0 {
		return file, nil
	}
	return parseDeclarationsAsCalls(parser, src, declarations)
}

// parseLoneNegations blanks a `!` that only a comment ending in a backslash follows, and returns the source it parsed:
// Bash accepts a negation without a command, the parser does not, and the comment does not join the next line to it.
func parseLoneNegations(parser *syntax.Parser, src string) (*syntax.File, string, error) {
	for attempt := 0; ; attempt++ {
		file, err := parser.Parse(strings.NewReader(src), "")
		var pe syntax.ParseError
		if attempt == loneNegationLimit || !errors.As(err, &pe) || pe.Text != "`!` cannot form a statement alone" {
			return file, src, err
		}
		offset := int(pe.Pos.Offset())
		if !negatesContinuedComment(src, offset) {
			return file, src, err
		}
		src = src[:offset] + " " + src[offset+1:]
	}
}

func negatesContinuedComment(src string, offset int) bool {
	if offset >= len(src) || src[offset] != '!' {
		return false
	}
	line, _, found := strings.Cut(src[offset+1:], "\n")
	return found && strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") && strings.HasSuffix(strings.TrimSuffix(line, "\r"), `\`)
}

// mayDeclare reports whether src may name a declaration builtin, which a line continuation can split: most inputs
// have no such name and need no tree walk.
func mayDeclare(src string) bool {
	if hasBackslashLineEnding(src) {
		return true
	}
	for _, name := range declarationCommands {
		if strings.Contains(src, name) {
			return true
		}
	}
	return strings.Contains(src, "nameref")
}

// parserDifferences finds the first here-document without a closing word and the declarations with prefix assignments.
func parserDifferences(file *syntax.File) (unclosed *syntax.Redirect, declarations []*syntax.DeclClause) {
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Redirect:
			heredoc := node.Op == syntax.Hdoc || node.Op == syntax.DashHdoc
			if heredoc && !node.ClosePos.IsValid() && (unclosed == nil || node.Pos().Offset() < unclosed.Pos().Offset()) {
				unclosed = node
			}
		case *syntax.DeclClause:
			if len(node.Assigns) > 0 {
				declarations = append(declarations, node)
			}
		}
		return true
	})
	return unclosed, declarations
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

// parseDeclarationsAsCalls parses src again with the declaration names capitalized, so that the parser reads them as
// call names and their arguments as words, and puts the names back.
func parseDeclarationsAsCalls(parser *syntax.Parser, src string, declarations []*syntax.DeclClause) (*syntax.File, error) {
	masked := []byte(src)
	names := make(map[uint]string, len(declarations))
	for _, decl := range declarations {
		offset := decl.Variant.Pos().Offset()
		if int(offset) >= len(masked) || masked[offset] != decl.Variant.Value[0] {
			return nil, fmt.Errorf("shellcmd: cannot locate %s in shell input", decl.Variant.Value)
		}
		masked[offset] -= 'a' - 'A'
		names[offset] = decl.Variant.Value
	}
	file, err := parser.Parse(strings.NewReader(string(masked)), "")
	if err != nil {
		return nil, fmt.Errorf("declaration after assignments: %w", err)
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			if lit, ok := call.Args[0].Parts[0].(*syntax.Lit); ok && names[lit.Pos().Offset()] != "" {
				lit.Value = names[lit.Pos().Offset()]
			}
		}
		return true
	})
	return file, nil
}
