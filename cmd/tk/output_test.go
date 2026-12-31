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
		{Args: []string{"guide"}},
		{Args: []string{"ls"}, Setup: cliouttest.Write(t, "docs/tasks/README", "")},
		{Args: []string{"show", "demo"}, Setup: cliouttest.Write(t, "docs/tasks/20261025-1000-LOW-demo.md", "# Demo\n\n**Статус**: новая\n")},
	} {
		c.Name, c.Failed = "tk", exitUsage
		cliouttest.Check(t, c)
	}
}
