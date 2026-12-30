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
	} {
		c.Name, c.Failed = "mut", 2
		cliouttest.Check(t, c)
	}
}
