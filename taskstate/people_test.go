package taskstate

import (
	"os/exec"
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

func TestForPeopleWrapperCompatibility(t *testing.T) {
	body := "# Sample\n\nStatus: open\n## Work\nText\n## Журнал\n- 2026-01-01 12:00 note — worker: hidden\n- 2026-01-01 12:01 note — guest: shown\n continued\n- 2026-01-01 12:02 done — guest\n"
	awk := `BEGIN{print "---body---"} /^## Журнал/{exit} /^## /{on=1} on`
	extra := `/^## /{on = /^## Журнал/; take = 0; next} !on {next} /^- /{take=0; if (match($0, /^- [0-9-]+ [0-9:]+ note — [^ :]+/)) {who=substr($0,RSTART,RLENGTH); sub(/^.* — /,"",who); take=who !~ /^(aguard|graft|worker|tk)$/ && who != master}} take`
	run := func(script, input string) string {
		t.Helper()
		cmd := exec.Command("awk", "-v", "master=river-master", script)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	filtered := ForPeople(body, "river-master")
	for _, script := range []string{awk, extra} {
		if a, b := run(script, body), run(script, filtered); a != b {
			t.Errorf("wrapper output differs: %q != %q", a, b)
		}
	}
}
