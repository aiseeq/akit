package main

import (
	"slices"
	"testing"
)

// A ticket edited in place counts as a habit tk replaces; one read by a command with -i somewhere in its words does not.
func TestTicketEditedInPlace(t *testing.T) {
	var u run
	for cmd, want := range map[string]bool{
		"sed -i 's/a/b/' docs/tasks/x.md":           true,
		"sed -Ei 's/a/b/' docs/tasks/x.md":          true,
		"perl -pi -e 's/a/b/' docs/tasks/x.md":      true,
		"sed -n 1,20p docs/tasks/a-index-single.md": false,
		"sed -n '/-item/p' docs/tasks/x.md":         false,
	} {
		if got := slices.Contains(u.utilityHabit(cmd), "tk"); got != want {
			t.Errorf("%s: tk habit %t, want %t", cmd, got, want)
		}
	}
}
