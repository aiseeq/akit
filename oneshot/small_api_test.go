package oneshot

import (
	"reflect"
	"testing"
)

func TestCleanEnv(t *testing.T) {
	in := []string{"PATH=/bin", "CLAUDE_CODE_SESSION_NAME=x", "CLAUDE_PID=7", "CLAUDE_CODE_SESSION_ID=id", "CLAUDECODE=1", "CODEX_HOME=/x", "CLAUDE_CODE_ENTRYPOINT=cli"}
	want := []string{"PATH=/bin", "CODEX_HOME=/x", "CLAUDE_CODE_ENTRYPOINT=cli"}
	if got := CleanEnv(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("CleanEnv = %q, want %q", got, want)
	}
}
