package shellcmd

import "testing"

func TestPythonProgram(t *testing.T) {
	tests := []struct {
		args   []string
		source ScriptSource
		index  int
		script string
	}{
		{[]string{"-W", "ignore", "f.py"}, ScriptFile, 2, "f.py"},
		{[]string{"-Wignore", "f.py"}, ScriptFile, 1, "f.py"},
		{[]string{"-X", "dev", "f.py"}, ScriptFile, 2, "f.py"},
		{[]string{"-IW", "ignore", "f.py"}, ScriptFile, 2, "f.py"},
		{[]string{"--", "f.py"}, ScriptFile, 1, "f.py"},
		{[]string{"-c", "TEXT", "a"}, ScriptText, 1, "TEXT"},
		{[]string{"-Ic", "TEXT", "a"}, ScriptText, 1, "TEXT"},
		{[]string{"-m", "mod", "a"}, ScriptModule, 1, "mod"},
		{[]string{"-", "a"}, ScriptStdin, 1, ""},
		{nil, ScriptStdin, 0, ""},
		{[]string{"--"}, ScriptStdin, 1, ""},
		{[]string{"-cTEXT"}, ScriptText, 0, "TEXT"},
		{[]string{"-mMOD"}, ScriptModule, 0, "MOD"},
		{[]string{"--version"}, NoScript, 1, ""},
		{[]string{"--help-xoptions"}, NoScript, 1, ""},
		{[]string{"--", "-", "a"}, ScriptStdin, 2, ""},
		{[]string{"--", "-c", "a"}, ScriptFile, 1, "-c"},
		{[]string{"", "a"}, ScriptFile, 0, ""},
		{[]string{"-W", "ignore"}, ScriptStdin, 2, ""},
		{[]string{"-W"}, NoScript, 1, ""},
		{[]string{"-c"}, NoScript, 1, ""},
		{[]string{"-uOOm", "mod", "a"}, ScriptModule, 1, "mod"},
		{[]string{"-IV", "f.py"}, NoScript, 2, ""},
		{[]string{"-Vc", "TEXT"}, NoScript, 2, ""},
		{[]string{"-?", "f.py"}, NoScript, 2, ""},
		{[]string{"-z", "f.py"}, NoScript, 2, ""},
		{[]string{"--unknown", "f.py"}, NoScript, 2, ""},
		{[]string{"--check-hash-based-pycs", "always", "f.py"}, ScriptFile, 2, "f.py"},
		{[]string{"--check-hash-based-pycs", "-"}, NoScript, 2, ""},
		{[]string{"--check-hash-based-pycs=always", "f.py"}, NoScript, 2, ""},
	}
	for _, tt := range tests {
		source, index, script := PythonProgram(tt.args)
		if source != tt.source || index != tt.index || script != tt.script {
			t.Errorf("PythonProgram(%q) = (%v, %d, %q), want (%v, %d, %q)", tt.args, source, index, script, tt.source, tt.index, tt.script)
		}
	}
}
