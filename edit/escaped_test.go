package edit

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEscapedOldIsNamedInTheRefusal(t *testing.T) {
	const code = "package a\n\nfunc f() {\n\tprint(\"a\\n\")\n\treturn\n}\n\nfunc g() {\n\treturn\n}\n"
	for name, tc := range map[string]struct {
		old  string
		want []string
		not  string
	}{
		"line breaks and tabs": {`func f() {\n\tprint(`, []string{`literal \n and \t`, "real line breaks and tabs in their place there is 1 match at", "a.go:3;", "heredoc"}, "first line"},
		"one of them stays":    {`print("a\n")\n\treturn`, []string{"1 match at", "a.go:4;"}, ""},
		"tab alone":            {`\tprint(`, []string{`literal \t,`, "real tabs in their place", "a.go:4;"}, ""},
		"in a block":           {"func f() {\n\\tprint(", []string{`literal \t,`, "a.go:3;"}, ""},
		"doubled backslash":    {`print("a\\n")`, []string{`literal \n`, "one backslash less there is 1 match", "a.go:4;"}, ""},
		"quotes escaped too":   {`{\n\tprint(\"a\n\")`, []string{"1 match at", "a.go:3;"}, ""},
		"several places":       {`{\n\treturn\n}`, []string{"1 match at", "a.go:8;"}, ""},
		"many matches":         {`\n\treturn\n}`, []string{"2 matches at", "a.go:4,8;"}, ""},
		"nowhere":              {`func h() {\n\treturn`, []string{"not found either", "is not there with real ones either"}, "match at"},
		"code as it is":        {"\tprint(\"a\\n\")\n\tnothing()", []string{"found at"}, "literal"},
		"no escapes":           {"func h() {", []string{"not found either"}, "literal"},
		"not UTF-8":            {"\xff\\n", []string{`literal \n`, "not looked for with real ones"}, "match at"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(writeFiles(t, map[string]string{"a.go": code}), "a.go")
			plan, err := Build([]Edit{{Files: []string{path}, Old: tc.old, New: "x", Want: 1, Origin: "OLD"}})
			if err != nil {
				t.Fatal(err)
			}
			m := plan.Mismatches()
			if len(m) != 1 || !strings.HasPrefix(m[0], "OLD: expected 1, found 0 in ") {
				t.Fatalf("mismatches: %q", m)
			}
			for _, want := range tc.want {
				if !strings.Contains(m[0], want) {
					t.Errorf("no %q in %q", want, m[0])
				}
			}
			if tc.not != "" && strings.Contains(m[0], tc.not) {
				t.Errorf("%q in %q", tc.not, m[0])
			}
			if got := readFile(t, path); got != code {
				t.Errorf("the file changed: %q", got)
			}
		})
	}
}

// Backslashes before n read in every way: the last one may belong to the line break and the others stand for themselves.
func TestEscapedOldWithSeveralBackslashes(t *testing.T) {
	for _, tc := range []struct{ old, file, want string }{
		{`run a \\n  b`, "run a \\\n  b\n", "real line breaks in their place there is 1 match at"},
		{`run a \\\n  b`, "run a \\\n  b\n", "real line breaks in their place there is 1 match at"},
		{`run a \\n  b`, "run a\n  b\n", "is not there with real ones either"},
		{`a \\\\n b`, `a \\n b`, "one backslash less there is 1 match at"},
		{`a\nb\`, "a\nb\\", "real line breaks in their place there is 1 match at"},
		{`a\n\\d+`, "a\n\\d+", "real line breaks in their place there is 1 match at"},
	} {
		path := filepath.Join(writeFiles(t, map[string]string{"a.sh": tc.file}), "a.sh")
		plan, err := Build([]Edit{{Files: []string{path}, Old: tc.old, New: "x", Want: 1, Origin: "OLD"}})
		if err != nil {
			t.Fatal(err)
		}
		if m := plan.Mismatches(); len(m) != 1 || !strings.Contains(m[0], tc.want) {
			t.Errorf("OLD %q in %q: no %q in %q", tc.old, tc.file, tc.want, m)
		}
	}
}

func TestLiteralEscapesFoundAsTypedAreReplaced(t *testing.T) {
	path := filepath.Join(writeFiles(t, map[string]string{"a.go": "a\\nb\na\nb\n"}), "a.go")
	plan, err := Build([]Edit{{Files: []string{path}, Old: `a\nb`, New: "x", Want: 1, Origin: "OLD"}})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() {
		t.Fatalf("plan should match: %q", plan.Mismatches())
	}
	if _, err := plan.Write(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "x\na\nb\n" {
		t.Errorf("got %q", got)
	}
}
