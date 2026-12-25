package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
		{Args: []string{"file", "f.txt"}, Setup: cliouttest.Write(t, "f.txt", "text\n")},
	} {
		c.Name, c.Failed = "wfor", exitUsage
		cliouttest.Check(t, c)
	}
}

// The write of the answer into a pipe nobody reads ends wfor at once: the commands have ended before it.
func TestCommandsEndBeforeTheAnswer(t *testing.T) {
	var pid string
	cliouttest.Check(t, cliouttest.Command{
		Name: "wfor", Failed: exitUsage,
		Args: []string{"ok", "echo $$ >pid; sleep 60", "file", "pid", "--any", "--every", "10ms"},
		Setup: func(home string) {
			pid = filepath.Join(home, "pid")
			if err := os.RemoveAll(pid); err != nil {
				t.Fatal(err)
			}
		},
	})
	assertEnded(t, pid)
}
