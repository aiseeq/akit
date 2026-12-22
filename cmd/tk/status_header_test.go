package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/taskstate"
)

// The status tk writes is the one it reads back, and a section that quotes a status line stays as it is.
func TestSetStatusWritesTheHeaderLine(t *testing.T) {
	const quoted = "\n## Описание\nСтатус: готово\n"
	for body, want := range map[string]string{
		"# T\n\nСтатус: открыт\n" + quoted:  "# T\n\nСтатус: в работе\n" + quoted,
		"# T\n  Статус: открыт \n" + quoted: "# T\nСтатус: в работе\n" + quoted,
		"# T\n" + quoted: "# T\n\nСтатус: в работе\n" + quoted,
	} {
		got := setStatus(body, "в работе")
		if got != want {
			t.Errorf("setStatus(%q) = %q, want %q", body, got, want)
		}
		if st, err := taskstate.Status(got); err != nil || st != "в работе" {
			t.Errorf("read back %q, %v", st, err)
		}
	}
}
