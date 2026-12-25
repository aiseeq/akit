// Package cliout keeps a command from ending with exit code 0 when its answer was not written: a full disk under
// a redirect loses the text, and the caller believes the code.
//
// A reader that has gone (cmd | head -1) is not such a failure: a write to a closed pipe on the standard output ends
// a Go program by SIGPIPE, silently, before the error gets here. An output closed by the caller (>&-) is not seen
// either: the Go runtime opens /dev/null in its place before the program starts.
package cliout

import (
	"fmt"
	"io"
	"os"
	"sync"
)

// Writer writes to os.Stdout and remembers the first failed write. The zero value is ready for use.
type Writer struct {
	mu  sync.Mutex
	err error
}

func (w *Writer) Write(p []byte) (int, error) {
	n, err := os.Stdout.Write(p) // without the lock: Exit must not wait for a write that a full pipe holds
	if err != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.err == nil {
			w.err = err
		}
	}
	return n, err
}

// Exit is the exit code of the command name whose work ended with code. If a write failed, 0 becomes failed, the
// code of an error of the command, and stderr says what was lost: the work itself is done, so a repeat may do it
// twice. Another code stays: it already carries a part of the answer.
func (w *Writer) Exit(name string, code, failed int) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err == nil {
		return code
	}
	fmt.Fprintf(os.Stderr, "%s: write output: %v; the output is lost, the command itself ended with code %d\n", name, w.err, code)
	if code == 0 {
		return failed
	}
	return code
}

// Run runs command and ends the process with its exit code, see Writer.Exit.
func Run(name string, failed int, command func(stdout io.Writer) int) {
	var stdout Writer
	code := command(&stdout)
	os.Exit(stdout.Exit(name, code, failed))
}
