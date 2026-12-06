package shellcmd

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type killWant struct {
	via  []string
	line int
}

func checkKills(t *testing.T, src string, want []killWant) {
	t.Helper()
	calls, err := Find(src, "kill")
	if err != nil {
		t.Fatalf("Find(%q) error: %v", src, err)
	}
	var got, exp []string
	for _, call := range calls {
		got = append(got, fmt.Sprintf("%v@%d", call.Via, call.Line))
	}
	for _, w := range want {
		exp = append(exp, fmt.Sprintf("%v@%d", w.via, w.line))
	}
	if !reflect.DeepEqual(got, exp) {
		t.Errorf("Find(%q) kills = %v; want %v", src, got, exp)
	}
}

// A function body takes the stdin of each place it is called from, not only of
// its last call.
func TestFunctionStdinPerCallSite(t *testing.T) {
	sshBash := []string{"ssh", "bash"}
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"heredoc call then null call", "f() { ssh host bash; }; f <<'EOF'\nkill 1\nEOF\nf </dev/null", []killWant{{sshBash, 2}}},
		{"null call then heredoc call", "f() { ssh host bash; }; f </dev/null; f <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"local shell, heredoc then null", "f() { bash; }; f <<'EOF'\nkill 1\nEOF\nf </dev/null", []killWant{{[]string{"bash"}, 2}}},
		{"two heredoc calls", "f() { bash; }; f <<'A'\nkill 1\nA\nf <<'B'\nkill 2\nB", []killWant{{[]string{"bash"}, 2}, {[]string{"bash"}, 5}}},
		{"call from another function", "h() { g; }; g() { ssh host bash; }; h <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"call from another function, then null", "h() { g; }; g() { ssh host bash; }; h <<'EOF'\nkill 1\nEOF\nh </dev/null", []killWant{{sshBash, 2}}},
		{"remote plain call then null call", "ssh host 'f() { bash -s; }; f; f </dev/null' <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"remote null call then plain call", "ssh host 'f() { bash -s; }; f </dev/null; f' <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"remote call from another function", "ssh host 'h() { g; }; g() { bash -s; }; h; h </dev/null' <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"redirection around the definition", "{ f() { ssh host bash; }; } </dev/null; f <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"remote command, two heredoc calls", "f() { ssh host 'bash -s'; }; f <<'A'\nkill 1\nA\nf <<'B'\nkill 2\nB", []killWant{{sshBash, 2}, {sshBash, 5}}},
		{"redirection around the calling function's definition", "{ h() { g; }; } </dev/null; g() { ssh host bash; }; h <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"recursive call brings its own stdin", "f() { if [ \"$1\" ]; then f <<'EOF'\nkill 1\nEOF\nfi; ssh host bash; }; f x </dev/null", []killWant{{sshBash, 2}}},
		{"script descriptor read for each call", "f() { bash /dev/fd/3 3<<'EOF'\nkill 1\nEOF\n}; f <<'A'\nx\nA\nf </dev/null", []killWant{{[]string{"bash"}, 2}}},
		{"every call gets data", "f() { ssh host bash; }; f </dev/null; f </dev/null; cat <<'EOF'\nkill 1\nEOF", nil},
		{"remote every call gets data", "ssh host 'f() { bash -s; }; f </dev/null; f </dev/null' <<'EOF'\nkill 1\nEOF", nil},
		{"mutually recursive functions", "f() { if [ \"$1\" ]; then g; fi; }; g() { f; ssh host bash; }; f x <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"recursive function", "f() { if [ \"$1\" ]; then f </dev/null; ssh host bash; fi; }; f x <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// With -a or --arg-file xargs reads its arguments from the file, and the
// command it runs inherits its stdin; -o gives the command the terminal.
func TestXargsArgFileChildInheritsStdin(t *testing.T) {
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"-a FILE", "xargs -a FILE ssh host bash <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"xargs", "ssh", "bash"}, 2}}},
		{"-aFILE", "xargs -aFILE ssh host bash <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"xargs", "ssh", "bash"}, 2}}},
		{"-ra FILE", "xargs -ra FILE ssh host bash <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"xargs", "ssh", "bash"}, 2}}},
		{"--arg-file FILE", "xargs --arg-file FILE ssh host bash <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"xargs", "ssh", "bash"}, 2}}},
		{"--arg-file=FILE", "xargs --arg-file=FILE ssh host bash <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"xargs", "ssh", "bash"}, 2}}},
		{"remote -a", "ssh host 'xargs -a /dev/null bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"ssh", "xargs", "bash"}, 2}}},
		{"remote --arg-file=", "ssh host 'xargs --arg-file=/dev/null bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"ssh", "xargs", "bash"}, 2}}},
		{"no arg file", "xargs ssh host bash <<'EOF'\nkill 1\nEOF", nil},
		{"arg file named by -d value", "xargs -d -a ssh host bash <<'EOF'\nkill 1\nEOF", nil},
		{"arg file and open tty", "xargs -a FILE -o ssh host bash <<'EOF'\nkill 1\nEOF", nil},
		{"remote no arg file", "ssh host 'xargs bash -s' <<'EOF'\nkill 1\nEOF", nil},
		{"remote arg file from an expansion, then open tty", "ssh host 'xargs -a \"$list\" -o bash -s' <<'EOF'\nkill 1\nEOF", nil},
		{"remote arg file from an expansion", "ssh host 'xargs -a \"$list\" bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"ssh", "xargs", "bash"}, 2}}},
		{"remote arg file and open tty", "ssh host 'xargs -o -a /dev/null bash -s' <<'EOF'\nkill 1\nEOF", nil},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// exec without a command redirects the shell's own descriptors for the
// commands after it in the same list.
func TestExecRedirectionSetsStdinOfLaterCommands(t *testing.T) {
	sshBash := []string{"ssh", "bash"}
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"group exec null", "{ exec 0</dev/null; ssh host bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"group exec null without fd", "{ exec </dev/null; ssh host bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"group exec null, local shell", "{ exec </dev/null; bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"remote exec null", "ssh host 'exec 0</dev/null; bash -s' <<'EOF'\nkill 1\nEOF", nil},
		{"remote exec null in and-list", "ssh host 'exec 0</dev/null && bash -s' <<'EOF'\nkill 1\nEOF", nil},
		{"exec heredoc feeds a later shell", "exec <<'EOF'\nkill 1\nEOF\nbash", []killWant{{[]string{"bash"}, 2}}},
		{"exec heredoc feeds a later ssh", "exec <<'EOF'\nkill 1\nEOF\nssh host bash", []killWant{{sshBash, 2}}},
		{"exec after the shell", "{ ssh host bash; exec 0</dev/null; } <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"exec of another fd", "{ exec 3</dev/null; ssh host bash; } <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"exec in a subshell", "{ ( exec 0</dev/null ); ssh host bash; } <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"exec in a pipeline", "{ exec 0</dev/null | true; ssh host bash; } <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"exec in background", "{ exec 0</dev/null & ssh host bash; } <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"exec in an if may restore stdin", "{ exec 3<&0 0</dev/null; if true; then exec 0<&3; fi; ssh host bash; } <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"exec in a function body", "f() { exec 0</dev/null; ssh host bash; }; f <<'EOF'\nkill 1\nEOF", nil},
		{"remote exec in a subshell", "ssh host '( exec 0</dev/null ); bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// A backslash-newline in an unquoted here-document is removed before the
// shell reads the body; a call after it keeps the line it has in the source.
func TestHeredocContinuationKeepsSourceLine(t *testing.T) {
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"local shell", "bash <<EOF\necho ok; \\\nkill 1\nEOF", []killWant{{[]string{"bash"}, 3}}},
		{"ssh", "ssh host bash <<EOF\necho ok; \\\nkill 1\nEOF", []killWant{{[]string{"ssh", "bash"}, 3}}},
		{"two continuations", "bash <<EOF\necho ok; \\\n\\\nkill 1\nEOF", []killWant{{[]string{"bash"}, 4}}},
		{"call after the continued line", "bash <<EOF\necho a \\\nb\nkill 1\nEOF", []killWant{{[]string{"bash"}, 4}}},
		{"quoted delimiter", "bash <<'EOF'\necho ok; \\\nkill 1\nEOF", []killWant{{[]string{"bash"}, 3}}},
		{"here-string", "bash <<< \"echo ok; \\\nkill 1\"", []killWant{{[]string{"bash"}, 2}}},
		{"ssh here-string", "ssh host bash <<< \"echo ok; \\\nkill 1\"", []killWant{{[]string{"ssh", "bash"}, 2}}},
		{"after a script line", "echo start\nbash <<EOF\necho ok; \\\nkill 1\nEOF", []killWant{{[]string{"bash"}, 4}}},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// A shell in a function that is never called still has its script input
// judged from its own redirections.
func TestUncalledFunctionShellKeepsScriptInput(t *testing.T) {
	calls, err := Calls("f() { bash /dev/stdin; }; true </dev/null")
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if call.Name == "bash" {
			if !call.ScriptInput {
				t.Errorf("bash ScriptInput = false, want true: %#v", call)
			}
			return
		}
	}
	t.Fatalf("no bash call in %#v", calls)
}

// A function body that calls a function never started from outside it does
// not run: its calls get no stdin.
func TestFunctionCalledOnlyFromItsOwnBody(t *testing.T) {
	checkKills(t, "f() { ssh host bash; f <<'EOF'\nkill 1\nEOF\n}", nil)
}

// A shell whose script is the same body for every stdin of its function
// reads that body once.
func TestFunctionShellScriptParsedOnce(t *testing.T) {
	src := "f() { bash /dev/fd/3 3<<'EOF'\nkill 1\nEOF\n}; f <<'A'\nx\nA\nf </dev/null"
	budget := newNestedParseBudget(len(src))
	budget.trackWork = true
	var calls []Call
	if err := parseWithBudget(src, 0, nil, make(map[string]string), &calls, budget); err != nil {
		t.Fatalf("parse = %v", err)
	}
	if got := budget.parsedShells["kill 1\n"]; got != 1 {
		t.Fatalf("script parsed %d times; want once (%v)", got, budget.parsedShells)
	}
}

// An exec whose redirection fails leaves the descriptor as it was, and a
// shell that is not POSIX goes on: only a source that surely opens replaces
// stdin for the commands after it.
func TestFailedExecKeepsStdin(t *testing.T) {
	bash, sshBash := []string{"bash"}, []string{"ssh", "bash"}
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"missing file", "{ exec 0</nonexistent/x; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"file from an expansion", "{ exec 0<\"$nofile\"; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"missing file before ssh", "{ exec 0<missing.txt; ssh host bash; } <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"remote file from an expansion", "ssh host 'exec 0<\"$IN\"; bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"in a function body", "f() { exec 0</no/such; bash; }; f <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of a closed descriptor", "{ exec 0<&7; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of the caller's descriptor", "f() { exec 0<&3; bash; }\n{ exec 3<&0; f; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 3}}},
		{"copy of a descriptor set before the call", "{ exec 4<&0; f() { exec 0<&4; bash; }; f </dev/null; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of a descriptor after a failed open", "{ exec 3</no/such; exec 0<&3; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"failed exec after or, at the end of a line", "{ false || exec 0</no/such\nbash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 3}}},
		{"exec that may not run", "exec <<'EOF'\nkill 1\nEOF\nif false; then exec </dev/null; fi; bash", []killWant{{bash, 2}}},
		{"copy of an open descriptor", "{ exec 3</dev/null; exec 0<&3; bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"closed stdin", "{ exec 0<&-; bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"exec in a group", "{ { exec </dev/null; }; bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"descriptor number with a leading zero", "{ exec 00</dev/null; bash; } <<'EOF'\nkill 1\nEOF", nil},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// A chain of functions that each call the next with a here-document gives
// the shell at the end every body once, without running out of budget.
func TestFunctionChainReadsEveryBodyOnce(t *testing.T) {
	const n = 1000
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "f%d() { true; f%d; f%d <<'E%d'\nkill %d\nE%d\n}\n", i, i+1, i+1, i, i, i)
	}
	fmt.Fprintf(&b, "f%d() { bash; }\nf0 </dev/null\n", n)
	calls, err := Find(b.String(), "kill")
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	if len(calls) != n {
		t.Fatalf("got %d kill calls; want %d", len(calls), n)
	}
}

// exec in a list the shell may leave early, or not reach, may or may not have
// set a descriptor; one in a subshell, a pipeline or a substitution sets it
// for that only.
func TestExecInNestedLists(t *testing.T) {
	bash := []string{"bash"}
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"copy of a descriptor after closing it", "{ exec 3<&-; exec 0<&3; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of a descriptor from an expansion", "{ exec 0<&$fd; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"statement copy of the caller's descriptor", "f() { bash 0<&3; }; f 3<<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec in a group with its own stdin", "{ { exec 0</dev/null; } </dev/null; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec in a for loop", "{ exec 3<&0 0</dev/null; for i in 1; do exec 0<&3; done; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec in a while condition", "{ exec 3<&0 0</dev/null; while exec 0<&3; do break; done; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec in a case item", "{ exec 3<&0 0</dev/null; case x in x) exec 0<&3;; esac; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec after and", "{ exec 3<&0 0</dev/null; true && exec 0<&3; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec in a timed group", "{ exec 3<&0 0</dev/null; time { exec 0<&3; }; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec in elif", "{ exec 3<&0 0</dev/null; if false; then :; elif true; then exec 0<&3; fi; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"exec after or, at the end of a line", "{ exec 3<&0 0</dev/null; false || exec 0<&3\nbash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 3}}},
		{"group after or, at the end of a line", "{ exec 3<&0 0</dev/null; false || {\nexec 0<&3\n}\nbash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 5}}},
		{"timed exec at the end of a line", "{ exec 3<&0 0</dev/null; time exec 0<&3\nbash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 3}}},
		{"exec in a group in a pipeline", "{ { exec 0</dev/null; bash; } | cat; } <<'EOF'\nkill 1\nEOF", nil},
		{"exec in a subshell, then a shell", "( exec 0</dev/null; bash ) <<'EOF'\nkill 1\nEOF", nil},
		{"exec in a command substitution", "{ x=$(exec 0</dev/null; bash); } <<'EOF'\nkill 1\nEOF", nil},
		{"exec in a background group", "{ exec 0</dev/null; bash; } <<'EOF' &\nkill 1\nEOF\nwait", nil},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

func TestRangeIndexInnermostMatchesFullScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ranges [][2]int
	}{
		{"nested", [][2]int{{0, 20}, {2, 5}, {6, 15}, {7, 9}, {16, 18}}},
		{"same start", [][2]int{{0, 10}, {0, 4}, {5, 8}}},
		{"same end", [][2]int{{0, 10}, {4, 10}, {6, 10}}},
		{"touching", [][2]int{{0, 5}, {5, 9}, {9, 9}, {9, 12}}},
		{"overlap", [][2]int{{0, 10}, {2, 5}, {4, 12}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var index rangeIndex
			for id, r := range tc.ranges {
				index.add(r[0], r[1], id)
			}
			for offset := -1; offset <= 22; offset++ {
				want := -1
				for id, r := range tc.ranges {
					if r[0] <= offset && offset < r[1] && (want < 0 || r[1]-r[0] < tc.ranges[want][1]-tc.ranges[want][0]) {
						want = id
					}
				}
				if got := index.innermost(offset); got != want {
					t.Errorf("innermost(%d) = %d; want %d", offset, got, want)
				}
			}
		})
	}
}

// A function no call names directly, or one called only from such
// functions, may still run through a name from an expansion: its calls read
// the stdin at its definition.
func TestFunctionStartedThroughExpansion(t *testing.T) {
	bash := []string{"bash"}
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"called through a variable", "{ f() { bash; }; g=f; $g; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"functions calling each other", "{ f() { g; }; g() { bash; f; }; $x; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"closed stdin in such a function", "{ f() { g; }; g() { exec 0<&-; bash; f; }; $x; } <<'EOF'\nkill 1\nEOF", nil},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// Merged stdin sets list each id once, in order, small or large.
func TestStdinSetBuilderMergesWithoutDuplicates(t *testing.T) {
	ids := func(from, to, step int) *stdinSet {
		var set stdinSet
		for id := from; id < to; id += step {
			set.ids = append(set.ids, int32(id))
		}
		return &set
	}
	for _, tt := range []struct {
		name string
		sets []*stdinSet
		want []int
	}{
		{"overlapping", []*stdinSet{ids(1, 4, 2), ids(3, 6, 2)}, []int{1, 3, 5}},
		{"same", []*stdinSet{ids(2, 3, 1), ids(2, 3, 1), ids(0, 1, 1)}, []int{0, 2}},
		{"past the small size", []*stdinSet{ids(0, 60, 1), ids(30, 90, 1)}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var builder stdinSetBuilder
			for _, set := range tt.sets {
				builder.add(set)
			}
			want := tt.want
			if want == nil {
				for id := range 90 {
					want = append(want, id)
				}
			}
			var got []int
			for id := range builder.set().all {
				got = append(got, id)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("merged ids = %v; want %v", got, want)
			}
		})
	}
}

// A shell that reads /dev/stdin as its script, in a function called with
// two here-documents, runs both.
func TestFunctionShellReadsDevStdinOfEachCall(t *testing.T) {
	bash := []string{"bash"}
	checkKills(t, "f() { bash /dev/stdin; }; f <<'A'\nkill 1\nA\nf <<'B'\nkill 2\nB", []killWant{{bash, 2}, {bash, 5}})
}

// The shell applies none of the redirections of an exec when one of them
// fails, output ones too: stdin stays unless every one surely succeeds.
func TestExecWithFailingRedirectionKeepsStdin(t *testing.T) {
	bash, sshBash := []string{"bash"}, []string{"ssh", "bash"}
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"copy of a closed descriptor after it", "{ exec 0</dev/null 3<&7; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of a closed descriptor before it", "{ exec 3<&7 0</dev/null; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"output to a missing directory after it", "{ exec 0</dev/null >/no/dir/f; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"output to a missing directory before it", "{ exec >/no/dir/f 0</dev/null; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"errors to a file from an expansion", "{ exec 0</dev/null 2>\"$nf\"; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"remote errors appended to a log", "ssh host 'exec 0</dev/null 2>>$LOG; bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{sshBash, 2}}},
		{"output and errors to a missing directory", "{ exec 0</dev/null >&/no/dir/f; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of a descriptor that may be closed", "{ exec 3</dev/null; if $c; then exec 3<&-; fi; exec 0<&3; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of a descriptor the caller does not open", "f() { exec 0<&7; bash; }; f <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"errors to /dev/null", "{ exec 0</dev/null 2>/dev/null; bash; } <<'EOF'\nkill 1\nEOF", nil},
		// Standard output may be closed: not followed, so the copy may fail.
		{"errors to standard output", "{ exec 0</dev/null 2>&1; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"here-string on another descriptor", "{ exec 0</dev/null 3<<<x; bash; } <<'EOF'\nkill 1\nEOF", nil},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// A copy of standard output or error may fail as well: the script may have
// closed it. An exec with one keeps stdin as it was, or not.
func TestExecCopyingClosedOutputKeepsStdin(t *testing.T) {
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"standard error closed before", "{ exec 2>&-; exec 0</dev/null >&2; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 2}}},
		{"standard output closed before", "{ exec 1>&-; exec 0</dev/null 2>&1; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 2}}},
		{"standard error closed, then also sent to /dev/null", "{ exec 2>&-; exec 0</dev/null >&2 2>/dev/null; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 2}}},
		{"standard error closed at the top", "exec 2>&-\n{ exec 0</dev/null >&2; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 3}}},
		{"standard error closed before the call", "f() { exec 0</dev/null >&2; bash; }\nexec 2>&-\nf <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 4}}},
		{"standard error closed for the group", "{ exec 0</dev/null >&2; bash; } 2>&- <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 2}}},
		{"remote standard error closed before", "ssh host 'exec 2>&-; exec 0</dev/null >&2; bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"ssh", "bash"}, 2}}},
		{"remote copy of a closed descriptor", "ssh host 'exec 0</dev/null 3<&7; bash -s' <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"ssh", "bash"}, 2}}},
		{"output to a missing directory in a function", "f() { exec 0</dev/null >/no/dir/f; bash; }; f <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 2}}},
		{"remote errors to a missing directory in a function", "ssh host 'f() { exec 2>/no/x 0</dev/null; bash -s; }; f' <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"ssh", "bash"}, 2}}},
		{"standard error closed for the call", "f() { exec 0</dev/null >&2; bash; }; f 2>&- <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"bash"}, 2}}},
		{"standard error closed for the group, then ssh", "{ exec 0</dev/null >&2; ssh host bash; } 2>&- <<'EOF'\nkill 1\nEOF", []killWant{{[]string{"ssh", "bash"}, 2}}},
		{"remote shell with stdin from a closed copy", "exec 3</dev/null\nssh host 'f0() {\nlocal d=$((${d:-0}+1)); [ $d -le 4 ] || return 0\nf0 </dev/null\nexec 2>&-\nbash <<E1\nkill 1\nE1\n}\nf1() {\nlocal d=$((${d:-0}+1)); [ $d -le 4 ] || return 0\nssh host bash <&3\nexec 2>&-\n}\nf2() {\nlocal d=$((${d:-0}+1)); [ $d -le 4 ] || return 0\nf1\nf0 <<E2\nkill 2\nE2\n}\nf3() {\nlocal d=$((${d:-0}+1)); [ $d -le 4 ] || return 0\nexec 4<&-\n}\nf0 <&3\nexec 0</dev/null >&2\nssh host bash\n' <<'TOP'\nkill 3\nTOP", []killWant{{[]string{"ssh", "bash"}, 7}, {[]string{"ssh", "ssh", "bash"}, 30}}},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}

// Output redirections set descriptors too: a copy of one the script opened
// surely succeeds, and one of a descriptor it closed may fail.
func TestExecTracksOutputDescriptors(t *testing.T) {
	bash := []string{"bash"}
	for _, tt := range []struct {
		name, src string
		want      []killWant
	}{
		{"copy of a descriptor closed for writing", "{ exec 3</dev/null; exec 3>&-; exec 0<&3; bash; } <<'EOF'\nkill 1\nEOF", []killWant{{bash, 2}}},
		{"copy of standard error sent to /dev/null by &>", "{ exec &>/dev/null; exec 0</dev/null >&2; bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"copy of standard error sent to /dev/null by >&", "{ exec >&/dev/null; exec 0</dev/null >&2; bash; } <<'EOF'\nkill 1\nEOF", nil},
		{"copy of standard error after closing standard output", "{ exec 2>/dev/null; exec >&-; exec 0</dev/null >&2; bash; } <<'EOF'\nkill 1\nEOF", nil},
	} {
		t.Run(tt.name, func(t *testing.T) { checkKills(t, tt.src, tt.want) })
	}
}
