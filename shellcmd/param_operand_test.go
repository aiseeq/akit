package shellcmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// paramOperandCases are commands with <(…) or >(…) in the operand of a
// parameter expansion. X and Y are unset; mark is the command whose runs are
// counted. Where a substitution writes before it runs mark, cat reads it:
// echo would leave the pipe unread, and the write could end the subshell.
var paramOperandCases = []string{
	"echo ${X:-<(mark 101)}",
	"echo ${X-<(mark 101)}",
	"echo ${X:=<(mark 101)}",
	"echo ${X=<(mark 101)}",
	"echo ${X:?<(mark 101)}",
	"X=1; echo ${X:+<(mark 101)}",
	"X=; echo ${X+<(mark 101)}",
	"X=ab; echo ${X#<(mark 101)}",
	"echo ${X:->(mark 101)}",
	"${X-<(mark 101)}''",
	"${X-<(mark 101)} \"`<<5`\"",
	// A command substitution inside the process substitution.
	"cat ${X:-<(echo $(mark 101); mark 102)}",
	// Several process substitutions, and text and a command substitution beside them.
	"echo ${X:-<(mark 101) <(mark 102)}",
	"echo ${X:-<(mark 101)<(mark 102)}",
	"echo ${X:-}${Y:-<(mark 101)}",
	"echo ${X-a)<(mark 101)}",
	// A process substitution inside one: the inner one runs once.
	"cat ${X-<(cat <(mark 101))}",
	"cat ${X-<(echo \"a\" <(mark 101))}",
	// <( in a comment of the substitution, after a quoted part, is text.
	"cat ${X-<(echo \"a\" # <(case\nmark 101)}",
	"echo ${X:-a<(mark 101)b$(mark 102)c>(mark 103)}",
	"cat ${X-<(echo ')'; mark 101)}",
	"cat ${X-<(echo \")\"; mark 101)}",
	"echo ${X-<(case a in a) mark 101;; esac)}",
	// A script only the parser's own preprocessing reads: a comment and a
	// negation continued onto the next lines.
	"cat ${X:-<(true # c\\\nmark 101\n! \\\n# c\\\nmark 102\n)}",
	"cat ${X-<(echo\nmark 101)}",
	"echo ${X-<(echo ${Y-<(mark 101)})}",
	"echo ${X-${Y-<(mark 101)}}",
	// Quoted or escaped, <(…) is text.
	"echo \"${X:-<(mark 101)}\"",
	"echo ${X:-\"<(mark 101)\"}",
	"echo ${X:-'<(mark 101)'}",
	"echo ${X:-\\<(mark 101)}",
	"echo ${X-\"${Y-<(mark 101)}\"}",
	"echo $(( ${X-<(mark 101)} ))",
	"(( ${X-<(mark 101)} ))",
	// Back quotes in double quotes run a command line of their own.
	"echo \"`echo ${X:-<(mark 101)}`\"",
	"echo \"$(echo ${X:-<(mark 101)})\"",
	"x=${X-<(mark 101)}",
	"[[ -n ${X-<(mark 101)} ]]",
	"case ${X-<(mark 101)} in *) ;; esac",
	"case x in ${X-<(mark 101)}) ;; esac",
	"let x=${X-<(mark 101)}",
	"for ((i=${X-<(mark 101)}; i<1; i++)); do :; done",
	// The index of an unset element is expanded before the operand.
	"echo ${b[$(mark 101)]-<(mark 102)}",
	"bash <<< ${b[$(mark 101)]-<(mark 102)}",
	"for i in ${X-<(mark 101)}; do :; done",
	"for i in 1; do echo ${X-<(mark 101)}; done",
	"echo ${X-<(mark 101)} & wait",
	"eval ${X-<(mark 101)}",
	"bash -c ${X-<(mark 101)}",
	// The outer shell runs the substitution of an unquoted here-string; the
	// inner one reads its path.
	"cat <<< ${X:-<(mark 101)}",
	"bash <<< ${X:-<(mark 101)}",
	"bash <<< ${X:->(mark 101)}",
	"bash <<< ${X-$(mark 101)<(mark 102)}",
	"bash <<< ${X-$(mark 101)${Y-<(mark 102)}}",
	"bash <<< ${X-<(true $(mark 101); mark 102)}",
	// In double quotes, a heredoc body and a nested here-string the inner
	// shell reads the text and runs it.
	"bash <<< \"${X:-<(mark 101)}\"",
	"bash <<< \"bash <<< \\${X-<(mark 101)}\"",
	"bash <<EOF\necho ${X:-<(mark 101)}\nEOF",
	"bash <<EOF\necho ${X:-<(mark 101)} $(true)\nEOF",
	"bash <<EOF\necho ${X:-${Y:-<(mark 101)}}\nEOF",
	"cat <<EOF\n${X:-<(mark 101)}\nEOF",
	"cat <<EOF\n$(echo ${X-<(mark 101)})\nEOF",
}

func TestFindParamOperandProcessSubstitution(t *testing.T) {
	want := map[string][]string{
		"echo \"${X:-<(mark 101)}\"":                                 nil,
		"echo ${X:-\"<(mark 101)\"}":                                 nil,
		"echo ${X:-'<(mark 101)'}":                                   nil,
		"echo ${X:-\\<(mark 101)}":                                   nil,
		"echo ${X-\"${Y-<(mark 101)}\"}":                             nil,
		"echo $(( ${X-<(mark 101)} ))":                               nil,
		"(( ${X-<(mark 101)} ))":                                     nil,
		"for ((i=${X-<(mark 101)}; i<1; i++)); do :; done":           nil,
		"cat ${X:-<(true # c\\\nmark 101\n! \\\n# c\\\nmark 102\n)}": {"101", "102"},
		"echo ${b[$(mark 101)]-<(mark 102)}":                         {"101", "102"},
		"bash <<< ${b[$(mark 101)]-<(mark 102)}":                     {"101", "102"},
		"cat <<EOF\n${X:-<(mark 101)}\nEOF":                          nil,
		"cat ${X:-<(echo $(mark 101); mark 102)}":                    {"101", "102"},
		"bash <<< ${X-$(mark 101)<(mark 102)}":                       {"101", "102"},
		"bash <<< ${X-$(mark 101)${Y-<(mark 102)}}":                  {"101", "102"},
		"echo ${X:-<(mark 101)<(mark 102)}":                          {"101", "102"},
		"echo ${X:-<(mark 101) <(mark 102)}":                         {"101", "102"},
		"echo ${X:-a<(mark 101)b$(mark 102)c>(mark 103)}":            {"101", "102", "103"},
		"bash <<< ${X-<(true $(mark 101); mark 102)}":                {"101", "102"},
	}
	checkMarkCalls(t, paramOperandCases, want)
}

// checkMarkCalls checks the arguments of the mark calls Find reports in each
// case: those want gives, or 101 alone.
func checkMarkCalls(t *testing.T, cases []string, want map[string][]string) {
	t.Helper()
	for _, src := range cases {
		calls, err := Find(src, "mark")
		if err != nil {
			t.Errorf("%q: %v", src, err)
			continue
		}
		expected, ok := want[src]
		if !ok {
			expected = []string{"101"}
		}
		if got := markArgs(calls); !slices.Equal(got, expected) {
			t.Errorf("%q: mark calls %v, want %v", src, got, expected)
		}
	}
}

func markArgs(calls []Call) []string {
	args := []string{}
	for _, call := range calls {
		args = append(args, strings.Join(call.Args, " "))
	}
	slices.Sort(args)
	return args
}

func TestFindParamOperandProcessSubstitutionMatchesBash(t *testing.T) {
	compareMarkRunsWithBash(t, paramOperandCases)
}

// compareMarkRunsWithBash runs each case in bash and compares the runs of
// mark with the calls Find reports.
func compareMarkRunsWithBash(t *testing.T, cases []string) {
	t.Helper()
	runs := bashMarkRuns(t, cases)
	for i, src := range cases {
		calls, err := Find(src, "mark")
		if err != nil {
			t.Errorf("%q: %v", src, err)
			continue
		}
		if got := markArgs(calls); !slices.Equal(got, runs[i]) {
			t.Errorf("%q: Find reports mark %v, bash ran %v", src, got, runs[i])
		}
	}
}

// bashMarkRuns runs each case in bash with a mark command that only logs its
// arguments, and returns the sorted arguments of the runs of each case.
func bashMarkRuns(t *testing.T, cases []string) [][]string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	stub := "#!/bin/sh\necho \"MARK $*\" >&2\n"
	if err := os.WriteFile(filepath.Join(dir, "mark"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	runs := make([][]string, len(cases))
	for i, src := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, bash, "--norc", "--noprofile", "-c", src)
		cmd.Env = []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + dir}
		cmd.Dir = dir
		var stderr strings.Builder
		cmd.Stderr = &stderr
		_ = cmd.Run()
		timedOut := ctx.Err() != nil
		cancel()
		if timedOut {
			t.Fatalf("%q: bash did not finish", src)
		}
		ran := []string{}
		for line := range strings.SplitSeq(stderr.String(), "\n") {
			if args, ok := strings.CutPrefix(line, "MARK "); ok {
				ran = append(ran, args)
			}
		}
		slices.Sort(ran)
		runs[i] = ran
	}
	return runs
}

func TestFindParamOperandProcessSubstitutionContext(t *testing.T) {
	checkOperandCalls(t, "kill", []operandCall{
		{src: "while :; do echo ${X:-<(kill 101)}; done", loop: true, line: 1, raw: "kill 101"},
		{src: "for i in 1; do\n  echo ${X:-<(echo; kill 101)}\ndone", loop: true, line: 2, raw: "kill 101"},
		{src: "echo ${X:-<(kill 101)} &", background: true, line: 1, raw: "kill 101"},
		{src: "{ echo ${X:-<(kill 101)}; } &", background: true, line: 1, raw: "kill 101"},
		{src: "while ${X:-<(kill 101)}; do :; done", line: 1, raw: "kill 101"},
		{src: "for i in ${X:-<(kill 101)}; do :; done", line: 1, raw: "kill 101"},
		{src: "echo ${X-<(echo\n\nkill 101)}", line: 3, raw: "kill 101"},
		{src: "echo ${X-a\n<(echo; kill 101)}", line: 2, raw: "kill 101"},
		{src: "ssh host echo ${X:-<(kill 101)}", line: 1, raw: "kill 101"},
		{src: "ssh host \"echo ${X:-<(kill 101)}\"", via: []string{"ssh"}, line: 1, raw: "kill 101"},
		{src: "ssh host <<EOF\necho ${X:-<(kill 101)}\nEOF", via: []string{"ssh", "bash"}, line: 2, raw: "kill 101"},
		{src: "bash -c 'echo ${X:-<(kill 101)}'", via: []string{"bash", "-c"}, line: 1, raw: "kill 101"},
		{src: "bash -c 'echo ${X:-<(kill 101)}' &", via: []string{"bash", "-c"}, background: true, line: 1, raw: "kill 101"},
		{src: "bash <<< ${X:-<(kill 101)}", line: 1, raw: "kill 101"},
		{src: "bash <<< \"${X:-<(kill 101)}\"", via: []string{"bash"}, line: 1, raw: "kill 101"},
		{src: "while :; do bash <<EOF\necho ${X:-<(kill 101)}\nEOF\ndone", via: []string{"bash"}, loop: true, line: 2, raw: "kill 101"},
	})
}

// operandCall is the one call of a command a context test expects.
type operandCall struct {
	src              string
	via              []string
	loop, background bool
	line             int
	raw              string
	// noOffset allows a call whose offset in src is unknown.
	noOffset bool
}

// checkOperandCalls checks that Find reports one call of name in each case,
// as the case expects.
func checkOperandCalls(t *testing.T, name string, cases []operandCall) {
	t.Helper()
	for _, tc := range cases {
		calls, err := Find(tc.src, name)
		if err != nil {
			t.Fatalf("%q: %v", tc.src, err)
		}
		if len(calls) != 1 {
			t.Fatalf("%q: %s calls = %+v, want one", tc.src, name, calls)
		}
		call := calls[0]
		if !slices.Equal(call.Via, tc.via) && len(call.Via)+len(tc.via) > 0 || call.Loop != tc.loop || call.Background != tc.background || call.Line != tc.line || call.Raw != tc.raw {
			t.Fatalf("%q: %s call = %+v, want via %v, loop %v, background %v, line %d, raw %q", tc.src, name, call, tc.via, tc.loop, tc.background, tc.line, tc.raw)
		}
		if (call.Offset >= 0 || !tc.noOffset) && (call.Offset < 0 || !strings.HasPrefix(tc.src[call.Offset:], tc.raw)) {
			t.Fatalf("%q: %s offset %d does not point at %q", tc.src, name, call.Offset, tc.raw)
		}
	}
}

func TestFindParamOperandProcessSubstitutionErrors(t *testing.T) {
	// Every closing parenthesis ends a case pattern: the substitution
	// never closes before the operand does.
	open := "echo ${X-<(case a in " + strings.Repeat("a) ;; ", maxOperandProcSubstEnds+1) + "}\n"
	for _, tc := range []struct{ src, where, why string }{
		{"echo ${X-<(}\n", "1:10:", "not closed"},
		{"true\necho ${X-<(}\n", "2:10:", "not closed"},
		{"echo ${X-a\n<(}\n", "2:1:", "not closed"},
		{"echo ${X-<(case a in a) ;; }\n", "1:10:", "not closed"},
		{open, "1:10:", "not closed"},
		// An error of a script nested in the substitution.
		{"echo ${X-<(bash -c 'if')}\n", "", "`if` must be followed"},
	} {
		calls, err := Find(tc.src, "echo")
		if err == nil {
			t.Fatalf("%q: no error, calls %+v; want an error for the unclosed substitution", tc.src, calls)
		}
		if !strings.Contains(err.Error(), tc.where) || !strings.Contains(err.Error(), tc.why) {
			t.Fatalf("%q: error %v, want %q at %q", tc.src, err, tc.why, tc.where)
		}
		// The parts of the operand are still walked.
		if len(calls) != 1 {
			t.Fatalf("%q: calls %+v, want the echo", tc.src, calls)
		}
	}
}
