package shellcmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testShellCommand(t *testing.T, ctx context.Context, tempDir string, env []string, name string, args ...string) *exec.Cmd {
	t.Helper()
	var cmd *exec.Cmd
	if ctx != nil {
		cmd = exec.CommandContext(ctx, name, args...)
	} else {
		cmd = exec.Command(name, args...)
	}
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, "TMPDIR=") && !strings.HasPrefix(entry, "TMPPREFIX=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	// zsh names the files of =(…) and here-documents by TMPPREFIX (default
	// /tmp/zsh), not by TMPDIR.
	cmd.Env = append(cmd.Env, "TMPDIR="+tempDir, "TMPPREFIX="+filepath.Join(tempDir, "zsh"))
	return cmd
}

func TestShellCommandUsesTestTempDir(t *testing.T) {
	tempDir := t.TempDir()
	cmd := testShellCommand(t, nil, tempDir, []string{"TMPDIR=/tmp", "TMPPREFIX=/tmp/zsh"}, "true")
	got := map[string]string{}
	for _, entry := range cmd.Env {
		if name, value, ok := strings.Cut(entry, "="); ok {
			got[name] = value
		}
	}
	if got["TMPDIR"] != tempDir {
		t.Fatalf("TMPDIR = %q, want test directory %q", got["TMPDIR"], tempDir)
	}
	if want := filepath.Join(tempDir, "zsh"); got["TMPPREFIX"] != want {
		t.Fatalf("TMPPREFIX = %q, want %q", got["TMPPREFIX"], want)
	}
}
