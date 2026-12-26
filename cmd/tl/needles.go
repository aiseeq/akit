package main

import (
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/internal/needles"
)

const (
	rawMaxNeedles = 12  // a search of more needles costs as much as match, and over 255 the server refuses
	rawMaxRunes   = 128 // a longer needle rejects nothing more
	rawMinBytes   = 2   // a single byte is in almost every line
)

// rawOtherForms are the forms (?i) takes for s, k, в, д, о, с, т and ъ, and the case-insensitive search of the server
// does not: --raw and --grep find a word spelled with them only by a pattern that has them itself.
const rawOtherForms = "\u017f\u212a\u1c80\u1c81\u1c82\u1c83\u1c84\u1c85\u1c86"

// rawSearches are the needles every raw line that matches the regexp has: one of each group. The pattern is matched
// against the very string the needles are searched in, so a needle keeps the punctuation of the pattern: an escaped
// quote or a \uXXXX of the JSON is the same bytes for both.
func rawSearches(re *syntax.Regexp) [][]string {
	var searches [][]string
	for _, texts := range needles.Required(re, utf8.RuneCountInString) {
		if group := needlesOf(texts); len(group) > 0 {
			searches = append(searches, group)
		}
	}
	return searches
}

// needlesOf are the longest needles of a group of texts, none when one of the texts gives none or there are too many.
// The lines are JSON; next to broken UTF-8, which JSON has not, the search may miss a needle.
func needlesOf(texts []string) []string {
	var group []string
	for _, text := range texts {
		needle := longestRun(text)
		if len(needle) < rawMinBytes {
			return nil
		}
		group = append(group, needle)
	}
	slices.Sort(group)
	if group = slices.Compact(group); len(group) > rawMaxNeedles {
		return nil
	}
	return group
}

// longestRun is the longest part of a text whose case the search of the server is known to fold.
func longestRun(text string) string {
	var best []rune
	for _, run := range strings.FieldsFunc(text, func(r rune) bool { return !knownCase(r) }) {
		if runes := []rune(run); len(runes) > len(best) {
			best = runes[:min(len(runes), rawMaxRunes)]
		}
	}
	return string(best)
}

// knownCase reports ASCII, Cyrillic and runes without case.
func knownCase(r rune) bool {
	key := needles.Fold(r)
	return key <= unicode.MaxASCII || needles.Cyrillic(key) || unicode.SimpleFold(key) == key
}
