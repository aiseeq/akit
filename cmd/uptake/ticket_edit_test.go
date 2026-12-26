package main

import (
	"slices"
	"testing"
)

// A ticket written by the shell counts as a habit tk replaces; one read, or only named in the words of an edit, does not.
func TestTicketEditedInPlace(t *testing.T) {
	var u run
	for cmd, want := range map[string]bool{
		"sed -i 's/a/b/' docs/tasks/x.md":           true,
		"sed -Ei 's/a/b/' docs/tasks/x.md":          true,
		"perl -pi -e 's/a/b/' docs/tasks/x.md":      true,
		"cat > docs/tasks/x.md <<'E'\ntext\nE":      true,
		"cat docs/tasks/x.md > copy.md":             false,
		"sed -i 's#docs/tasks/#x#' README.md":       false,
		"sed -n 1,20p docs/tasks/a-index-single.md": false,
		"sed -n '/-item/p' docs/tasks/x.md":         false,
	} {
		if got := slices.Contains(u.utilityHabit(cmd), "tk"); got != want {
			t.Errorf("%s: tk habit %t, want %t", cmd, got, want)
		}
	}
}
