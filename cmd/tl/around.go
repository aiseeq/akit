package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// aroundTexts cuts the texts of the shown events to what stands around the matches of --grep. The listing query
// brings no texts: only the shown ones are read, whole, one at a time, so a search over long events keeps little.
func (d *dbPath) aroundTexts(hits []sortedHit) error {
	re, err := regexp.Compile("(?i)" + d.opts.grep)
	if err != nil {
		return fmt.Errorf("--grep: %w", err)
	}
	return d.eachText(hits, shownIndexes(len(hits), d.opts.max), false, func(at int, text string, _ int) {
		cut := textAround(hits[at].ev.Who, text, re, d.opts.around, d.opts.width)
		hits[at].cut = &cut
	})
}

// shownIndexes are the indexes of the last limit of n sorted events, of all of them when limit is 0.
func shownIndexes(n, limit int) []int {
	first := 0
	if limit > 0 {
		first = max(0, n-limit)
	}
	shown := make([]int, 0, n-first)
	for i := first; i < n; i++ {
		shown = append(shown, i)
	}
	return shown
}

// hiddenLabel is a marker of secretmask, drawn with or without length and tag.
var hiddenLabel = regexp.MustCompile(`\[скрыто(:[^\]\n]*)?\]`)

// textAround is n characters of text on each side of every match of re, on one line, "…(+N)…" for N characters left
// out between two pieces. The text is masked whole before the search, so a secret at the edge of a piece is hidden;
// a match inside secrets only counts as all the hidden values of the text. With no match in the text (one in who, a
// neighbour of -C) it is the start of the text, width characters.
func textAround(who, text string, re *regexp.Regexp, n, width int) string {
	masked, _ := hide(text)
	labels := hiddenLabel.FindAllStringIndex(masked, -1)
	found := slices.DeleteFunc(textMatches(who, masked, re), func(m []int) bool { // a word of a label is not in the text
		return slices.ContainsFunc(labels, func(l []int) bool { return l[0] <= m[0] && m[1] <= l[1] })
	})
	if len(found) == 0 && len(textMatches(who, text, re)) > 0 {
		found = labels
	}
	if len(found) == 0 {
		return maskedShort(text, width)
	}
	var b strings.Builder
	end := 0 // of the part of masked already passed
	for i := 0; i < len(found); {
		from, last := found[i][0], found[i][1]
		for i++; i < len(found) && utf8.RuneCountInString(masked[last:found[i][0]])-n <= n; i++ {
			last = found[i][1]
		}
		from = max(end, runesBack(masked, from, n))
		to := len(masked)
		if ahead, ok := runeEnd(masked[last:], n); ok {
			to = last + ahead
		}
		for _, l := range labels { // a cut label would tell nothing
			if l[0] < from && from < l[1] {
				from = l[0]
			}
			if l[0] < to && to < l[1] {
				to = l[1]
			}
		}
		if left := utf8.RuneCountInString(masked[end:from]); left > 0 {
			if end > 0 {
				b.WriteString("…")
			}
			fmt.Fprintf(&b, "(+%d)…", left)
		}
		piece, _ := flatten(masked[from:to], -1)
		b.WriteString(piece)
		end = to
	}
	if left := utf8.RuneCountInString(masked[end:]); left > 0 {
		fmt.Fprintf(&b, "…(+%d)", left)
	}
	return b.String()
}

// textMatches are the matches of re in who + ' ' + text, what --grep searches, as byte offsets in text; those that
// end before the text are left out.
func textMatches(who, text string, re *regexp.Regexp) [][]int {
	start := len(who) + 1
	var found [][]int
	for _, m := range re.FindAllStringIndex(who+" "+text, -1) {
		if m[1] > start {
			found = append(found, []int{max(m[0]-start, 0), m[1] - start})
		}
	}
	return found
}

// runesBack is the byte offset n runes before at in s, 0 when there are fewer.
func runesBack(s string, at, n int) int {
	for ; n > 0 && at > 0; n-- {
		_, size := utf8.DecodeLastRuneInString(s[:at])
		at -= size
	}
	return at
}
