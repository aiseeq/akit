package shellcmd

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// paramPatternCases are commands with <(…) or >(…) in a pattern or a
// replacement string, which bash expands outside double quotes wherever the
// expansion stands, and in a value word the outer shell passes to a shell that
// reads it. X is set where bash expands the pattern only for a set X; mark is
// the command whose runs are counted.
var paramPatternCases = []string{
	"X=abc; echo ${X/a/<(mark 101)}",
	"X=abc; echo ${X//a/<(mark 101)}",
	"X=abc; echo ${X/<(mark 101)/y}",
	"X=abc; echo ${X/#a/<(mark 101)}",
	"X=abc; echo ${X/%c/<(mark 101)}",
	"X=abc; echo ${X/#<(mark 101)/y}",
	"X=abc; echo ${X/%<(mark 101)/y}",
	"X=abc; echo ${X//<(mark 101)}",
	"X=abc; echo ${X/<(mark 101)/<(mark 102)}",
	"X=abc; echo ${X/a/<(mark 101)>(mark 102)}",
	// A slash in the substitution is not the one that ends the pattern.
	"X=abc; cat ${X/<(echo a/b; mark 101)/y}",
	"X=abc; cat ${X/a/<(echo \"/\"; mark 101)}",
	// In double quotes, a heredoc body and arithmetic a pattern, a
	// replacement string and the message of ${X:?word} still run <(…).
	"X=abc; echo \"${X/a/<(mark 101)}\"",
	"X=abc; echo \"${X/<(mark 101)/y}\"",
	"X=abc; echo \"${X%<(mark 101)}\"",
	"X=abc; echo \"${X#<(mark 101)}\"",
	"X=abc; echo \"${X^^<(mark 101)}\"",
	"X=abc; echo \"${X,,<(mark 101)}\"",
	"echo \"${X:?<(mark 101)}\"",
	"X=abc; x=\"${X/a/<(mark 101)}\"",
	"X=abc; echo \"${X/a/${Y:-<(mark 101)}}\"",
	"Y=abc; echo \"${X:-${Y/a/<(mark 101)}}\"",
	"X=abc; cat <<EOF\n${X/a/<(mark 101)}\nEOF",
	"X=abc; cat <<EOF\n${X%<(mark 101)}\nEOF",
	"X=abc; bash <<EOF\necho ${X/a/<(mark 101)}\nEOF",
	"X=abc; bash <<EOF\necho \"${X/a/<(mark 101)}\"\nEOF",
	"X=abc; (( ${X/a/<(mark 101)} ))",
	"X=abc; echo $(( ${X%<(mark 101)} ))",
	"X=abc; for ((i=${X/a/<(mark 101)}; 0; )); do :; done",
	"X=abc; echo ${X:1:${X/a/<(mark 101)}}",
	"X=abc; for i in 1; do echo ${X/a/<(mark 101)}; done",
	"X=abc; echo ${X/a/<(mark 101)} & wait",
	// The outer shell runs them; the inner one reads the path.
	"X=abc; bash <<< ${X/a/<(mark 101)}",
	"X=abc; bash <<< \"${X/a/<(mark 101)}\"",
	"X=abc; cat <<< \"${X/a/<(mark 101)}\"",
	"X=abc; bash -c \"${X/a/<(mark 101)}\"",
	"X=abc; eval \"${X/a/<(mark 101)}\"",
	// Quoted or escaped, <(…) is text.
	"X=abc; echo ${X/a/\"<(mark 101)\"}",
	"X=abc; echo ${X/a/'<(mark 101)'}",
	"X=abc; echo ${X/a/\\<(mark 101)}",
	"X=abc; echo \"${X/a/\"<(mark 101)\"}\"",
	"X=abc; echo \"${X/a/\\<(mark 101)}\"",
	"X=abc; echo ${X/a/\"${Y:-<(mark 101)}\"}",
	"X=abc; cat <<'EOF'\n${X%<(mark 101)}\nEOF",
	"X=1; echo \"${X:+<(mark 101)}\"",
	// The word given to a shell runs what its quotes held.
	"bash -c \"${X:-<(mark 101)}\"",
	"bash -c \"${X:-${Y:-<(mark 101)}}\"",
	"bash <<< ${X:-'<(mark 101)'}",
	"bash <<< ${X:-x\"<(mark 101)\"}",
	"bash <<< ${X:-\"${Y:-<(mark 101)}\"}",
	"bash <<< ${X:-${Y:-'<(mark 101)'}}",
	"bash <<< ${X:-'<(mark 101)'<(mark 102)}",
	"X=abc; bash <<< ${X/a/'<(mark 101)'}",
	"cat ${X:-x\"<(mark 101)\"}",
	// In arithmetic the subscript of an array named without $ is expanded
	// once more, outside quotes.
	"(( a[${X:-<(mark 101)}] ))",
	"echo $(( a[${X:-<(mark 101)}] ))",
	"(( a[1] + b[${X:-<(mark 101)}] ))",
	"(( a[b[${X:-<(mark 101)}]] ))",
	"a=(1); b=(0); echo \"${a[b[${X:-<(mark 101)}]]}\"",
	"a=(1); b=(0); echo $(( a[b[${X:-<(mark 101)}]] ))",
	"X=abc; echo ${X:1:a[${Y:-<(mark 101)}]}",
	"a=(1); (( ${a[${X:-<(mark 101)}]} ))",
	"(( a[\"${X:-<(mark 101)}\"] ))",
	// The offset and length of ${X:offset:length} are arithmetic.
	"X=abc; echo ${X:1:${Y:-<(mark 101)}}",
	"X=abc; echo ${X:${Y:-<(mark 101)}}",
	"a=(1); echo ${a[@]:${Y:-<(mark 101)}}",
	// A line continuation between < and (.
	"cat ${X:-<\\\n(mark 101)}",
	"cat ${X:-<\\\n\\\n(mark 101)}",
	"X=abc; cat ${X/a/<\\\n(mark 101)}",
	"cat ${X:-<\\\\\n(mark 101)}",
}

func TestFindParamPatternProcessSubstitution(t *testing.T) {
	none := []string{}
	want := map[string][]string{
		"X=abc; echo ${X/<(mark 101)/<(mark 102)}":            {"101", "102"},
		"X=abc; echo ${X/a/<(mark 101)>(mark 102)}":           {"101", "102"},
		"bash <<< ${X:-'<(mark 101)'<(mark 102)}":             {"101", "102"},
		"X=abc; echo ${X/a/\"<(mark 101)\"}":                  none,
		"X=abc; echo ${X/a/'<(mark 101)'}":                    none,
		"X=abc; echo ${X/a/\\<(mark 101)}":                    none,
		"X=abc; echo \"${X/a/\"<(mark 101)\"}\"":              none,
		"X=abc; echo \"${X/a/\\<(mark 101)}\"":                none,
		"X=abc; echo ${X/a/\"${Y:-<(mark 101)}\"}":            none,
		"X=abc; cat <<'EOF'\n${X%<(mark 101)}\nEOF":           none,
		"X=1; echo \"${X:+<(mark 101)}\"":                     none,
		"cat ${X:-x\"<(mark 101)\"}":                          none,
		"a=(1); (( ${a[${X:-<(mark 101)}]} ))":                none,
		"(( a[\"${X:-<(mark 101)}\"] ))":                      none,
		"X=abc; echo ${X:1:${Y:-<(mark 101)}}":                none,
		"X=abc; echo ${X:${Y:-<(mark 101)}}":                  none,
		"a=(1); echo ${a[@]:${Y:-<(mark 101)}}":               none,
		"cat ${X:-<\\\\\n(mark 101)}":                         none,
		"X=abc; bash <<EOF\necho \"${X/a/<(mark 101)}\"\nEOF": {"101"},
	}
	checkMarkCalls(t, paramPatternCases, want)
}

func TestFindParamPatternProcessSubstitutionMatchesBash(t *testing.T) {
	compareMarkRunsWithBash(t, paramPatternCases)
}

func TestFindParamPatternProcessSubstitutionContext(t *testing.T) {
	checkOperandCalls(t, "kill", []operandCall{
		{src: "X=abc; while :; do echo ${X/a/<(kill 101)}; done", loop: true, line: 1, raw: "kill 101"},
		{src: "X=abc; echo \"${X/a/<(kill 101)}\" &", background: true, line: 1, raw: "kill 101"},
		{src: "X=abc; bash <<EOF\necho ${X/a/<(kill 101)}\nEOF", line: 2, raw: "kill 101"},
		{src: "X=abc; bash <<< \"${X/<(echo a/b\nkill 101)/y}\"", line: 2, raw: "kill 101"},
		{src: "(( a[${X:-<(kill 101)}] ))", line: 1, raw: "kill 101"},
		{src: "echo ${X:-<\\\n(kill 101)}", line: 2, raw: "kill 101"},
		{src: "bash -c \"${X:-<(kill 101)}\"", via: []string{"bash", "-c"}, line: 1, raw: "kill 101"},
		{src: "bash <<< ${X:-'<(kill 101)'}", via: []string{"bash"}, line: 1, raw: "kill 101"},
		{src: "bash <<< ${X:-\"${Y:-<(kill 101)}\"}", via: []string{"bash"}, line: 1, raw: "kill 101"},
	})
}

// paramOperandBoundCases are operands past the bounds on the ends tried one
// by one and on the depth of nested scripts, which bash runs.
var paramOperandBoundCases = []string{
	"cat ${X:-<(echo " + strings.Repeat("\\) ", maxOperandProcSubstEnds+1) + "; mark 101)}",
	"cat ${X:-<(echo #" + strings.Repeat(")", maxOperandProcSubstEnds+1) + "\nmark 101)}",
	"cat ${X:-<(echo #" + strings.Repeat(")", 4*maxOperandProcSubstEnds) + "\nmark 101)}",
	"cat ${X:-<(case a in " + strings.Repeat("a) ;; ", maxOperandProcSubstEnds+1) + "esac; mark 101)}",
	"X=abc; cat \"${X/a/<(echo #" + strings.Repeat(")", maxOperandProcSubstEnds+1) + "\nmark 101)}\"",
	"cat " + strings.Repeat("${X:-<(cat ", maxNestedScripts) + "<(mark 101)" + strings.Repeat(")}", maxNestedScripts),
}

func TestFindParamOperandProcessSubstitutionBounds(t *testing.T) {
	for _, src := range paramOperandBoundCases {
		calls, err := Find(src, "mark")
		if err != nil {
			t.Errorf("%q: %v", src, err)
			continue
		}
		if got := markArgs(calls); !slices.Equal(got, []string{"101"}) {
			t.Errorf("%q: mark calls %v, want [101]", src, got)
		}
	}
}

// deepOperandCases nest process substitutions in parameter operands deeper
// than the nested scripts go; bash runs the innermost call.
func deepOperandCases() []string {
	var cases []string
	for _, n := range []int{maxNestedScripts + 1, maxNestedScripts + 2, maxNestedScripts + 8} {
		cases = append(cases,
			"cat "+strings.Repeat("${X:-<(cat ", n)+"<(mark 101)"+strings.Repeat(")}", n),
			"bash <<< "+strings.Repeat("${X:-<(cat ", n)+"<(mark 101)"+strings.Repeat(")}", n),
			"X=abc; cat "+strings.Repeat("${X/a/<(cat ", n)+"<(mark 101)"+strings.Repeat(")}", n))
	}
	return cases
}

// TestFindParamOperandProcessSubstitutionTooDeep checks that a call nested
// deeper than the nested scripts go is not missed silently: the depth error
// tells it may be missing.
func TestFindParamOperandProcessSubstitutionTooDeep(t *testing.T) {
	cases := deepOperandCases()
	cases = append(cases, "X=abc; cat "+strings.Repeat("${X/a/<(cat ", 3000)+"<(mark 101)"+strings.Repeat(")}", 3000))
	for _, src := range cases {
		calls, err := Find(src, "mark")
		if len(markArgs(calls)) == 0 && (err == nil || !strings.Contains(err.Error(), fmt.Sprintf("nested script depth exceeds %d", maxNestedScripts))) {
			t.Errorf("%.60q…: no mark call and error %v, want the depth error", src, err)
		}
	}
}

func TestFindParamOperandProcessSubstitutionTooDeepRunsInBash(t *testing.T) {
	cases := deepOperandCases()
	ran := bashMarkRuns(t, cases)
	for i, src := range cases {
		if !slices.Equal(ran[i], []string{"101"}) {
			t.Errorf("%.60q…: bash ran mark %v, want [101]", src, ran[i])
		}
	}
}

func TestFindParamOperandProcessSubstitutionBoundsMatchBash(t *testing.T) {
	compareMarkRunsWithBash(t, paramOperandBoundCases)
}

// TestParamOperandProcessSubstitutionArgStatic checks that a call in a process
// substitution of a parameter operand, parsed on its own, has static words
// only where the script around it and its own text both allow, as a process
// substitution the parser reads has.
func TestParamOperandProcessSubstitutionArgStatic(t *testing.T) {
	for _, tc := range []struct {
		src    string
		static bool
	}{
		{"echo <(mark 1)", true},
		{"echo ${X:-<(mark 1)}", true},
		{"X=abc; echo \"${X/a/<(mark 1)}\"", true},
		{"echo ${X:-<(echo ${Y:-<(mark 1)})}", true},
		{"f() { :; }; echo <(mark 1)", false},
		{"f() { :; }; echo ${X:-<(mark 1)}", false},
		{"shopt -s expand_aliases; alias mark='mark 2'; echo ${X:-<(mark 1)}", false},
		{"echo ${X:-<(shopt -s expand_aliases; alias mark='mark 2'\nmark 1)}", false},
		{"f() { :; }; echo ${X:-<(echo ${Y:-<(mark 1)})}", false},
		{"echo <(f() ( :; ); mark 1)", false},
		{"echo ${X:-<(f() ( :; ); mark 1)}", false},
		{"X=abc; echo \"${X/a/<(f() ( :; ); mark 1)}\"", false},
		{"echo ${X:-<(echo; f() ( :; ); mark 1)}", false},
		{"echo <(echo `echo \\`mark 1\\``)", false},
		{"echo ${X:-<(echo `echo \\`mark 1\\``)}", false},
		{"echo ${X:-<(echo; echo `echo \\`mark 1\\``)}", false},
	} {
		calls, err := Find(tc.src, "mark")
		if err != nil {
			t.Fatalf("%q: %v", tc.src, err)
		}
		var got []bool
		for _, call := range calls {
			if slices.Equal(call.Args, []string{"1"}) {
				got = append(got, call.ArgStatic(0))
			}
		}
		if !slices.Equal(got, []bool{tc.static}) {
			t.Errorf("%q: ArgStatic(0) of mark 1 = %v, want %v", tc.src, got, tc.static)
		}
	}
}
