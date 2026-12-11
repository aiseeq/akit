package shellcmd

import (
	"testing"
)

// A word names the same program behind a wrapper as on its own.
func TestCallsProgramWord(t *testing.T) {
	for _, tc := range []struct{ before, word, name string }{
		{`X=/usr/bin/kill; `, `$X`, "kill"},
		{`X=/usr/bin/kill; `, `${X}`, "kill"},
		{`X=/usr/bin/kill; `, `"$X"`, "kill"},
		{`X='/usr/bin/kill -9'; `, `$X`, "kill"},
		{`X='/usr/bin/kill -9'; `, `"$X"`, "kill -9"},
		{`X=' '; `, `"$X"`, " "},
		{``, `$X`, "$X"},
		{``, `"$X"`, "$X"},
		{`X=$(date); `, `"$X"`, ""},
		{`X=$1; `, `"$X"`, "$1"},
		{`X=kill; `, `'$X'`, "$X"},
		{`X=kill; `, `"$X/"a`, "a"},
		{`X=kill; `, `"${X:-1}"`, "${X:-1}"},

		{``, `$'\x6b'ill`, "kill"},
		{``, `k$'\x69'll`, "kill"},
		{``, `$HOME/bin/$'\x6bill'`, "kill"},
		{``, `"$HOME"/bin/'kill'`, "kill"},
		{``, `$HOME/bin/$"kill"`, "kill"},
		{``, `$HOME/bin/'\x6bill'`, `\x6bill`},

		{``, `/usr/bin/k{i,}ll`, "kill"},
		{``, `"/usr"/bin/k{i,}ll`, "kill"},
		{``, `k{i,}l{l,}`, "kill"},
		{``, `{{kill,a},b}`, "kill"},
		{``, `kil{l..n}`, "kill"},
		{``, `$HOME/k{i,}ll`, "kill"},
		{``, `{$'\x6bill',a}`, "kill"},
		{``, `{,kill}`, "kill"},
		{``, `{,,{,kill}}`, "kill"},
		{``, `{,kill}{,x}`, "x"},
		{``, `{,x}{,}`, "x"},
		{``, `{,kill,a}`, "kill"},
		{``, `{,a}kill`, "kill"},
		{``, `{,}`, "{,}"},
		{``, `k{,x}ill`, "kill"},
		{``, `{k,x}ill`, "kill"},
		{``, `k{i}ll`, "k{i}ll"},
		{``, `'k{i,}ll'`, "k{i,}ll"},
		{``, `k\{i,}ll`, "k{i,}ll"},
		{`set +B; `, `k{i,}ll`, "k{i,}ll"},
		{`set +B; eval "$y"; `, `k{i,}ll`, "kill"},
	} {
		for _, wrapper := range []string{"", "nice ", "sudo nice ", "timeout 5 "} {
			script := tc.before + wrapper + tc.word + " 1"
			calls, err := Calls(script)
			if err != nil {
				t.Errorf("%s: %v", script, err)
				continue
			}
			last := calls[len(calls)-1]
			if last.Name != tc.name || len(last.Args) == 0 || last.Args[len(last.Args)-1] != "1" {
				t.Errorf("%s: %q %q, want %q", script, last.Name, last.Args, tc.name)
			}
		}
	}
}

// A wrapper and a shell in a variable run what is after them.
func TestCallsWrapperInVariable(t *testing.T) {
	for _, script := range []string{
		`X=nice; sudo $X kill 1`,
		`X=nice; sudo "$X" kill 1`,
		`X=bash; nice $X -c 'kill 1'`,
		`X=' '; $X kill 1`,
		`X=' '; $X k{i,}ll 1`,
		`X=' '; Y=kill; $X $Y 1`,
		`X=' '; nice $X kill 1; kill 1`,
	} {
		calls, err := Calls(script)
		if err != nil {
			t.Errorf("%s: %v", script, err)
			continue
		}
		if last := calls[len(calls)-1]; last.Name != "kill" {
			t.Errorf("%s: %+v", script, calls)
		}
	}
}
