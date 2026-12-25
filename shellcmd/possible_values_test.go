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
		{"D=zr; while c; do D=zk; done; $D x", both},
		{"D=zr; for i in 1 2; do D=zk; done; $D x", both},
		{"D=zr; c || eval 'D=zk'; $D x", both},
		{"D=zr; eval 'c && D=zk'; $D x", both},
		{"D=zr; c && D+=k; $D x", []string{"zr x", "zrk x"}},
		{"D=zr; if c; then if e; then D=zk; fi; fi; $D x", both},
		{"D=zr; f() { D=zk; }; c && f; $D x", both},
		{"D=zr; c && read D; e && D=zk; $D x", []string{"$D x", "zk x"}},
		{"read D; c && D=zk; $D x", []string{"$D x", "zk x"}},
		{"D=zk; readonly D; c && D=zr; export D=zr; $D x", both},
		{"D=zr; c && D=zk; (e && D=zz); $D x", both},
		{"D=zr; c && D=zk; (eval 'D=zz'); $D x", both},
		{"D=zr; c && D=zk; f() { local D; D=zz; }; f; $D x", both},
		{"read D; c && D=z; D+=k; $D x", []string{"$D x", "zk x"}},
		// A name with no value drops out, and the next word is the program.
		{"c && D=echo; $D zk 1", []string{"echo zk 1", "zk 1"}},
		{"bash -c '(D=zr); $D zk 1'", []string{"zr zk 1", "zk 1"}},
		// What takes the value runs scripts and programs of its own.
		{"D='zr x'; c && D='zk x'; env $D", both},
		{"D=zr; c && D=zk; eval \"$D x\"", both},
		{"D=zr; c && D=zk; bash -c \"$D x\"", both},
		{"D='zr x'; c && D='zk x'; bash -c \"$D\"", both},
		// A new shell may give the names false and f another meaning.
		{"bash -c 'D=zr; (D=zk); $D x'", both},
		{"bash -c 'D=zr; false && D=zk; $D x'", both},
		{"bash -c 'D=zr; c && D=zk; $D x'", both},
		{"bash -c 'D=zr; f() { typeset -r D; }; export D=zk; $D x'", both},
	})
}

// A value every way to the command replaces is not possible any more, nor is one a subshell gave.
func TestPossibleValuesReplaced(t *testing.T) {
	for _, src := range []string{
		"D=zr; D=zk; $D x",
		"D=zr; c && D=zz; D=zk; $D x",
		"D=zr; if c; then D=zk; $D x; fi",
		"D=zr; c && D=zk && $D x",
		"c && D=zk && e && $D x",
		"D=zr; for i in 1 2; do D=zk; $D x; D=zr; done",
		"D=zk; (D=zr); $D x",
		"D=zk; (c && D=zr); $D x",
		"D=zk; (c && D=zr; e && D=zz); $D x",
		"D=zk; (eval 'c && D=zr'); $D x",
		"D=zk; f() { c && D=zr; }; $D x",
		"D=zk; f() { local D; c && D=zr; }; f; $D x",
		"D=zk; false && D=zr; $D x",
		"E=a; c && E=b; D=zk; bash -c 'c && D=zr'; $D x",
		"E=a; c && E=b; D=zk; (c && D=zr; e && D=zz); $D x",
		"bash -c 'D=zr; c && D=zz; D=zk; $D x'",
		"E=a; c && E=b; D=zk; bash -c 'D=zr; c && D=zz'; $D x",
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

// What the script does not tell stays in the answer as an unknown word: a further read only adds calls.
func TestPossibleValuesKeepUnknown(t *testing.T) {
	checkCalls(t, []wantCalls{
		{"[ -d /a ] && D=/a; ssh h \"zr -a src/ $D/\"", []string{"zr -a src/ $D/"}},
		{"D='/a b'; ssh h \"zr -a src/ $D/\"", []string{"zr -a src/ $D/", "zr -a src/ /a b/"}},
		{"[ -d /a ] && D='/a b'; bash -c \"zr $D/\"", []string{"zr $D/", "zr /a b/"}},
		{"m=zr; f() { m=zz; bash -c \"zk --m $1\"; }; f \"$m\"", []string{"zk --m $1"}},
		{"S=/tmp/x; ssh h \"zk -f $S/run.sh\"", []string{"zk -f $S/run.sh"}},
		{"D=; $D x", []string{"$D x"}},
		{"D=zr; trap 'D=zk' USR1; $D x", []string{"$D x"}}, // a signal comes at any time
		{"D=zz; c && D=zr; trap 'D=zk' USR1; $D x", []string{"$D x"}},
		{"read D; D+=zk; $D x", []string{"$D x"}},
		{"D=zr; c && read D; D+=k; $D x", []string{"$D x"}},
		{"D=zr; c && { read D; D+=k; D=zk; }; $D x", []string{"zk x", "zr x"}},
		{"D='zk ('; bash -c \"$D\"", []string{"bash -c \"$D\""}}, // the first read has no error
	})
	for src, wrong := range map[string]string{
		"read D; D+=zk; $D x":                 "zk x",                // a part added to an unknown value is not all of it
		"read D; c && D=zr; $D zk x":          "zk x",                // read may leave any value
		"S=/tmp/x; ssh h \"zk -f $S/run.sh\"": "zk -f /tmp/x/run.sh", // a value in one word changes no command
		"c && D=zk; trap \"$D\" EXIT":         "",                    // an empty script runs nothing
	} {
		calls, err := Calls(src)
		if err != nil || slices.ContainsFunc(calls, func(call Call) bool {
			return strings.TrimSpace(call.Name+" "+strings.Join(call.Args, " ")) == wrong
		}) {
			t.Errorf("Calls(%q) = %+v, %v, want no %q", src, calls, err, wrong)
		}
	}
}

// A name with more values than are kept also has an unknown one, and the last value stays.
func TestPossibleValuesCount(t *testing.T) {
	for _, command := range []string{"$D x", "F=\"$D x\"; bash -c \"$F\"", "bash -c \"$D x\"", "eval \"$D x\""} {
		for others := maxOtherValues - 1; others <= maxOtherValues+2; others++ {
			var src strings.Builder
			src.WriteString("D=z0; ")
			for i := range others {
				fmt.Fprintf(&src, "c && D=z%d; ", i+1)
			}
			src.WriteString(command)
			calls, err := Calls(src.String())
			if err != nil {
				t.Fatal(err)
			}
			names := targetNames(calls, "x")
			if unknown := names["$D"]; unknown != (others > maxOtherValues) || !names[fmt.Sprintf("z%d", others)] {
				t.Errorf("%s with %d other values: x runs as %v", command, others, names)
			}
			if others <= maxOtherValues && len(names) != others+1 {
				t.Errorf("%s with %d other values: x runs as %v", command, others, names)
			}
		}
	}
}

// A value that is empty makes no call of its own.
func TestPossibleValuesEmpty(t *testing.T) {
	calls, err := Calls("c && D=zk; $D")
	if err != nil || len(calls) != 2 {
		t.Errorf("calls %+v, error %v, want c and zk", calls, err)
	}
}

// So does a script that is the value itself.
func TestPossibleScriptsCount(t *testing.T) {
	var values strings.Builder
	values.WriteString("D='z x'; ")
	for i := range maxOtherValues + 1 {
		fmt.Fprintf(&values, "c && D='z%d x'; ", i)
	}
	src := values.String()
	checkCalls(t, []wantCalls{
		{src + "bash -c \"$D\"", []string{"$D", "z8 x"}},
		{src + "eval \"$D\"", []string{"$D", "z8 x"}},
		{src + "ssh h $D", []string{"$D", "z8 x"}},
	})
}

// Past the bound of further reads the calls of the first one stay, and a call of an unknown program stands for the rest.
func TestPossibleValuesBound(t *testing.T) {
	var manyValues strings.Builder
	manyValues.WriteString("D=z; ")
	for i := range maxOtherValues {
		fmt.Fprintf(&manyValues, "c && D=z%d; ", i)
	}
	for _, tc := range []struct {
		src     string
		unknown bool
		most    int
	}{
		{"D='zk x; " + strings.Repeat(":; ", maxOtherBytes/3) + "'; c && D=zr; bash -c \"$D x\"", true, 5},
		{"D=zz; c && D=zr; " + strings.Repeat("$D "+strings.Repeat("a", 1000)+"; ", 100), true, 110},
		{manyValues.String() + strings.Repeat("$D x; ", 40) + "zr", true, 40 + 2*maxOtherValues + maxOtherBytes/otherCallCost},
		{"E=z; c && E=zz; " + strings.Repeat("$E x; ", 1000) + "D=zz; c && D=zr; $D x", true, 1010 + maxOtherBytes/otherCallCost},
		{"D=zz; c && D=zr; : " + strings.Repeat("a ", 50000) + "; " + strings.Repeat("$D x; ", 50), true, 55},
		// The first read has a script as an unknown word.
		{"x='" + strings.Repeat(":; ", maxOtherBytes/3) + "zk x'; bash -c \"$x\"; zr", false, 2},
	} {
		calls, err := Calls(tc.src)
		if err != nil {
			t.Errorf("Calls(%.60q): %v", tc.src, err)
		}
		if len(calls) > tc.most {
			t.Errorf("Calls(%.60q): %d calls, want at most %d", tc.src, len(calls), tc.most)
		}
		unknown := 0
		for _, call := range calls {
			if strings.HasPrefix(call.Name, "$") {
				unknown++
			}
		}
		if unknown > 1 || (unknown == 1) != tc.unknown {
			t.Errorf("Calls(%.60q): %d calls of an unknown program, want one: %v", tc.src, unknown, tc.unknown)
		}
		if !slices.ContainsFunc(calls, func(call Call) bool { return call.Name == "zr" }) {
			t.Errorf("Calls(%.60q): no call of zr", tc.src)
		}
	}
}

// What further reads of a script spend is not taken from the bounds of the first one.
func TestPossibleValuesSpend(t *testing.T) {
	src := "x=" + strings.Repeat("a", 100) + "; D=zr; c && D=zk; " + strings.Repeat("eval \"$D "+strings.Repeat("$x", 12)+"\"; ", 3)
	if _, err := Calls(src); err != nil {
		t.Error(err)
	}
}

// The calls a further read adds have the source text of the command, and leave the first ones theirs.
func TestPossibleValuesRaw(t *testing.T) {
	calls, err := Calls(`bash <<<"D=zr; c && D=zk; \$D \"x\""`)
	if err != nil {
		t.Fatal(err)
	}
	if names := targetNames(calls, "x"); len(names) != 2 {
		t.Errorf("x runs as %v, want zr and zk", names)
	}
	for _, call := range calls {
		if slices.Equal(call.Args, []string{"x"}) && call.Raw != `$D \"x\"` {
			t.Errorf("%s has the source text %q", call.Name, call.Raw)
		}
	}
}

// The value of a known variable is the text of the script it is passed as, and an unquoted one is the words of it.
func TestKnownValuesInScriptsAndWrappers(t *testing.T) {
	kill := []string{"zk 1"}
	checkCalls(t, []wantCalls{
		{"x='zk 1'; bash -c \"$x\"", kill},
		{"x=zk; bash -c \"$x\"", []string{"zk"}},
		{"x=zk; trap \"$x\" EXIT", []string{"zk"}},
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
		{"x='zk 1'; env \"$x\"", []string{"zk 1"}}, // one word: a program of that name
	})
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
