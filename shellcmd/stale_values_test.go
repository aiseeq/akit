package shellcmd

import (
	"slices"
	"testing"
)

// A value with a name that changed after its assignment adds no call beside the one with the value's own name. A call
// that shows a current value as well stays.
func TestStaleValueAddsNoCall(t *testing.T) {
	for _, c := range []struct{ script, name, gone, stays string }{
		{`root=$PWD; cd "$X"; bash -c "bash $root/d.sh"`, "bash", "$PWD/d.sh", "$root/d.sh"},
		{`root=$PWD; cd /tmp; bash -c "bash $root/d.sh"`, "bash", "$PWD/d.sh", "$root/d.sh"},
		{`root=$PWD; cd "$X"; bash $root/d.sh`, "bash", "$PWD/d.sh", "$root/d.sh"},
		{`a=$b; b=2; bash -c "bash $a.sh"`, "bash", "$b.sh", "$a.sh"},
		{`root=$PWD; bash -c "bash $root/d.sh"`, "bash", "", "$PWD/d.sh"},
		{`root=$PWD; bash -c "bash $root/d.sh"`, "bash", "", "$root/d.sh"},
		{`root=$PWD; rootx=$HOME/etc; cd "$X"; bash -c "rm $rootx $root/a"`, "rm", "", "$HOME/etc"},
		{`root=$PWD; rootx=$HOME/etc; cd "$X"; bash -c "cat $root; rm $rootx"`, "rm", "", "$HOME/etc"},
		{`root=$PWD; dir=$HOME/etc; cd "$X"; bash -c "rm $root/$dir"`, "rm", "", "$PWD/$HOME/etc"},
		{`root=$PWD; (cd sub); bash -c "rm $root/a"`, "rm", "", "$PWD/a"},
		{`root=$PWD; d=$(cd /tmp && pwd); bash -c "rm $root/a"`, "rm", "", "$PWD/a"},
		{`root=$PWD; cd /tmp | cat; bash -c "rm $root/a"`, "rm", "", "$PWD/a"},
		{`root=$HOME/x; (export HOME=/tmp; make); bash -c "rm $root/a"`, "rm", "", "$HOME/x/a"},
		{`root=$PWD; (cd sub; bash -c "rm $root/a")`, "rm", "$PWD/a", "$root/a"},
		{`root=$PWD; cd /tmp; (cd sub); bash -c "rm $root/a"`, "rm", "$PWD/a", "$root/a"},
		{`x="rm -rf $PWD/build"; cd "$X"; bash -c "$x"`, "rm", "", "$PWD/build"},
		{`x="rm $b"; b=2; bash -c "$x"`, "rm", "", "$b"},
	} {
		calls, err := Calls(c.script)
		if err != nil {
			t.Fatal(err)
		}
		has := func(arg string) bool {
			return slices.ContainsFunc(calls, func(call Call) bool { return call.Name == c.name && slices.Contains(call.Args, arg) })
		}
		if c.gone != "" && has(c.gone) || !has(c.stays) {
			t.Errorf("%s: want %s %s, not %q; got %v", c.script, c.name, c.stays, c.gone, calls)
		}
	}
}
