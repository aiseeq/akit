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
		"no block":                       {"# t\n\n## A\ntext\n", "....."},
		"backticks and tildes":           {"```sh\n## A\n```\n## B\n~~~\n## C\n~~~", "xxx.xxx"},
		"other or shorter mark inside":   {"````\n```\n~~~\n## A\n````\n## B", "xxxxx."},
		"a mark with words does not end": {"```\n```sh\n## A\n```\n## B", "xxxx."},
		"never closed":                   {"```\n## A\ntext", "..."},
		"code within a line":             {"```x``` text\n## A\n```x```", "..."},
		"in a list":                      {"- item\n    ```\n## A\n    ```\n## B", ".xxx."},
		"closed only by a note":          {"```\n## Журнал\n- a note\n      ```\n      x", "....."},
		"the journal has no blocks":      {"## Журнал\n```\n## A\n```\nx\n```", "...xxx"},
		"carriage returns":               {"```\r\n## A\r\n```\r\n## B\r", "xxx."},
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
