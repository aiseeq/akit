package session

import "slices"

// subcommands are the first words that make claude run a command and not a session: those of claude --help and those
// only its code knows (config, project, remote-control, sandbox, serve, setup, worktree-hook, xaa).
var subcommands = []string{
	"accept-program", "agents", "attach", "auth", "auto-mode", "config", "doctor", "gateway", "import", "install", "kill",
	"logs", "mcp", "plugin", "plugins", "project", "purge", "remote-control", "respawn", "rm", "sandbox", "serve", "setup",
	"setup-token", "stop", "ultrareview", "update", "upgrade", "worktree-hook", "xaa",
}

// Subcommand reports whether claude takes word, as its first operand, for a command and not for a prompt.
func Subcommand(word string) bool { return slices.Contains(subcommands, word) }
