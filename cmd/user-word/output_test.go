package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	t.Parallel()
	const file = ".claude/projects/-home-x/6a7b8c9d-0000-4000-8000-000000000009.jsonl"
	transcript := cliouttest.Write(t, file,
		`{"type":"user","origin":{"kind":"human"},"timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"synthetic fragment"}}`+"\n")
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
		{Args: []string{file, "synthetic"}, Setup: transcript},
		{Args: []string{"--search", "synthetic"}, Setup: transcript},
	} {
		c.Name, c.Failed = "user-word", exitUsage
		cliouttest.Check(t, c)
	}
}
