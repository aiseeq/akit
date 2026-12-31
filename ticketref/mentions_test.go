package ticketref_test

import (
	"fmt"
	"testing"

	"github.com/aiseeq/akit/v2/ticketref"
)

func TestMentions(t *testing.T) {
	for _, tc := range []struct {
		text, name string
		want       bool
	}{
		{"fix-time", "fix-time", true},
		{"(fix-time)", "fix-time", true},
		{"cache-fix-time", "fix-time", false},
		{"cache-fix-time (fix-time)", "fix-time", true},
		{"fix-time-2", "fix-time", false},
		{"fix-time_old, fix-time.", "fix-time", true},
		{"fix-time_old", "fix-time", false},
		{"old_fix-time", "fix-time", false},
		{"old.md.md", "md.md", true},
		{"amd.md.md", "md.md", true},
		{"afix-time", "fix-time", false},
		{"яfix-time", "fix-time", false},
		{"fix-timeя", "fix-time", false},
		{"fix-time²", "fix-time", false},
		{"см. «fix-time»", "fix-time", true},
		{"docs/tasks/20260301-1000-MED-DO-fix-time.md", "20260301-1000-MED-DO-fix-time", true},
		{"docs/tasks/20260301-1000-MED-DO-fix-time.md", "fix-time", false},
		{"\xfffix-time\xff", "fix-time", true},
		{"a-a-a", "a-a", false},
		{"text", "", false},
		{"", "fix-time", false},
	} {
		if got := ticketref.Mentions(tc.text, tc.name); got != tc.want {
			t.Errorf("Mentions(%q, %q) = %v, want %v", tc.text, tc.name, got, tc.want)
		}
	}
}

func ExampleMentions() {
	fmt.Println(ticketref.Mentions("done: fix-time", "fix-time"), ticketref.Mentions("done: cache-fix-time", "fix-time"))
	// Output: true false
}

func TestInTasks(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/p/docs/tasks/a.md", true},
		{"docs/tasks/a.md", true},
		{"./docs/tasks/a.md", true},
		{"docs/tasks/../tasks/a.md", true},
		{"/p/docs/tasks/archive/a.md", false},
		{"/p/docs/tasks-archive/a.md", false},
		{"/p/docs/tasks", false},
		{"/other/docs/tasks/a.md", false},
		{"/p/sub/docs/tasks/a.md", false},
		{"a.md", false},
		{"", false},
	} {
		for _, root := range []string{"/p", "/p/", "/x/../p"} {
			if got := ticketref.InTasks(tc.path, root); got != tc.want {
				t.Errorf("InTasks(%q, %q) = %v, want %v", tc.path, root, got, tc.want)
			}
		}
	}
}

func ExampleInTasks() {
	fmt.Println(ticketref.InTasks("docs/tasks/20260301-1000-MED-DO-fix-time.md", "/srv/demo"))
	// Output: true
}

func TestInStore(t *testing.T) {
	for path, want := range map[string]bool{
		"docs/tasks":               true,
		"docs/tasks/a.md":          true,
		"docs/tasks/archive/a.md":  true,
		"docs/tasks-archive":       true, // a symlink to the archive, as git status shows it
		"docs/tasks-archive/a.md":  true,
		"docs/tasks-archive2/a.md": false,
		"docs/tasksheet.md":        false,
		"docs":                     false,
		"sub/docs/tasks/a.md":      false,
		"":                         false,
	} {
		if got := ticketref.InStore(path); got != want {
			t.Errorf("InStore(%q) = %v, want %v", path, got, want)
		}
	}
}

func ExampleInStore() {
	fmt.Println(ticketref.InStore("docs/tasks-archive"), ticketref.InStore("docs/plan.md"))
	// Output: true false
}
