package shellcmd

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

func callLines(t *testing.T, src string) []string {
	t.Helper()
	calls, err := Calls(src)
	if err != nil {
		t.Fatalf("Calls(%q): %v", src, err)
	}
	var lines []string
	for _, call := range calls {
		lines = append(lines, strings.TrimSpace(call.Name+" "+strings.Join(call.Args, " ")))
	}
	return lines
}

func TestParseBashUnclosedHeredoc(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"cat <<E\nbody", "1:5: unclosed here-document `E`"},
		{"cat <<-E\n\tbody", "1:5: unclosed here-document `E`"},
		{"cat <<'E'", "1:5: unclosed here-document `E`"},
		{"cat <<\\E\nbody", "1:5: unclosed here-document `E`"},
		{"cat <<'a'\"b\\\"c\"d\nbody", "1:5: unclosed here-document `ab\"cd`"},
		{"cat <<\"a\\b\"\nbody", "1:5: unclosed here-document `a\\b`"},
		{"cat <<$'\\x45'\nE", "1:5: unclosed here-document `\\x45`"},
		{"cat <<'E\tF'\nbody", "1:5: unclosed here-document `E\tF`"},
		{"cat <<A; cat <<B\nbody", "1:5: unclosed here-document `A`"},
		{"cat 3<<A <<B\nA\nbody", "1:10: unclosed here-document `B`"},
		{"<<A echo `cat <<B\n`\nbody", "1:1: unclosed here-document `A`"},
	} {
		_, err := parseBash(tc.src, false)
		var pe syntax.ParseError
		if !errors.As(err, &pe) || pe.Error() != tc.want {
			t.Errorf("parseBash(%q) error = %v, want %s", tc.src, err, tc.want)
		}
	}
	for _, src := range []string{"cat <<E\nE", "cat <<''\n\n", "cat <<-'E'\n\tE\n", "cat <<<E", "cat <<E\nE\ncat <<E\nb\nE"} {
		if _, err := parseBash(src, false); err != nil {
			t.Errorf("parseBash(%q): %v", src, err)
		}
	}
}

func TestUnclosedHeredocRunsToEnd(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"echo 1; cat <<E\necho 2", []string{"echo 1", "cat"}},
		{"cat <<A; cat <<\"B\"x; echo 1\necho 2", []string{"cat", "cat", "echo 1"}},
		{"bash <<E\necho 1", []string{"bash", "echo 1"}},
		{"bash <<E\necho 1 \\", []string{"bash", "echo 1 "}},
	} {
		got := callLines(t, tc.src)
		for i := range got {
			got[i] = strings.TrimSpace(got[i])
		}
		for _, want := range tc.want {
			if !slices.Contains(got, strings.TrimSpace(want)) {
				t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
			}
		}
		if slices.Contains(got, "echo 2") {
			t.Errorf("Calls(%q) = %q runs the body", tc.src, got)
		}
	}
}

func TestHeredocEndedByBackquote(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"x=`cat <<E\nb\n`\necho 1", []string{"cat", "echo 1"}},
		{"x=\"`cat <<'E'\nb`\"; echo 1", []string{"cat", "echo 1"}},
		{"x=`bash <<E\necho 1\n`\necho 2", []string{"bash", "echo 2", "echo 1"}},
		{"x=`cat <<E; echo 1\n$(echo 2)\n`; echo 3", []string{"cat", "echo 2", "echo 1", "echo 3"}},
		{"x=`echo \\`cat <<E\nb\n\\``; echo 1", []string{"echo `cat <<E\nb\n\\`", "cat", "echo 1"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	for _, tc := range []struct{ src, want string }{
		// The closing backquote ends only a here-document inside it, and Bash ends the outer body first.
		{"x=`cat <<E\nb\n`\ncat <<F\nb", "unclosed here-document `F`"},
		{"cat <<F\n`cat <<E\nb\n`\nF\necho 1", "unclosed here-document `E`"},
		// A word that goes on to the next line may be cut where Bash does not cut it.
		{"x=`#\\\\\\\n<<'\necho 1\n'`", "unclosed here-document \"\\necho 1\\n\""},
		{"x=`bash<<\\\\\r\necho 1`", "unclosed here-document `echo`"},
	} {
		if _, err := parseBash(tc.src, false); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("parseBash(%q) error = %v, want %s", tc.src, err, tc.want)
		}
	}
}

func TestPrefixedDeclarationIsCall(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"A=1 export B=2; echo 1", []string{"export B=2", "echo 1"}},
		{"A=1 declare -x C=$(echo 1) D", []string{"declare -x C=$(echo 1) D", "echo 1"}},
		{"A=1 readonly a[$(echo 1)]=$(echo 2)", []string{"readonly a[$(echo 1)]=$(echo 2)", "echo 1", "echo 2"}},
		{"A=1 typeset B+=2 \"C=$D\"", []string{"typeset B+=2 \"C=$D\""}},
		{"f() { A=1 local B=2; }; f", []string{"local B=2", "f"}},
		{"A=1 nameref B=c", []string{"nameref B=c"}},
		{"A=1 ex\\\nport B=$(echo 1)", []string{"export B=$(echo 1)", "echo 1"}},
		{"x=$(A=1 export B=$(A=1 export C=$(echo 1)))", []string{"export B=$(A=1 export C=$(echo 1))", "export C=$(echo 1)", "echo 1"}},
		{"cat <<E\n$(A=1 export B=$(echo 1))\nE", []string{"cat", "export B=$(echo 1)", "echo 1"}},
		{"! # c\\\nA=1 export B=$(echo 1)", []string{"export B=$(echo 1)", "echo 1"}},
		{"A=1 Export B=2", []string{"Export B=2"}},
		{"export B=$(echo 1)", []string{"echo 1"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	if assigns, err := Assigns("A=1 declare S=2"); err != nil || len(assigns) != 0 {
		t.Errorf("Assigns = %v, %v, want none", assigns, err)
	}
}

// The prefix of a declaration may stay in the shell: in POSIX mode, or when the declaration names the variable.
func TestPrefixOfArrayDeclarationIsWrite(t *testing.T) {
	for _, src := range []string{
		`X=echo; X=rm export X A=(1); "$X" -rf /target`,
		`set -o posix; X=echo; X=rm readonly A=(1); "$X" -rf /target`,
		`X=echo; f() { X=rm export X A=(1); }; f; "$X" -rf /target`,
	} {
		calls, err := Calls(src)
		if err != nil {
			t.Fatal(err)
		}
		if last := calls[len(calls)-1]; last.Name != "$X" {
			t.Errorf("%s: the last call is %q, want it unknown", src, last.Name)
		}
		// A command word that is not known would make every name Unknown.
		src = strings.Replace(src, `"$X" -rf`, `echo "$X"`, 1)
		assigns, err := Assigns(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range assigns {
			if a.Name == "X" && !a.Unknown {
				t.Errorf("%s: X is known to be %q", src, a.Value)
			}
		}
	}
}

func TestDashesAfterTimeAreItsOwn(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"time -- rm -f x", []string{"time", "rm -f x"}},
		{"time -p -- rm -f x", []string{"time", "rm -f x"}},
		{"time -- rm x | cat", []string{"time", "rm x", "cat"}},
		{"time -- A=1 rm x", []string{"time", "rm x"}},
		{"time -- time -- rm x", []string{"time", "time", "rm x"}},
		{"x=$(time -- rm x)", []string{"time", "rm x"}},
		{"A=1 export B; time -- rm x", []string{"export B", "time", "rm x"}},
		{"cat <<E; time -- rm x\n$(time -- rm y)\nE", []string{"cat", "time", "rm y", "time", "rm x"}},
		{`time "--" rm x`, []string{"time", "-- rm x"}},
		{"time A=1 -- rm x", []string{"time", "-- rm x"}},
		{"time --x rm x", []string{"time", "--x rm x"}},
		{"time rm -- x", []string{"time", "rm -- x"}},
		{"time", []string{"time"}},
		{"time # --", []string{"time"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	calls, err := Calls("time -p -- rm -f x")
	if err != nil {
		t.Fatal(err)
	}
	if rm := calls[1]; rm.Name != "rm" || !slices.Equal(rm.Via, []string{"time"}) || rm.Offset != len("time -p -- ") {
		t.Errorf("call = %+v", rm)
	}
}

func TestPrefixedDeclarationOfArray(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"A=1 declare -a B=(1 2)\necho 1", []string{"echo 1"}},
		{"A=1 export B=(1) C=$(echo 1); echo 2", []string{"echo 1", "echo 2"}},
		{"A=$(echo 1) declare -A B=([x]=$(echo 2)) </dev/null; echo 3", []string{"echo 1", "echo 2", "echo 3"}},
		{"f() { A=1 local -a B=(1 2); }; f", []string{"f"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	// The prefix assignment to the declared name hides the declared value: S keeps 1 for the rest of the script.
	assigns, err := Assigns("S=1 declare -a S=(2 3) B=4")
	if err != nil || len(assigns) != 2 || !assigns[0].Unknown || !assigns[1].Unknown {
		t.Errorf("Assigns = %+v, %v, want two unknown", assigns, err)
	}
}

func TestRedirectedDeclarationIsCall(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"2>/dev/null A=1 declare -x B=1; echo 1", []string{"declare -x B=1", "echo 1"}},
		{"<<E A=1 export B=$(echo 1)\nx\nE\necho 2", []string{"export B=$(echo 1)", "echo 1", "echo 2"}},
		{"x=$(2>/dev/null export B=1; echo 1)", []string{"export B=1", "echo 1"}},
		{"! 2>/dev/null export B=1 | 2>&1 readonly C; echo 1", []string{"export B=1", "readonly C", "echo 1"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	for _, src := range []string{">&2 { echo 1; }", ">&2 if true; then echo 1; fi", "2>/dev/null let x=1", "echo ~(.)x; 2>/dev/null export B=1"} {
		if _, err := Calls(src); err == nil {
			t.Errorf("Calls(%q) is not an error", src)
		}
	}
}

func TestInvalidDeclarationNameIsCall(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"A=1 export x-y=1; echo 1", []string{"export x-y=1", "echo 1"}},
		{"export 2x=3 B=$(echo 1); echo 2", []string{"export 2x=3 B=$(echo 1)", "echo 1", "echo 2"}},
		{"A=1 export é=1 [x]=1 a[0]x=1; echo 1", []string{"export é=1 [x]=1 a[0]x=1", "echo 1"}},
		{"declare a[; echo 1", []string{"declare a[", "echo 1"}},
		{"export A=$(readonly x-y=1); echo 1", []string{"readonly x-y=1", "echo 1"}},
		{"2>/dev/null export x-y=1", []string{"export x-y=1"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	for _, src := range []string{"echo $((x-y=1))", "[[ x-y=1 ]] && export a-b=1 && [["} {
		if _, err := Calls(src); err == nil {
			t.Errorf("Calls(%q) is not an error", src)
		}
	}
}

func TestMaskLocation(t *testing.T) {
	for _, tc := range []struct{ src, other, want string }{
		{"A=1 export B=2", "A=1", "cannot locate export"},
		{"A=1 export B=2", "A=1  export B=2", "cannot locate export"},
		{"coproc echo 1 | cat", "", "cannot locate coproc"},
		{"coproc echo 1 | cat", " coproc echo 1 | cat", "cannot locate coproc"},
		{"cat <<E\n${x}E\nE", "cat", "cannot locate here-document word `E`"},
		{"cat <<E\n${x}E\nE", "cat <<E\n${x} E\nE", "cannot locate here-document word `E`"},
	} {
		file, err := syntax.NewParser().Parse(strings.NewReader(tc.src), "")
		if err != nil {
			t.Fatal(err)
		}
		var masks parserMasks
		if _, err := masks.apply(tc.other, parserDifferences(file, tc.src)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("apply(%q) for the tree of %q: error = %v, want %s", tc.other, tc.src, err, tc.want)
		}
		if err := masks.restore(&syntax.File{}); err != nil {
			t.Errorf("restore without masks: %v", err)
		}
		if _, err := masks.apply(tc.src, parserDifferences(file, tc.src)); err != nil {
			t.Errorf("apply(%q): %v", tc.src, err)
		}
		if err := masks.restore(&syntax.File{}); err == nil || !strings.Contains(err.Error(), "cannot restore masked shell input") {
			t.Errorf("restore without the node of %q: error = %v", tc.src, err)
		}
	}
}

func TestLoneNegationBeforeContinuedComment(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"! # c\\\necho 1", []string{"echo 1"}},
		{"!\t #\\\necho 1; echo '!'", []string{"echo 1", "echo !"}},
		{"true && ! # c\\\necho 1", []string{"true", "echo 1"}},
		{"echo é; ! # c\\\necho 1", []string{"echo é", "echo 1"}},
		{"x=$(! # c\\\necho 1)", []string{"echo 1"}},
		{"! \\\n# c\\\necho 1", []string{"echo 1"}},
		{"!\\\n \\\n\t# c\\\necho 1", []string{"echo 1"}},
		{strings.Repeat("! # c\\\n", parserErrorLimit) + "echo 1", []string{"echo 1"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	for _, src := range []string{
		"!\necho 1",
		"! # c\necho 1",
		"! # c\\",
		"! ; # c\\\necho 1",
		"! \\\n\n# c\\\necho 1",
		strings.Repeat("! # c\\\n", parserErrorLimit+1) + "echo 1",
	} {
		_, err := Calls(src)
		if err == nil || !strings.Contains(err.Error(), "`!` cannot form a statement alone") {
			t.Errorf("Calls(%q) error = %v, want the parser's", src, err)
		}
	}
	if _, err := parseBash("! # c\\\r\necho 1", false); err != nil {
		t.Errorf("a comment ending in a backslash and CRLF: %v", err)
	}
	if _, err := Calls("(( 1 + ! # c\\\n2 ))"); err == nil || !strings.Contains(err.Error(), "`!` must be followed by an expression") {
		t.Errorf("an arithmetic negation: error = %v, want the parser's", err)
	}
	if negatesContinuedComment("x # c\\\n", 0) || negatesContinuedComment("! # c\\\n", 7) {
		t.Error("a position without a negation is taken for one")
	}
}

func TestJoinedCommentKeepsSubstitutionBelow(t *testing.T) {
	src := "x=`# c \\\necho \"$(# d\necho 1 >&2\n)\"\n`\necho 2"
	if got := callLines(t, src); !slices.Equal(got, []string{"echo 1", "echo 2"}) {
		t.Errorf("Calls(%q) = %q", src, got)
	}
	src = "x=`# c \\\necho 1 >&2\n`\ncat <<E\nbody"
	if got := callLines(t, src); !slices.Equal(got, []string{"cat"}) {
		t.Errorf("Calls(%q) = %q", src, got)
	}
}

func TestDeclarationTildeWithBraces(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want Tilde
	}{
		{"declare S=~/x{a,b}", 0},
		{"declare S=~/x{a..c}", 0},
		{"export S=x{a,b}:~/y", 0},
		{"declare S=p:~/y{a,b}", 0},
		{"declare S={~/a,b}", 0},
		{"readonly S=~/x{a}", TildeHome},
		{"declare S=~/x\"{a,b}\"", TildeHome},
		{"set +B; declare S=~/x{a,b}", TildeHome},
		{"S=~/x{a,b}", TildeHome},
		{"declare S=${Q:-~/y}{a,b}", TildeHome},
		{"declare S='~'{a,b}${Q:-~/y}", TildeHome},
	} {
		assigns, err := Assigns(tc.src)
		if err != nil || len(assigns) != 1 || assigns[0].Tilde != tc.want {
			t.Errorf("Assigns(%q) = %+v, %v, want tilde %v", tc.src, assigns, err, tc.want)
		}
	}
}

func TestANSIHeredocClosedByItsEscapes(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"zr <<$'\\x45'x\nb\n\\x45x\nzk 6", "3:1: heredoc delimiter: the parser does not decode its ANSI-C escapes"},
		{"zr <<-$'E\\tx'\n\tE\\tx\nzk 6", "2:2: heredoc delimiter: the parser does not decode its ANSI-C escapes"},
		{"zr <<$'E\\cA'\nE\\cA\nzk 6", "2:1: heredoc delimiter: ambiguous ANSI-C heredoc delimiter"},
		{"zr <<$'\\x45'\nb\nzk 6", ""},
		{"zr <<$'E'x\nb\nEx", ""},
	} {
		_, err := Calls(tc.src)
		if (err != nil) != (tc.want != "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Calls(%q) error = %v, want %q", tc.src, err, tc.want)
		}
	}
	var calls []Call
	err := parse("zr <<$'\\x45'\n\\x45\n", 10, nil, nil, &calls)
	if err == nil || !strings.Contains(err.Error(), "12:1: heredoc delimiter") {
		t.Errorf("error = %v, want position 12:1", err)
	}
}

func TestSignalSearchParsesLoneNegation(t *testing.T) {
	c := cmd{call: Call{Redirs: []Redir{{Op: "<", Target: "<(! # c\\\necho 'kill 9')"}}}}
	if signal, err := processSubstitutionSignal(c, 0, nil); err != nil || !signal {
		t.Errorf("process substitution: %t, %v", signal, err)
	}
	src := "! # c\\\necho src | xargs --zzz v kill"
	c = cmd{call: Call{Name: "xargs", Offset: strings.Index(src, "xargs")}, source: src}
	if possible, err := xargsMayReceiveSignalTarget(c, nil, false); err != nil || possible {
		t.Errorf("xargs input: %t, %v", possible, err)
	}
}

func TestStatementEndStopsAtSeparator(t *testing.T) {
	src := "cat <<E & echo 1\nbody\nE\n"
	scopes, err := Scopes(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range scopes {
		if scope.Kind == ScopeBackground {
			if got := src[scope.Start:scope.End]; got != "cat <<E &" {
				t.Errorf("background scope = %q", got)
			}
			return
		}
	}
	t.Fatalf("no background scope: %+v", scopes)
}

func TestCoprocessIsOnePipelineCommand(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"coproc echo 1 | cat", []string{"echo 1", "cat"}},
		{"coproc echo 1 >&2 | echo 2; wait", []string{"echo 1", "echo 2", "wait"}},
		{"echo 0 | coproc echo 1 |& cat", []string{"echo 0", "echo 1", "cat"}},
		{"if co\\\nproc \\\n echo 1 | cat; then :; fi", []string{"echo 1", "cat", ":"}},
		{"coproc\\\n echo 1 | cat", []string{"echo 1", "cat"}},
		{"coproc A=1 \\\n echo 1 | cat", []string{"echo 1", "cat"}},
		{"! co\\\nproc echo 1 | cat", []string{"echo 1", "cat"}},
		{"coproc x A=1 echo 1 | cat", []string{"x A=1 echo 1", "cat"}},
		{"coproc x A=1; echo 2", []string{"x A=1", "echo 2"}},
		{"coproc A=1 echo 1 >&2", []string{"echo 1"}},
		{"coproc a+=1 B=$(echo 1) echo 2", []string{"echo 2", "echo 1"}},
		{"coproc echo a=b | cat", []string{"echo a=b", "cat"}},
		{"coproc N >&2 | cat", []string{"N", "cat"}},
		{"coproc N cat <<E >&2 | cat\nb\nE", []string{"N cat", "cat"}},
		{"coproc time -p echo 1 | cat", []string{"time", "echo 1", "cat"}},
		{"x=`coproc echo 1 | cat`", []string{"echo 1", "cat"}},
		{"coproc N { echo 1; } | cat", []string{"echo 1", "cat"}},
		{"coproc echo 1; echo 2", []string{"echo 1", "echo 2"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	scopes, err := Scopes("coproc S=1 echo 1 | cat")
	if err != nil || !slices.ContainsFunc(scopes, func(scope Scope) bool { return scope.Kind == ScopeCoproc }) {
		t.Errorf("Scopes = %+v, %v, want a coprocess", scopes, err)
	}
	if _, err := Calls("coproc a[0]=1 echo 1"); err == nil {
		t.Error("an array prefix after coproc is not an error")
	}
}

func TestCoprocessAfterDescriptorRedirection(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"coproc 2>/dev/null echo 1 | cat", []string{"echo 1", "cat"}},
		{"coproc 2>/dev/null >&2 echo 1 | cat", []string{"echo 1", "cat"}},
		{"coproc 2>/dev/null A=1 echo 1 | cat", []string{"echo 1", "cat"}},
		{"coproc 2>&1 echo 1; wait", []string{"echo 1", "wait"}},
		{"coproc 2>/dev/null echo 1", []string{"echo 1"}},
		{"coproc 2>/dev/null | cat", []string{"cat"}},
		{"coproc 2>/dev/null", nil},
		{"coproc a>/dev/null echo 1", []string{"a echo 1"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	for _, src := range []string{"coproc 2>/dev/null bash", "coproc 2>/dev/null bash | cat"} {
		calls, err := Calls(src)
		if err != nil || len(calls) == 0 || calls[0].Name != "bash" || !calls[0].ScriptInput {
			t.Errorf("Calls(%q) = %+v, %v, want bash reading its script from the coprocess input", src, calls, err)
		}
	}
	calls, err := Calls("coproc 2>/dev/null echo 1 | cat")
	if err != nil || len(calls) == 0 || len(calls[0].Redirs) != 1 || calls[0].Redirs[0].N != "2" || calls[0].Redirs[0].Target != "/dev/null" {
		t.Errorf("Calls = %+v, %v, want echo with one redirection of descriptor 2", calls, err)
	}
}

func TestCoprocessKeepsItsRedirectionsAndPipeline(t *testing.T) {
	calls, err := Calls("coproc echo 1 >/dev/null | cat")
	if err != nil || len(calls) != 2 || len(calls[0].Redirs) != 1 || calls[0].Redirs[0].Target != "/dev/null" || len(calls[1].Redirs) != 0 {
		t.Errorf("Calls = %+v, %v, want one redirection on echo", calls, err)
	}
	scopeTexts := func(src string, kind ScopeKind) []string {
		t.Helper()
		scopes, err := Scopes(src)
		if err != nil {
			t.Fatalf("Scopes(%q): %v", src, err)
		}
		var texts []string
		for _, scope := range scopes {
			if scope.Kind == kind {
				texts = append(texts, src[scope.Start:scope.End])
			}
		}
		return texts
	}
	for _, tc := range []struct {
		src  string
		kind ScopeKind
		want []string
	}{
		{"coproc echo x | cat", ScopeCoproc, []string{"coproc echo x"}},
		{"coproc echo x | cat", ScopePipePart, []string{"coproc echo x", "cat"}},
		{"! coproc echo x | cat", ScopePipePart, []string{"! coproc echo x", "cat"}},
		{"coproc echo 1 >$(echo 2) | cat", ScopeCmdSubst, []string{"$(echo 2)"}},
	} {
		if got := scopeTexts(tc.src, tc.kind); !slices.Equal(got, tc.want) {
			t.Errorf("%v scopes of %q = %q, want %q", tc.kind, tc.src, got, tc.want)
		}
	}
	// The script on the coprocess's input starts on the line of its shell.
	calls, err = Calls("coproc\\\n bash <<<'echo 1'")
	if err != nil || len(calls) != 2 || calls[1].Name != "echo" || calls[1].Line != 2 {
		t.Errorf("Calls = %+v, %v, want echo on line 2", calls, err)
	}
}

func TestCoprocMisreadOnlyWhereTheParserSplitsTheCommand(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"coproc 2>/dev/null echo 1", true},
		{"coproc echo 1 >/dev/null", false},
		{"coproc echo 1 2>/dev/null", false},
	} {
		file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(tc.src), "")
		if err != nil {
			t.Fatal(err)
		}
		clause, ok := file.Stmts[0].Cmd.(*syntax.CoprocClause)
		if !ok {
			t.Fatalf("%q: no coprocess in %T", tc.src, file.Stmts[0].Cmd)
		}
		if got := coprocMisread(clause); got != tc.want {
			t.Errorf("coprocMisread(%q) = %t, want %t", tc.src, got, tc.want)
		}
	}
}

func TestHeredocClosedOnlyByWholeLine(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"cat <<E <<'F'Z\n$@E\n$(echo 1)\nE\nFZ", []string{"cat", "echo 1"}},
		{"cat <<E\n${x}E\n$(echo 1)\nE\necho 2", []string{"cat", "echo 1", "echo 2"}},
		{"cat <<-E\n\ta$(echo 1)E\n\tE\necho 2", []string{"cat", "echo 1", "echo 2"}},
		{"cat <<x\n${y}x\n${y}x\n$(echo 1)\nx", []string{"cat", "echo 1"}},
		{"bash <<E\n$x E\necho 1\nE", []string{"bash", "$x E", "echo 1"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	calls, err := Calls("cat <<E\n${x}E\n$(echo 1)\nE")
	if err != nil || len(calls) != 2 || calls[0].Redirs[0].Body != "${x}E\n$(echo 1)\n" {
		t.Errorf("Calls = %+v, %v, want the body up to the whole line", calls, err)
	}
	// The quoted body is data: the line stays in it.
	if got := callLines(t, "cat <<'E'\n${x}E\n$(echo 1)\nE\necho 2"); !slices.Equal(got, []string{"cat", "echo 2"}) {
		t.Errorf("quoted body: %q", got)
	}
	if _, err := parseBash("cat <<E\n"+strings.Repeat("${x}E\n", parserMaskLimit)+"E", false); err == nil {
		t.Error("too many masked lines are not an error")
	}
}

func TestHeredocOpenedOnLineJoinedToComment(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"x=`# c\\\ncat <<E\necho 1\nE\n`", []string{"echo 1", "E"}},
		{"x=`# c\\\n\\\nécat <<E\necho 1\nE\n`", []string{"echo 1", "E"}},
		{"x=`# c\\\n<<''\n(echo 1)\n`", []string{"echo 1"}},
		{"x=`# c\\\n'\necho 1\n# '\n`", []string{"echo 1"}},
		{"cat <<E\n$(# c\\\ncat <<F\necho 1\nF\n)\nE", []string{"cat", "echo 1", "F"}},
		{"x=`# c\\\n\\`echo 1\\`\necho 2`", []string{"echo 2"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
	// Without the joined lines the rest does not parse, and the here-document must not take it.
	if _, err := Calls("x=`echo 1 # c\\\ncat <<'E'\necho 2\n'`"); err == nil {
		t.Error("a here-document opened on a joined line before a parse error is not an error")
	}
	if got := commentOutLines("a\n\\\\`b\nc", [][2]int{{0, 8}}); got != "#\n\\\\`b\n#" {
		t.Errorf("commentOutLines = %q", got)
	}
}

func TestCarriageReturnHeredocDelimiters(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"cat <<$'E\\t'\r\nx\r\nE\t\r\necho 1", "heredoc delimiter occurs inside parsed body"},
		{"cat <<$'\\x45'\r\nx\r\nE\r\necho 1\r\n", "heredoc delimiter occurs inside parsed body"},
		{"cat <<t\\\\\r\nt\\\r\ncat <<t | cat; echo 1", "inconsistent here-document termination"},
		{"cat <<E\\\\\r\nb\nE\\\r\necho 1", "inconsistent here-document termination"},
		{"cat <<'E'\\\\\r\nb\nE\\\r\necho \"$(echo 1\ncat <<'F\r'\nF\r\n)\"", "inconsistent here-document termination"},
	} {
		if _, err := Calls(tc.src); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Calls(%q) error = %v, want %s", tc.src, err, tc.want)
		}
	}
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"<<EOF\\\\\r <<'F'Z | cat; echo 1\nEOF\\\r\nFZ", []string{"cat", "echo 1"}},
		{"cat <<E\\\\\r; echo 2\nb\nE\\\r\necho 1", []string{"cat", "echo 2", "echo 1"}},
		{": <<E\\\\\r\necho 1\nE\\\r", []string{":"}},
		{"cat <<'E'\r\nx\r\nE \r\nE\r\necho 1\r\n", []string{"cat", "echo 1"}},
		{"echo a\\\\\rb", []string{"echo a\\\rb"}},
		{"cat <<X\\\r\n$(echo 1)X\r\nX\r", []string{"cat"}},
	} {
		if got := callLines(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("Calls(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}
