// Package dbtest keeps the tests of the tools that read the transcript database away from the database of the
// machine that runs them: tools read it by default (TL_BACKEND unset), so a test that does not name its own
// database would otherwise depend on the loader state and server of whoever runs it.
package dbtest

import (
	"errors"
	"fmt"
	"os"
)

// NoServer is an address nothing listens at. A free port taken and released does not do: the system gives it to the next
// server, one of another package tested at the same time.
const NoServer = "http://127.0.0.1:1"

// Isolate points the loader state at an empty folder and the database address at NoServer, for the whole test
// binary; a test that needs a database sets its own. The returned function removes the folder.
func Isolate() (func() error, error) {
	dir, err := os.MkdirTemp("", "dbtest-state-")
	if err != nil {
		return nil, fmt.Errorf("dbtest: %w", err)
	}
	cleanup := func() error { return os.RemoveAll(dir) }
	for k, v := range map[string]string{"XDG_STATE_HOME": dir, "TL_CLICKHOUSE_URL": NoServer, "TL_BACKEND": ""} {
		if err := os.Setenv(k, v); err != nil {
			return nil, errors.Join(fmt.Errorf("dbtest: %w", err), cleanup())
		}
	}
	return cleanup, nil
}

// Main runs the tests of a package under Isolate and exits with their code.
func Main(m interface{ Run() int }) {
	cleanup, err := Isolate()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	code := m.Run()
	if err := cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}
