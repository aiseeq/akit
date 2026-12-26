package transcriptdb

import (
	"strings"
	"unicode/utf8"
)

// LineWordsSQL is the text the index tok of event_lines takes the words of: the line in lower case with the signs that
// are part of a word written as capital letters, which it has none of else. So a JSON field with its value is one word,
// "name":"Agent" is SnameSQSagentS, and so are kill-guard, tool_use and v2.18. Words are the runs of ASCII letters,
// digits and any other characters past ASCII (the tokenizer splitByNonAlpha).
const LineWordsSQL = `translate(replaceAll(lowerUTF8(raw), '":', 'SQ'), '"-_.', 'SHUD')`

// LinePairsSQL is the array of the tokens of the index pair of event_lines: of each two neighbour words of a line, those
// of LineWordsSQL, with one to three characters between them, the last two characters of the first word, what is
// between, and the first two of the second. Every digit is a 0. "git push" is "it pu": so a search of words finds the
// token without a look through the dictionary, and few other neighbours have the same one. extractAll gives no
// matches that overlap, so each word is first written twice, with the byte 01, which JSON escapes, in between.
const LinePairsSQL = `extractAll(replaceRegexpAll(translate(replaceAll(lowerUTF8(raw), '":', 'SQ'), '"-_.0123456789', 'SHUD0000000000'), ` +
	`'(` + wordRune + `+)', '\\1\x01\\1'), '\x01` + wordRune + `*?(` + wordRune + `{1,2}` + gapRune + `{1,3}` + wordRune + `{1,2})')`

// LinePairsBuilt is the comment of the table event_lines when the index pair holds all of its rows.
const LinePairsBuilt = "the index pair holds every row"

// wordRune and gapRune are the characters of a word and those between words, but 00 and 01, in the RE2 of an SQL string.
const (
	wordRune = `[^\\x00-\\x2F\\x3A-\\x40\\x5B-\\x60\\x7B-\\x7F]`
	gapRune  = `[\\x02-\\x2F\\x3A-\\x40\\x5B-\\x60\\x7B-\\x7F]`
)

const (
	pairRunes = 2 // characters of each word in a token of the index pair
	gapRunes  = 3 // characters between the words, at most
)

var lineWords = strings.NewReplacer(`":`, "SQ", `"`, "S", "-", "H", "_", "U", ".", "D")

func inWord(r rune) bool {
	return r >= utf8.RuneSelf || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z'
}

// LineWords are the words of a lower-case text as the index has them. A line that holds the text holds each of them as
// a part of one of its words; whole says that the converse is true too: the text is one word.
func LineWords(text string) (words []string, whole bool) {
	signs := lineWords.Replace(text)
	words = strings.FieldsFunc(signs, func(r rune) bool { return !inWord(r) })
	return words, len(words) == 1 && words[0] == signs
}

// LinePair is what the index pair has of a line with a text.
type LinePair struct {
	Token string
	Part  bool // a token has Token as a part: a word at an end of the text may go on in the line
}

// LinePairs are the tokens of the index pair, or parts of them, that a line with the lower-case text has. whole says
// that the converse is true too: a line with the token has the text.
func LinePairs(text string) (pairs []LinePair, whole bool) {
	signs := []rune(lineWords.Replace(text))
	for i, r := range signs {
		if r >= '0' && r <= '9' {
			signs[i] = '0'
		}
	}
	end := func(from int, word bool) int { // of the run of characters of words, or of those between
		for from < len(signs) && inWord(signs[from]) == word {
			from++
		}
		return from
	}
	start := end(0, false)
	for start < len(signs) {
		stop := end(start, true)
		next := end(stop, false)
		if next == len(signs) {
			break
		}
		last := end(next, true)
		if next-stop <= gapRunes {
			left, right := max(start, stop-pairRunes), min(last, next+pairRunes)
			// a leading colon may be part of a word in the line, the Q of ":
			begins := start == 0 || start == 1 && signs[0] == ':'
			pairs = append(pairs, LinePair{Token: string(signs[left:right]),
				Part: begins && stop-start < pairRunes || last == len(signs) && last-next < pairRunes})
			whole = len(pairs) == 1 && start == 0 && left == 0 && right == len(signs) && !strings.ContainsRune(string(signs), '0')
		} else {
			whole = false
		}
		start = next
	}
	return pairs, whole
}
