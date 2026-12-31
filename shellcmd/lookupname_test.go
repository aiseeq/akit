package shellcmd_test

import (
	"testing"

	"github.com/aiseeq/akit/v2/shellcmd"
)

// command -v only looks a name up, so the words after it start no callback and leave the arguments of the script certain.
func TestLookupOfNameRunsNothing(t *testing.T) {
	for script, want := range map[string]bool{
		`command -v mapfile -C; tool one`:        true,
		`command -V mapfile -C; tool one`:        true,
		`time command -v mapfile -C; tool one`:   true,
		`command -v mapfile "$x" -C; tool one`:   true,
		`command -v trap eval; tool one`:         true,
		`command mapfile -C f a; tool one`:       false,
		`command -p mapfile -C f a; tool one`:    false,
		`command -- mapfile -C f a; tool one`:    false,
		`builtin mapfile -C f a; tool one`:       false,
		`command "$how" mapfile -C f; tool one`:  false,
		`command -v x; mapfile -C f a; tool one`: false,
	} {
		calls, err := shellcmd.Calls(script)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, c := range calls {
			if c.Name == "tool" {
				found = true
				if got := c.ArgStatic(0); got != want {
					t.Errorf("%q: ArgStatic %v, want %v", script, got, want)
				}
			}
		}
		if !found {
			t.Errorf("%q: no call of tool", script)
		}
	}
}
