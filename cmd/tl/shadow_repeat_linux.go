package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/aiseeq/akit/proc"
)

// shadowRepeatStop asks the repeat to stop with an interrupt: graft leaves its queue and ends its command.
func shadowRepeatStop(cmd *exec.Cmd) func() error {
	return func() error { return proc.SignalCmd(cmd, syscall.SIGINT) }
}

// lowPriority runs exe at the lowest CPU priority (nice 19) and in the idle disk class (ionice -c 3): the light repeat
// runs past the machine queue and must not slow the work beside it. The tools set it on themselves and exec, so every
// thread of the repeat has it; a missing tool is named in the log and its part skipped.
func lowPriority(exe string) (string, []string) {
	argv := []string{exe}
	for _, wrap := range [][]string{{"ionice", "-c", "3"}, {"nice", "-n", "19"}} {
		path, err := exec.LookPath(wrap[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s tl: shadow: %v; light repeat without %s\n", time.Now().Format(time.RFC3339), err, wrap[0])
			continue
		}
		argv = append(append([]string{path}, wrap[1:]...), argv...)
	}
	return argv[0], argv[1:]
}
