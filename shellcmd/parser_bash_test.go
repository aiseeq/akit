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
	if calls, err := Calls("x=`cat <<E\nb\n`\necho 1"); err == nil {
		t.Errorf("a here-document closed by a backquote = %v, want an error", calls)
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
	if _, err := Calls("A=1 export B=(1)"); err == nil || !strings.Contains(err.Error(), "encountered `(`") {
		t.Errorf("array in a call argument: error = %v", err)
	}
	if assigns, err := Assigns("A=1 declare S=2"); err != nil || len(assigns) != 0 {
		t.Errorf("Assigns = %v, %v, want none", assigns, err)
	}
}

func TestDeclarationsAsCallsLocation(t *testing.T) {
	parser := syntax.NewParser()
	file, err := parser.Parse(strings.NewReader("A=1 export B=2"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, declarations := parserDifferences(file)
	for _, src := range []string{"A=1", "A=1  export B=2"} {
		if _, err := parseDeclarationsAsCalls(parser, src, declarations); err == nil {
			t.Errorf("a declaration not found in %q is not an error", src)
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
		{strings.Repeat("! # c\\\n", loneNegationLimit) + "echo 1", []string{"echo 1"}},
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
		strings.Repeat("! # c\\\n", loneNegationLimit+1) + "echo 1",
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
	if possible, err := xargsMayReceiveSignalTarget(c, nil); err != nil || possible {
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
