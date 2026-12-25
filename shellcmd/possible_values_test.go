package shellcmd

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

type wantCalls struct {
	src   string
	calls []string
}

// checkCalls checks that each script has the calls named, a call being its name and arguments.
func checkCalls(t *testing.T, cases []wantCalls) {
	t.Helper()
	for _, tc := range cases {
		calls, err := Calls(tc.src)
		if err != nil {
			t.Errorf("Calls(%q): %v", tc.src, err)
			continue
		}
		var got []string
		for _, call := range calls {
			got = append(got, strings.Join(append([]string{call.Name}, call.Args...), " "))
		}
		for _, want := range tc.calls {
			if !slices.Contains(got, want) {
				t.Errorf("Calls(%q) = %q, no %q", tc.src, got, want)
			}
		}
	}
}

// An assignment that may not run leaves the earlier value of its name possible: the command is each of them.
func TestPossibleValues(t *testing.T) {
	both := []string{"zr x", "zk x"}
	checkCalls(t, []wantCalls{
		{"D=zr; c && D=zk; $D x", both},
		{"D=zr; c || D=zk; $D x", both},
		{"D=zr; c && D=zk && e; $D x", both},
		{"c && D=zk && D=zr && e; $D x", both},
		{"D=zr; if c; then D=zk; fi; $D x", both},
		{"if c; then D=zr; else D=zk; fi; $D x", both},
		{"D=zz; if c; then D=zr; elif e; then D=zk; fi; $D x", []string{"zz x", "zr x", "zk x"}},
		{"D=zr; case $1 in a) D=zk;; b) D=zz;; esac; $D x", []string{"zr x", "zk x", "zz x"}},
		{"D=zr; for i in 1 2; do $D x; D=zk; done", both},
		{"D=zr; while c; do D=zk; done; $D x", both},
		{"D=zr; c || eval 'D=zk'; $D x", both},
		{"D=zr; c && D+=k; $D x", []string{"zr x", "zrk x"}},
		{"D=zr; if c; then if e; then D=zk; fi; fi; $D x", both},
		{"D=zr; f() { D=zk; }; $D x; f; $D x", both},
		{"D=zr; f() { $D x; }; D=zk; f", both},
		{"f() { local D=zk; g; }; g() { $D x; }; f", []string{"zk x"}},
		{"f() { (D=zz); $D x; }; D=zk; f", []string{"zk x"}},
		{"D=zr; trap '$D x' EXIT; D=zk", both},
		{"D=zr; read D; c && D=zk; $D x", []string{"$D x", "zk x"}},
		{"read D; c && D=zk; $D x", []string{"$D x", "zk x"}},
		{"D=zr; D[1]=zk; $D x", []string{"zr x"}},
		// A name with no value drops out, and the next word is the program.
		{"c && D=echo; $D zk 1", []string{"echo zk 1", "zk 1"}},
		{"if c; then D=echo; fi; env $D zk 1", []string{"echo zk 1", "zk 1"}},
		{"bash -c '(D=zr); $D zk 1'", []string{"zr zk 1", "zk 1"}},
		// What takes the value runs scripts and programs of its own.
		{"D=zr; c && D=zk; env $D x", both},
		{"D=zr; c && D=zk; eval \"$D x\"", both},
		{"D=zr; c && D=zk; bash -c \"$D x\"", both},
		{"export D=zr; c && D=zk; bash -c '$D x'", both},
		{"D='zr x'; c && D='zk x'; bash -c \"$D\"", both},
		// A new shell may give the names false and f another meaning.
		{"bash -c 'D=zr; (D=zk); $D x'", both},
		{"bash -c 'D=zr; false && D=zk; $D x'", both},
		{"bash -c 'D=zr; c && D=zk; $D x'", both},
		{"bash -c 'D=zr; coproc { D=zk; }; $D x'", both},
		{"bash -c 'D=zr; f() { typeset -r D; }; export D=zk; $D x'", both},
		{"bash <<'E'\nD=zr; f() { D=zk; }; $D x\nE", both},
	})
}

// A value every way to the command replaces is not possible any more.
func TestPossibleValuesReplaced(t *testing.T) {
	for _, src := range []string{
		"D=zr; D=zk; $D x",
		"D=zr; c && D=zz; D=zk; $D x",
		"D=zr; if c; then D=zk; $D x; fi",
		"D=zr; c && D=zk && $D x",
		"c && D=zk && e && $D x",
		"D=zr; for i in 1 2; do D=zk; $D x; D=zr; done",
		"D=zk; (D=zr); $D x",
		"D=zr; D=(zk a); $D x",
		"D=zr; D=; $D zk x",
		"D=zk; false && D=zr; $D x",
		"bash -c 'D=zr; c && D=zz; D=zk; $D x'",
	} {
		calls, err := Calls(src)
		if err != nil {
			t.Errorf("Calls(%q): %v", src, err)
		}
		if names := targetNames(calls, "x"); len(names) != 1 || !names["zk"] {
			t.Errorf("Calls(%q): x runs as %v, want zk", src, names)
		}
	}
}

// A name with more values than are kept is unknown, and the reads of calls with other values are bounded.
func TestPossibleValuesLimits(t *testing.T) {
	var src strings.Builder
	src.WriteString("D=z; ")
	for i := range 2 * maxOtherValues {
		fmt.Fprintf(&src, "c && D=z%d; ", i)
	}
	calls, err := Calls(src.String() + "$D x")
	if err != nil {
		t.Fatal(err)
	}
	if names := targetNames(calls, "x"); !names["$D"] {
		t.Errorf("x runs as %v, want $D among them", names)
	}

	src.Reset()
	for i := range maxOtherValues {
		fmt.Fprintf(&src, "c && D=z%d; ", i)
	}
	src.WriteString(strings.Repeat("$D x; ", maxOtherReads))
	if calls, err := Calls(src.String()); err == nil || len(calls) == 0 {
		t.Errorf("%d calls, error %v, want calls and an error", len(calls), err)
	}
}

// The value of a known variable is the text of the script it is passed as, and an unquoted one is the words of it.
func TestKnownValuesInScriptsAndWrappers(t *testing.T) {
	kill := []string{"zk 1"}
	checkCalls(t, []wantCalls{
		{"x='zk 1'; bash -c \"$x\"", kill},
		{"x='zr; zk 1'; bash -c \"$x 2\"", []string{"zr", "zk 1 2"}},
		{"x='zr; zk 1'; timeout 5 bash -c \"$x\"", []string{"zr", "zk 1"}},
		{"x='zk 1'; ssh h \"$x\"", kill},
		{"x='zk 1'; ssh h $x", kill},
		{"x='zk 1'; trap \"$x\" EXIT", kill},
		{"x='zk 1'; trap $x EXIT", []string{"zk"}},
		{"x='zk 1'; su -c \"$x\"", kill},
		{"x='zk 1'; watch $x", kill},
		{"x='zk 1'; env $x", kill},
		{"x='zk 1'; sudo env $x 2", []string{"zk 1 2"}},
		{"x='zk 1'; exec $x", kill},
		{"x='zk 1'; command ${x}", kill},
		{"x='-p zk'; command $x 1", kill},
		{"x='nice zk 1'; env $x", kill},
		{"x='-n 5'; nice $x zk 1", kill},
		{"x='zk 1'; find . -exec $x \\;", kill},
		{"x='-c'; bash $x 'zk 1'", kill},
		{"x=; env $x zk 1", kill},
		{"x='5 sh -c eval$IFS$0$IFS$1'; timeout $x zk", []string{"eval$IFS$0$IFS$1"}},
		{"x='zk 1'; env \"$x\"", []string{"zk 1"}}, // one word: a program of that name
	})
}

// The text of an alias takes the place of its name.
func TestAliasText(t *testing.T) {
	const on = "shopt -s expand_aliases\n"
	checkCalls(t, []wantCalls{
		{on + "alias q=zk\nq 1", []string{"q 1", "zk 1"}},
		{on + "alias q='nice zk' z=:\nc && q 1 2", []string{"zk 1 2"}},
		{on + "alias q='zr | zk'\nq 1", []string{"zr", "zk 1"}},
		{on + "alias q=z z=zk\nq 1", []string{"zk 1"}},
		{on + "alias zk='zk -a'\nzk 1", []string{"zk -a 1"}},
		{on + "alias n='nice ' q=zk\nn q 1", []string{"zk 1"}},
		{on + "BASH_ALIASES[q]=zk\nq 1", []string{"zk 1"}},
		{on + "alias q=zk\neval 'q 1'", []string{"zk 1"}},
	})
	calls, err := Calls(on + "alias q=zk\n\\q x; bash -c 'q x'")
	if names := targetNames(calls, "x"); err != nil || names["zk"] {
		t.Errorf("a quoted name or one in another shell is no alias: %v, %v", names, err)
	}
}

// A shell xargs gives its script to runs unknown text.
func TestXargsScriptInput(t *testing.T) {
	for src, want := range map[string]bool{
		"zr | xargs bash -c":               true,
		"zr | xargs -0 timeout 5 sh -c":    true,
		"zr | xargs bash -c 'zk \"$@\"' _": false,
	} {
		calls, err := Calls(src)
		if err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(calls, func(call Call) bool { return isShell(call.Name) && call.ScriptInput })
		if got != want {
			t.Errorf("Calls(%q): ScriptInput = %v, want %v", src, got, want)
		}
	}
}

// What a substitution prints is not known, and the shell that assigns it runs it, not the script given its value.
func TestSubstitutedValueIsNotScript(t *testing.T) {
	calls, err := Calls("F=$(zr a | zq); bash -c \"zk '$F'\"; ssh h zk $F")
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Via) > 0 && call.Name != "zk" || call.Name == "zk" && !slices.Equal(call.Args, []string{"$F"}) {
			t.Errorf("unexpected call %s %q via %q", call.Name, call.Args, call.Via)
		}
	}
}

// Some builtins run the text of an argument: as a command, or the substitutions in it.
func TestBuiltinRunsText(t *testing.T) {
	kill := []string{"zk 1"}
	checkCalls(t, []wantCalls{
		{"mapfile -c 1 -C 'zk 1' x <<< y", kill},
		{"readarray -tC 'zk 1' -c1 x <<< y", kill},
		{"compgen -C 'zk 1' x", kill},
		{"compgen -W '$(zk 1)' x", kill},
		{"unset -v 'a[$(zk 1)]'", kill},
		{"printf -v 'a[`zk 1`]' x", kill},
		{"read 'a[$(zk 1)]' <<< x", kill},
		{"test -v 'a[$(zk 1)]'", kill},
		{"c && [ -v 'a[$(zk 1)]' ]", kill},
	})
	for _, src := range []string{
		"printf '%s' '$(zk 1)'",
		"[ '$(zk 1)' = x ]",
		"read -p '$(zk 1)' x",
		"mapfile -d 'zk 1' x",
	} {
		calls, err := Calls(src)
		if names := targetNames(calls, "1"); err != nil || names["zk"] {
			t.Errorf("Calls(%q) runs %v, %v", src, names, err)
		}
	}
}
