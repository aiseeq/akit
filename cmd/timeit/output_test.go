package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
		{Args: []string{"--runs", "1", "--", "true"}},
	} {
		c.Name, c.Failed = "timeit", exitError
		cliouttest.Check(t, c)
	}
}
