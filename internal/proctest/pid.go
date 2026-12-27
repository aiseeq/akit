// Package proctest is for the tests of the packages that start and stop processes.
package proctest

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// ReadPID reads the file a process under test has written its PID to.
func ReadPID(t testing.TB, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid PID in %s: %q (%v)", path, b, err)
	}
	return pid
}
