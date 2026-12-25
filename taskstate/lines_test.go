package taskstate

import (
	"slices"
	"strings"
	"testing"
)

func TestLinesTellCodeFromText(t *testing.T) {
	for name, test := range map[string]struct {
		body string
		code string // one mark for a line: x for code
	}{
		"no block":                                  {"# t\n\n## A\ntext\n", "....."},
		"backticks and tildes":                      {"```sh\n## A\n```\n## B\n~~~\n## C\n~~~", "xxx.xxx"},
		"other or shorter mark inside":              {"````\n```\n~~~\n## A\n````\n## B", "xxxxx."},
		"a mark with words does not end":            {"```\n```sh\n## A\n```\n## B", "xxxx."},
		"never closed":                              {"```\n## A\ntext", "..."},
		"code within a line":                        {"```x``` text\n## A\n```x```", "..."},
		"in a list":                                 {"- item\n    ```\n## A\n    ```\n## B", ".xxx."},
		"closed only by a note":                     {"```\n## Журнал\n- a note\n      ```\n      x", "....."},
		"the journal has no blocks":                 {"## Журнал\n```\n## A\n```\nx\n```", "...xxx"},
		"an indented block is not closed by a note": {"   ```\n## Журнал\n- a note\n      ```\n      x", "....."},
		"nor a block of a deep list":                {"      ```\n## Журнал\n- a note\n      ```\n      x", "....."},
		"a deeper fence is text":                    {"```\n    ```\n## A\n   ```\n## B", "xxxx."},
		"a deep fence without an end above a note":  {"      ```\n## Журнал\n- a note\n## B\n      ```\n## Q\n      ```", "....xxx"},
		"carriage returns":                          {"```\r\n## A\r\n```\r\n## B\r", "xxx."},
	} {
		var lines []string
		var code strings.Builder
		for line, isCode := range Lines(test.body) {
			lines = append(lines, line)
			code.WriteString(map[bool]string{true: "x", false: "."}[isCode])
		}
		if code.String() != test.code || !slices.Equal(lines, strings.Split(test.body, "\n")) {
			t.Errorf("%s: code %s, want %s; lines %q", name, code.String(), test.code, lines)
		}
	}
}

func TestQuotedTicketIsText(t *testing.T) {
	const quoted = "~~~\n## Журнал\n- 2026-01-01 10:00 переименован — a: x → 20260101-1000-MED-old.md\n~~~\n"
	body := "\n# title\n\n" + quoted + "Статус: ждёт\n\n## Work\n" + strings.ReplaceAll(quoted, "~~~", "```") + "# glint debt\n"
	if status, err := Status(body); err != nil || status != "ждёт" {
		t.Errorf("status %q, %v", status, err)
	}
	if _, rest := Header(body); !strings.HasPrefix(rest, "\n## Work\n") {
		t.Errorf("the header ends at %q", rest)
	}
	if names := historyFilenames(body); len(names) != 0 {
		t.Errorf("former names from a quote: %q", names)
	}
	if title, ok := Title(body); !ok || title != "title" || titleNamesGlintDebt(body) {
		t.Errorf("title %q, %v", title, ok)
	}
	if title, ok := Title("text\n# comment"); ok {
		t.Errorf("a later line is the title %q", title)
	}
}

func TestOpenBlock(t *testing.T) {
	for name, test := range map[string]struct {
		body           string
		fence, heading int
		open           bool
	}{
		"no block":                          {"## A\ntext", 0, 0, false},
		"closed":                            {"## A\n```\nx\n```\n## B\n```sh\ny\n```", 0, 0, false},
		"took in no heading":                {"## A\n```\nx\n```\n```sh\ny", 5, 0, true},
		"closed by the next block":          {"## A\n```sh\nx\n## B\n```\ny\n```", 2, 4, true},
		"words after the next fence":        {"## A\n```\nx\n## B\n```sh\ny\n```", 2, 4, true},
		"two blocks below":                  {"## A\n```\nx\n## B\n```\ny\n```\n```sh\nz\n```", 2, 4, true},
		"a chain through sections":          {"## A\n```\nx\n## B\n```\ny\n```\n## C\nz\n## D\n```\nv\n```", 2, 4, true},
		"after a quote":                     {"## A\n```\n## Q\n```\n```sh\nx\n## B\n```\ny\n```", 5, 7, true},
		"in the journal":                    {"## A\n```\n## Q\n```\n## Журнал\n```\nx", 2, 3, false},
		"an open block between two quotes":  {"## A\n~~~\n## Q\n~~~\n```sh\nx\n## B\n```\n## Q\n```\n```\ny\n```", 5, 7, true},
		"a quote":                           {"## A\n```\n# t\n## Q\nq\n```\ntext\n```\nx\n```\n## B\n```\ny\n```", 2, 4, false},
		"a quote with blocks":               {"## A\n~~~\n## Q\n```\nq\n```\n~~~\n````\n## Q\n```sh\nq\n```\n````", 2, 3, false},
		"a longer fence below a quote":      {"## A\n```\n## Q\n```\n````\n```sh\nq\n```\n````", 2, 3, false},
		"a quote with a block in its notes": {"## A\n```\n## Журнал\n- a note\n      ```sh\n      ```\n```\n## B", 2, 3, false},
		"a fence with words above a quote":  {"## A\n```\n```sh\nq\n```\n```\n## Q\n```", 6, 7, false},
		"an open block in another section":  {"## A\n```\n## Q\n```\n## B\n```\ny", 2, 3, true},
	} {
		if fence, heading, open := OpenBlock(test.body); fence != test.fence || heading != test.heading || open != test.open {
			t.Errorf("%s: block %d, heading %d, open %v, want %d, %d, %v", name, fence, heading, open, test.fence, test.heading, test.open)
		}
	}
}
