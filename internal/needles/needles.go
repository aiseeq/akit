// Package needles finds the texts every match of a regexp has, so that a search rejects by them the lines the regexp
// cannot match before it runs.
package needles

import (
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxTexts = 4 // texts a part of a pattern may match before it is cut in two

// Required are the texts every match of the regexp has, whatever the case: one of each group. The runes are those of
// Fold. Of the texts that would do, the longest are taken, by the length the search has a use for.
func Required(re *syntax.Regexp, length func(string) int) [][]string {
	return partOf(re.Simplify(), length).groups()
}

// patternPart is what is known of the matches of a part of a pattern: either texts, every text it matches with anchors
// and \b taken for nothing, or, when texts is nil, need: a match holds one text of every group.
type patternPart struct {
	texts []string
	need  [][]string
}

// groups are the conditions of a part. Texts give one group, or none when an empty text is among them.
func (p patternPart) groups() [][]string {
	if p.texts == nil {
		return p.need
	}
	if slices.Contains(p.texts, "") {
		return nil
	}
	// a text that holds another one of the group adds nothing to it
	return [][]string{slices.DeleteFunc(slices.Clone(p.texts), func(text string) bool {
		return slices.ContainsFunc(p.texts, func(other string) bool { return other != text && strings.Contains(text, other) })
	})}
}

// partOf reads a simplified regexp, one without counted repeats.
func partOf(re *syntax.Regexp, length func(string) int) patternPart {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return patternPart{texts: []string{""}}
	case syntax.OpLiteral:
		return patternPart{texts: literalTexts(re.Rune)}
	case syntax.OpCharClass:
		return patternPart{texts: classTexts(re.Rune)}
	case syntax.OpCapture:
		return partOf(re.Sub[0], length)
	case syntax.OpQuest:
		if sub := partOf(re.Sub[0], length); sub.texts != nil {
			return patternPart{texts: addTexts([]string{""}, sub.texts)}
		}
	case syntax.OpPlus:
		return concatPart([]*syntax.Regexp{re}, length)
	case syntax.OpConcat:
		return concatPart(re.Sub, length)
	case syntax.OpAlternate:
		return alternatePart(re.Sub, length)
	}
	return patternPart{}
}

func literalTexts(runes []rune) []string {
	var b strings.Builder
	for _, r := range runes {
		if !oneFormRune(r) {
			return nil
		}
		b.WriteRune(Fold(r))
	}
	return []string{b.String()}
}

// classTexts are the runes of a small class, nil for a large one: a needle for each would cost more than it rejects.
func classTexts(ranges []rune) []string {
	var texts []string
	for i := 0; i+1 < len(ranges); i += 2 {
		for r := ranges[i]; r <= ranges[i+1]; r++ {
			if !oneFormRune(r) {
				return nil
			}
			if texts = addTexts(texts, []string{string(Fold(r))}); len(texts) > maxTexts {
				return nil
			}
		}
	}
	return texts
}

// oneFormRune reports a rune that Go and the server write in the same bytes: not half of a surrogate pair, nor the
// rune that stands for broken bytes.
func oneFormRune(r rune) bool { return utf8.ValidRune(r) && r != utf8.RuneError }

// concatPart joins the texts of neighbours. A part without texts, or too many texts, cuts the match in two: what is
// joined so far becomes a condition of its own.
func concatPart(subs []*syntax.Regexp, length func(string) int) patternPart {
	var need [][]string
	texts, whole := []string{""}, true
	cut := func(next []string) {
		need = append(need, patternPart{texts: texts}.groups()...)
		texts, whole = next, false
	}
	for _, re := range subs {
		repeated := re.Op == syntax.OpPlus
		if repeated {
			re = re.Sub[0]
		}
		sub := partOf(re, length)
		if sub.texts == nil {
			cut([]string{""})
			need = append(need, sub.need...)
			continue
		}
		if len(texts)*len(sub.texts) > maxTexts {
			cut([]string{""})
		}
		texts = joinTexts(texts, sub.texts)
		if repeated {
			cut(sub.texts) // the first repeat follows what precedes x+, the last one precedes what follows it
		}
	}
	if whole {
		return patternPart{texts: texts}
	}
	cut(nil)
	return patternPart{need: need}
}

// alternatePart is the texts of all the branches or, where a branch has none, one group of the best of every branch.
// A branch without conditions leaves the whole without them.
func alternatePart(subs []*syntax.Regexp, length func(string) int) patternPart {
	parts := make([]patternPart, len(subs))
	var texts, group []string
	whole := true
	for i, re := range subs {
		parts[i] = partOf(re, length)
		whole = whole && parts[i].texts != nil
		texts = addTexts(texts, parts[i].texts)
	}
	if whole && len(texts) <= maxTexts {
		return patternPart{texts: texts}
	}
	shortest := func(texts []string) int {
		return length(slices.MinFunc(texts, func(a, b string) int { return length(a) - length(b) }))
	}
	for _, part := range parts {
		groups := part.groups()
		if len(groups) == 0 {
			return patternPart{}
		}
		group = addTexts(group, slices.MaxFunc(groups, func(a, b []string) int { return shortest(a) - shortest(b) }))
	}
	return patternPart{need: [][]string{group}}
}

// addTexts are the texts of both lists, each once.
func addTexts(texts, more []string) []string {
	all := slices.Concat(texts, more)
	slices.Sort(all)
	return slices.Compact(all)
}

func joinTexts(heads, tails []string) []string {
	var texts []string
	for _, head := range heads {
		for _, tail := range tails {
			texts = append(texts, head+tail)
		}
	}
	return addTexts(texts, nil)
}

// Fold is one rune for all the runes (?i) takes for r: the smallest of them, an ASCII or Cyrillic letter in lower
// case.
func Fold(r rune) rune {
	first := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		first = min(first, f)
	}
	if first <= unicode.MaxASCII || Cyrillic(first) {
		return unicode.ToLower(first)
	}
	return first
}

// Cyrillic reports a letter whose case Unicode has folded in one way since its first versions.
func Cyrillic(r rune) bool { return 'Ѐ' <= r && r <= 'џ' }
