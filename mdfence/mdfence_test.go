package mdfence

import (
	"strings"
	"testing"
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
		"no block":                                {"a\n\nb\n", "...."},
		"empty text":                              {"", "."},
		"three backticks inside four":             {"````md\n```sh\nx\n```\n````\ntext", "fxxxf."},
		"tildes":                                  {"~~~\n```\n\n~~~\ntext", "fxxf."},
		"tildes inside backticks":                 {"```\n~~~\n```\ntext", "fxf."},
		"backticks inside a line":                 {"```x``` text\nuse ``` here\n```x```", "..."},
		"never closed":                            {"text\n```\nx\n\n", ".fxxx"},
		"two blocks":                              {"```\nx\n```\n~~~\ny\n~~~", "fxffxf"},
		"up to three spaces":                      {" ```\nx\n   ```\n  ~~~\n ~~~\ntext", "fxfff."},
		"four spaces do not open":                 {"    ```\ntext", "i."},
		"nor does a tab":                          {"\t```\ntext", "i."},
		"four spaces do not close":                {"```\n    ```\n\t```\n```\ntext", "fxxf."},
		"in a list item":                          {"- a\n  ```\n  x\n  ```\n- b", ".fxf."},
		"right after a marker":                    {"1. ```sh\n   x\n   ```\ntext", "fxf."},
		"in a nested item":                        {"- a\n  - b\n\n    ```\n    x\n    ```\n    text\n- c", "...fxf.."},
		"in a deeply nested item":                 {"1. a\n   - b\n     - c\n       ~~~\n       x\n       ~~~\ntext", "...fxf."},
		"under the outer of two markers":          {"1. - a\n\n    ```\n    x\n    ```", "..fxf"},
		"four spaces deeper than the item":        {"- a\n\n      ```\n  text", "..i."},
		"after the list the indent counts anew":   {"- a\n\ntext\n\n    ```\ntext", "....i."},
		"four spaces deeper than the item inside": {"- ```\n      ```\n  ```\ntext", "fxf."},
		"tabs after markers":                      {"-\ta\n\n\t```\n\tx\n\t```\n- \t~~~\n    ~~~", "..fxfff"},
		"code after a marker":                     {"-     ```\n- text", "i."},
		"a rule begins no list":                   {"- - -\n    x", ".i"},
		"nor does one in an item":                 {"1. - - -\n\n       ```", "..i"},
		"a quote is prose":                        {"> ```\n> x\ntext", "..."},
		"carriage returns":                        {"```\r\nx\r\n```\r\ntext\r", "fxf."},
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
		if open := name == "never closed"; last > 0 != open {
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
		{Raw: "# b", Text: "# b"},
		{Raw: "~~~", Text: "~~~", Kind: FenceLine, Block: 6},
		{Raw: "", Kind: CodeLine, Block: 6},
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
