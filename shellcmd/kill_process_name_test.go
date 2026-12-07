package shellcmd

import (
	"errors"
	"strings"
	"testing"
)

// kill(1) from util-linux also takes a process name as its target; the kill
// builtins of bash, sh, zsh, ksh and mksh reject it. A wrapper executes the
// program, so a name behind a wrapper with an unknown option may be signalled.
func TestUnknownWrapperKillByProcessName(t *testing.T) {
	for _, src := range []string{
		"nice -Z v kill -9 firefox",
		"timeout --zzz v 5 kill -TERM sshd",
		"timeout --zzz v ' 5' kill -9 -1",
		"timeout --zzz v ' 5' kill firefox",
		"timeout -s KILL --zzz v ' 5' kill firefox",
		"sudo -Z v kill firefox",
		"env -Z v kill firefox",
		"setsid -Z v kill firefox",
		"command nice -Z v kill firefox",
		"exec nice -Z v kill firefox",
		"nice -Z v nice kill firefox",
		"nice -Z v kill -- firefox",
		"nice -Z v kill -s TERM firefox",
		"nice -Z v kill -q 1 firefox",
		"nice -Z v /usr/bin/kill firefox",
		"time -Z v kill firefox",
		"nice -Z v zsh -c 'command kill firefox'",
		"nice -Z v fish -c 'kill firefox'",
		"echo firefox | nice -Z v xargs kill",
		// xargs may take grep as the value of --zzz and run kill src.
		"echo src | xargs --zzz grep -r kill",
		"printf %s src | xargs --zzz grep -r kill",
	} {
		_, err := Find(src, "kill")
		if !errors.Is(err, errUnknownWrapperSignal) {
			t.Errorf("%s: err %v, want unknown wrapper signal", src, err)
		}
	}
}

func TestUnknownWrapperKillWithoutNameTarget(t *testing.T) {
	for _, src := range []string{
		"nice -Z v kill -l firefox",
		"nice -Z v kill -9",
		"nice -Z v kill -- ''",
		// /usr/bin/command runs the kill builtin of sh.
		"nice -Z v command kill firefox",
		"printf '' | nice -Z v xargs kill",
		"echo firefox | nice -Z v xargs command kill",
		// kill(1) matches the command name, never a path.
		"nice -Z v kill /usr/bin/firefox",
		"echo /usr/bin/firefox | nice -Z v xargs kill",
		"strace --zzz grep kill /var/log/syslog",
	} {
		calls, err := Find(src, "kill")
		if err != nil || len(calls) != 0 {
			t.Errorf("%s: calls %v, err %v", src, calls, err)
		}
	}
}

func TestKillRunsProgram(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		via  string
		want bool
	}{
		{"kill x", "", false},
		{"nice kill x", "nice", true},
		{"command kill x", "command", false},
		{"exec kill x", "exec", true},
		{"builtin kill x", "builtin", false},
		{"kill x", "time", true},
		{"kill x", "eval", false},
		{"noglob kill x", "noglob", false},
		{"nocorrect kill x", "nocorrect", false},
		{"kill x", "bash -c", false},
		{"kill x", "sh", false},
		{"kill x", "fish -c", true},
		{"command kill x", "fish -c command", true},
		{"builtin kill x", "fish -c builtin", false},
		{"command kill x", "zsh -c command", true},
		{"exec kill x", "zsh -c exec", false},
		{"command kill x", "ksh -c command", false},
		{"nice command kill x", "nice command", false},
		{"command exec kill x", "command exec", true},
		{"exec nice kill x", "exec nice", true},
		{"find . -exec kill x ;", "find -exec", true},
		{"find . -exec command kill x ;", "find -exec command", false},
		{"kill x", "zsh -c command command", true},
		{"kill x", "zsh -c builtin command", true},
		{"kill x", "zsh -c exec command", true},
		{"kill x", "zsh -c eval command", true},
		{"kill x", "zsh -c noglob command", true},
		{"kill x", "zsh -c nocorrect command", true},
		{"kill x", "zsh -c time command", true},
		{"kill x", "zsh -c nice command", false},
		{`command "/bin/kill" x`, "command", true},
		{"kill x", "nice v bash -c", false},
		{"kill x", "bash -c fish -c", true},
		{"kill x", "fish -c bash -c", false},
		{"kill x", "nice v fish -c command", true},
		{"/usr/bin/kill x", "", true},
		{"command '/bin/kill' x", "command", true},
		{`\/bin/kill x`, "bash -c", true},
		{"kill /x", "", false},
		{"kill x/killer", "", false},
	} {
		call := Call{Name: "kill", Raw: tc.raw, Via: strings.Fields(tc.via)}
		if got := killRunsProgram(&call); got != tc.want {
			t.Errorf("%q via %q: got %t, want %t", tc.raw, tc.via, got, tc.want)
		}
	}
}

func TestSignalCallProcessName(t *testing.T) {
	for _, tc := range []struct {
		args string
		via  string
		want bool
	}{
		{"-9 firefox", "nice", true},
		{"-9 firefox", "", false},
		{"-9 firefox", "command", false},
		{"firefox", "sudo", true},
		{"-9", "nice", false},
		{"-l firefox", "nice", false},
		{"-- firefox", "nice", true},
		{"-- firefox", "", false},
		{"-s TERM firefox", "env", true},
		{"--timeout 1000 KILL firefox", "timeout", true},
		{"-9 123", "", true},
		{"-9 /usr/bin/firefox", "nice", false},
		{"-- ./firefox", "nice", false},
	} {
		call := Call{Name: "kill", Raw: "kill " + tc.args, Args: strings.Fields(tc.args), Via: strings.Fields(tc.via)}
		if got := signalCall(&call); got != tc.want {
			t.Errorf("kill %s via %q: got %t, want %t", tc.args, tc.via, got, tc.want)
		}
	}
	empty := Call{Name: "kill", Args: []string{"--", ""}, Via: []string{"nice"}}
	if signalCall(&empty) {
		t.Error("empty word counted as a process name")
	}
	empty.Args = []string{""}
	if signalCall(&empty) {
		t.Error("empty word counted as a process name before --")
	}
}

func TestXargsKillReceivesProcessName(t *testing.T) {
	for _, tc := range []struct {
		src   string
		names bool
		want  bool
	}{
		{"echo src | xargs --zzz v kill", true, true},
		{"echo src | xargs --zzz v kill", false, false},
		{"printf '' | xargs --zzz v kill", true, false},
		{"echo -1 | xargs --zzz v kill", false, true},
	} {
		c := cmd{call: Call{Name: "xargs", Offset: strings.Index(tc.src, "xargs")}, source: tc.src}
		got, err := xargsMayReceiveSignalTarget(c, nil, tc.names)
		if err != nil || got != tc.want {
			t.Errorf("%s names %t: got %t, %v; want %t", tc.src, tc.names, got, err, tc.want)
		}
	}
}

// GNU timeout reads its duration with strtod, which skips leading white space.
func TestTimeoutDurationLeadingSpace(t *testing.T) {
	for value, want := range map[string]bool{" 5": true, "\t5": true, "\n\v\f\r 1.5s": true, " 0x5": true, "5 ": false, " ": false, "kill": false} {
		if got := uncertainPositionalValid("timeout", value); got != want {
			t.Errorf("%q: got %t, want %t", value, got, want)
		}
	}
}
