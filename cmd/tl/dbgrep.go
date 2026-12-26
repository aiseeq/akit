package main

import (
	"cmp"
	"fmt"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/internal/needles"
)

// grepCondition is --grep over the events table: match (RE2, the syntax and case folding of Go's regexp) over
// who + ' ' + text as written decides, (?-s) turns off the server's default of a
// dot matching a newline, which Go's regexp does not. Before it, a prefilter over hay — lowerUTF8 of the same
// string — keeps the rows that hold the texts every match has (hayPrefilter), by the ngram index of hay alone: its
// trigrams tell of a text of three or more characters, and its dictionary which of them hold a shorter one. The
// dictionary is that of all events: LIKE, which reads hay, takes its place where there are not many to read, and for a
// single character of a pattern. A pattern that is a text is decided without match: by the index up
// to three characters, else by LIKE, as hay is smaller to read than text.
func grepCondition(pattern string, many bool) (string, map[string]string, error) {
	parsed, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		return "", nil, fmt.Errorf("--grep: %w", err)
	}
	plain, err := syntax.Parse(pattern, syntax.Perl) // without (?i) a rune keeps its form, and \x{…} becomes the rune
	if err != nil {
		return "", nil, fmt.Errorf("--grep: %w", err)
	}
	forms := strings.ContainsAny(plain.String(), rawOtherForms)
	params := map[string]string{"grep": chString("(?-s)(?i)" + pattern)}
	groups := hayPrefilter(needles.Required(parsed, func(text string) int { return hayLength(text, forms) }), forms)
	literal := grepLiteral(parsed, forms)
	if literal == "" || len(groups) != 1 || len(groups[0]) != 1 || groups[0][0].longest != literal {
		literal, groups = "", hayIndexed(groups)
	}
	var conds []string
	for i, group := range groups {
		var choices []string
		for j, choice := range group {
			name := fmt.Sprintf("hay%d_%d", i, j)
			switch {
			case len(choice.trigrams) > 0:
				params[name] = chStrings(choice.trigrams)
				choices = append(choices, fmt.Sprintf("hasAllTokens(hay, {%s:Array(String)})", name))
			case many && (choice.length > 1 || literal != ""):
				params[name] = chString(choice.longest)
				choices = append(choices, fmt.Sprintf(hayTokensSQL, name))
				if choice.length == 1 || strings.Contains(choice.longest, " ") {
					choices = append(choices, fmt.Sprintf(hayShortSQL, name))
				}
			default:
				params[name] = chString(choice.like)
				choices = append(choices, fmt.Sprintf("hay LIKE {%s:String}", name))
			}
		}
		conds = append(conds, "("+strings.Join(choices, " OR ")+")")
	}
	switch {
	case literal == "":
		conds = append(conds, "match(concat(who, ' ', text), {grep:String})")
	case utf8.RuneCountInString(literal) > 3:
		params["like"] = chString("%" + likeEscape(literal) + "%")
		conds = append(conds, "(hay LIKE {like:String})")
	}
	return strings.Join(conds, " AND "), params, nil
}

// hayTokensSQL holds for a hay of three characters or more with a text of one or two: some token of it holds the text.
// A shorter hay is a space and at most one character; hayShortSQL finds the text there.
const hayTokensSQL = "hasAnyTokens(hay, (SELECT groupUniqArray(token) FROM mergeTreeTextIndex(currentDatabase(), events, hay_ng) WHERE position(token, {%s:String}) > 0))"

const hayShortSQL = "(file_id, line, seq) IN (SELECT file_id, line, seq FROM events PREWHERE length(who) + length(text) < 5 WHERE position(hay, {%s:String}) > 0)"

// grepLiteral is the text in lower case that the pattern is, in any case and nothing else, when hay has it just where the
// pattern matches; else it is empty. A text that part of İ may be is no such one: hay has İ as i and U+0307.
func grepLiteral(re *syntax.Regexp, forms bool) string {
	if re.Op != syntax.OpLiteral || re.Flags&syntax.FoldCase == 0 {
		return ""
	}
	text := string(re.Rune)
	pieces := hayPieces(text, forms)
	if len(pieces) != 1 || utf8.RuneCountInString(pieces[0]) != len(re.Rune) || strings.HasSuffix(pieces[0], "i") || strings.ContainsRune(pieces[0], 0x307) {
		return ""
	}
	return pieces[0]
}

// hayIndexed leaves the groups worth asking: all that trigrams answer, else the one with the longest texts.
func hayIndexed(groups [][]hayChoice) [][]hayChoice {
	shortest := func(group []hayChoice) int {
		return slices.MinFunc(group, func(a, b hayChoice) int { return cmp.Compare(a.length, b.length) }).length
	}
	if slices.ContainsFunc(groups, func(group []hayChoice) bool { return shortest(group) > 2 }) {
		return slices.DeleteFunc(groups, func(group []hayChoice) bool { return shortest(group) <= 2 })
	}
	if len(groups) == 0 {
		return nil
	}
	return [][]hayChoice{slices.MaxFunc(groups, func(a, b []hayChoice) int { return cmp.Compare(shortest(a), shortest(b)) })}
}

// hayChoice is one text over hay: its LIKE pattern, its longest piece with the length in characters, and the trigrams of
// its pieces of three or more characters.
type hayChoice struct {
	like     string
	longest  string
	length   int
	trigrams []string
}

// hayPrefilter is the texts over hay that every match passes: groups that all hold, each of choices one of
// which holds. A text goes in lowered rune by rune; a rune whose case folding lowerUTF8 may not bring to one
// rune — σ and ς, İ — splits it, so a match with any of its forms passes. ſ, which lowerUTF8 does not bring to s, splits
// at every s only for a pattern with such forms (forms): else each s of a pattern would keep it from the index, for a
// spelling that no one writes. A group with a choice of no kept rune is left out.
func hayPrefilter(texts [][]string, forms bool) [][]hayChoice {
	var out [][]hayChoice
	for _, group := range texts {
		pieces := make([][]string, len(group))
		for i, text := range group {
			pieces[i] = hayPieces(text, forms)
		}
		var choices []hayChoice
		for _, p := range pieces {
			choice := hayChoice{like: hayLike(p), trigrams: trigrams(p)}
			for _, piece := range p {
				if n := utf8.RuneCountInString(piece); n > choice.length {
					choice.longest, choice.length = piece, n
				}
			}
			wider := func(other []string) bool { return piecesWithin(other, p) && !piecesWithin(p, other) }
			// a choice that holds only where another one does adds nothing
			if !slices.ContainsFunc(pieces, wider) && !slices.ContainsFunc(choices, func(c hayChoice) bool { return c.like == choice.like }) {
				choices = append(choices, choice)
			}
		}
		if !slices.ContainsFunc(pieces, func(p []string) bool { return len(p) == 0 }) {
			out = append(out, choices)
		}
	}
	return out
}

// piecesWithin tells whether a string that holds all of whole, in order, holds pieces so too.
func piecesWithin(pieces, whole []string) bool {
	for _, w := range whole {
		for len(pieces) > 0 {
			_, rest, ok := strings.Cut(w, pieces[0])
			if !ok {
				break
			}
			w, pieces = rest, pieces[1:]
		}
	}
	return len(pieces) == 0
}

// hayPieces is a text lowered as hay has it, split at the runes lowerUTF8 may not fold to one: the runs of
// the rest, in order.
func hayPieces(text string, forms bool) []string {
	var pieces []string
	var b strings.Builder
	for _, r := range text {
		lower, ok := foldsToOneLower(r, forms)
		if !ok {
			if b.Len() > 0 {
				pieces = append(pieces, b.String())
				b.Reset()
			}
			continue
		}
		b.WriteRune(lower)
	}
	if b.Len() > 0 {
		pieces = append(pieces, b.String())
	}
	return pieces
}

// hayLength compares texts by what the index and LIKE reject by: the longest piece, then the number of trigrams.
func hayLength(text string, forms bool) int {
	longest, pieces := 0, hayPieces(text, forms)
	for _, piece := range pieces {
		longest = max(longest, utf8.RuneCountInString(piece))
	}
	return longest<<16 + len(trigrams(pieces))
}

// hayLike is the LIKE pattern over hay of the pieces of one text.
func hayLike(pieces []string) string {
	escaped := make([]string, len(pieces))
	for i, p := range pieces {
		escaped[i] = likeEscape(p)
	}
	return "%" + strings.Join(escaped, "%") + "%"
}

// trigrams are the tokens the ngrams(3) tokenizer of the index on hay makes of the pieces: every three
// consecutive characters. A hay that holds the pieces holds all of them; a piece shorter than three gives none.
func trigrams(pieces []string) []string {
	var out []string
	for _, p := range pieces {
		r := []rune(p)
		for i := 0; i+3 <= len(r); i++ {
			if t := string(r[i : i+3]); !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

// foldsToOneLower is the lower case of every rune case folding matches r with, when it is one rune. The other forms of a
// letter (rawOtherForms) count only for a pattern that has one.
func foldsToOneLower(r rune, forms bool) (rune, bool) {
	lower, found := unicode.ToLower(r), false
	for f := unicode.SimpleFold(r); ; f = unicode.SimpleFold(f) {
		found = found || f == lower
		if unicode.ToLower(f) != lower && (forms || !strings.ContainsRune(rawOtherForms, f)) {
			return 0, false
		}
		if f == r {
			return lower, found
		}
	}
}

// likeEscape escapes the LIKE wildcards of a literal.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// rawMatchSQL decides whether --raw matches a line; the other conditions only spare it lines.
const rawMatchSQL = "match(raw, {raw:String})"

// rawCondition is --raw over the raw lines: match (RE2, the syntax and case folding of Go's regexp) after a
// case-insensitive search of the needles every match has.
func rawCondition(pattern string) (string, map[string]string, error) {
	parsed, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		return "", nil, fmt.Errorf("--raw: %w", err)
	}
	params := map[string]string{"raw": chString("(?i)" + pattern)}
	var conds []string
	plain, err := syntax.Parse(pattern, syntax.Perl) // without (?i) a rune keeps its form, and \x{…} becomes the rune
	if err != nil {
		return "", nil, fmt.Errorf("--raw: %w", err)
	}
	if !strings.ContainsAny(plain.String(), rawOtherForms) {
		for i, needles := range rawSearches(parsed) {
			name := fmt.Sprintf("rawlit%d", i)
			params[name] = chStrings(needles)
			conds = append(conds, fmt.Sprintf("multiSearchAnyCaseInsensitiveUTF8(raw, {%s:Array(String)})", name))
		}
	}
	conds = append(conds, rawMatchSQL)
	return strings.Join(conds, " AND "), params, nil
}
