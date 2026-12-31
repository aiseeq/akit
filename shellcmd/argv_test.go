package shellcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

func TestUnwrap(t *testing.T) {
	for _, tc := range []struct {
		argv    string // words separated by spaces
		command string // the words from the program on
		via     string
	}{
		{"go test", "go test", ""},
		{"/usr/bin/nohup psql -c x", "psql -c x", "nohup"},
		{"stdbuf -oL redis-cli", "redis-cli", "stdbuf"},
		{"sudo -u root go test", "go test", "sudo"},
		{"sudo -nu root A=1 go test", "go test", "sudo"},
		{"env -iu HOME go test", "go test", "env"},
		{"env -a name go test", "go test", "env"},
		{"exec -ca n go test", "go test", "exec"},
		{"systemd-run --user --scope -p MemoryMax=1G go test", "go test", "systemd-run"},
		{"xargs -0 -n 1 go vet", "go vet", "xargs"},
		{"timeout -k 5 1m nice -5 /usr/bin/go test", "/usr/bin/go test", "timeout nice"},
		{"flock /tmp/l go test", "go test", "flock"},
		{"command -- go test", "go test", "command"},
		{"parallel -j 4 go test {} ::: a b", "go test {} ::: a b", "parallel"},
		{"parallel -j 4 go test", "go test", "parallel"},
		{"nohup sudo -Z x go", "sudo -Z x go", "nohup"},
		{"command -v go", "command -v go", ""},
		{"nice env", "env", "nice"},
		{"sudo -l go", "sudo -l go", ""},
		{"sudo -u root -ne go", "sudo -u root -ne go", ""},
		{"sudo --list go", "sudo --list go", ""},
		{"sudo --login go", "go", "sudo"},
		{"sudo -u -- X=1 kill", "X=1 kill", "sudo"},
		{"sudo -g -- X=1 kill", "X=1 kill", "sudo"},
		{"nohup sudo -n A=1 --user -- X=1 Y=2 kill", "X=1 Y=2 kill", "nohup sudo"},
		{"sudo -u -- kill", "kill", "sudo"},
		{"sudo -u -- -n kill", "kill", "sudo"},
		{"sudo -u -- -E X=1 kill", "kill", "sudo"},
		{"sudo -u -- -g -- X=1 kill", "X=1 kill", "sudo"},
		{"sudo -u --", "sudo -u --", ""},
		{"sudo -u -- X=1", "X=1", "sudo"},
		{"sudo -u -- X=1 -l kill", "X=1 -l kill", "sudo"},
		{"sudo -l -u -- X=1 kill", "sudo -l -u -- X=1 kill", ""},
		{"sudo -- -u -- X=1 kill", "-u -- X=1 kill", "sudo"},
		{"sudo -u root X=1 kill", "kill", "sudo"},
		{"sudo -- X=1 kill", "X=1 kill", "sudo"},
		{"sudo -p -l go", "go", "sudo"},
		{"sudo -ul go", "go", "sudo"},
		{"nohup env -S go test", "env -S go test", "nohup"},
		{"nohup env -i --split-string=go x", "env -i --split-string=go x", "nohup"},
		{"su -c go", "su -c go", ""},
		{"runuser -u me -c go sh", "runuser -u me -c go sh", ""},
		{"flock /tmp/l -c go", "flock /tmp/l -c go", ""},
		{"strace --help go", "strace --help go", ""},
		{"timeout 5", "timeout 5", ""},
		{"", "", ""},
	} {
		argv := strings.Fields(tc.argv)
		start, via := Unwrap(argv)
		if got := strings.Join(argv[start:], " "); got != tc.command || strings.Join(via, " ") != tc.via {
			t.Errorf("Unwrap(%s) = %q via %q, want %q via %q", tc.argv, got, via, tc.command, tc.via)
		}
	}
}

// Each case runs in the shell itself too, when the machine has it.
func TestShellScript(t *testing.T) {
	const text = `printf 'text:%s:%s' "$0" "$*"`
	for _, tc := range []struct {
		argv   []string
		source ScriptSource
		params string // the words the shell gets from the script on
	}{
		{[]string{"bash", "-c", text, "a", "b"}, ScriptText, "a b"},
		{[]string{"bash", "-oc", "pipefail", text, "a", "b"}, ScriptText, "a b"},
		{[]string{"bash", "-euo", "pipefail", "-c", text, "a", "b"}, ScriptText, "a b"},
		{[]string{"bash", "-c", "--", text, "a"}, ScriptText, "a"},
		{[]string{"bash", "-c", "-", text, "a"}, ScriptText, "a"},
		{[]string{"bash", "-c", "+", text, "a"}, ScriptText, "a"},
		{[]string{"bash", "--rcfile", "rc", "-c", text, "a"}, ScriptText, "a"},
		{[]string{"bash", "-n", "+n", "-c", text, "a"}, ScriptText, "a"},
		{[]string{"sh", "-ec", text, "a"}, ScriptText, "a"},
		{[]string{"zsh", "-oerrexit", "-c", text, "a"}, ScriptText, "a"},
		{[]string{"ksh", "-o", "errexit", "-c", text, "a"}, ScriptText, "a"},
		{[]string{"bash", "--rcfile", "rc", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"bash", "-O", "extglob", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"bash", "-oe", "pipefail", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"bash", "+x", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"bash", "+", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"bash", "-", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"bash", "--", "y.sh", "--help"}, ScriptFile, "--help"},
		{[]string{"bash"}, ScriptStdin, ""},
		{[]string{"bash", "-o", "pipefail"}, ScriptStdin, ""},
		{[]string{"bash", "-s", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"bash", "-n", "y.sh"}, NoScript, ""},
		{[]string{"bash", "-nc", text}, NoScript, ""},
		{[]string{"bash", "+n", "-n", "--", "y.sh"}, NoScript, ""},
		{[]string{"bash", "--version", "-c", text}, NoScript, ""},
		{[]string{"bash", "--help", "y.sh"}, NoScript, ""},

		{[]string{"fish", "-n", "y.sh"}, NoScript, ""},
		{[]string{"ksh", "y.sh", "--foo"}, ScriptFile, "--foo"},
		{[]string{"ksh", "-n", "y.sh"}, NoScript, ""},
		{[]string{"ksh", "-n", "+n", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-eo", "pipefail", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"mksh", "-eopipefail", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"mksh", "+o", "errexit", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-eo", "noexec", "y.sh"}, NoScript, ""},
		{[]string{"mksh", "-onoexec", "y.sh"}, NoScript, ""},
		{[]string{"zsh", "-o", "NO_EXEC", "y.sh"}, NoScript, ""},
		{[]string{"zsh", "+o", "exec", "y.sh"}, NoScript, ""},
		{[]string{"zsh", "--noexec", "y.sh"}, NoScript, ""},
		{[]string{"ksh", "-n", "--exec", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-n", "--ex", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "--noexec=off", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "--no-exec", "y.sh"}, NoScript, ""},
		{[]string{"ksh", "-onoex", "y.sh"}, NoScript, ""},
		{[]string{"bash", "-n", "+on", "errexit", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"dash", "-n", "+on", "errexit", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"zsh", "-bs", "-c", "y.sh"}, ScriptStdin, "-c y.sh"},
		{[]string{"zsh", "-sb", "+s", "y.sh"}, ScriptStdin, "+s y.sh"},
		{[]string{"zsh", "-eb"}, ScriptStdin, ""},
		{[]string{"zsh", "+", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"zsh", "-s", "+", "-n", "y.sh"}, ScriptStdin, "-n y.sh"},
		{[]string{"ksh", "+", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"mksh", "-e", "+"}, ScriptStdin, ""},
		{[]string{"mksh", "-o", "+s", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"mksh", "+o", "-s", "y.sh", "a"}, ScriptFile, "a"},
		// a letter glued to o is the beginning of a name in ksh
		{[]string{"ksh", "-on", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-n", "+on", "y.sh"}, NoScript, ""},
		{[]string{"ksh", "-os", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-s", "+os", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"ksh", "-c", "+oc", text, "a"}, ScriptText, "a"},
		{[]string{"ksh", "-n", "+o", "noexec", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"bash", "-eo", "noexec", "y.sh"}, NoScript, ""},
		{[]string{"bash", "--rcfile", "noexec", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-co", "errexit", text, "a"}, ScriptText, "a"},
		{[]string{"ksh", "--noglob", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "--noclobber", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "--noexec", "y.sh"}, NoScript, ""},
		{[]string{"mksh", "-co", "errexit", text, "a"}, ScriptText, "a"},
		{[]string{"zsh", "-o", "noexec", "y.sh"}, NoScript, ""},
		{[]string{"bash", "-c"}, NoScript, ""},

		// a plus takes -c and -s back in ksh and mksh, only -s in zsh, neither in bash
		{[]string{"ksh", "+c", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-c", "+c", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "+s", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-s", "+s", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"ksh", "-s", "+c", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"ksh", "+c", "-c", text, "a"}, ScriptText, "a"},
		{[]string{"ksh", "+c"}, ScriptStdin, ""},
		{[]string{"mksh", "+c", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"mksh", "+s", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"mksh", "-sc", "+sc", "y.sh", "a"}, ScriptFile, "a"},
		// the same mode by its name
		{[]string{"mksh", "+s", "-o", "stdin", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"mksh", "-s", "+ostdin", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"dash", "-o", "stdin", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"dash", "-oo", "stdin", "errexit", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"dash", "-s", "+o", "stdin", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"zsh", "+s", "-o", "SH_IN_STDIN", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"zsh", "--no-stdin", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"zsh", "+o", "nostdin", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"zsh", "--emulate", "sh", "-c", text, "a"}, ScriptText, "a"},
		{[]string{"zsh", "+s", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"zsh", "+c", text, "a"}, ScriptText, "a"},
		{[]string{"dash", "+s", "y.sh", "a"}, ScriptFile, "a"},
		{[]string{"dash", "+c", text, "a"}, ScriptText, "a"},
		{[]string{"bash", "+s", "y.sh", "a"}, ScriptStdin, "y.sh a"},
		{[]string{"bash", "+c", text, "a"}, ScriptText, "a"},

		// the value of an option is not one that prints and exits
		{[]string{"bash", "--rcfile", "--help", "y.sh", "a"}, ScriptFile, "a"},
	} {
		t.Run(strings.Join(tc.argv, " "), func(t *testing.T) {
			args := tc.argv[1:]
			source, index, script := ShellScript(tc.argv[0], args)
			params := args[index:]
			want := ""
			switch tc.source {
			case ScriptText:
				want, params = text, args[min(index+1, len(args)):]
			case ScriptFile:
				want, params = "y.sh", args[min(index+1, len(args)):]
			}
			if source != tc.source || script != want || strings.Join(params, " ") != tc.params {
				t.Fatalf("ShellScript = %d, %d, %q with parameters %q, want %d, %q with %q", source, index, script, params, tc.source, want, tc.params)
			}
			if _, err := exec.LookPath(tc.argv[0]); err != nil {
				return
			}
			dir := t.TempDir()
			for name, body := range map[string]string{"rc": "", "y.sh": `printf 'file:%s' "$*"`} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := testShellCommand(t, nil, dir, nil, tc.argv[0], args...)
			cmd.Dir, cmd.Stdin = dir, strings.NewReader(`printf 'stdin:%s' "$*"`)
			out, err := cmd.Output()
			if err != nil && tc.source != NoScript {
				t.Fatalf("%s: %v", tc.argv[0], err)
			}
			got := string(out)
			switch tc.source {
			case ScriptText:
				zero, rest, _ := strings.Cut(tc.params, " ")
				want = "text:" + zero + ":" + rest
			case ScriptFile:
				want = "file:" + tc.params
			case ScriptStdin:
				want = "stdin:" + tc.params
			case NoScript:
				for _, source := range []string{"text:", "file:", "stdin:"} {
					if strings.HasPrefix(got, source) {
						t.Fatalf("the shell ran a script: %q", got)
					}
				}
				return
			}
			if got != want {
				t.Fatalf("the shell printed %q, want %q", got, want)
			}
		})
	}
}

// c glued to -o is the beginning of the name clobber, but ksh runs a word that names no file as a text.
func TestShellScriptOfKshWithAGluedLetter(t *testing.T) {
	if source, index, script := ShellScript("ksh", []string{"-oc", "echo run"}); source != ScriptText || index != 1 || script != "echo run" {
		t.Fatalf("ShellScript = %d, %d, %q", source, index, script)
	}
}

func TestShellScriptOfFish(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		source ScriptSource
		index  int
		script string
	}{
		{[]string{"-c", "ls", "a"}, ScriptText, 1, "ls"},
		{[]string{"--command=ls", "a"}, ScriptText, 0, "ls"},
		{[]string{"-C", "true", "-cls"}, ScriptText, 2, "ls"},
		{[]string{"-C", "true", "x.fish", "a"}, ScriptFile, 2, "x.fish"},
		{[]string{"x.fish", "--foo"}, ScriptFile, 0, "x.fish"},
		{[]string{"-n", "x.fish"}, NoScript, 2, ""},
		{[]string{"-c", "ls", "a", "-n"}, ScriptText, 1, "ls"},
		{[]string{"-c", "ls", "-n"}, NoScript, 3, ""},
		{[]string{"-n", "-i", "-c", "ls"}, ScriptText, 3, "ls"},
		{[]string{"--no-execute", "--interactive", "-c", "ls"}, ScriptText, 3, "ls"},
		{[]string{"--no-execute", "x.fish"}, NoScript, 2, ""},
		{nil, ScriptStdin, 0, ""},
		{[]string{"--no-such-option", "x.fish"}, NoScript, 2, ""},
		{[]string{"-o", "--help", "x.fish"}, ScriptFile, 2, "x.fish"}, // the value of an option
		{[]string{"-d", "--version"}, ScriptStdin, 2, ""},
		{[]string{"-v", "x.fish"}, NoScript, 2, ""},
		{[]string{"-Pv", "-c", "ls"}, NoScript, 3, ""},
		{[]string{"-c", "ls", "-v"}, NoScript, 3, ""},
		{[]string{"-h", "x.fish"}, NoScript, 2, ""},
		{[]string{"-h", "-c", "ls"}, ScriptText, 2, "ls"}, // after the help
		{[]string{"-c", "ls", "--help"}, ScriptText, 1, "ls"},
		{[]string{"--print-debug-categories"}, NoScript, 1, ""},
		{[]string{"x.fish", "-v"}, ScriptFile, 0, "x.fish"},
	} {
		if source, index, script := ShellScript("fish", tc.args); source != tc.source || index != tc.index || script != tc.script {
			t.Errorf("ShellScript(fish, %q) = %d, %d, %q, want %d, %d, %q", tc.args, source, index, script, tc.source, tc.index, tc.script)
		}
	}
	if _, err := exec.LookPath("fish"); err == nil {
		path := filepath.Join(t.TempDir(), "f.fish")
		if err := os.WriteFile(path, []byte("echo fish-ran\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("fish", path, "--foo").Output()
		if err != nil || string(out) != "fish-ran\n" {
			t.Fatalf("fish %s --foo = %q, %v", path, out, err)
		}
	}
}

func TestGitSubcommand(t *testing.T) {
	for args, want := range map[string]string{
		"push --force":                           "push --force",
		"--attr-source HEAD push --force":        "push --force",
		"--attr-source=HEAD push":                "push",
		"-C dir -c a.b=c --no-pager -P log -1":   "log -1",
		"--git-dir d --work-tree w status":       "status",
		"--namespace n --config-env a=B fetch x": "fetch x",
		"--shallow-file f gc":                    "gc",
		"--exec-path=/x push":                    "push",
		"--exec-path push --force":               "",
		"--list-cmds=main push":                  "",
		"--version push":                         "",
		"-C":                                     "",
		"":                                       "",
	} {
		words := strings.Fields(args)
		if got := strings.Join(words[GitSubcommand(words):], " "); got != want {
			t.Errorf("subcommand of git %s = %q, want %q", args, got, want)
		}
	}
}

func TestGitValueOptionsAreThoseGitSubcommandSkips(t *testing.T) {
	options := GitValueOptions()
	if !slices.Contains(options, "--shallow-file") {
		t.Errorf("options %q", options)
	}
	for _, option := range options {
		if got := GitSubcommand([]string{option, "value", "push"}); got != 2 {
			t.Errorf("the subcommand after %s is at %d, want 2", option, got)
		}
	}
	options[0] = "changed"
	if GitValueOptions()[0] == "changed" {
		t.Error("the caller changes the list of the package")
	}
}

func TestWordValue(t *testing.T) {
	for _, tc := range []struct {
		src, want string
		literal   bool
	}{
		{`cl\aude`, "claude", true},
		{`$'a\x20b'`, "a b", true},
		{`"a\"b"'c d'e`, `a"bc de`, true},
		{`a"$X"b`, "", false},
		{"`x`", "", false},
		{`$'\u00e9'`, "", false},
		{`~/*.go`, "~/*.go", true},
	} {
		file, err := syntax.NewParser().Parse(strings.NewReader("x "+tc.src), "")
		if err != nil {
			t.Fatal(err)
		}
		word := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[1]
		if got, literal := WordValue(word); got != tc.want || literal != tc.literal {
			t.Errorf("WordValue(%s) = %q, %v, want %q, %v", tc.src, got, literal, tc.want, tc.literal)
		}
	}
}

// A value of an option of a wrapper is not a program: the search past unknown
// options knows the same options as the exact one.
func TestWrapperOptionValueIsNotACall(t *testing.T) {
	for src, want := range map[string][]string{
		"sudo -R /x kill 1":               {"sudo", "kill"},
		"env -a foo kill 1":               {"env", "kill"},
		"xargs --process-slot-var V kill": {"xargs", "kill"},
		"xargs --max-lines kill 1":        {"xargs", "kill"},
		"env -S 'ls -l' kill":             {"env", "ls"},
		"env -iS -1 kill":                 {"env", "-1"},
		"env -S 'nice kill' ''":           {"env", "nice", "kill"},
		"sudo -l kill 1":                  {"sudo"},
		"sudo -u root --edit kill":        {"sudo"},
		"env - kill 1":                    {"env", "kill"},
	} {
		calls, err := Calls(src)
		if err != nil {
			t.Errorf("Calls(%s): %v", src, err)
			continue
		}
		var names []string
		for _, call := range calls {
			names = append(names, call.Name)
		}
		if !slices.Equal(names, want) {
			t.Errorf("Calls(%s) = %q, want %q", src, names, want)
		}
	}
}

func TestAssignsReadsShellArgumentsAsCallsDoes(t *testing.T) {
	for src, unknown := range map[string]bool{
		`S=x; bash -euo pipefail -c 'S=y'`:       true,
		`S=x; bash -oc pipefail 'S=y'`:           true,
		`S=x; nohup bash -O extglob -c 'S=y'`:    true,
		`S=x; bash --rcfile rc -c 'S=y'`:         true,
		"S=x; bash -euo pipefail <<'E'\nS=y\nE":  true,
		"S=x; bash -O extglob y.sh <<'E'\nx\nE":  false,
		"S=x; bash --rcfile rc y.sh <<'E'\nx\nE": false,
		`S=x; bash -O extglob y.sh -c`:           false,
		`S=x; bash -s b`:                         true,
		`S=x; echo a | bash`:                     false,
		`S=x; echo a | fish`:                     false,
		`S=x; command -v bash -c`:                false,
	} {
		assigns, err := Assigns(src)
		if err != nil {
			t.Fatal(err)
		}
		if len(assigns) != 1 || assigns[0].Unknown != unknown {
			t.Errorf("Assigns(%s) = %+v, want Unknown %v", src, assigns, unknown)
		}
	}
}

// The options of GNU parallel: without a value the next word is the command, with one it is the word after.
func TestUnwrapParallelOptions(t *testing.T) {
	check := func(command, options string) {
		t.Helper()
		argv := append(append([]string{"parallel"}, strings.Fields(options)...), "echo", "{}", ":::", "a")
		start, _ := Unwrap(argv)
		if got := argv[start]; got != command {
			t.Errorf("Unwrap(%q) finds %q, want %q", argv, got, command)
		}
	}
	for option := range strings.FieldsSeq(`-k -q --tag --dry-run --will-cite --bar --progress --eta --lb --linebuffer
		--line-buffer -0 --null --pipe -X -m -u -t --verbose -r --no-run-if-empty --resume --shuf --plus --link
		--cleanup --regexp --record-env --cf --fast --keep --dry -kq`) {
		check("echo", option)
		check("echo", "-j 4 "+option)
		check("echo", option+" -j4")
	}
	for option := range strings.FieldsSeq(`-N -n -j -a -S -s --max-replace-args --tagstring --tag-string --joblog
		--halt --colsep --rpl --work --wd -kN`) {
		check("echo", option+" 2")
		check("echo", "-j 4 "+option+" 2")
	}
	check("echo", "-N2")
	check("echo", "--max-replace-args=2")
	// The value may be left out; the answers are those of parallel --dry-run.
	for options := range strings.SplitSeq("-i {}|-i -k|-i{}|-ki {}|-i -|--replace {}|--replace --|--replace={}|-e X|--eof X|"+
		"-l|-l 2|-l2|-l 1.5|-l +2|-l -1|-l2k|-kl 2|-lj 4|-lN 2|-l2j 4|-li {}|-lkj4|--max-lines|--max-lines 2|--max-lines=2|-j 4 -l", "|") {
		check("echo", options)
	}
	check("{}", "-i") // echo is the string to replace
	check("{}", "--eof")
	check("2x", "-l 2x")
	check("parallel", "--no-such-option")
	check("parallel", "-j 4 --no-such-option")
}

func TestCallsBehindOptionalValueOfParallel(t *testing.T) {
	for _, options := range []string{"--max-lines", "--max-lines 2", "-l", "-l 2", "-i {}", "--rpl '{x} s/a//'"} {
		calls, err := Calls("parallel " + options + " rm {} ::: a")
		if err != nil || !slices.ContainsFunc(calls, func(c Call) bool { return c.Name == "rm" }) {
			t.Errorf("%s: calls %+v, %v; want rm among them", options, calls, err)
		}
	}
}
