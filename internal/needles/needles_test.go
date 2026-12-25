package needles

import (
	"math/rand/v2"
	"reflect"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func required(t *testing.T, pattern string) [][]string {
	t.Helper()
	re, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		t.Fatalf("%q: %v", pattern, err)
	}
	return Required(re, utf8.RuneCountInString)
}

func TestRequired(t *testing.T) {
	for _, tt := range []struct {
		pattern string
		want    [][]string
	}{
		{`Kelvin`, [][]string{{"kelvin"}}},
		{`слов[оа]`, [][]string{{"слова", "слово"}}},
		{`300 ?тыс`, [][]string{{"300 тыс", "300тыс"}}},
		{`окн(о|а|у|ом|ах)`, [][]string{{"окн"}, {"а", "ах", "о", "ом", "у"}}}, // more texts than are joined
		{`foo.*bar`, [][]string{{"foo"}, {"bar"}}},
		{`(ab)+c`, [][]string{{"ab"}, {"abc"}}}, // the first repeat and the last one
		{`foo|`, nil},
		{`foo|\d+`, nil},
		{`[а-я]+`, nil},
		{`(foo)*`, nil},
		{``, nil},
		{"foo\uFFFD", nil},
	} {
		if got := required(t, tt.pattern); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q: %q, want %q", tt.pattern, got, tt.want)
		}
	}
}

// TestRequiredHoldsInEveryMatch: a text the regexp matches has a text of every group, whatever the forms of its letters.
func TestRequiredHoldsInEveryMatch(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	atoms := []string{"k", "ks", "ж", "ки", "σ", "б", "a", "[ab]", "[^k]", ".", `\d`, "^", "$", `\b`, " ", "ё"}
	forms := []string{"k", "K", "\u212a", "s", "S", "ſ", "ж", "Ж", "к", "К", "и", "И", "σ", "Σ", "ς", "б", "a", "A", "b", " ", "7", "ё", "Ё", "\n"}
	var pattern func(depth int) string
	pattern = func(depth int) string {
		if depth == 0 {
			return atoms[rng.IntN(len(atoms))]
		}
		a, b := pattern(depth-1), pattern(depth-1)
		switch rng.IntN(6) {
		case 0:
			return "(" + a + "|" + b + ")"
		case 1:
			return "(" + a + ")" + []string{"?", "*", "+", "{2}", "{0,2}", "{1,3}"}[rng.IntN(6)]
		case 2:
			return "(" + a + "|" + b + "|)"
		default:
			return a + b
		}
	}
	matched, filtered := 0, 0
	for range 20000 {
		p := pattern(3)
		re := regexp.MustCompile("(?i)" + p)
		groups := required(t, p)
		if len(groups) > 0 {
			filtered++
		}
		for range 10 {
			var b strings.Builder
			for range 1 + rng.IntN(12) {
				b.WriteString(forms[rng.IntN(len(forms))])
			}
			text := b.String()
			if !re.MatchString(text) {
				continue
			}
			matched++
			folded := strings.Map(Fold, text)
			for _, group := range groups {
				if !slices.ContainsFunc(group, func(needle string) bool { return strings.Contains(folded, needle) }) {
					t.Fatalf("%q matches %q without any of %q", p, text, group)
				}
			}
		}
	}
	if matched < 10000 || filtered < 5000 {
		t.Errorf("the test proves little: %d matches, %d patterns with texts", matched, filtered)
	}
}

func TestFoldIsOneRuneForEveryForm(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if form := unicode.SimpleFold(r); Fold(form) != Fold(r) {
			t.Fatalf("%U folds to %U, its form %U to %U", r, Fold(r), form, Fold(form))
		}
	}
	for r, want := range map[rune]rune{'K': 'k', '\u212a': 'k', 'ſ': 's', 'Ж': 'ж', 'Ё': 'ё', 'İ': 'İ', 'ß': 'ß'} {
		if got := Fold(r); got != want {
			t.Errorf("Fold(%c) = %c, want %c", r, got, want)
		}
	}
}
