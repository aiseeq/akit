package shellcmd_test

import (
	"slices"
	"testing"

	"github.com/aiseeq/akit/v2/shellcmd"
)

// --args and --jsonargs take the operands after them, but for the program; those before them stay.
func TestSplitOptionsThatTakeTheOperands(t *testing.T) {
	values := map[string]int{"args": -1, "jsonargs": -1, "arg": 2}
	for _, tc := range []struct{ args, options, operands []string }{
		{[]string{".", "in.json", "--args", "a", "b"}, []string{"args"}, []string{".", "in.json"}},
		{[]string{"--args", ".", "a", "--arg", "n", "v", "b"}, []string{"args", "arg"}, []string{"."}},
		{[]string{"--args", "--jsonargs", ".", "1"}, []string{"args", "jsonargs"}, []string{"."}},
		{[]string{"--args", "--", ".", "a"}, []string{"args"}, []string{"."}},
		{[]string{"--arg=n", ".", "x"}, []string{"arg"}, []string{".", "x"}},
	} {
		options, operands := shellcmd.SplitOptions(tc.args, values)
		if !slices.Equal(options, tc.options) || !slices.Equal(operands, tc.operands) {
			t.Errorf("%q: options %q, operands %q; want %q, %q", tc.args, options, operands, tc.options, tc.operands)
		}
	}
	for _, args := range [][]string{nil, {"--"}, {"--args"}, {"--arg", "n", "v"}} {
		if _, operands := shellcmd.SplitOptions(args, values); operands != nil {
			t.Errorf("%q: operands %#v, want nil", args, operands)
		}
	}
	if jq := shellcmd.ParseJq([]string{"--arg=n", ".", "x"}); len(jq.Values) != 0 {
		t.Errorf("an attached value is taken for a pair: %+v", jq.Values)
	}
}

func TestNeedsOwnNameInTextOfTrap(t *testing.T) {
	for script, want := range map[string]bool{
		`trap 'rm -f $0_tmp' EXIT`:   true,
		`trap 'rm -f ${01}' EXIT`:    false,
		`eval "$BUILD"`:              false,
		`echo 'eval $0'`:             false,
		`eval 'echo $BASH_SOURCE'`:   true,
		`trap cleanup EXIT; echo $0`: true,
	} {
		if got, err := shellcmd.NeedsOwnName(script); err != nil || got != want {
			t.Errorf("%q: %v, %v; want %v", script, got, err, want)
		}
	}
}
