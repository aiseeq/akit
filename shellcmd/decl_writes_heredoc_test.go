package shellcmd

import (
	"strings"
	"testing"
)

// commandNamed returns the name of the call whose only argument is arg.
func commandNamed(t *testing.T, src, arg string) string {
	t.Helper()
	calls, err := Calls(src)
	if err != nil {
		t.Fatalf("Calls(%q): %v", src, err)
	}
	for _, call := range calls {
		if len(call.Args) == 1 && call.Args[0] == arg {
			return call.Name
		}
	}
	t.Fatalf("Calls(%q) = %+v: no call with argument %q", src, calls, arg)
	return ""
}

// A command that writes a variable leaves no earlier value for a command word to resolve to: Bash runs zk or
// fails here, never zr.
func TestWrittenVariableIsNotResolvedToEarlierValue(t *testing.T) {
	for _, write := range []string{
		"export D=zk",
		"declare D=zk",
		"typeset D=zk",
		"readonly D=zk",
		"export -n D=zk",
		"declare -x D=zk",
		"declare D+=x",
		"read D <<< zk",
		"mapfile -t D <<< zk",
		"readarray -t D <<< zk",
		"unset D",
		"printf -v D zk",
		"let D=1",
		"((D=1))",
		"for D in zk; do :; done",
		"getopts a D",
		"declare -n D=E; E=zk",
		"command export D=zk",
		"builtin declare D=zk",
		"eval 'export D=zk'",
		"eval 'read D <<< zk'",
		"exec {D}>/dev/null",
		"coproc D { :; }",
		"wait -p D",
		"f() { read D; }; f <<< zk",
		"R=read; $R D <<< zk",
		"a[D=1]=y",
		": ${a[D=1]}",
		"set -o posix; D=zk :",
		"set -o posix; D=zk export E=1",
	} {
		src := "D=zr; " + write + "; $D x"
		if name := commandNamed(t, src, "x"); name == "zr" {
			t.Errorf("Calls(%q) runs zr", src)
		}
	}
	// In a function body a declaration makes a new local, unset without a value.
	for _, src := range []string{"f() { D=zr; local D=zk; $D x; }; f", "f() { D=zr; local D; $D x; }; f", "D=zr; f() { declare D; $D x; }; f"} {
		if name := commandNamed(t, src, "x"); name == "zr" {
			t.Errorf("Calls(%q) runs zr", src)
		}
	}
}

// A command that may write a name it does not spell out makes every value unknown.
func TestUnknownWriteForgetsEveryValue(t *testing.T) {
	for _, write := range []string{`eval "$X"`, `command eval "$X"`, `printf -v "$N" x`, "source ./f", ". ./f", `declare "$V"`, `command declare "$V"`, `export "$V"`} {
		src := "D=zr; " + write + "; $D x"
		if name := commandNamed(t, src, "x"); name != "$D" {
			t.Errorf("Calls(%q): command %q, want $D", src, name)
		}
	}
}

// A command that writes other names, only marks a name, or runs in a subshell keeps the value; so does a command
// whose name is unknown, taken for a program.
func TestOtherWritesKeepValue(t *testing.T) {
	for _, src := range []string{
		"D=zr; export D; $D x",
		"D=zr; readonly D; $D x",
		"D=zr; read E <<< y; $D x",
		"D=zr; R=read; $R E <<< y; $D x",
		"D=zr; unset E; $D x",
		"D=zr; declare -a E=(y); $D x",
		"D=zr; declare +x E; $D x",
		"D=zr; \"$HOME\"/bin/t; $D x",
		"D=zr; B=/b; $B/t; $D x",
		"D=zr; ~/t; $D x",
		"D=zr; \"$H/t\"; $D x",
		"D=zr; \"$H\"'/t'; $D x",
		"D=zr; B=/b; $B$C; $D x",
		"D=zr; printf '%s' y; $D x",
		"D=zr; echo $((1 + 2)); $D x",
		"D=zr; $X D=zk; $D x",
		"D=zr; $B/t; $D x",
		"D=zr; $(echo t)/t; $D x",
		"D=zr; (export D=zk); $D x",
		"D=zr; export D=zk | cat; $D x",
		"D=zr; export D=zk & wait; $D x",
		"D=zr; local D=zk; $D x",
		"D=zr; unset -f D; $D x",
		"D=zr; f() { declare D=zk; }; f; $D x",
	} {
		if name := commandNamed(t, src, "x"); name != "zr" {
			t.Errorf("Calls(%q): command %q, want zr", src, name)
		}
	}
	for _, src := range []string{"D=zr; eval D=zk; $D x", "D=zr; A=1 eval D=zk; $D x"} {
		if name := commandNamed(t, src, "x"); name != "zk" {
			t.Errorf("Calls(%q): command %q, want zk", src, name)
		}
	}
}

// Bash ends an unquoted here-document at the first delimiter line, also inside a ${…} the parser goes on with:
// the commands after that line run, so they are reported or the parse fails.
func TestHeredocDelimiterInsideOpenExpansion(t *testing.T) {
	for _, op := range []string{"<<", "<<-"} {
		for _, stop := range []string{"E", "true"} {
			for _, src := range []string{
				"zr\ncat " + op + stop + "\n${x:-\n" + stop + "\nzk 6\n}",
				"cat " + op + stop + "\na ${x:+\n" + stop + "\nzk 6\n}\n",
				"cat " + op + stop + "\n${x#\n" + stop + "\nzk 6\n}\nzr\n",
				"zr; cat " + op + stop + "; zk 1\n${x:-\n" + stop + "\nzk 6\n}\nzr\n",
				"bash <<A\ncat " + op + stop + "\n${x:-\n" + stop + "\nzk 6\n}\nA\nzr\n",
			} {
				// Either outcome is right: zk 6 among the calls, or an error for the whole input.
				calls, err := Find(src, "zk")
				found := false
				for _, call := range calls {
					found = found || strings.Join(call.Args, " ") == "6"
				}
				if err == nil && !found {
					t.Errorf("Find(%q) = %+v without zk 6 and without error", src, calls)
				}
			}
		}
	}
	// A tab before the delimiter ends only <<-: after << the rest is the body.
	calls, err := Calls("cat <<E\n${x:-\n\tE\nzk 6\n}\nzr\n")
	if err != nil || len(calls) != 1 || calls[0].Name != "cat" {
		t.Errorf("Calls = %+v, %v; want only cat", calls, err)
	}
}

// A declaration the running shell always runs itself sets a literal value as an assignment does.
func TestTopLevelDeclarationSetsValue(t *testing.T) {
	for _, write := range []string{
		"export D=zk",
		"declare D=zk",
		"typeset -x D=zk",
		"readonly D=zk",
		"export -n D=zk",
		"declare -g D=zk",
		"{ export D=zk; }",
		"export D=zk || :",
		"export D=zk E",
	} {
		src := "D=zr; " + write + "; $D x"
		if name := commandNamed(t, src, "x"); name != "zk" {
			t.Errorf("Calls(%q): command %q, want zk", src, name)
		}
	}
}

// A declaration that may not run, changes the value it is given or sets an array leaves the value unknown: after
// the first one and a failed redirection Bash still runs zr.
func TestScopedDeclarationSetsNoValue(t *testing.T) {
	for _, write := range []string{
		"[ -z x ] && export D=zk",
		"f() { declare -g D=zk; }; f",
		"export D+=k",
		"declare -i D=1",
		"declare -l D=ZK",
		"declare D=(zk y)",
		"declare D[1]=zk",
		"export D=\"$E\"",
		"export D=zk < /nonexistent/f",
	} {
		src := "D=zr; " + write + "; $D x"
		if name := commandNamed(t, src, "x"); name != "$D" {
			t.Errorf("Calls(%q): command %q, want $D", src, name)
		}
	}
}

// targetName is the name of the last call whose last argument is arg.
func targetName(calls []Call, arg string) string {
	name := ""
	for _, call := range calls {
		if len(call.Args) > 0 && call.Args[len(call.Args)-1] == arg {
			name = call.Name
		}
	}
	return name
}

// Each command runs under the name Bash runs it by, or under a name left unknown where exact is false: a value
// is set after the words of its declaration are expanded, never by a script another shell runs or an eval that
// may not run, never for a name that may be readonly or a word Bash expands further, and a value Bash keeps is
// kept.
func TestDeclaredValuesMatchBash(t *testing.T) {
	checkBashTargets(t, []bashTarget{
		{"D=zr; export D=zk; $D x", "x", "zk", true},
		{"D=zr; declare D=zk; $D x", "x", "zk", true},
		{"D=zr; read D <<< zk; $D x", "x", "zk", false},
		{"D=zr; export D=zk E=$($D y); $D x", "x", "zk", true},
		{"D=zr; export D=zk E=$($D y); $D x", "y", "zr", true},
		{"D=zr; declare D=zk E=`$D y`; $D x", "x", "zk", true},
		{"D=zr; declare D=zk E=`$D y`; $D x", "y", "zr", true},
		{"D=zr; export D=zk; export E=$($D y); $D x", "x", "zk", true},
		{"D=zr; export D=zk; export E=$($D y); $D x", "y", "zk", true},
		{"D=zr; D=zk E=$($D y); $D x", "x", "zk", true},
		{"D=zr; D=zk E=$($D y); $D x", "y", "zk", true},
		{"D=zr; readonly D; export D=zk; $D x", "x", "zr", true},
		{"D=zr; readonly D; export D=zk || :; $D x", "x", "zr", true},
		{"readonly D=zr; declare D=zk; $D x", "x", "zr", true},
		{"D=zr; export \"D=zk\"; $D x", "x", "zk", false},
		{"D=zr; export 'D'=zk; $D x", "x", "zk", false},
		{"D=zr; declare \"D\"=zk; $D x", "x", "zk", false},
		{"D=zr; export D=\"zk\"; $D x", "x", "zk", true},
		{"D=zr; export D='zk'; $D x", "x", "zk", true},
		{"D=zr; export D=z\\k; $D x", "x", "zk", true},
		{"D=zr; \\export D=zk; $D x", "x", "zk", false},
		{"D=zr; 'export' D=zk; $D x", "x", "zk", false},
		{"D=zr; e=export; $e D=zk; $D x", "x", "zk", false},
		{"D=zr; export -- D=zk; $D x", "x", "zk", false},
		{"D=zr; declare -- D=zk; $D x", "x", "zk", false},
		{"D=zr; declare -gx D=zk; $D x", "x", "zk", true},
		{"D=zr; declare -x -- D=zk; $D x", "x", "zk", false},
		{"D=zr; export -p D=zk; $D x", "x", "zk", false},
		{"D=zr; declare -p D=zk; $D x", "x", "zr", true},
		{"D=zr; declare -f D=zk; $D x", "x", "zr", true},
		{"D=zr; declare -F D=zk; $D x", "x", "zr", true},
		{"D=zr; export -f D=zk; $D x", "x", "zr", true},
		{"D=zr; readonly -f D=zk; $D x", "x", "zr", true},
		{"D=zr; declare -t D=zk; $D x", "x", "zk", false},
		{"D=zr; declare -I D=zk; $D x", "x", "zk", false},
		{"D=zr; declare -a D=zk; $D x", "x", "zk", false},
		{"D=zr; declare -A D=zk; $D x", "x", "zk", false},
		{"zk=zr; D=zr; declare -n R=D; R=zk; $D x", "x", "zk", false},
		{"D=zr; declare -n R=D; read R <<< zk; $D x", "x", "zk", false},
		{"D=zr; export D=zk D=yy; $D x", "x", "yy", true},
		{"D=zr; export D=zk; export -n D; $D x", "x", "zk", true},
		{"D=zr; declare -l D=zk; $D x", "x", "zk", false},
		{"D=zr; declare -rx D=zk; $D x", "x", "zk", true},
		{"D=zr; export D=zk 2>/dev/null; $D x", "x", "zk", false},
		{"D=zr; export D=zk </nonexistent/f; $D x", "x", "zr", false},
		{"D=zr; { export D=zk; } </nonexistent/f; $D x", "x", "zr", false},
		{"D=zr; ! export D=zk; $D x", "x", "zk", true},
		{"D=zr; time export D=zk; $D x", "x", "zk", false},
		{"D=zr; export D=zk && export D=yy; $D x", "x", "yy", false},
		{"D=zr; false || export D=zk; $D x", "x", "zk", false},
		{"D=zr; export D=zk; $D x & wait", "x", "zk", true},
		{"D=zr; (export D=zk; $D x); $D y", "x", "zk", false},
		{"D=zr; (export D=zk; $D x); $D y", "y", "zr", true},
		{"D=zr; (read D <<< zk); $D x", "x", "zr", true},
		{"D=zr; echo zk | read D; $D x", "x", "zr", true},
		{"D=zr; shopt -s lastpipe; echo zk | read D; $D x", "x", "zk", false},
		{"D=zr; f() { export D=zk; }; f; $D x", "x", "zk", false},
		{"D=zr; if export D=zk; then $D x; fi; $D y", "x", "zk", false},
		{"D=zr; if export D=zk; then $D x; fi; $D y", "y", "zk", false},
		{"D=zr; if true; then export D=zk; fi; $D x", "x", "zk", false},
		{"D=zr; while read D; do $D x; done <<< zk", "x", "zk", false},
		{"D=zr; case a in a) export D=zk;; esac; $D x", "x", "zk", false},
		{"D=zr; [[ -n x ]] && export D=zk; $D x", "x", "zk", false},
		{"D=zr; x=$(export D=zk); $D x", "x", "zr", true},
		{"D=zr; read -r D <<< zk; $D x", "x", "zk", false},
		{"D=zr; read -a D <<< zk; $D x", "x", "zk", false},
		{"D=zr; read -rd '' D <<< zk; $D x", "x", "zk", false},
		{"D=zr; read -p p D <<< zk; $D x", "x", "zk", false},
		{"REPLY=zr; read <<< zk; $REPLY x", "x", "zk", false},
		{"D=zr; printf -vD zk; $D x", "x", "zk", false},
		{"D=zr; printf -v D -- zk; $D x", "x", "zk", false},
		{"D=zr; unset -f D; $D x", "x", "zr", true},
		{"D=zr; unset -n D; $D x", "x", "zr", false},
		{"D=zr; read D E <<< 'zk y'; $D x", "x", "zk", false},
		{"D=zr; bash -c 'D=zk'; $D x", "x", "zr", true},
		{"D=zr; bash -c 'export D=zk'; $D x", "x", "zr", true},
		{"D=zr; sh -c 'read D'; $D x", "x", "zr", true},
		{"D=zr; eval 'export D=zk'; $D x", "x", "zk", true},
		{"D=zr; eval 'export D=zk' >/nonexistent/f; $D x", "x", "zr", false},
		{"D=zr; eval 'D=zk' & wait; $D x", "x", "zr", true},
		{"D=zr; (eval 'D=zk'); $D x", "x", "zr", true},
		{"D=zr; source /dev/null; $D x", "x", "zr", false},
		{"D=zr; bash <<A\nexport D=zk\nA\n$D x", "x", "zr", true},
		{"D=zr; D=zk true; $D x", "x", "zr", true},
		{"D=zr; D=zk export E=1; $D x", "x", "zr", false},
		{"D=zr; D=zk :; $D x", "x", "zr", true},
		{"set -o posix; D=zr; D=zk :; $D x", "x", "zk", false},
		{"D=zr; D=zk eval :; $D x", "x", "zr", true},
		{"D=; : ${D:=zk}; $D x", "x", "zk", false},
		{"D=; echo ${D:=zk} >/dev/null; $D x", "x", "zk", false},
		{"D=; echo > ${D:=zk}.t; $D x", "x", "zk", false},
		{"D=zr; $X; $D x", "x", "zr", true},
		{"D=zr; \"$X\" y; $D x", "x", "zr", true},
		{"D=zr; X=; $X; $D x", "x", "zr", true},
		{"D=zr; X=read; $X D <<< zk; $D x", "x", "zk", false},
		{"D=zr; command read D <<< zk; $D x", "x", "zk", false},
		{"D=zr; builtin read D <<< zk; $D x", "x", "zk", false},
		{"D=zr; exec 3<<<zk; read -u3 D; $D x", "x", "zk", false},
		{"D=zr; cd / ; $D x", "x", "zr", true},
		{"D=zr; declare D; $D x", "x", "zr", true},
		{"D=zr; local D=zk; $D x", "x", "zr", true},
		{"D=zr; f() { local D=zk; }; f; $D x", "x", "zr", true},
		{"D=zr; f() { local D=zk; $D x; }; f; $D y", "x", "zk", false},
		{"D=zr; f() { local D=zk; $D x; }; f; $D y", "y", "zr", true},
		{"D=zr; f() { declare -g D=zk; }; f; $D x", "x", "zk", false},
		{"D=zr; false && eval \"export D=zk\"; $D x", "x", "zr", true},
		{"D=zr; (eval \"export D=zk\"); $D x", "x", "zr", true},
		{"D=zr; f() { eval \"export D=zk\"; }; $D x", "x", "zr", true},
		{"D=zr; eval \"export D=zk\" | cat; $D x", "x", "zr", true},
		{"D=zr; if false; then eval \"export D=zk\"; fi; $D x", "x", "zr", true},
		{"D=zr; x=$(eval \"export D=zk\"); $D x", "x", "zr", true},
		{"D=zr; bash -c \"eval \\\"export D=zk\\\"; \\$D y\"; $D x", "x", "zr", true},
		{"D=zr; bash -c \"eval \\\"export D=zk\\\"; \\$D y\"; $D x", "y", "zk", true},
		{"D=zr; false && export D=zk; $D x", "x", "zr", false},
		{"D=zr; true || export D=zk; $D x", "x", "zr", false},
		{"D=zr; export D=zk >/nonexistent/f; $D x", "x", "zr", false},
		{"G=zk; declare G; $G x", "x", "zk", true},
		{"G=zk; $X; $G x", "x", "zk", true},
		{"G=zk; \"$CMD\" y; $G x", "x", "zk", true},
		{"G=zk; (export G=zr); $G x", "x", "zk", true},
		{"G=zk; echo | read G; $G x", "x", "zk", true},
		{"G=zk; local G; $G x", "x", "zk", true},
		{"D=zr; export D=$'z\\x6b'; $D x", "x", "zk", false},
		{"D=zr; export D={zk,yy}; $D x", "x", "yy", false},
		{"D=zr; export D=zk\\ yy; $D x", "x", "zk", true},
		{"D=zr; E=zz export D=zk; $D x", "x", "zk", false},
		{"D=zr; D=zz export D=zk; $D x", "x", "zk", false},
		{"D=zr; export D=zk; declare +x D; $D x", "x", "zk", true},
		{"E=zk; D=zr; export D=$E; $D x", "x", "zk", false},
		{"D=zr; { export D=zk; } & wait; $D x", "x", "zr", true},
		{"D=zr; { export D=zk; } | cat; $D x", "x", "zr", true},
		{"D=zr; export D=zk; exec $D x", "x", "zk", false},
		{"D=zr; export D=zk; command $D x", "x", "zk", false},
		{"D=zr; export D=\"zk\"\"\"; $D x", "x", "zk", true},
		{"D=zr; export D=zk\nexport D=yy 2>/dev/null\n$D x", "x", "yy", false},
		{"D=zr\ndeclare D=zk\n$D x", "x", "zk", true},
		{"D=zr; typeset -gx D=zk; $D x", "x", "zk", true},
		{"D=zr; command export D=zk E=$($D y); $D x", "x", "zk", false},
		{"D=zr; command export D=zk E=$($D y); $D x", "y", "zr", true},
		{"D=zr; readonly D=zk E=$($D y); $D x", "x", "zk", true},
		{"D=zr; readonly D=zk E=$($D y); $D x", "y", "zr", true},
		{"D=zr; local D=zk E=$($D y); $D x", "x", "zr", true},
		{"D=zr; local D=zk E=$($D y); $D x", "y", "zr", true},
		{"D=zr; false && eval 'export D=zk'; $D x", "x", "zr", true},
		{"D=zr; (eval 'export D=zk'); $D x", "x", "zr", true},
		{"D=zr; f() { eval 'export D=zk'; }; $D x", "x", "zr", true},
		{"D=zr; eval 'export D=zk' | cat; $D x", "x", "zr", true},
		{"D=zr; x=$(eval 'export D=zk'); $D x", "x", "zr", true},
		{"D=zr; if false; then eval 'export D=zk'; fi; $D x", "x", "zr", true},
		{"D=zr; bash -c \"eval 'export D=zk'; \\$D y\"; $D x", "x", "zr", true},
		{"D=zr; bash -c \"eval 'export D=zk'; \\$D y\"; $D x", "y", "zk", true},
		{"D=zr; trap 'D=zk' USR1; $D x", "x", "zr", false},
		{"D=zr; eval 'D=zk'; $D x", "x", "zk", true},
		{"D=zr; (eval 'read D' <<< zk; $D y); $D x", "x", "zr", true},
		{"D=zr; f() { eval 'declare D'; $D y; }; f; $D x", "x", "zr", true},
		{"D=zr; declare -r D; export D=zk; $D x", "x", "zr", true},
		{"D=zr; eval 'readonly D'; export D=zk; $D x", "x", "zr", true},
		{"D=zr; command readonly D; export D=zk; $D x", "x", "zr", true},
		{"D=zr; f() { readonly D; }; f; export D=zk; $D x", "x", "zr", true},
		{"D=zr; $X D; export D=zk; $D x", "x", "zk", true},
		{"D=zr; readonly E; export D=zk; $D x", "x", "zk", true},
		{"D=zr; export D=$\"zk\"; $D x", "x", "zk", false},
		{"G=zk; typeset G; $G x", "x", "zk", true},
		{"G=zk; declare -x G; $G x", "x", "zk", true},
		{"G=zk; declare -a G; $G x", "x", "zk", true},
		{"G=zk; declare -i G; $G x", "x", "zk", true},
		{"G=zk; echo zr | read G; $G x", "x", "zk", true},
		{"G=zk; (read G <<< zr); $G x", "x", "zk", true},
		{"G=zk; read G <<< zr & wait; $G x", "x", "zk", true},
		{"G=zk; x=$(read G <<< zr); $G x", "x", "zk", true},
		{"G=zk; cat <(read G <<< zr); $G x", "x", "zk", true},
		{"G=zk; shopt -s lastpipe; echo zr | read G; $G x", "x", "zr", false},
		{"G=zk; (read G <<< zr; $G y); $G x", "x", "zk", true},
		{"G=zk; (read G <<< zr; $G y); $G x", "y", "zr", false},
		{"G=zk; echo zr | { read G; $G y; }; $G x", "x", "zk", true},
		{"G=zk; echo zr | { read G; $G y; }; $G x", "y", "zr", false},
		{"G=zk; f() { declare G; $G y; }; f; $G x", "x", "zk", true},
		{"G=zk; f() { local G=zr; }; f; $G x", "x", "zk", true},
		{"G=zk; (unset G); $G x", "x", "zk", true},
		{"G=zk; (eval \"$X\"); $G x", "x", "zk", true},
		{"G=zk; ($X); $G x", "x", "zk", true},
		{"D=zr; R=D; readonly \"$R\"; export D=zk; $D x", "x", "zr", false},
		{"D=zr; E=zr; declare -r D[1]=zk; export E=yy; $E x", "x", "yy", true},
		{"D=zr; export -r D; export D=zk; $D x", "x", "zk", true},
		{"D=zr; export -r D=zk; $D x", "x", "zr", false},
		{"D=zr; declare D=rr; export D=zk; $D x", "x", "zk", true},
		{"D=zr; f() { eval 'local D=zk; $D x'; }; f", "x", "zk", false},
		{"D=zr; f() { eval 'g() { local D=zk; }; $D x'; }; f", "x", "zr", true},
		{"D=zr; f() { :; };declare D; $D x", "x", "zr", true},
		{"D=zr; readonly D; false || export D=zk; $D x", "x", "zr", true},
		{"D=zr; f() { eval \"eval 'export D=zk'\"; }; $D x", "x", "zr", true},
		{"D=zr; true && eval 'D=zk'; $D x", "x", "zk", true},
		{"D=zr; if true; then eval 'D=zk'; fi; $D x", "x", "zk", true},
		{"HOME=zk; export D=~; $D x", "x", "zk", false},
		{"D=zr; : >yy; export D=y?; $D x", "x", "yy", false},
		{"D=zr; export D=y{k,y}; $D x", "x", "yy", false},
		{"D=zr; unset fq D; ${D:-yy} x", "x", "yy", false},
		{"D=zr; export D=zk |& cat; $D x", "x", "zr", true},
		{"D=zr; D=zk printf y; $D x", "x", "zr", true},
		{"D=zr; true 2>/dev/null; $D x", "x", "zr", true},
		{"D=zr; D=zk printf yy; $D x", "x", "zr", true},
		{"D=zr; readonly D; D=zk printf yy; $D x", "x", "zr", true},
		{"rD=zr; declare rD=zk; export rD=yy; $rD x", "x", "yy", true},
		{"D=zr; declare rD; export D=yy; $D x", "x", "yy", true},
		{"D=zr; E=zr; readonly \"D[1]\"; export E=yy; $E x", "x", "yy", true},
		{"D=zr; E=zr; readonly 'D[1]=zk'; export E=yy; $E x", "x", "yy", true},
		{"D=zr; readonly 'D[1]=zk'; export D=yy; $D x", "x", "yy", false},
		{"R=; readonly \"$R\"; D=zr; false || export D=zk; $D x", "x", "zk", false},
		{"D=zr; unset fq D; $D zk x", "x", "zk", false},
		{"export D=zk |& cat; $D yy x", "x", "yy", false},
		{"export D=zk | cat; $D yy x", "x", "yy", false},
		{"(export D=zk); $D yy x", "x", "yy", false},
		{"S=\"zk y\"; eval \"$S\"; $S x", "x", "zk", true},
		{"S=\"zk y\"; eval \"$S\"; $S x", "y", "zk", true},
		{"F=zk; S=zr; eval \"$S y\"; $F x", "x", "zk", true},
		{"F=zk; S=zr; eval \"$S y\"; $F x", "y", "zr", true},
		{"S=\"zk y\"; eval \"$S\"; eval \"$S\" | cat; $S x", "x", "zk", true},
		{"S=\"zk y\"; eval \"$S\"; eval \"$S\" | cat; $S x", "y", "zk", true},
		{"F=zk; eval \"$(echo zr y)\"; $F x", "x", "zk", false},
		{"F=zk; eval \"${X:-zr} y\"; $F x", "x", "zk", false},
		{"F=zk; eval \"${X:-zr} y\"; $F x", "y", "zr", false},
		{"S='F=zr'; F=zk; eval \"$S\"; $F x", "x", "zr", true},
		{"S='export F=zr'; F=zk; eval \"$S\"; $F x", "x", "zr", true},
		{"S='F=zr'; F=zk; eval \"$S\" | cat; $F x", "x", "zk", true},
		{"S='zr y'; F=zk; command eval \"$S\"; $F x", "x", "zk", true},
		{"F=zk; eval \"$(echo F=zr)\"; $F x", "x", "zr", false},
		{"F=zk; eval \"$(echo export F=zr)\"; $F x", "x", "zr", false},
		{"zsh -c 'D=zr; echo | export D=zk; $D x'", "x", "zk", false},
		{"D1=zr; ((D1=1)); $D1 x", "x", "1", false},
		{"D=zr; export D=z{k; $D x", "x", "z{k", true},
		// An eval that may not run makes unknown what its script forgets.
		{"D=zr; if true; then eval 'export D=zk'; fi; $D x", "x", "zk", false},
		{"D=zr; for i in 1; do eval 'export D=zk'; done; $D x", "x", "zk", false},
		{"D=zr; f() { eval 'export D=zk'; }; f; $D x", "x", "zk", false},
		{"D=zr; while true; do eval 'export D=zk'; break; done; $D x", "x", "zk", false},
		{"D=zr; true && eval 'export D=zk'; $D x", "x", "zk", false},
		{"D=zr; f() { eval 'read D'; }; f <<< zk; $D x", "x", "zk", false},
		{"D=zr; if true; then eval 'readonly D'; fi; export D=zk; $D x", "x", "zr", false},
		{"D=zr; f() { eval 'local D=zk'; }; f; $D x", "x", "zr", true},
		{"D=zr; if false; then eval 'export D=zk'; fi; $D x", "x", "zr", true},
		// A readonly declaration that does not act on this shell leaves later writes alone.
		{"D=zr; (readonly D); export D=zk; $D x", "x", "zk", true},
		{"D=zr; (readonly D); read D <<< zk; $D x", "x", "zk", false},
		{"D=zr; f() { readonly D; }; export D=zk; $D x", "x", "zk", true},
		{"D=zr; false && readonly D; export D=zk; $D x", "x", "zk", true},
		{"D=zr; readonly D | cat; export D=zk; $D x", "x", "zk", true},
		{"D=zr; x=$(readonly D); export D=zk; $D x", "x", "zk", true},
		{"D=zr; bash -c \"readonly D\"; export D=zk; $D x", "x", "zk", true},
		{"D=zr; f() { local -r D=yy; }; f; export D=zk; $D x", "x", "zk", true},
		{"D=zr; f() { declare -r D=yy; }; f; export D=zk; $D x", "x", "zk", true},
		{"D=zr; f() { local -r D=yy; $D y; }; f; export D=zk; $D x", "x", "zk", true},
		{"D=zr; f() { local -r D=yy; $D y; }; f; export D=zk; $D x", "y", "yy", false},
		{"D=zr; readonly D & wait; export D=zk; $D x", "x", "zk", true},
		{"D=zr; (readonly D); D=zk; $D x", "x", "zk", true},
		{"D=zr; cat <(readonly D); export D=zk; $D x", "x", "zk", true},
		{"D=zr; eval 'readonly D' | cat; export D=zk; $D x", "x", "zk", true},
		{"D=zr; (eval 'readonly D'); export D=zk; $D x", "x", "zk", true},
		{"D=zr; f() { readonly D; }; f; read D <<< zk; $D x", "x", "zr", true},
		{"D=zr; true && readonly D; export D=zk; $D x", "x", "zr", false},
		{"D=zr; if true; then readonly D; fi; export D=zk; $D x", "x", "zr", false},
		{"D=zr; { readonly D; }; export D=zk; $D x", "x", "zr", true},
		// A positional parameter may name a builtin; a function sees the locals of the functions that call it.
		{"D=zr; set -- read; $1 D <<< zk; $D x", "x", "zk", false},
		{"D=zr; set -- read; \"$1\" D <<< zk; $D x", "x", "zk", false},
		{"D=zr; set -- read; ${1} D <<< zk; $D x", "x", "zk", false},
		{"D=zr; set -- read; $@ D <<< zk; $D x", "x", "zk", false},
		{"D=zr; set -- export; $1 D=zk; $D x", "x", "zk", false},
		{"D=zr; f() { $1 D <<< zk; }; f read; $D x", "x", "zk", false},
		{"D=zr; f() { local D=zk; g; }; g() { $D x; }; f", "x", "zk", false},
		{"D=zr; g() { $D x; }; f() { local D=zk; g; }; f", "x", "zk", false},
		{"D=zr; f() { local D=zk; g; }; g() { $D x; }; g", "x", "zr", false},
		{"D=zr; f() { local D=zk; g; }; g() { $D x; }; f; $D y", "y", "zr", true},
		{"D=zr; f() { D=zk; g; }; g() { $D x; }; f", "x", "zk", true},
		{"D=zr; f() { local D=zk; g; }; g() { h; }; h() { $D x; }; f", "x", "zk", false},
		{"D=zr; f() { local D=zk; g; }; g() { ${D} x; }; f; $D y", "y", "zr", true},
		{"D=zr; f() { local D=zk; g; }; g() { D=yy; }; g; $D x", "x", "yy", true},
		{"D=zr; (f() { local D=zk; g; }; g() { D=yy; }; f); $D x", "x", "zr", true},
		{"D=zr; f() { readonly D; g; }; g() { $D x; }; f", "x", "zr", true},
		{"D=zr; f() { export D; g; }; g() { $D x; }; f", "x", "zr", true},
		{"D=zr; f() { eval 'local D=zk; time -Z echo'; }; f; $D x", "x", "zr", true},
		{"D=zr; nice -Z bash < <(echo 'readonly D'); export D=zk; $D x", "x", "zk", true},

		// Plain assignments in a subshell, a part the shell never runs or a function it never calls stay there.
		{"D=zr; (D=zk); $D x", "x", "zr", true},
		{"D=zr; ( D=zk; $D x ); $D y", "x", "zk", true},
		{"D=zr; ( D=zk; $D x ); $D y", "y", "zr", true},
		{"D=zr; { D=zk; } | cat; $D x", "x", "zr", true},
		{"D=zr; echo $(D=zk); $D x", "x", "zr", true},
		{"D=zr; x=$(D=zk; $D y); $D x", "y", "zk", true},
		{"D=zr; x=$(D=zk; $D y); $D x", "x", "zr", true},
		{"D=zr; if false; then D=zk; fi; $D x", "x", "zr", true},
		{"D=zr; if ! true; then D=zk; else D=yy; fi; $D x", "x", "yy", true},
		{"D=zr; while false; do D=zk; done; $D x", "x", "zr", true},
		{"D=zr; until true; do D=zk; done; $D x", "x", "zr", true},
		{"D=zr; false && D=zk; $D x", "x", "zr", true},
		{"D=zr; : || D=zk; $D x", "x", "zr", true},
		{"D=zr; f() { D=zk; }; $D x", "x", "zr", true},
		{"D=zr; coproc { D=zk; }; $D x", "x", "zr", true},
		{"D=zr; export D=zk; (D=yy); $D x", "x", "zk", true},
		{"(D=zk); $D yy x", "x", "yy", false},
		{"D=zr; D=zk | cat; $D x", "x", "zr", true},
		{"D=zr; cat <(D=zk); $D x", "x", "zr", true},
		{"D=zr; D=zk & wait; $D x", "x", "zr", true},
		{"D=zr; (D=zk; (D=yy)); $D x", "x", "zr", true},
		{"(eval 'E=zk'); $E yy x", "x", "yy", false},
		{"D=zr; f() (D=zk); f; $D x", "x", "zr", true},
		{"D=zr; f() { D=zk; }; f; $D x", "x", "zk", true},
		{"D=zr; if true; then D=zk; fi; $D x", "x", "zk", true},
		{"D=zr; while true; do D=zk; break; done; $D x", "x", "zk", true},
		{"D=zr; true && D=zk; $D x", "x", "zk", true},
		{"D=zr; false || D=zk; $D x", "x", "zk", true},
		{"D=zr; f() { local D=zk; D=yy; }; f; $D x", "x", "zr", true},
		{"D=zr; f() { local D; D=yy; }; f; $D x", "x", "zr", true},
		{"D=zr; { D=zk; }; $D x", "x", "zk", true},
		{"D=zr; shopt -s lastpipe; echo | D=zk; $D x", "x", "zk", false},
		{"D=zr; f() { D=zk; }; g() { f; }; g; $D x", "x", "zk", true},
		{"D=zr; false() { :; }; false && D=zk; $D x", "x", "zk", true},
		{"D=zr; eval 'f() { D=zk; }'; f; $D x", "x", "zk", true},
		{"(read D <<< zk); $D yy x", "x", "yy", false},
		{"D=zr; true >/nonexistent/f || D=zk; $D x", "x", "zk", true},
		{"D=zr; if false & then D=zk; fi; $D x", "x", "zk", true},
		{"D=zr; E=y && D=zk; $D x", "x", "zk", true},
		{"D=zr; E=y false && D=zk; $D x", "x", "zr", true},
		{"D=zr; false y && D=zk; $D x", "x", "zr", true},
		{"D=zr; false y && D=zk; $D x", "y", "false", true},
		{"D=zr; ! true && D=zk; $D x", "x", "zr", true},
		{"D=zr; if ! false; then D=zk; fi; $D x", "x", "zk", true},
	})
}
