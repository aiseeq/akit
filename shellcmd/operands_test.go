package shellcmd

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func TestSourceFile(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]string{
		"/abs/w.sh a":             "/abs/w.sh",
		"-- /abs/w.sh":            "/abs/w.sh",
		"-p /opt /abs/w.sh":       "/abs/w.sh",
		"-p/opt /abs/w.sh":        "/abs/w.sh",
		"-p /opt -- -p":           "-p",
		"-":                       "-",
		"-x /abs/w.sh":            "",
		"--":                      "",
		"-p /opt":                 "",
		"-p":                      "",
		"-p /opt -- /abs/w.sh -p": "/abs/w.sh",
	} {
		args := strings.Fields(command)
		index, ok := SourceFile(args)
		got := ""
		if ok {
			got = args[index]
		} else if index != len(args) {
			t.Errorf("SourceFile(%q) = %d without a file, want %d", command, index, len(args))
		}
		if got != want || ok != (want != "") {
			t.Errorf("SourceFile(%q) = %q, %t, want %q", command, got, ok, want)
		}
	}
}

func TestShellScriptPassesTheValueOfAnOption(t *testing.T) {
	t.Parallel()
	source, index, script := ShellScript("bash", []string{"-o", "pipefail", "/abs/w.sh"})
	if source != ScriptFile || index != 2 || script != "/abs/w.sh" {
		t.Errorf("ShellScript = %v, %d, %q", source, index, script)
	}
}

func TestWrapperOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		command string
		want    []WrapperOption
		rest    string
	}{
		{"sudo --role staff X=y tool", []WrapperOption{{"--role", "staff", 0, 1}, {"", "X=y", 2, 2}}, "tool"},
		{"sudo --rol staff tool", []WrapperOption{{"--role", "staff", 0, 1}}, "tool"},
		{"sudo -nu root -S tool -k", []WrapperOption{{"-n", "", 0, -1}, {"-u", "root", 0, 1}, {"-S", "", 2, -1}}, "tool -k"},
		{"sudo -uS tool", []WrapperOption{{"-u", "S", 0, 0}}, "tool"},
		{"sudo --preserve-env=A,B -- X=1 tool", []WrapperOption{{"--preserve-env", "A,B", 0, 0}}, "X=1 tool"},
		{"sudo --zzz tool", []WrapperOption{{"--zzz", "", 0, -1}}, "tool"},
		{"sudo -u", []WrapperOption{{"-u", "", 0, -1}}, ""},
		{"env -C/tmp pwd", []WrapperOption{{"-C", "/tmp", 0, 0}}, "pwd"},
		{"env -iC /tmp pwd", []WrapperOption{{"-i", "", 0, -1}, {"-C", "/tmp", 0, 1}}, "pwd"},
		{"env --chdir=/tmp A=1 pwd", []WrapperOption{{"--chdir", "/tmp", 0, 0}}, "A=1 pwd"},
		{"env -C / --chdir /tmp pwd", []WrapperOption{{"-C", "/", 0, 1}, {"--chdir", "/tmp", 2, 3}}, "pwd"},
		{"env -u -C git", []WrapperOption{{"-u", "-C", 0, 1}}, "git"},
		{"env git -C /tmp status", nil, "git -C /tmp status"},
		{"env A=1 -C /tmp", nil, "A=1 -C /tmp"},
		{"env -S git -C /tmp status", []WrapperOption{{"-S", "git", 0, 1}}, "-C /tmp status"},
		{"env", nil, ""},
		{"env -S", []WrapperOption{{"-S", "", 0, -1}}, ""},
		{"env -S -i -C/tmp pwd", []WrapperOption{{"-S", "-i", 0, 1}, {"-i", "", 1, -1}, {"-C", "/tmp", 2, 2}}, "pwd"},
		{"env -C /tmp -S -C / pwd", []WrapperOption{{"-C", "/tmp", 0, 1}, {"-S", "-C", 2, 3}, {"-C", "/", 3, 4}}, "pwd"},
		{"sudo -u -- X=1 kill", []WrapperOption{{"-u", "--", 0, 1}}, "X=1 kill"},
		{"xargs -r -i{} -n 1 tool", []WrapperOption{{"-r", "", 0, -1}, {"-i", "", 1, -1}, {"-n", "1", 2, 3}}, "tool"},
		{"unbuffer -ignore INT tool", []WrapperOption{{"-ignore", "INT", 0, 1}}, "tool"},
	} {
		words := strings.Fields(tc.command)
		got, end := WrapperOptions(words[0], words[1:])
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("WrapperOptions(%q) = %+v, want %+v", tc.command, got, tc.want)
		}
		if rest := strings.Join(words[1+end:], " "); rest != tc.rest {
			t.Errorf("WrapperOptions(%q) leaves %q, want %q", tc.command, rest, tc.rest)
		}
	}
}

func TestWrapperOptionsInTheTextOfEnv(t *testing.T) {
	t.Parallel()
	for text, dir := range map[string]string{
		`-C "/tmp" pwd`: "/tmp", `-C "work tree"`: "work tree", `-C 'a\b\'c'`: `a\b'c`, `-C a\_b`: "a", `-C "a\_b"`: "a b",
		`-C a#b # c`: "a#b", `-C a\c b`: "a", `-C ''`: "", `-C "${HOME}/x"`: "${HOME}/x", `-C a\`: `a\`, "-C\t'a b'c": "a bc",
	} {
		options, _ := WrapperOptions("env", []string{"-S", text, "pwd"})
		if len(options) != 2 || options[1].Name != "-C" || options[1].Value != dir {
			t.Errorf("env -S %q: %+v, want -C %q", text, options, dir)
		}
	}
	options, end := WrapperOptions("env", []string{"-S", "-i # comment", "-C", "/tmp", "pwd"})
	if len(options) != 3 || options[2] != (WrapperOption{"-C", "/tmp", 2, 3}) || end != 4 {
		t.Errorf("after a comment: %+v, %d", options, end)
	}
	options, end = WrapperOptions("env", []string{"-S", "-u A -C /tmp git", "-C", "/", "status"})
	want := []WrapperOption{{"-S", "-u A -C /tmp git", 0, 1}, {"-u", "A", 1, 1}, {"-C", "/tmp", 1, 1}}
	if !reflect.DeepEqual(options, want) || end != 2 {
		t.Errorf("WrapperOptions = %+v, %d", options, end)
	}
}

func TestParseKill(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]struct {
		signal, all, targets string
	}{
		"123":                    {"", "", "123"},
		"-s0 0":                  {"0", "0", "0"},
		"-n9 5":                  {"9", "9", "5"},
		"-s 0 -9 -1":             {"0", "0", "-9 -1"},
		"-0 -s 9 -- -1":          {"9", "0 9", "-1"},
		"-s $S -s 0 5":           {"0", "$S 0", "5"},
		"-9 -1":                  {"9", "9", "-1"},
		"-- -1":                  {"", "", "-1"},
		"-KILL %1":               {"KILL", "KILL", "%1"},
		"-stop 5":                {"stop", "stop", "5"},
		"-sigterm 5":             {"sigterm", "sigterm", "5"},
		"-sTERM 5":               {"TERM", "TERM", "5"},
		"-s$S 5":                 {"$S", "$S", "5"},
		"-$S 5":                  {"$S", "$S", "5"},
		"--signal=TERM 5":        {"TERM", "TERM", "5"},
		"--signal KILL --all 5":  {"KILL", "KILL", "5"},
		"--timeout 10 KILL 5":    {"", "KILL+", "5"},
		"--timeout 9 KILL -s0 5": {"0", "KILL+ 0", "5"},
		"-0 --timeout 9 KILL 5":  {"0", "0 KILL+", "5"},
		"--timeout 9 KILL -9 5":  {"", "KILL+", "-9 5"},
		"--timeout 9":            {"", "", ""},
		"-r -TERM 5":             {"TERM", "TERM", "5"},
		"-q 1 5":                 {"", "", "5"},
		"-q 5 -1":                {"", "", "-1"},
		"-q 5 -TERM 7":           {"TERM", "TERM", "7"},
		"-9 $PID":                {"9", "9", "$PID"},
		"-9":                     {"9", "9", ""},
		"-s":                     {"", "", ""},
		"-0 -s":                  {"", "", ""},
		"-q":                     {"", "", ""},
		"--pid bash":             {"", "lists", ""},
		"-0 -p 5":                {"0", "0", "-p 5"},
		"-":                      {"", "", "-"},
		"-l 9":                   {"", "lists", ""},
		"--table":                {"", "lists", ""},
		"":                       {"", "", ""},
	} {
		args := strings.Fields(command)
		got := ParseKill(args)
		var all []string
		for _, signal := range got.Signals {
			if !strings.HasSuffix(args[signal.Index], signal.Value) {
				t.Errorf("ParseKill(%q): %q is not in the word %q", command, signal.Value, args[signal.Index])
			}
			if signal.Later {
				signal.Value += "+"
			}
			all = append(all, signal.Value)
		}
		if got.Lists {
			all = append(all, "lists")
		}
		targets := strings.Join(args[min(got.Targets, len(args)):], " ")
		if got.Signal() != want.signal || strings.Join(all, " ") != want.all || targets != want.targets || got.Targets > len(args) {
			t.Errorf("ParseKill(%q) = %+v, signal %q, want %+v", command, got, got.Signal(), want)
		}
	}
}

func TestPgrepPattern(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		command, pattern string
		full, ancestors  bool
	}{
		{"pgrep -f -A worker", "worker", true, true},
		{"pgrep worker -f", "worker", true, false},
		{"pgrep -d A -f worker", "worker", true, false},
		{"pgrep -dA worker", "worker", false, false},
		{"pgrep -u root -fa worker", "worker", true, false},
		{"pgrep -O 5 worker", "worker", false, false},
		{"pgrep --ful --ignore-a worker", "worker", true, true},
		{"pgrep --ignore- worker", "worker", false, false},
		{"pgrep --parent 1 --euid=0 worker", "worker", false, false},
		{"pgrep -- -f", "-f", false, false},
		{"pgrep -u root", "", false, false},
		{"pkill -9 -f worker", "worker", true, false},
		{"pkill -ALRM worker", "worker", false, false},
		{"pkill -f worker -INT", "worker", true, false},
		{"pkill -$S -f worker", "worker", true, false},
		{"pkill -fAu$USER worker", "worker", true, true},
		{"pkill -f -- -abc$", "-abc$", true, false},
		{"pkill -f -- -$name", "-$name", true, false},
		{"pkill --signal KILL -A worker", "worker", false, true},
	} {
		words := strings.Fields(tc.command)
		index, full, ancestors := PgrepPattern(words[0], words[1:])
		pattern := strings.Join(words[1:][index:min(index+1, len(words)-1)], "")
		if pattern != tc.pattern || full != tc.full || ancestors != tc.ancestors {
			t.Errorf("PgrepPattern(%q) = %q, full %t, ignoreAncestors %t", tc.command, pattern, full, ancestors)
		}
	}
}

func TestParsePgrepInverse(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]PgrepArgs{
		"pgrep -v -f x":              {Pattern: 2, Full: true, Inverse: true},
		"pgrep -fv x":                {Pattern: 1, Full: true, Inverse: true},
		"pgrep --inverse -f x":       {Pattern: 2, Full: true, Inverse: true},
		"pgrep --inv -f x":           {Pattern: 2, Full: true, Inverse: true},
		"pgrep -f x -v":              {Pattern: 1, Full: true, Inverse: true},
		"pgrep -f -d -v x":           {Pattern: 3, Full: true},
		"pgrep -f x -dv":             {Pattern: 1, Full: true},
		"pgrep --env --inverse -f x": {Pattern: 3, Full: true},
		"pgrep -f -- -v":             {Pattern: 2, Full: true},
	} {
		words := strings.Fields(command)
		if got := ParsePgrep(words[0], words[1:]); got != want {
			t.Errorf("ParsePgrep(%q) = %+v, want %+v", command, got, want)
		}
	}
}

func TestRedirWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op, n, target string
		literal, want bool
	}{
		{">", "", "out", true, true},
		{">", "2", "$log", false, true},
		{">|", "", "out", true, true},
		{"&>>", "", "out", true, true},
		{">&", "", "out", true, true},
		{">&", "1", "1-2", true, true},
		{">&", "2", "out", true, false},
		{">&", "2", "$fd", false, false},
		{">&", "", "", false, true},
		{">&", "", "", true, false},
		{">&", "", "2", true, false},
		{">&", "", "2-", true, false},
		{">&", "01", "out", true, true},
		{">&", "0", "out", true, false},
		{">&", "", "-", true, false},
		{"<", "", "in", true, false},
		{"<>", "", "both", true, false},
	} {
		if got := RedirWrites(tc.op, tc.n, tc.target, tc.literal); got != tc.want {
			t.Errorf("RedirWrites(%q, %q, %q, %t) = %t", tc.op, tc.n, tc.target, tc.literal, got)
		}
	}
}

func TestCommandLookupChangesNoVariable(t *testing.T) {
	t.Parallel()
	for command, unknown := range map[string]bool{
		"x=1; command -v source":    false,
		"x=1; command -pV eval":     false,
		"x=1; command source f":     true,
		"x=1; command -p source f":  true,
		"x=1; builtin -- source f":  true,
		"x=1; command builtin . f":  true,
		"x=1; command -- source -v": true,
	} {
		assigns, err := Assigns(command)
		if err != nil || len(assigns) != 1 {
			t.Fatalf("Assigns(%q) = %+v, %v", command, assigns, err)
		}
		if assigns[0].Unknown != unknown {
			t.Errorf("Assigns(%q): Unknown = %t, want %t", command, assigns[0].Unknown, unknown)
		}
	}
}

func TestQuote(t *testing.T) {
	t.Parallel()
	words := map[string]string{
		"":              "''",
		"a/b-c_1.go":    "a/b-c_1.go",
		"--x=y":         "--x=y",
		"=ls":           "'=ls'",
		"a b":           "'a b'",
		"it's":          `'it'\''s'`,
		"$HOME":         "'$HOME'",
		"~":             "'~'",
		"два\nслова`x`": "'два\nслова`x`'",
	}
	for word, want := range words {
		got := Quote(word)
		if got != want {
			t.Errorf("Quote(%q) = %s, want %s", word, got, want)
		}
		out, err := exec.Command("sh", "-c", "printf %s "+got).Output()
		if err != nil || string(out) != word {
			t.Errorf("sh reads %s as %q, %v", got, out, err)
		}
	}
}

// The indexes stay within the arguments whatever the words are.
func TestOperandIndexesStayWithinTheArguments(t *testing.T) {
	t.Parallel()
	words := []string{"", "-", "--", "-s", "-S", "-S -C", "-C", "-C/tmp", "--timeout", "-9", "-$S", "$x", "X=1", "--chdir=", "-p", "--f", "tool"}
	check := func(what string, args []string, low int, indexes ...int) {
		for _, index := range indexes {
			if index < low || index > len(args) {
				t.Errorf("%s(%q): index %d", what, args, index)
			}
		}
	}
	var try func(args []string)
	try = func(args []string) {
		index, _ := SourceFile(args)
		check("SourceFile", args, 0, index)
		for _, name := range []string{"env", "sudo", "xargs", "parallel", "nice", "exec"} {
			options, end := WrapperOptions(name, args)
			check("WrapperOptions "+name, args, 0, end)
			for _, option := range options {
				check("WrapperOptions "+name, args, 0, option.Index)
				check("WrapperOptions "+name, args, -1, option.ValueIndex)
			}
		}
		kill := ParseKill(args)
		check("ParseKill", args, 0, kill.Targets)
		for _, signal := range kill.Signals {
			check("ParseKill", args, 0, signal.Index)
		}
		for _, name := range []string{"pgrep", "pkill"} {
			index, _, _ := PgrepPattern(name, args)
			check("PgrepPattern", args, 0, index)
		}
		if len(args) < 3 {
			for _, word := range words {
				try(append(args[:len(args):len(args)], word))
			}
		}
	}
	try(nil)
}
