package transcriptdb

import (
	"fmt"
	"strings"
	"testing"
)

func TestLinePairs(t *testing.T) {
	for _, test := range []struct {
		text  string
		want  string // "~" before a part of a token
		whole bool
	}{
		{"git push", "[it pu]", false},
		{"is it", "[is it]", true},
		{"не в", "[~не в]", true},
		{"в git", "[~в gi]", false},
		{"в git push", "[~в gi it pu]", false},
		{"a b c", "[~a b ~b c]", false},
		{"a, b", "[~a, b]", true},
		{"git", "[]", false},
		{" git ", "[]", false},
		{" git push", "[it pu]", false},
		{" is it", "[is it]", false},
		{"is it ", "[is it]", false},
		{"is    it", "[]", false}, // four characters between
		{"is   it", "[is   it]", true},
		{"is    it is", "[it is]", false},
		{"is it    is", "[is it]", false},
		{"12 it", "[00 it]", false},
		{"kill-guard x_y", "[rd xU]", false},
		{`"a": "b"`, "[SQ Sb]", false},
		{": it", "[]", false},
		{":a b", "[~a b]", false}, // the line may have ":a, a word SQa
		{",a b", "[~a b]", false},
		{":aa b", "[~aa b]", false},
		{",aa bb", "[aa bb]", false},
	} {
		pairs, whole := LinePairs(test.text)
		var got []string
		for _, pair := range pairs {
			if pair.Part {
				got = append(got, "~"+pair.Token)
			} else {
				got = append(got, pair.Token)
			}
		}
		if fmt.Sprint(got) != test.want || whole != test.whole {
			t.Errorf("%q: %v %t, want %s %t", test.text, got, whole, test.want, test.whole)
		}
	}
}

// Each token of a text is in every line with the text, and a text that is whole is in every line with its token.
func TestLinePairsOfLines(t *testing.T) {
	letters := []string{"a", "b", "7", " ", ",", ":", `"`, `":`, "я"}
	var grow func(text string, n int, fn func(string))
	grow = func(text string, n int, fn func(string)) {
		fn(text)
		if n > 0 {
			for _, letter := range letters {
				grow(text+letter, n-1, fn)
			}
		}
	}
	var lines []string
	grow("", 4, func(line string) { lines = append(lines, line) })
	tokens := make([]string, len(lines)) // of each line, with a mark around each
	for i, line := range lines {
		pairs, _ := LinePairs(line)
		for _, pair := range pairs {
			tokens[i] += "|" + pair.Token + "|"
		}
	}
	grow("", 3, func(text string) {
		pairs, whole := LinePairs(text)
		for i, line := range lines {
			holds := strings.Contains(line, text)
			for _, pair := range pairs {
				has := strings.Contains(tokens[i], "|"+pair.Token+"|")
				if pair.Part {
					has = strings.Contains(tokens[i], pair.Token)
				}
				if holds && !has {
					t.Fatalf("%q has %q, and no token %+v: %s", line, text, pair, tokens[i])
				}
				if whole && has && !holds {
					t.Fatalf("%q has the token %+v, and no %q", line, pair, text)
				}
			}
		}
	})
}

func TestLineGrams(t *testing.T) {
	for _, test := range []struct {
		text  string
		want  string
		whole bool
	}{
		{"не", "[не]", true},
		{"удал", "[уда дал]", false},
		{"раб", "[раб]", true},
		{"в git", "[]", false},
		{"в на-git", "[на]", false},
		{"model", "[]", false},
		{"— é🙂", "[é🙂]", false},
	} {
		if grams, whole := LineGrams(test.text); fmt.Sprint(grams) != test.want || whole != test.whole {
			t.Errorf("%q: %v %t, want %s %t", test.text, grams, whole, test.want, test.whole)
		}
	}
}
