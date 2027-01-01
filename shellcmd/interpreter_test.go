package shellcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Each case runs in the interpreter itself too, when the machine has it: # in args stands for a text that prints text, the
// files print file and standard input prints stdin.
func TestInterpreterProgram(t *testing.T) {
	texts := map[string]string{"node": `console.log("text")`, "ruby": `puts "text"`, "perl": `print "text\n"`}
	suffixes := map[string]string{"node": "js", "ruby": "rb", "perl": "pl"}
	tests := []struct {
		command string // words separated by spaces
		source  ScriptSource
		index   int
		script  string
	}{
		{"node -e #", ScriptText, 1, "#"},
		{"node -e # a", ScriptText, 1, "#"},
		{"node -pe #", ScriptText, 1, "#"},
		{"node -p #", ScriptText, 1, "#"},
		{"node --print #", ScriptText, 1, "#"},
		{"node --eval #", ScriptText, 1, "#"},
		{"node --eval=#", ScriptText, 0, "#"},
		{"node --no-warnings -e #", ScriptText, 2, "#"},
		{"node -p -e #", ScriptText, 2, "#"},
		{"node -p", ScriptStdin, 1, ""},
		{"node --print=x", ScriptStdin, 1, ""},
		{"node --print=x #", ScriptText, 1, "#"},
		{"node -p --no-warnings f.js", ScriptFile, 2, "f.js"},
		{"node --disable-warning X f.js", ScriptFile, 2, "f.js"},
		{"node --unhandled-rejections warn f.js", ScriptFile, 2, "f.js"},
		{"node --unhandled-rejections=warn f.js", ScriptFile, 1, "f.js"},
		{"node -e -1", NoScript, 2, ""},
		{"node -r -- f.js", NoScript, 3, ""},
		{"node -p -", ScriptStdin, 2, ""},
		{"node -p -- f.js", ScriptFile, 2, "f.js"},
		{"node -r ./m.js f.js", ScriptFile, 2, "f.js"},
		{"node --require=./m.js f.js", ScriptFile, 1, "f.js"},
		{"node --require ./m.js", ScriptStdin, 2, ""},
		{"node -C dev f.js a", ScriptFile, 2, "f.js"},
		{"node --title x f.js", ScriptFile, 2, "f.js"},
		{"node -- f.js", ScriptFile, 1, "f.js"},
		{"node - a", ScriptStdin, 1, ""},
		{"node -- -", ScriptStdin, 2, ""},
		{"node -- - a", ScriptStdin, 2, ""},
		{"node --", ScriptStdin, 1, ""},
		{"node", ScriptStdin, 0, ""},
		{"node -e", NoScript, 1, ""},
		{"node -pe", NoScript, 1, ""},
		{"node -r", NoScript, 1, ""},
		{"node -c", NoScript, 1, ""},
		{"node --check", NoScript, 1, ""},
		{"node -c -", NoScript, 2, ""},
		{"node -c -- -", NoScript, 3, ""},

		{"ruby -rcsv f.rb", ScriptFile, 1, "f.rb"},
		{"ruby -r set f.rb", ScriptFile, 2, "f.rb"},
		{"ruby -X . f.rb", ScriptFile, 2, "f.rb"},
		{"ruby --parser prism f.rb", ScriptFile, 2, "f.rb"},
		{"ruby --encoding=utf-8 f.rb", ScriptFile, 1, "f.rb"},
		{"ruby --crash-report t f.rb", ScriptFile, 2, "f.rb"},
		{"ruby --crash-report=t f.rb", ScriptFile, 1, "f.rb"},
		{"ruby -Ku f.rb", ScriptFile, 1, "f.rb"},
		{"ruby -Ke f.rb", ScriptFile, 1, "f.rb"},
		{"ruby -Kue #", ScriptText, 1, "#"},
		{"ruby -e # f.rb", ScriptText, 1, "#"},
		{"ruby -e#", ScriptText, 0, "#"},
		{"ruby -e", NoScript, 1, ""},
		{"ruby - a", ScriptStdin, 1, ""},
		{"ruby -- - a", ScriptStdin, 2, ""},
		{"ruby", ScriptStdin, 0, ""},

		{"perl -lane # f.pl", ScriptText, 1, "#"},
		{"perl -e # f.pl", ScriptText, 1, "#"},
		{"perl -e#", ScriptText, 0, "#"},
		{"perl -E #", ScriptText, 1, "#"},
		{"perl -I lib f.pl", ScriptFile, 2, "f.pl"},
		{"perl -Mstrict f.pl", ScriptFile, 1, "f.pl"},
		{"perl -w -- f.pl", ScriptFile, 2, "f.pl"},
		{"perl -e", NoScript, 1, ""},
		{"perl -I", NoScript, 1, ""},
		{"perl -", ScriptStdin, 1, ""},
		{"perl -- -", ScriptStdin, 2, ""},
		{"perl", ScriptStdin, 0, ""},
	}
	outputs := map[ScriptSource]string{ScriptText: "text", ScriptFile: "file", ScriptStdin: "stdin"}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			t.Parallel()
			words := strings.Fields(tt.command)
			name, args := words[0], words[1:]
			for i := range args {
				args[i] = strings.Replace(args[i], "#", texts[name], 1)
			}
			source, index, script := InterpreterProgram(name, args)
			if want := strings.Replace(tt.script, "#", texts[name], 1); source != tt.source || index != tt.index || script != want {
				t.Fatalf("InterpreterProgram = (%v, %d, %q), want (%v, %d, %q)", source, index, script, tt.source, tt.index, want)
			}
			if _, err := exec.LookPath(name); err != nil {
				return
			}
			dir := t.TempDir()
			for file, body := range map[string]string{"m.js": "", "f." + suffixes[name]: strings.Replace(texts[name], "text", "file", 1)} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(name, args...)
			cmd.Dir = dir
			cmd.Stdin = strings.NewReader(strings.Replace(texts[name], "text", "stdin", 1))
			out, err := cmd.Output()
			got, _, _ := strings.Cut(string(out), "\n")
			if got != outputs[source] || err != nil && source != NoScript {
				t.Fatalf("%s itself printed %q, %v, want %q", name, out, err, outputs[source])
			}
		})
	}
}

// What these print is not the program's.
func TestInterpreterProgramByTable(t *testing.T) {
	for _, tt := range []struct {
		name   string
		args   []string
		source ScriptSource
		index  int
		script string
	}{
		{"perl", []string{"-de", "0"}, ScriptText, 1, "0"},
		{"node", []string{"-e", "0"}, ScriptText, 1, "0"},
		{"node", []string{"--eval=0"}, ScriptText, 0, "0"},
		{"node", []string{"--inspect", "f.js"}, ScriptFile, 1, "f.js"},
		{"node", []string{"--test", "f.js"}, ScriptFile, 1, "f.js"},
		{"node", []string{"--env-file-if-exists", ".env", "f.js"}, ScriptFile, 2, "f.js"},
		{"node", []string{"--test"}, NoScript, 1, ""},
		{"node", []string{"--run", "build"}, NoScript, 2, ""},
		{"node", []string{"--run", "build", "--", "f.js"}, NoScript, 4, ""},
		{"node", []string{"--run=build", "f.js"}, NoScript, 2, ""},
		{"node", []string{"", "a"}, ScriptStdin, 1, ""},
		{"perl", []string{""}, ScriptStdin, 1, ""},
		{"ruby", []string{"-e", ""}, ScriptText, 1, ""},
		{"node", []string{"-c", "f.js"}, ScriptFile, 1, "f.js"},
		{"ruby", []string{"-X", "dir", "f.rb"}, ScriptFile, 2, "f.rb"},
		{"sed", []string{"-i", "s/a/b/", "f"}, NoScript, 3, ""},
	} {
		source, index, script := InterpreterProgram(tt.name, tt.args)
		if source != tt.source || index != tt.index || script != tt.script {
			t.Errorf("InterpreterProgram(%s, %q) = (%v, %d, %q), want (%v, %d, %q)", tt.name, tt.args, source, index, script, tt.source, tt.index, tt.script)
		}
	}
}
