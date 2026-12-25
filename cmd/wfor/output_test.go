package main

import (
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
