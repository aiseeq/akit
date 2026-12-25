package main

import (
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/internal/needles"
)

func TestFoldTextSpecialCaseFolds(t *testing.T) {
	for _, input := range []string{"ASCII ascii", "КИРИЛЛИЦА кириллица", "ёЁ", "İiI", "Σσς", "KK", "ſecret"} {
		var want strings.Builder
		for _, r := range input {
			want.WriteRune(needles.Fold(r))
		}
		if got := foldText(input); got != want.String() {
			t.Errorf("foldText(%q) = %q, want %q", input, got, want.String())
		}
	}
}

func TestFoldRuneFastMatchesBMP(t *testing.T) {
	for r := rune(0); r <= 0xFFFF; r++ {
		if got, want := foldRuneFast(r), needles.Fold(r); got != want {
			t.Fatalf("foldRuneFast(%U) = %U, want %U", r, got, want)
		}
	}
}

func TestFoldTextEquivalentAllRunes(t *testing.T) {
	for r := rune(0); r <= 0x10FFFF+1; r++ {
		input := string(r)
		var want strings.Builder
		for _, folded := range input {
			want.WriteRune(needles.Fold(folded))
		}
		if got := foldText(input); got != want.String() {
			t.Fatalf("rune %U: foldText = %q, want %q", r, got, want.String())
		}
	}
	for b := range 256 {
		for c := range 256 {
			input := string([]byte{byte(b), byte(c), 'a'})
			var want strings.Builder
			for _, folded := range input {
				want.WriteRune(needles.Fold(folded))
			}
			if got := foldText(input); got != want.String() {
				t.Fatalf("bytes %02x %02x: foldText = %q, want %q", b, c, got, want.String())
			}
		}
	}
}

func TestAppendFoldMatchesFoldText(t *testing.T) {
	var buf []byte
	for r := rune(0); r <= 0x10FFFF+1; r++ {
		input := string(r)
		buf = appendFold(buf[:0], []byte(input))
		if string(buf) != foldText(input) {
			t.Fatalf("rune %U: appendFold = %q, foldText = %q", r, buf, foldText(input))
		}
	}
	for _, input := range []string{"", "ASCII", "ΣΊΣΥΦΟΣ", "Ёж"} {
		if got := appendFold(nil, []byte(input)); string(got) != foldText(input) {
			t.Errorf("appendFold(%q) = %q, foldText = %q", input, got, foldText(input))
		}
	}
	for b := range 256 {
		for c := range 256 {
			input := []byte{byte(b), byte(c), 'a', 0xd0}
			buf = appendFold(buf[:0], input)
			if string(buf) != foldText(string(input)) {
				t.Fatalf("bytes % x: appendFold = %q, foldText = %q", input, buf, foldText(string(input)))
			}
		}
	}
}

func TestMatchingLinesMatchesRegexp(t *testing.T) {
	for _, tc := range []struct{ pattern, text string }{
		{`kelvin`, "before\nKELVIN\nKelvin\nafter"},
		{`ſecret`, "SECRET\nſecret\n"},
		{`σίσυφος`, "ΣΊΣΥΦΟΣ"},
		{`^start`, "no\nSTART here\n"},
		{`a\s+b`, "a\nb\nA B"},
		{`foo|bar`, "none\nBAR"},
		{`foo|^`, "unrelated"},
		{`x{0,2}y`, "Y"},
		{`[а-я]+`, "first\nЖУРНАЛ\nlast\n"},
	} {
		q, err := newQuery([]string{tc.pattern})
		if err != nil {
			t.Fatal(err)
		}
		var want []queryLine
		for i, line := range strings.Split(tc.text, "\n") {
			if i == strings.Count(tc.text, "\n") && line == "" && strings.HasSuffix(tc.text, "\n") {
				break
			}
			if q.any.MatchString(line) {
				want = append(want, queryLine{number: i + 1, text: line})
			}
		}
		if got := matchingLines(q, []byte(tc.text)); !reflect.DeepEqual(got, want) {
			t.Errorf("%q in %q: got %#v, want %#v", tc.pattern, tc.text, got, want)
		}
	}
}

func TestMatchingLinesWithoutRequiredLiteral(t *testing.T) {
	q, err := newQuery([]string{`[а-я]+`})
	if err != nil {
		t.Fatal(err)
	}
	if len(q.required) != 0 {
		t.Fatalf("required literals = %#v", q.required)
	}
	got := matchingLines(q, []byte("first\nЖУРНАЛ\nlast\n"))
	if !reflect.DeepEqual(got, []queryLine{{number: 2, text: "ЖУРНАЛ"}}) {
		t.Fatalf("matches = %#v", got)
	}
}

// The anchor scanner skips only lines the filter rejects: on random text with case variants, multi-byte and
// invalid sequences, reply and line matching agree with the regexp applied to every line.
func TestLineScannerMatchesRegexpRandomized(t *testing.T) {
	alphabet := []string{
		"ж", "Ж", "у", "У", "р", "Р", "к", "К", "a", "A", "k", "K", "K", "s", "S", "ſ", "σ", "Σ", "ς",
		"ё", "Ё", " ", "\n", "\n", "—", "\xd0", "\xb6", "\xff", "\xe2\x84", "x", "ки",
	}
	words := []string{"жур", "к", "ks", "Kk", "ſs", "σς", "ёж", "ки", "a k", "—к", "xx", "ж\n", "zzz", "kи"}
	rng := rand.New(rand.NewSource(0x5ca4))
	randomText := func() string {
		var b strings.Builder
		for range rng.Intn(60) {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		return b.String()
	}
	for range 3000 {
		var query []string
		for range 1 + rng.Intn(3) {
			query = append(query, words[rng.Intn(len(words))])
		}
		if rng.Intn(5) == 0 {
			query = append(query, "к[иa]")
		}
		q, err := newQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		text := randomText()
		var wantLines []queryLine
		for i, line := range strings.Split(text, "\n") {
			if i == strings.Count(text, "\n") && line == "" && text != "" {
				break // no line after the final newline
			}
			if q.any.MatchString(line) {
				wantLines = append(wantLines, queryLine{number: i + 1, text: line})
			}
		}
		if got := matchingLines(q, []byte(text)); !reflect.DeepEqual(got, wantLines) {
			t.Fatalf("query %q, text %q: lines %+v, want %+v", query, text, got, wantLines)
		}
		reply := "### 2026-01-01T00:00:00Z x · claude 0123abcd\n" + text
		hits := replyBlocks(reply, q)
		if (len(hits) > 0) != (len(wantLines) > 0) {
			t.Fatalf("query %q, text %q: reply hits %+v, want lines %+v", query, text, hits, wantLines)
		}
		if len(hits) > 0 {
			wantWords := 0
			for _, word := range q.words {
				for _, line := range wantLines {
					if word.MatchString(line.text) {
						wantWords++
						break
					}
				}
			}
			if len(hits[0].matched) != wantWords {
				t.Fatalf("query %q, text %q: reply words %d, want %d", query, text, len(hits[0].matched), wantWords)
			}
		}
	}
}

func TestDecodeRuneMatchesUTF8(t *testing.T) {
	check := func(p []byte) {
		r, n := decodeRune(p)
		wr, wn := utf8.DecodeRune(p)
		if r != wr || n != wn {
			t.Fatalf("decodeRune(%x) = %U %d, want %U %d", p, r, n, wr, wn)
		}
		r, n = decodeLastRune(p)
		wr, wn = utf8.DecodeLastRune(p)
		if r != wr || n != wn {
			t.Fatalf("decodeLastRune(%x) = %U %d, want %U %d", p, r, n, wr, wn)
		}
	}
	check(nil)
	for a := range 256 {
		check([]byte{byte(a)})
		for b := range 256 {
			check([]byte{byte(a), byte(b)})
			check([]byte{0xe2, byte(a), byte(b)})
			check([]byte{byte(a), byte(b), 0x80})
		}
	}
}

// A word of the query is filtered by the texts --grep of tl is: a class, an optional character and a join of
// alternatives give texts too, and the texts of the query are those of its words, not of their common beginning.
func TestQueryRequiresTheTextsOfItsWords(t *testing.T) {
	for _, tc := range []struct {
		words []string
		want  [][]string
	}{
		{[]string{`слов[оа]`}, [][]string{{"слова", "слово"}}},
		{[]string{`300 ?тыс`, `ABC`}, [][]string{{"300 тыс", "300тыс", "abc"}}},
		{[]string{"проверка", "прогон", "проект", "программа", "правка"}, [][]string{{"правка", "проверка", "прогон", "программа", "проект"}}},
		{[]string{`task.*id`}, [][]string{{"task"}}},
		{[]string{`x`, ``}, nil},
		{[]string{`x`, `\d+`}, nil},
	} {
		q, err := newQuery(tc.words)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(q.required, tc.want) {
			t.Errorf("%q: %q, want %q", tc.words, q.required, tc.want)
		}
		if _, scan := q.scanner(); scan != (tc.want != nil) {
			t.Errorf("%q: scanner %v", tc.words, scan)
		}
	}
}

func TestMayMatchNeedsEveryGroup(t *testing.T) {
	required := [][]string{{"ab", "cd"}, {"ef"}}
	for text, want := range map[string]bool{"cd ef": true, "ab cd": false, "ef": false, "": false} {
		if got := mayMatch(required, func(needle string) bool { return strings.Contains(text, needle) }); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	if !mayMatch(nil, func(string) bool { return false }) {
		t.Error("no required texts reject a line")
	}
}
