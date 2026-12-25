package main

import (
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/aiseeq/akit/v2/internal/cliouttest"
)

func init() {
	cliouttest.Main(func() {
		// pstop stops only a process of its own tree, so the target is started here.
		child := exec.Command("sleep", "60")
		if err := child.Start(); err != nil {
			panic(err)
		}
		os.Args = []string{os.Args[0], "--signal", "KILL", strconv.Itoa(child.Process.Pid)}
		main()
	})
}

func TestAnswerNotWritten(t *testing.T) {
	cliouttest.Check(t, cliouttest.Command{Name: "pstop", Failed: 1})
}
