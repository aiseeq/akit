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

func TestParseKill(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]KillArgs{
		"123":                    {"", -1, 0, false},
		"-s0 0":                  {"0", 0, 1, false},
		"-n9 5":                  {"9", 0, 1, false},
		"-s 0 -9 -1":             {"0", 1, 2, false},
		"-0 -s 9 -- -1":          {"9", 2, 4, false},
		"-9 -1":                  {"9", 0, 1, false},
		"-- -1":                  {"", -1, 1, false},
		"-KILL %1":               {"KILL", 0, 1, false},
		"-stop 5":                {"stop", 0, 1, false},
		"-sigterm 5":             {"sigterm", 0, 1, false},
		"-sTERM 5":               {"TERM", 0, 1, false},
		"-s$S 5":                 {"$S", 0, 1, false},
		"-$S 5":                  {"$S", 0, 1, false},
		"--signal=TERM 5":        {"TERM", 0, 1, false},
		"--signal KILL --all 5":  {"KILL", 1, 3, false},
		"--timeout 10 KILL -9 5": {"9", 3, 4, false},
		"-q 1 5":                 {"", -1, 2, false},
		"-9 $PID":                {"9", 0, 1, false},
		"-9":                     {"9", 0, 1, false},
		"-s":                     {"", -1, 1, false},
		"-q":                     {"", -1, 1, false},
		"-":                      {"", -1, 0, false},
		"-l 9":                   {"", -1, 2, true},
		"--table":                {"", -1, 1, true},
		"":                       {"", -1, 0, false},
	} {
		args := strings.Fields(command)
		if got := ParseKill(args); got != want {
			t.Errorf("ParseKill(%q) = %+v, want %+v", command, got, want)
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
