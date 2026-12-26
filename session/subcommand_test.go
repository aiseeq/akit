package session

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSubcommand(t *testing.T) {
	for _, word := range []string{"accept-program", "ultrareview", "worktree-hook", "mcp"} {
		if !Subcommand(word) {
			t.Errorf("%s is a command", word)
		}
	}
	for _, word := range []string{"", "fix", "MCP", "--resume"} {
		if Subcommand(word) {
			t.Errorf("%q is not a command", word)
		}
	}
	if !slices.IsSorted(subcommands) || len(slices.Compact(slices.Clone(subcommands))) != len(subcommands) {
		t.Error("the list is not sorted or has a word twice")
	}
}

var helpCommand = regexp.MustCompile(`(?m)^  ([a-z][a-z0-9|-]*)(?: |$)`)

// helpCommands are the names, aliases too, under "Commands:" of a claude --help.
func helpCommands(help string) []string {
	_, commands, _ := strings.Cut(help, "\nCommands:\n")
	var names []string
	for _, m := range helpCommand.FindAllStringSubmatch(commands, -1) {
		names = append(names, strings.Split(m[1], "|")...)
	}
	return names
}

func TestHelpCommands(t *testing.T) {
	help := "Usage: claude\n\nOptions:\n  -p, --print  Print\n\nCommands:\n" +
		"  stop|kill <id>    Stop a session, `claude\n                    attach` opens it\n  brand-new2\n                    Does it\n"
	if got, want := helpCommands(help), []string{"stop", "kill", "brand-new2"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// A new Claude Code may bring a command: it goes to the list by hand.
func TestSubcommandsOfInstalledClaude(t *testing.T) {
	path, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("no claude here: ", err)
	}
	if _, err := os.Stat(path); err != nil { // a cached result ends with an update of the program
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), path, "--help")
	cmd.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR="+t.TempDir())
	help, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	names := helpCommands(string(help))
	if !slices.Contains(names, "mcp") {
		t.Fatalf("no commands read from the help: %q", names)
	}
	for _, name := range names {
		if !Subcommand(name) {
			t.Errorf("claude has a command %q that the list misses", name)
		}
	}
}
