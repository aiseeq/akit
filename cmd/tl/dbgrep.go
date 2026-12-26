package main

import (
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
// string — keeps the rows that hold the texts every match has (hayPrefilter): where every choice of a group has
// a piece of three or more characters, its trigrams in the ngram index of hay, which the server answers from the
// index alone; LIKE, which reads hay, only where the index answers no group.
func grepCondition(pattern string) (string, map[string]string, error) {
	parsed, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		return "", nil, fmt.Errorf("--grep: %w", err)
	}
	params := map[string]string{"grep": chString("(?-s)(?i)" + pattern)}
	groups := hayPrefilter(needles.Required(parsed, hayLength))
	unindexed := func(group []hayChoice) bool {
		return slices.ContainsFunc(group, func(c hayChoice) bool { return len(c.trigrams) == 0 })
	}
	indexed := slices.ContainsFunc(groups, func(group []hayChoice) bool { return !unindexed(group) })
	if indexed {
		groups = slices.DeleteFunc(groups, unindexed)
	}
	var conds []string
	for i, group := range groups {
		var choices []string
		for j, choice := range group {
			name := fmt.Sprintf("hay%d_%d", i, j)
			if indexed {
				params[name] = chStrings(choice.trigrams)
				choices = append(choices, fmt.Sprintf("hasAllTokens(hay, {%s:Array(String)})", name))
				continue
			}
			params[name] = chString(choice.like)
			choices = append(choices, fmt.Sprintf("hay LIKE {%s:String}", name))
		}
		conds = append(conds, "("+strings.Join(choices, " OR ")+")")
	}
	conds = append(conds, "match(concat(who, ' ', text), {grep:String})")
	return strings.Join(conds, " AND "), params, nil
}

// hayChoice is one text over hay: its LIKE pattern and the trigrams of its pieces of three or more characters.
type hayChoice struct {
	like     string
	trigrams []string
}

// hayPrefilter is the texts over hay that every match passes: groups that all hold, each of choices one of
// which holds. A text goes in lowered rune by rune; a rune whose case folding lowerUTF8 may not bring to one
// rune — ſ and s, the Kelvin sign and k, σ and ς, İ — splits it, so a match with any of its forms passes. A group
// with a choice of no kept rune is left out.
func hayPrefilter(texts [][]string) [][]hayChoice {
	var out [][]hayChoice
	for _, group := range texts {
		pieces := make([][]string, len(group))
		for i, text := range group {
			pieces[i] = hayPieces(text)
		}
		var choices []hayChoice
		for _, p := range pieces {
			choice := hayChoice{like: hayLike(p), trigrams: trigrams(p)}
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
func hayPieces(text string) []string {
	var pieces []string
	var b strings.Builder
	for _, r := range text {
		lower, ok := foldsToOneLower(r)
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
func hayLength(text string) int {
	longest, pieces := 0, hayPieces(text)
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

// foldsToOneLower is the lower case of every rune case folding matches r with, when it is one rune: a rune
// without case, or a pair of an upper and a lower case.
func foldsToOneLower(r rune) (rune, bool) {
	orbit := []rune{r}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		orbit = append(orbit, f)
	}
	lower := unicode.ToLower(r)
	switch len(orbit) {
	case 1:
		return r, lower == r
	case 2:
		return lower, unicode.ToLower(orbit[0]) == lower && unicode.ToLower(orbit[1]) == lower && slices.Contains(orbit, lower)
	}
	return 0, false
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
