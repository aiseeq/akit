package clihelp

import (
	"fmt"
	"os"
	"testing"
)

// The child leaves the test by os.Exit, past the cleanup of its temporary folders: the check removes them itself.
func TestMachineHelp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	CheckHelpJSON(t, "sample", func() { fmt.Println(`{"tool":"sample"}`) })
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("the child left %v", left)
	}
}
