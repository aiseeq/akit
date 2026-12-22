package glintconf

import "testing"

func TestTicketsDir(t *testing.T) {
	for data, want := range map[string]string{
		"":                       "",
		"other: 1\n":             "",
		"tickets_dir:\n":         "",
		"tickets_dir: ~/tasks\n": "~/tasks",
		"other: [1]\ntickets_dir: \"/a b\" # c\n": "/a b",
		"nested:\n  tickets_dir: /x\n":            "",
	} {
		if got, err := TicketsDir([]byte(data)); err != nil || got != want {
			t.Errorf("TicketsDir(%q) = %q, %v; want %q", data, got, err, want)
		}
	}
	for _, data := range []string{"tickets_dir: [1]\n", "tickets_dir: \"/a\n", "text"} {
		if got, err := TicketsDir([]byte(data)); err == nil || got != "" {
			t.Errorf("TicketsDir(%q) = %q, %v; want an error", data, got, err)
		}
	}
}
