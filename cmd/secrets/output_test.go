package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	registry := cliouttest.Write(t, "secrets/LEDGER.md", "## Demo\n\n| Место | Что | Откуда | Проверка | Где ещё | Статус |\n|---|---|---|---|---|---|\n")
	for _, c := range []cliouttest.Command{
		{Args: []string{"-h"}},
		{Args: []string{"find", "synthetic"}, Setup: registry},
		{Args: []string{"check"}, Setup: registry},
	} {
		c.Name, c.Failed = "secrets", 1
		cliouttest.Check(t, c)
	}
}
