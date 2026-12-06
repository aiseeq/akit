package shellcmd

import (
	"errors"
	"strings"
	"testing"
)

// targetNames are the names of the commands a script runs with the last argument arg.
func targetNames(calls []Call, arg string) map[string]bool {
	names := make(map[string]bool)
	for _, call := range calls {
		if len(call.Args) > 0 && call.Args[len(call.Args)-1] == arg {
			names[call.Name] = true
		}
	}
	return names
}

// A script a new shell process runs is walked as before declarations were followed: that shell may first run code
// its environment, options or startup files give, which may define false, true, a function the script never calls
// or a builtin. So the assignment its literal false guards is taken as one that may run. In the shell the command
// line runs itself, and in an eval of it, the literal false is known.
func TestNewShellScriptWalksAsBefore(t *testing.T) {
	const script = "D=zr; false && D=zk; $D x"
	const global = "D=zr; f() { declare -gr D; }; f; export D=zk 2>/dev/null; $D x"
	newShell := []string{
		"bash -c '@S@'",
		"sh -c '@S@'",
		"env bash -c '@S@'",
		"timeout 5 bash -c '@S@'",
		"bash -x -c '@S@'",
		"bash -o pipefail -c '@S@'",
		"bash <<'EOF'\n@S@\nEOF",
		"echo '@S@' | bash",
		"y=v; export Y=1; bash -c '@S@'",
		"script -c '@S@'",
		"set -- export; $1 $'BASH_\\x45NV=e'; bash -c '@S@'",
		"x=export; $x $'BASH_\\x45NV=e'; bash -c '@S@'",
		"BASH_ENV=e bash -c '@S@'",
		"ENV=e sh -c '@S@'",
		"PS4=p bash -xc '@S@'",
		"BASHOPTS=extdebug bash -c '@S@'",
		"SHELLOPTS=xtrace bash -c '@S@'",
		"env 'BASH_FUNC_false%%=() { :; }' bash -c '@S@'",
		"env BASH_ENV=e bash -c '@S@'",
		"env \"$(cat f)\" bash -c '@S@'",
		"env \"$X\" bash -c '@S@'",
		"$E X=1 bash -c '@S@'",
		"`cat w` X=1 bash -c '@S@'",
		"env BASH_E{M..O}V=e bash -c '@S@'",
		"env $'BASH_E\\116V=e' bash -c '@S@'",
		"env $'BASH_FUNC_false\\x25%=() { :; }' bash -c '@S@'",
		"env \"$(printf 'BASH_FU%s' 'NC_false%%=() { :; }')\" bash -c '@S@'",
		"bash -l -c '@S@'",
		"bash -lc '@S@'",
		"bash -i -c '@S@'",
		"bash --login -c '@S@'",
		"bash --log -c '@S@'",
		"bash --rcfile=r -c '@S@'",
		"bash --rcfile r -c '@S@'",
		"bash --init-file r -c '@S@'",
		"bash --debugger -c '@S@'",
		"bash -O extdebug -c '@S@'",
		"bash -o pipefail -l -c '@S@'",
		"sh -i -c '@S@'",
		"(exec -a -bash bash -c '@S@')",
		"zsh -c '@S@'",

		"export BASH_ENV=e; bash -c '@S@'",
		"set -a; BASH_ENV=e; bash -c '@S@'",
		"declare -x \"BASH_E\"\"NV\"=e; bash -c '@S@'",
		"N=$(cat n); export ${N}NV=e; bash -c '@S@'",
		"export BASH_E{N,}V=e; bash -c '@S@'",
		"export BASH_E{M..O}V=e; bash -c '@S@'",
		"export $'BASH_E\\116V'=e; bash -c '@S@'",
		"N=$(cat n); declare -n r=$N; r=e; bash -c '@S@'",
		"N=$(cat n); printf -v \"$N\" e; bash -c '@S@'",
		"o=-v; N=$(cat n); printf \"$o\" \"$N\" e; bash -c '@S@'",
		"N=$(cat n); read \"$N\" <<< e; bash -c '@S@'",
		"N=$(cat n); printf -v\"$N\" e; bash -c '@S@'",
		"N=$(cat n); wait -n -p \"$N\"; bash -c '@S@'",
		"N=$(cat n); command export \"$N=e\"; bash -c '@S@'",
		"N=$(cat n); builtin declare -x \"$N=e\"; bash -c '@S@'",
		"N=$(cat n); command -p export \"$N=e\"; bash -c '@S@'",
		"X=$(cat f); eval \"$X\"; bash -c '@S@'",
		"a=$(cat f); : $((a)); bash -c '@S@'",
		"eval $'export BASH_\\x45NV=e'; bash -c '@S@'",
		"set -a; read $'BASH_\\x45NV' <<< e; bash -c '@S@'",
		"set -a; command read -r $'BASH_\\x45NV' <<< e; bash -c '@S@'",
		"set -a; read $\"N\" <<< e; bash -c '@S@'",
		"declare -x $\"N\"=e; bash -c '@S@'",
		`eval "export BASH_E''NV=e"; bash -c '@S@'`,
		`eval "eval \"export BASH_E\\\\NV=e\""; bash -c '@S@'`,
		`eval "export \$'BASH_\\x45NV'=e"; bash -c '@S@'`,

		"eval \"$X\"; bash -c '@S@'",
		"trap $'export BASH_\\x45NV=e' DEBUG; bash -c '@S@'",
		`trap "export BASH_E''NV=e" DEBUG; bash -c '@S@'`,
		"set -a; printf -v $'BASH_\\x45NV' e; bash -c '@S@'",
		"set -a; getopts a $'BASH_\\x45NV'; bash -c '@S@'",
		"set -a; mapfile -t $'BASH_\\x45NV' <<< e; bash -c '@S@'",
		"export 'BASH_E'NV=e; bash -c '@S@'",
		"export BASH_E\\NV=e; bash -c '@S@'",
		"bash -c 'export BASH_ENV=e; bash -c \"D=zr; false && D=zk; \\$D x\"'",
		"BASH_ENV=e bash <<'EOF'\n@S@\nEOF",
		"bash -l <<'EOF'\n@S@\nEOF",
		"echo '@S@' | bash -l",
		"zsh <<< '@S@'",

		"su - u -c '@S@'",
		"runuser -l u -c '@S@'",
		"ssh h '@S@'",
	}
	for _, launch := range newShell {
		src := strings.ReplaceAll(launch, "@S@", script)
		calls, err := Calls(src)
		if err != nil {
			t.Errorf("Calls(%q): %v", src, err)
			continue
		}
		if names := targetNames(calls, "x"); !names["zk"] {
			t.Errorf("Calls(%q): x runs as %v, want zk among them", src, names)
		}
	}
	checkBashTargets(t, []bashTarget{
		{script, "x", "zr", true},
		{"eval '" + script + "'", "x", "zr", true},

		{"y=v; export Y=1; bash -c 'echo'; " + script, "x", "zr", true},
		{global, "x", "zr", true},
	})
	// declare -g in a function names the global variable unless declare is a function the new shell was given.
	for _, src := range []string{"bash -c '" + global + "'", "bash <<'EOF'\n" + global + "\nEOF"} {
		calls, err := Calls(src)
		if err != nil {
			t.Errorf("Calls(%q): %v", src, err)
			continue
		}
		if names := targetNames(calls, "x"); len(names) == 1 && names["zr"] {
			t.Errorf("Calls(%q): x runs as zr only, want a value left unknown", src)
		}
	}
}

// The scripts reviews found to run a forbidden command in Bash, given code by the environment of a new shell: the
// walk gives that command among those the script may run.
func TestNewShellRunsWhatStartupCodeAllows(t *testing.T) {
	for _, row := range []struct{ program, src string }{
		{"kill", "G=echo; /usr/bin/env 'BASH_FUNC_false%%=() { :; }' /usr/bin/bash -c 'G=echo; false && G=kill; $G -9 4242'"},
		{"kill", "G=echo; /usr/bin/env 'BASH_FUNC_true%%=() { return 1; }' /usr/bin/bash -c 'G=echo; true || G=kill; $G -9 4242'"},
		{"kill", "/usr/bin/env 'BASH_FUNC_false%%=() { :; }' /usr/bin/bash -c 'G=echo; if false; then G=kill; fi; $G -9 4242'"},
		{"kill", "G=kill; /usr/bin/env 'BASH_FUNC_false%%=() { :; }' /usr/bin/bash -c 'G=kill; false && readonly G; export G=echo; $G -9 4242'"},
		{"kill", "G=echo; BASH_ENV=/dev/stdin bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; BASH_ENV=/dev/stdin bash -c 'G=echo; kk() { G=kill; }; :; $G -9 4242' <<< 'trap \"k\"k DEBUG'"},
		{"kill", "G=kill; BASH_ENV=/dev/stdin bash -c 'G=kill; kk() { readonly G; }; :; export G=echo; $G -9 4242' <<< 'trap \"k\"k DEBUG'"},
		{"git", "G=echo; /usr/bin/env 'BASH_FUNC_false%%=() { :; }' /usr/bin/bash -c 'G=echo; false && G=git; $G reset --hard'"},
		{"git", "G=echo; /usr/bin/env 'BASH_FUNC_true%%=() { return 1; }' /usr/bin/bash -c 'G=echo; true || G=git; $G reset --hard'"},
		{"git", "/usr/bin/env 'BASH_FUNC_false%%=() { :; }' /usr/bin/bash -c 'G=echo; if false; then G=git; fi; $G reset --hard'"},
		{"git", "G=git; /usr/bin/env 'BASH_FUNC_false%%=() { :; }' /usr/bin/bash -c 'G=git; false && readonly G; export G=echo; $G reset --hard'"},
		{"git", "G=echo; BASH_ENV=/dev/stdin bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; BASH_ENV=/dev/stdin bash -c 'G=echo; kk() { G=git; }; :; $G reset --hard' <<< 'trap \"k\"k DEBUG'"},
		{"git", "G=git; BASH_ENV=/dev/stdin bash -c 'G=git; kk() { readonly G; }; :; export G=echo; $G reset --hard' <<< 'trap \"k\"k DEBUG'"},
		{"kill", "G=echo; eval $'export BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; set -a; read $'BASH_\\x45NV' <<< /dev/stdin; bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; eval $'export BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; kk() { G=kill; }; :; $G -9 4242' <<< 'trap \"k\"k DEBUG'"},
		{"git", "G=echo; eval $'export BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; set -a; read $'BASH_\\x45NV' <<< /dev/stdin; bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; eval $'export BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; kk() { G=git; }; :; $G reset --hard' <<< 'trap \"k\"k DEBUG'"},
		{"kill", "G=echo; x=export; $x $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; set -- export; $1 $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; set -- declare; $1 -x $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; set -- typeset; \"$1\" -x $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; set -- export; $@ $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=kill; $G -9 4242' <<< 'false() { :; }'"},
		{"kill", "G=echo; set -- export; $1 $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; kk() { G=kill; }; :; $G -9 4242' <<< 'trap \"k\"k DEBUG'"},
		{"git", "G=echo; x=export; $x $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; set -- export; $1 $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; set -- declare; $1 -x $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; set -- typeset; \"$1\" -x $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; set -- export; $@ $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; false && G=git; $G reset --hard' <<< 'false() { :; }'"},
		{"git", "G=echo; set -- export; $1 $'BASH_\\x45NV=/dev/stdin'; bash -c 'G=echo; kk() { G=git; }; :; $G reset --hard' <<< 'trap \"k\"k DEBUG'"},
	} {
		calls, err := Calls(row.src)
		if err != nil {
			continue // a script the parse refuses is refused as a whole
		}
		found := false
		for _, call := range calls {
			found = found || call.Name == row.program
		}
		if !found {
			t.Errorf("Calls(%q) gives no %s", row.src, row.program)
		}
	}
}

// The script an unknown wrapper option may hand to a new shell is searched for a signal as before declarations were
// followed: the assignment a literal false guards may run there.
func TestNewShellUncertainWrapperScriptSignals(t *testing.T) {
	_, err := Calls("su --zzz v root -c 'D=echo; false && D=kill; $D 1'")
	if !errors.Is(err, errUnknownWrapperSignal) {
		t.Errorf("Calls: err = %v, want %v", err, errUnknownWrapperSignal)
	}
	if _, err := Calls("su --zzz v root -c 'D=echo; $D 1'"); err != nil {
		t.Errorf("Calls without the guarded assignment: %v", err)
	}
}
