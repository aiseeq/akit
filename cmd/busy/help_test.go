package main

import (
	"embed"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/clihelp"
)

//go:embed *.go
var sourceFiles embed.FS

func TestMachineHelp(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := t.TempDir()
	cmd := exec.Command("git", "init", "-q", repo)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	// A fixed clock keeps the sample --half-until and --quiet-until times in the future.
	now := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.Local)
	clihelp.CheckSourceFS(t, sourceFiles, machineHelp, []string{"parseArgs", "setSwitch", "set"}, map[string]string{"--": "prefix that distinguishes flags from positional arguments"})
	if !machineHelp.Commands[0].NoDashdash {
		t.Fatal("help does not say that -- is refused")
	}
	if _, err := parseArgs([]string{"--"}, now); err == nil {
		t.Error("parseArgs accepted --")
	}
	values := map[string]string{"--runnable": "2", "--mem-some": "5", "--io-full": "5", "--dirty-mb": "10", "--window": "1s", "--proc": "/proc", "--half-until": "14:45", "--half": "1h", "--quiet-until": "14:45", "--quiet": "1h", "--why": "test", "--rush": repo, "--ticket": "ticket", "--branch": "hotfix/*"}
	clihelp.CheckFlags(t, machineHelp, func(flag string) []string {
		if flag == "--ticket" {
			return []string{"--rush", repo, flag, "ticket"}
		}
		args := []string{flag}
		if value, ok := values[flag]; ok {
			args = append(args, value)
		}
		if flag == "--rush" {
			args = append(args, "--ticket", "ticket")
		}
		if flag == "--branch" {
			args = append([]string{"--rush", repo, "--ticket", "ticket"}, args...)
		}
		if flag == "--why" {
			args = append([]string{"--quiet", "1h"}, args...)
		}
		return args
	}, func(flag string) []string { return []string{flag} }, func(args []string) error {
		_, err := parseArgs(args, now)
		if errors.Is(err, errHelp) || errors.Is(err, errHelpJSON) {
			return nil
		}
		return err
	})
	clihelp.CheckHelpJSON(t, "busy", main)
}
