package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
		{Args: []string{"old", "new", "f.txt"}, Setup: cliouttest.Write(t, "f.txt", "old\n")},
		{Args: []string{"--dry-run", "old", "new", "f.txt"}, Setup: cliouttest.Write(t, "f.txt", "old\n")},
	} {
		c.Name, c.Failed = "sub", exitUsage
		cliouttest.Check(t, c)
	}
}
