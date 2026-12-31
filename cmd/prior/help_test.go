package main

import (
	"embed"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/clihelp"
)

//go:embed *.go
var sourceFiles embed.FS

func TestMachineHelp(t *testing.T) {
	if !strings.Contains(usage, "Exit: 0") || !strings.Contains(usage, strconv.Itoa(exitUsage)+" ошибка") {
		t.Fatalf("usage is missing the exit codes: %q", usage)
	}
	clihelp.CheckSourceFS(t, sourceFiles, machineHelp, []string{"parseArgs"}, map[string]string{"-": "prefix used to reject unrecognized leading-dash words"})
	if !machineHelp.Commands[0].NoDashdash {
		t.Fatal("help does not describe -- as an ordinary search word")
	}
	if _, _, err := parseArgs([]string{"--", "foo"}); err == nil {
		t.Error("parseArgs accepted -- as a separator")
	}
	if !machineHelp.Commands[0].NoEquals {
		t.Fatal("help does not say that --flag=value is refused")
	}
	for _, flag := range []string{"-i=1", "--ignore-case=1"} {
		if _, _, err := parseArgs([]string{flag, "foo"}); err == nil {
			t.Errorf("parseArgs accepted %s", flag)
		}
	}
	clihelp.CheckFlags(t, machineHelp, func(flag string) []string {
		args := []string{flag}
		if flag != "-h" && flag != "--help" && flag != "--help-json" {
			args = append(args, "topic")
		}
		return args
	}, func(flag string) []string {
		if flag == "-h" || flag == "--help" || flag == "--help-json" {
			return []string{flag}
		}
		return []string{flag, "topic"}
	}, func(args []string) error {
		_, _, err := parseArgs(args)
		if errors.Is(err, errHelp) || errors.Is(err, errHelpJSON) {
			return nil
		}
		return err
	})
	clihelp.CheckHelpJSON(t, "prior", main)
}
