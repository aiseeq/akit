package edit

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A refusal shows the lines of the file where the text went apart, so the file need not be read again.
func TestRefusalShowsTheClosestText(t *testing.T) {
	const load = "package a\n\nfunc load(path string) error {\n\tdata, err := os.ReadFile(path)\n\tif err != nil {\n\t\treturn err\n\t}\n\n\treturn parse(data)\n}\n"
	long := strings.Repeat("я", 260)
	numbered := func(from, to int, format string) string {
		var b strings.Builder
		for i := from; i <= to; i++ {
			fmt.Fprintf(&b, format+"\n", i)
		}
		return b.String()
	}
	for name, c := range map[string]struct {
		file, old string
		want      string // the end of the refusal; empty: no text is shown
	}{
		"one line of three changed": {load, "func load(path string) error {\n\tdata, err := os.ReadFile(name)\n\tif err != nil {",
			"; closest text, f:3-5, differs from line 4:\n    4\t\tdata, err := os.ReadFile(path)\n    5\t\tif err != nil {"},
		"the first line changed": {load, "func load(name string) error {\n\tdata, err := os.ReadFile(path)",
			"; closest text, f:3-4:\n    3\tfunc load(path string) error {\n    4\t\tdata, err := os.ReadFile(path)"},
		"another indent": {load, "  data, err := os.ReadFile(path)\n  if err != nil {",
			"; closest text, f:4-5:\n    4\t\tdata, err := os.ReadFile(path)\n    5\t\tif err != nil {"},
		"a line the file has not": {load, "\tdata, err := os.ReadFile(path)\n\tlog.Print(path)\n\tif err != nil {",
			"; closest text, f:4-5, differs from line 5:\n    5\t\tif err != nil {"},
		"a line OLD has not": {load, "func load(path string) error {\n\tif err != nil {\n\t\treturn err",
			"; closest text, f:3-6, differs from line 4:\n    4\t\tdata, err := os.ReadFile(path)\n    5\t\tif err != nil {\n    6\t\t\treturn err"},
		"a blank line inside": {load, "\t\treturn err\n\t}\n\n\treturn parse(date)",
			"; closest text, f:6-9, differs from line 9:\n    9\t\treturn parse(data)"},
		"literal line breaks":        {load, `func load(path string) error {\n\tdata, err := os.ReadFile(name)`, "; closest text, f:3-4, differs from line 4:\n    4\t\tdata, err := os.ReadFile(path)"},
		"CRLF":                       {"первая строка\r\nвторая строка\r\n", "первая строка\nвторая строчка", "; closest text, f:1-2, differs from line 2:\n    2\tвторая строка"},
		"a long line":                {"начало " + long + "\n", "начала " + long, "; closest text, f:1:\n    1\tначало " + strings.Repeat("я", maxQuote-7) + "… (+67)"},
		"a long line, its end":       {long + " конец\n", long + " начало", "; closest text, f:1:\n    1\t(+66) …" + strings.Repeat("я", 194) + " конец"},
		"a long OLD":                 {numbered(1, 15, "строка номер %d"), "строка номер один\n" + numbered(2, 15, "строка номер %d"), "    12\tстрока номер 12\n    … (+3 lines)"},
		"two such places":            {"alpha one\nbeta\n\nalpha one\nbeta\n", "alpha two\nbeta", ""},
		"two such places in a row":   {"unique anchor line\nunique anchor line\n", "unique anchor line\ncompletely unrelated text", ""},
		"the nearer of two":          {"alpha one\nalpha one\nbeta two\n", "alpha one\nbeta three\nbeta two", "; closest text, f:1-3, differs from line 2:\n    2\talpha one\n    3\tbeta two"},
		"the end of the file":        {"first\nalpha words\n", "alpha words\nmissing extra", "; closest text, f:2, is the same, and the file ends there"},
		"a blank line at the end":    {"alpha words\nmore\n", "alpha words\n\n", "; closest text, f:1-2, differs from line 2:\n    2\tmore"},
		"a blank line at the start":  {"more\nalpha words\n", "\n\nalpha words\n", "; closest text, f:1-2:\n    1\tmore\n    2\talpha words"},
		"line breaks of two kinds":   {"alpha words\r\nbeta words\nmore\n", "alpha words\nbeta words\n", "; closest text, f:1-2, differs in line breaks only"},
		"CRLF, the end of the file":  {"alpha words\r\n", "alpha words\nmissing extra", "; closest text, f:1, is the same, and the file ends there"},
		"spaces alone, a like line":  {"prefix alpha beta suffix\nalpha beto\n", "alpha  beta", "; closest text, f:1:\n    1\tprefix alpha beta suffix"},
		"spaces alone, two places":   {"alpha beta\nalpha beta\n", "alpha  beta", ""},
		"bytes out of UTF-8":         {"prefix \xff something\n", "prefix X something", `; closest text, f:1:` + "\n    1\t" + `"prefix \xff something"`},
		"no line break at the end":   {"alpha words", "alpha wards", "; closest text, f:1:\n    1\talpha words"},
		"an empty file":              {"", "alpha words", ""},
		"blank OLD":                  {"alpha words\n", " \n ", ""},
		"nothing alike":              {load, "type config struct {\n\tname string", ""},
		"less than half of the text": {load, "\tif err != nil {\n\t\tlog.Fatal(message)\n\t\tos.Exit(exitCode)\n\t\tpanic(unreachable)", ""},
		"short lines alone":          {"{\n}\n", "{\n\n}", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(writeFiles(t, map[string]string{"f": c.file}))
			m := build(t, one("f", c.old, "x")).Mismatches()
			if len(m) != 1 || !strings.HasPrefix(m[0], "OLD: expected 1, found 0 in f; ") {
				t.Fatalf("%q", m)
			}
			if shown := strings.Contains(m[0], "closest"); shown != (c.want != "") || !strings.HasSuffix(m[0], c.want) {
				t.Errorf("%s\nwant the end %s", m[0], c.want)
			}
		})
	}
}

// The order of the lines does not decide between places that are equally alike.
func TestClosestTextOfTwoFilesAlike(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"f": "aaaaaaaaax\nbbbbbbx\nccccccccxx\n", "g": "aaaaaaaaxx\nbbbbbbx\ncccccccccx\n"}))
	e := one("f", "aaaaaaaaaa\nbbbbbbb\ncccccccccc", "x")
	e.Files = []string{"f", "g"}
	if m := build(t, e).Mismatches(); len(m) != 1 || strings.Contains(m[0], "closest") {
		t.Errorf("%q, want no text", m)
	}
}

func TestRefusalOfTextAnEarlierEditChanged(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"f": "one\ntwo words\n"}))
	m := build(t, one("f", "two", "2"), one("f", "two words", "x")).Mismatches()
	if want := "; the file has it at f:2, an earlier edit of this call changed that place"; len(m) != 1 || !strings.HasSuffix(m[0], want) {
		t.Errorf("%q, want the end %q", m, want)
	}
	// The line is found where an earlier edit has written it, and the disk has it in another place.
	t.Chdir(writeFiles(t, map[string]string{"f": "abc def\nother\n"}))
	for _, edits := range [][]Edit{
		{one("f", "abc def", "removed"), one("f", "other", "abc def"), one("f", "abc  def", "x")},
		{one("f", "other", "abc def"), one("f", "abc  def", "x")},
	} {
		if m := build(t, edits...).Mismatches(); len(m) != 1 || !strings.Contains(m[0], "ignoring") || strings.Contains(m[0], "closest") {
			t.Errorf("%q, want no text of the file", m)
		}
	}
	// Found without regard to spaces in the text of the earlier edit only: the disk has nothing to show.
	t.Chdir(writeFiles(t, map[string]string{"f": "original line\n"}))
	m = build(t, one("f", "original line", "abc def"), one("f", "abc  def", "x")).Mismatches()
	if len(m) != 1 || strings.Contains(m[0], "closest") {
		t.Errorf("%q, want no text of the file", m)
	}
}

// Alike lines all over a large file do not make the refusal wait: it goes without the text then.
func TestClosestTextOfALargeFileIsQuick(t *testing.T) {
	var alike, apart, old strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&alike, "value %05d of the long table with many alike lines in it\n", i)
		fmt.Fprintf(&apart, "%x\n", i*i*7919)
	}
	for i := range 40 {
		fmt.Fprintf(&old, "value %05d of the long table with many alike rows in it\n", i)
	}
	t.Chdir(writeFiles(t, map[string]string{
		"alike": alike.String(), "apart": apart.String(), "repeated": strings.Repeat("alpha line\n", 20000),
		"unlike": strings.Repeat("zzzz\n", 20000), "half alike": strings.Repeat("abc12345\n", 100000),
	}))
	for name, old := range map[string]string{
		"alike": old.String(), "apart": old.String(), "repeated": strings.Repeat("alpha line\n", 39) + "zebra text",
		"unlike": strings.Repeat("yyyy\n", 1999) + "extra", "half alike": strings.Repeat("abc23456\n", 399) + "extra",
	} {
		plan := build(t, one(name, old, "x"))
		start := time.Now()
		plan.Mismatches()
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s: %v", name, took)
		} else {
			t.Logf("%s: %v", name, took)
		}
	}
}
