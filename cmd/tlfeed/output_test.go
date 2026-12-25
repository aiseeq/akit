package main

import (
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() { cliouttest.Main(main) }

func TestAnswerNotWritten(t *testing.T) {
	cliouttest.Check(t, cliouttest.Command{Name: "tlfeed", Args: []string{"-h"}, Failed: 1})
}
