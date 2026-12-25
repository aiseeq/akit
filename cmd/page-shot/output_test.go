package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	for _, c := range []cliouttest.Command{
		{
			Args:  []string{"--polished", "0", "--by", "synthetic", "page.html"},
			Setup: cliouttest.Write(t, "config/akit/polish", "journal=~/journal\nskip-after=2\n"),
		},
	} {
		c.Name, c.Failed = "page-shot", exitError
		cliouttest.Check(t, c)
	}
}
