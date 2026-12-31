package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	t.Parallel()
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
		{Args: []string{"--version"}},
	} {
		c.Name, c.Failed = "tl", exitRead
		cliouttest.Check(t, c)
	}
}
