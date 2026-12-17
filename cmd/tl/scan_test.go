package main

import (
	"regexp"
	"regexp/syntax"
	"testing"
	"unicode/utf8"
)

func TestRequiredLiterals(t *testing.T) {
	tests := []struct {
		pattern string
		want    [][]string
	}{
		{`hello`, [][]string{{"hello"}}},
		{`a|b|c`, [][]string{{"a", "b", "c"}}},
		{`[ab]`, [][]string{{"a", "b"}}},
		{`[a-z]`, nil},
		{`graft (commit|gate)`, [][]string{{"graft"}, {"commit", "gate"}}},
		{`.|\w+|x{2}`, nil},
		{`foo.*bar`, [][]string{{"foo"}, {"bar"}}},
		{`a"b`, [][]string{{"a"}, {"b"}}},
	}
	for _, tt := range tests {
		re, err := syntax.Parse(tt.pattern, syntax.Perl)
		if err != nil {
			t.Fatalf("%q: %v", tt.pattern, err)
		}
		got := requiredLiterals(re)
		if !equalNeedles(got, tt.want) {
			t.Errorf("%q: got %#v, want %#v", tt.pattern, got, tt.want)
		}
	}
}

func equalNeedles(a, b [][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i]) != len(b[i]) {
			return false
		}
		for j := range a[i] {
			if a[i][j] != b[i][j] {
				return false
			}
		}
	}
	return true
}

func FuzzHasFolded(f *testing.F) {
	for _, pair := range [][2]string{{"wfor", "WFor"}, {"ss", "ſS"}, {"k", "K"}, {"ab", "xAbY"}, {"я", "Я"}} {
		f.Add(pair[0], pair[1])
	}
	f.Fuzz(func(t *testing.T, pattern, raw string) {
		if len(pattern) > 128 || len(raw) > 4096 || !utf8.ValidString(pattern) {
			t.Skip()
		}
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(pattern))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := hasFolded([]byte(raw), pattern), re.MatchString(raw); got != want {
			t.Fatalf("pattern %q raw %q: got %t, want %t", pattern, raw, got, want)
		}
	})
}
