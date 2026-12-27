package mdfence

import (
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	for line, want := range map[string]Fence{
		"```":                  {Mark: "```"},
		"~~~~":                 {Mark: "~~~~"},
		"   ```` sh -x \r":     {Mark: "````", Indent: "   ", Info: "sh -x"},
		"\t ~~~go":             {Mark: "~~~", Indent: "\t ", Info: "go"},
		"~~~ a `b` ~~~":        {Mark: "~~~", Info: "a `b` ~~~"},
		"```~~~":               {Mark: "```", Info: "~~~"},
		"":                     {},
		"``":                   {},
		"~~ ~":                 {},
		"text ```":             {},
		"```echo x``` is code": {},
		"``` a ` b":            {},
		"- ```":                {},
	} {
		if got, ok := Parse(line); got != want || ok != (want.Mark != "") {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", line, got, ok, want)
		}
	}
}

func TestCloses(t *testing.T) {
	for _, test := range []struct {
		open, line string
		want       bool
	}{
		{"```sh", "```", true},
		{"```", "`````", true},
		{"~~~", "  ~~~ \r", true},
		{"````", "```", false},
		{"```", "~~~", false},
		{"~~~", "```", false},
		{"```", "```sh", false},
		{"```", "text", false},
		{"text", "```", false},
	} {
		open, _ := Parse(test.open)
		fence, _ := Parse(test.line)
		if got := fence.Closes(open); got != test.want {
			t.Errorf("%q closes %q: %v, want %v", test.line, test.open, got, test.want)
		}
	}
}

func TestLines(t *testing.T) {
	for name, test := range map[string]struct {
		text  string
		kinds string // one mark for a line: f for a fence, x for code in a block, i for code by its indent
	}{
		"no block":                                   {"a\n\nb\n", "...."},
		"empty text":                                 {"", "."},
		"three backticks inside four":                {"````md\n```sh\nx\n```\n````\ntext", "fxxxf."},
		"tildes":                                     {"~~~\n```\n\n~~~\ntext", "fxxf."},
		"tildes inside backticks":                    {"```\n~~~\n```\ntext", "fxf."},
		"backticks inside a line":                    {"```x``` text\nuse ``` here\n```x```", "..."},
		"never closed":                               {"text\n```\nx\n\n", ".fxxx"},
		"two blocks":                                 {"```\nx\n```\n~~~\ny\n~~~", "fxffxf"},
		"up to three spaces":                         {" ```\nx\n   ```\n  ~~~\n ~~~\ntext", "fxfff."},
		"four spaces do not open":                    {"    ```\ntext", "i."},
		"nor does a tab":                             {"\t```\ntext", "i."},
		"four spaces do not close":                   {"```\n    ```\n\t```\n```\ntext", "fxxf."},
		"in a list item":                             {"- a\n  ```\n  x\n  ```\n- b", ".fxf."},
		"right after a marker":                       {"1. ```sh\n   x\n   ```\ntext", "fxf."},
		"in a nested item":                           {"- a\n  - b\n\n    ```\n    x\n    ```\n    text\n- c", "...fxf.."},
		"in a deeply nested item":                    {"1. a\n   - b\n     - c\n       ~~~\n       x\n       ~~~\ntext", "...fxf."},
		"under the outer of two markers":             {"1. - a\n\n    ```\n    x\n    ```", "..fxf"},
		"four spaces deeper than the item":           {"- a\n\n      ```\n  text", "..i."},
		"after the list the indent counts anew":      {"- a\n\ntext\n\n    ```\ntext", "....i."},
		"four spaces deeper than the item inside":    {"- ```\n      ```\n  ```\ntext", "fxf."},
		"tabs after markers":                         {"-\ta\n\n\t```\n\tx\n\t```\n- \t~~~\n    ~~~", "..fxfff"},
		"code after a marker":                        {"-     ```\n- text", "i."},
		"a rule begins no list":                      {"- - -\n    x", ".i"},
		"nor does one in an item":                    {"1. - - -\n\n       ```", "..i"},
		"a quote is prose":                           {"> ```\n> x\ntext", "..."},
		"a paragraph goes on at a lesser indent":     {"1. a, and the\nb.\n\n    c", "...."},
		"in a nested item too":                       {"- a\n  - b\nc\n\n      d", "....."},
		"four spaces do not interrupt a paragraph":   {"a\n    b\n\n    c", "...i"},
		"nor one in a quote":                         {"- > a\n      b\n\n      c", "...i"},
		"a new item ends the paragraph":              {"- a\n  b\n- c\n\n      d", "....i"},
		"a heading ends the item":                    {"- a\n# b\n\n    c", "...i"},
		"so does a rule":                             {"- a\n***\n\n    c", "...i"},
		"and a fence":                                {"- a\n```\n```\n\n    c", ".ff.i"},
		"a heading leaves no paragraph":              {"- # a\nb\n\n    c", "...i"},
		"nor does one with a line under it":          {"a\n---\n    b", "..i"},
		"a line under a paragraph in an item":        {"- a\n  --\n      b", "..i"},
		"a line under it at a lesser indent is text": {"- a\n==\n\n    b", "...."},
		"a no-break space is text":                   {"\u00a0```\na\n```\nb", "..fx"},
		"a no-break space after a marker":            {"-\u00a0a\n\n    b", "..i"},
		"a marker with the text under it":            {"-\n  a\n\n    b", "...."},
		"a marker with nothing under it":             {"-\n\n    b", "..i"},
		"code under a bare marker":                   {"-\n      a", ".i"},
		"one dash under a paragraph is such a line":  {"a\n-\n    b", "..i"},
		"nor does an empty item":                     {"a\n*\n    b", "..."},
		"nor does a number other than one":           {"a\n1985. ```x\nb\n10) ```\nc", "....."},
		"but one does":                               {"a\n1. ```x\n   b\n   ```", ".fxf"},
		"with zeros before it too":                   {"a\n01) ```x\n    b\n    ```", ".fxf"},
		"and any number in a list":                   {"1. a\n2. ```x\n   b\n   ```", ".fxf"},
		"a marker before a rule":                     {"- ---\n      a", ".i"},
		"the item around a bare marker stays":        {"- -\n\n    x", "..."},
		"code after a bare marker leaves the item":   {"- a\n  -\nb\n\n    c", "....i"},
		"a heading of no words":                      {"#\n    a", ".i"},
		"a hash and a word are no heading":           {"#a\n    b", ".."},
		"nor are seven of them":                      {"####### a\n    b", ".."},
		"another line under a paragraph":             {"a\n===\n    b", "..i"},
		"a rule of underscores":                      {"___\n    a", ".i"},
		"two marks are no rule":                      {"* *a*\n\n      b", "..i"},
		"a plus is a marker":                         {"+ a\n\n      b", "..i"},
		"ten digits are none":                        {"1234567890. ```\nb", ".."},
		"nine are":                                   {"123456789. ```\n           b\n           ```", "fxf"},
		"four spaces after a marker":                 {"-    a\n\n        b\n\n         c", "....i"},
		"a bare number does not interrupt":           {"a\n1.\n    ```\nb", "...."},
		"nor does another number inside an item":     {"a\n- 2. b\n\n     c", "...."},
		"a paragraph in a quote in a quote":          {">> a\n    b", ".."},
		"and in a list in a quote":                   {"> - a\n    b", ".."},
		"a quote with nothing in it":                 {"> -\n    b", ".i"},
		"a bare marker is left once":                 {"-\n\n\n    a", "...i"},
		"text under a bare marker is of its item":    {"-\n      a\n\n    a", ".i.."},
		"code out of an item ends it":                {"1234567. a\n\n    b\n\n          c", "..i.i"},
		"a quote does not go on under a marker":      {"> a\n-\n    a", "..."},
		"nor when it goes on without the sign":       {"> a\na\n-\n    a", "...."},
		"code in an item ends the paragraph":         {"a\n-     a\n      a", ".ii"},
		"two markers after a paragraph":              {"a\n- 2. a\n\n      a", "...."},
		"an item of a bare marker begins after it":   {"-\n a\n\n    a", "...i"},
		"a plus is a marker with its indent":         {"+ a\n\n    a", "..."},
		"carriage returns":                           {"```\r\nx\r\n```\r\ntext\r\n\r\n    x\r", "fxf..i"},
	} {
		var kinds strings.Builder
		var raw []string
		last := 0
		var w Walker
		for number, line := range Lines(test.text) {
			if got := w.Next(line.Raw); got != line {
				t.Errorf("%s: Walker gives %+v for line %d, want %+v", name, got, number, line)
			}
			raw = append(raw, line.Raw)
			if number != len(raw) {
				t.Errorf("%s: line %d has number %d", name, len(raw), number)
			}
			mark := map[Kind]string{TextLine: ".", CodeLine: "x", FenceLine: "f"}[line.Kind]
			if line.Kind == CodeLine && line.Block == 0 {
				mark = "i"
			}
			kinds.WriteString(mark)
			last = line.Block
		}
		if kinds.String() != test.kinds || strings.Join(raw, "\n") != test.text {
			t.Errorf("%s: lines %s, want %s; raw %q", name, kinds.String(), test.kinds, raw)
		}
		if open := name == "never closed" || name == "a no-break space is text"; last > 0 != open {
			t.Errorf("%s: block %d at the end", name, last)
		}
	}
}

func TestLinesGiveTheBlockAndTheTextWithoutMarkers(t *testing.T) {
	want := []Line{
		{Raw: "1. - a ", Text: "a"},
		{Raw: "   - ```sh", Text: "```sh", Kind: FenceLine, Block: 2},
		{Raw: "     - x", Text: "x", Kind: CodeLine, Block: 2},
		{Raw: "     ```", Text: "```", Kind: FenceLine},
		{Raw: "a", Text: "a"},
		{Raw: "2. - b", Text: "b"},
		{Raw: "# b", Text: "# b"},
		{Raw: "~~~", Text: "~~~", Kind: FenceLine, Block: 8},
		{Raw: "", Kind: CodeLine, Block: 8},
	}
	var raw []string
	for _, line := range want {
		raw = append(raw, line.Raw)
	}
	for number, got := range Lines(strings.Join(raw, "\n")) {
		if got != want[number-1] {
			t.Errorf("line %d: %+v, want %+v", number, got, want[number-1])
		}
		if number == len(want)-1 {
			break // a caller may stop early
		}
	}
	for number, got := range Lines(strings.Join(raw, "\n")) {
		if got != want[number-1] {
			t.Errorf("line %d of the second walk: %+v, want %+v", number, got, want[number-1])
		}
	}
}

// The time is that of the length of a line, whatever its markers: the text of a caller may be of anyone.
func TestLongLinesOfMarkers(t *testing.T) {
	const n = 20_000
	for _, line := range []string{
		strings.Repeat("- ", n) + "x", strings.Repeat("* ", n) + "* x", strings.Repeat("- ", n), strings.Repeat(">", n), strings.Repeat("> ", n) + "x",
		"> " + strings.Repeat("- ", n) + "x", strings.Repeat("> - ", n/2) + strings.Repeat("-", n), strings.Repeat("1. ", n) + "x", strings.Repeat("- x ", n),
	} {
		start := time.Now()
		var w Walker
		for _, before := range []string{"", "a", "```"} {
			w.Next(before)
			w.Next(line)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%.20s… of %d bytes took %s", line, len(line), took)
		}
	}
}
