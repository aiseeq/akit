package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
	} {
		c.Name, c.Failed = "claude-rules-export", exitUsage
		cliouttest.Check(t, c)
	}
}
