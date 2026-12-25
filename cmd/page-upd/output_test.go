package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
		{Args: []string{"page.html", "page.html"}, Setup: cliouttest.Write(t, "page.html", "<html><body><main><p>text</p></main></body></html>")},
	} {
		c.Name, c.Failed = "page-upd", 1
		cliouttest.Check(t, c)
	}
}
