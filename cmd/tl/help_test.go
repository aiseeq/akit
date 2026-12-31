package main

import (
	"embed"
	"errors"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/clihelp"
	"time"
)

//go:embed *.go
var sourceFiles embed.FS

//go:embed testdata/listings.json testdata/waits.json
var expectedAnswers embed.FS

func TestMachineHelp(t *testing.T) {
	t.Parallel()
	root, restore, traces := machineHelp, machineHelp, machineHelp // each command has its own flags and parser
	root.Commands, restore.Commands, traces.Commands = root.Commands[:1], root.Commands[1:2], root.Commands[2:]
	clihelp.CheckSourceFS(t, sourceFiles, root, []string{"main", "start", "parseArgs", "setSwitch", "setFlag", "setOtherFlag"}, map[string]string{"--tmp": "flag of traces", "--to": "flag of restore", "--list": "flag of restore", "-": "prefix used to identify flags", "--": "separator is refused; tl treats positional words as refs", "--heavy": "internal graft command argument", "--local": "internal graft command argument", "-c": "internal ionice command argument", "--limit": "recognized only to reject a foreign event-count flag", "--head": "recognized only to reject a foreign event-count flag", "-n": "recognized only to reject a foreign event-count flag"})
	if machineHelp.Commands[0].Rest != "args" || !machineHelp.Commands[0].NoDashdash {
		t.Fatal("help does not describe positional session or reference arguments")
	}
	if !strings.Contains(machineHelp.Commands[0].Desc, "4 read or write error") {
		t.Fatalf("machine help omits read error exit code: %q", machineHelp.Commands[0].Desc)
	}
	if _, e := parseArgs([]string{"--", "session"}, time.Now()); e == nil {
		t.Error("parseArgs accepted -- as a separator")
	}
	values := map[string]string{"--role": "user", "--since": "1h", "--until": "1h", "--gap": "1m", "--key-gap": "1m", "--grep": "x", "--raw": "x", "--around": "1", "-C": "0", "--project": "x", "--wait": "go", "--q": "50", "--max": "1", "--width": "1"}
	companions := map[string][]string{"--around": {"--grep", "x"}, "--gap": {"--all", "--worktime", "--grep", "x"}, "--key-gap": {"--all", "--worktime", "--grep", "x"}, "--workweek": {"--all", "--worktime", "--grep", "x"}, "--q": {"--wait", "go"}, "--json": {"--raw", "x"}}
	clihelp.CheckFlags(t, root, func(f string) []string { return tlFlagArgs(f, values, companions) }, func(f string) []string { return tlMissingArgs(f, companions) }, func(a []string) error {
		_, e := parseArgs(a, time.Now())
		if errors.Is(e, errHelp) || errors.Is(e, errHelpJSON) {
			return nil
		}
		return e
	})
	clihelp.CheckSourceFS(t, sourceFiles, restore, []string{"parseRestoreArgs"}, map[string]string{"-": "prefix used to identify flags"})
	clihelp.CheckFlags(t, restore, func(f string) []string {
		if f == "--to" {
			return []string{"id", f, "dir"}
		}
		return []string{"id", f}
	}, func(f string) []string { return []string{"id", f} }, func(a []string) error {
		if _, err := parseRestoreArgs(a); !errors.Is(err, errHelp) {
			return err
		}
		return nil
	})
	const id = "11111111-2222-3333-4444-555555555555"
	clihelp.CheckSourceFS(t, sourceFiles, traces, []string{"parseTracesArgs"}, map[string]string{"-": "prefix used to identify flags"})
	clihelp.CheckFlags(t, traces, func(f string) []string {
		if f == "--tmp" {
			return []string{id, f, "/dir"}
		}
		return []string{id, f}
	}, func(f string) []string { return []string{id, f} }, func(a []string) error {
		if _, _, err := parseTracesArgs(a); !errors.Is(err, errHelp) {
			return err
		}
		return nil
	})
	clihelp.CheckHelpJSON(t, "tl", main)
}
func tlFlagArgs(f string, values map[string]string, companions map[string][]string) []string {
	if f == "-h" || f == "--help" || f == "--help-json" {
		return []string{f}
	}
	a := append([]string{}, companions[f]...)
	a = append(a, f)
	if v, ok := values[f]; ok {
		a = append(a, v)
	}
	if f == "--codex" || f == "--codex-ext" || f == "--project" || f == "--no-subagents" {
		a = append([]string{"--all"}, a...)
	}
	if f == "--worktime" {
		a = append(a, "--all", "--grep", "x")
	}
	return a
}
func tlMissingArgs(f string, companions map[string][]string) []string {
	if f == "-h" || f == "--help" || f == "--help-json" {
		return []string{f}
	}
	a := append([]string{}, companions[f]...)
	a = append(a, f)
	if f == "--codex" || f == "--codex-ext" || f == "--project" || f == "--no-subagents" {
		a = append([]string{"--all"}, a...)
	}
	if f == "--worktime" {
		a = append(a, "--all", "--grep", "x")
	}
	return a
}
