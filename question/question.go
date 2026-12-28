// Package question finds the questions an agent asked in a message.
package question

import (
	"strings"
	"unicode"

	"github.com/aiseeq/akit/v2/mdfence"
)

// InLastParagraph gives the questions of the last paragraph, where a message that waits for an answer asks it.
func InLastParagraph(text string) []string {
	paragraphs := plainParagraphs(text)
	if len(paragraphs) == 0 {
		return nil
	}
	return sentences(paragraphs[len(paragraphs)-1])
}

// In gives the questions of the whole message in their order, each one once.
func In(text string) []string {
	var found []string
	seen := map[string]bool{}
	for _, paragraph := range plainParagraphs(text) {
		for _, q := range sentences(paragraph) {
			if !seen[q] {
				seen[q] = true
				found = append(found, q)
			}
		}
	}
	return found
}

// plainParagraphs skips fenced code, including blank lines inside a fence. A trailing fence leaves
// the prose paragraph before it as the last paragraph. Code by its indent alone stays: it can be prose
// indented too far, and a question lost costs more than a row too many.
func plainParagraphs(text string) []string {
	var paragraphs []string
	var current []string
	finish := func() {
		if value := strings.TrimSpace(strings.Join(current, "\n")); value != "" {
			paragraphs = append(paragraphs, value)
		}
		current = nil
	}
	for _, line := range mdfence.Lines(text) {
		if line.Kind == mdfence.FenceLine || line.Block > 0 {
			continue
		}
		if strings.TrimSpace(line.Raw) == "" {
			finish()
			continue
		}
		current = append(current, line.Raw)
	}
	finish()
	return paragraphs
}

// sentences masks URLs, inline code and quoted text before extracting sentences with a question mark.
func sentences(paragraph string) []string {
	runes := []rune(paragraph)
	visible := maskQuestionContexts(runes)
	return extractQuestionSentences(runes, visible)
}

func maskQuestionContexts(runes []rune) []rune {
	visible := append([]rune(nil), runes...)
	var quote rune
	quoteDepth := 0
	inCode := false
	for i := 0; i < len(runes); {
		if quote == 0 && !inCode && startsURL(runes, i) {
			i = maskURL(runes, visible, i)
			continue
		}
		if inCode {
			inCode = maskCodeRune(runes, visible, i)
			i++
			continue
		}
		if quote != 0 {
			quote = maskQuotedRune(runes, visible, i, quote, &quoteDepth)
			i++
			continue
		}
		quote, inCode = openQuestionContext(runes, visible, i)
		if isNestedQuote(quote) {
			quoteDepth = 1
		}
		i++
	}
	return visible
}

func maskURL(runes, visible []rune, at int) int {
	for at < len(runes) && !isSpace(runes[at]) && !strings.ContainsRune(")]>}", runes[at]) && !trailingURLQuestion(runes, at) {
		visible[at] = ' '
		at++
	}
	return at
}

func maskCodeRune(runes, visible []rune, at int) bool {
	visible[at] = ' '
	return runes[at] != '`'
}

func maskQuotedRune(runes, visible []rune, at int, quote rune, depth *int) rune {
	visible[at] = ' '
	if isNestedQuote(quote) && runes[at] == quote {
		*depth++
		return quote
	}
	if runes[at] == quoteEnd(quote) {
		if isNestedQuote(quote) && *depth > 1 {
			*depth--
			return quote
		}
		*depth = 0
		return 0
	}
	return quote
}

func openQuestionContext(runes, visible []rune, at int) (rune, bool) {
	r := runes[at]
	if r == '`' && hasClosingInSentence(runes, at+1, '`', '`') {
		visible[at] = ' '
		return 0, true
	}
	if r == '"' && at > 0 && unicode.IsDigit(runes[at-1]) {
		return 0, false
	}
	if strings.ContainsRune("«“\"", r) && hasClosingInSentence(runes, at+1, quoteEnd(r), r) {
		visible[at] = ' '
		return r, false
	}
	return 0, false
}

func quoteEnd(open rune) rune {
	switch open {
	case '«':
		return '»'
	case '“':
		return '”'
	default:
		return open
	}
}

func hasClosingInSentence(text []rune, from int, closing, opener rune) bool {
	depth := 1
	for i := from; i < len(text); i++ {
		if isNestedQuote(opener) {
			if text[i] == opener {
				depth++
			}
			if text[i] == closing {
				depth--
				if depth == 0 {
					return true
				}
			}
			continue
		}
		if text[i] == closing {
			return true
		}
		if text[i] == '\n' {
			return false
		}
		if (text[i] == '.' || text[i] == '!') && isSpaceAfter(text, i) {
			if opener == '"' && hasClosingAfterQuotedQuestion(text, i+1, closing) {
				return true
			}
			return false
		}
	}
	return false
}

func hasClosingAfterQuotedQuestion(text []rune, from int, closing rune) bool {
	for i := from; i < len(text); i++ {
		if text[i] == '\n' {
			return false
		}
		if text[i] == closing {
			return i > 0 && text[i-1] == '?'
		}
	}
	return false
}

func isNestedQuote(quote rune) bool {
	return quote == '«' || quote == '“'
}

func isSpaceAfter(text []rune, at int) bool {
	return at+1 == len(text) || isSpace(text[at+1])
}

func extractQuestionSentences(runes, visible []rune) []string {
	var out []string
	seen := map[string]bool{}
	for i, r := range visible {
		if r != '?' {
			continue
		}
		if i > 0 && visible[i-1] == '?' {
			continue
		}
		start := i
		for start > 0 && !sentenceBoundary(visible, start-1) {
			start--
		}
		end := i + 1
		for end < len(runes) && visible[end] == '?' {
			end++
		}
		text := strings.TrimSpace(string(runes[start:end]))
		text = strings.TrimLeft(text, "-*• ")
		if text != "" && !seen[text] {
			seen[text] = true
			out = append(out, text)
		}
	}
	return out
}

func startsURL(text []rune, at int) bool {
	for _, prefix := range []string{"https://", "http://", "www."} {
		p := []rune(prefix)
		if at+len(p) > len(text) {
			continue
		}
		match := true
		for i := range p {
			ch := text[at+i]
			if ch >= 'A' && ch <= 'Z' {
				ch += 'a' - 'A'
			}
			if ch != p[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func trailingURLQuestion(text []rune, at int) bool {
	if text[at] != '?' {
		return false
	}
	return at+1 == len(text) || isSpace(text[at+1]) || strings.ContainsRune(")]>}", text[at+1])
}

func isSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }

func sentenceBoundary(text []rune, at int) bool {
	r := text[at]
	if r == '.' {
		next := at + 1
		for next < len(text) && text[next] == '*' {
			next++
		}
		return next < len(text) && isSpace(text[next])
	}
	return strings.ContainsRune("!?\n", r)
}
