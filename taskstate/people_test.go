package taskstate

import (
	"strings"
	"testing"
)

func TestForPeople(t *testing.T) {
	body := "# Example\n\nStatus: open\n\n## Work\nBody\n\n## Журнал\n- 2026-01-01 12:00 note — river-master: internal\n continuation\n- 2026-01-01 12:01 note — worker: internal\n- 2026-01-01 12:02 note — guest: public\n continuation\n- 2026-01-01 12:03 closed — guest\n"
	got := ForPeople(body, "river-master")
	for _, s := range []string{"# Example", "## Work", "## Журнал", "guest: public", " continuation"} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q: %q", s, got)
		}
	}
	for _, s := range []string{"Status:", "internal", "closed"} {
		if strings.Contains(got, s) {
			t.Errorf("unexpected %q: %q", s, got)
		}
	}
}

// A journal carried over from another ticket is read as one, a second journal counts, and a heading that a note quotes
// opens nothing.
func TestForPeopleJournals(t *testing.T) {
	const note = "- 2026-01-01 12:00 note — "
	body := "# Example\n\n## Журнал of old\n" + note + "river-master: hidden\n" + note + "guest: zero\n\n## Журналы\ntext\n\n## Журнал\n" + note + "guest: one\n\n## Quoted\n" + note + "river-master: hidden\n\n## Журнал\n" + note + "guest: two\n"
	want := "# Example\n## Журнал of old\n" + note + "guest: zero\n\n## Журналы\ntext\n\n## Журнал\n" + note + "guest: one\n\n## Журнал\n" + note + "guest: two\n"
	if got := ForPeople(body, "River-Master"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
