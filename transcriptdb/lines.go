package transcriptdb

import "strings"

// LineWordsSQL is the text the index of event_lines takes the words of: the line in lower case with the signs that
// are part of a word written as capital letters, which it has none of else. So a JSON field with its value is one word,
// "name":"Agent" is SnameSQSagentS, and so are kill-guard, tool_use and v2.18. Words are the runs of ASCII letters,
// digits and any other characters past ASCII (the tokenizer splitByNonAlpha).
const LineWordsSQL = `translate(replaceAll(lowerUTF8(raw), '":', 'SQ'), '"-_.', 'SHUD')`

var lineWords = strings.NewReplacer(`":`, "SQ", `"`, "S", "-", "H", "_", "U", ".", "D")

// LineWords are the words of a lower-case text as the index has them. A line that holds the text holds each of them as
// a part of one of its words; whole says that the converse is true too: the text is one word.
func LineWords(text string) (words []string, whole bool) {
	signs := lineWords.Replace(text)
	words = strings.FieldsFunc(signs, func(r rune) bool {
		return r < 0x80 && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	})
	return words, len(words) == 1 && words[0] == signs
}
