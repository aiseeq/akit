// Package cliouttest checks what a command does when its answer cannot be written. The command is the test binary
// itself, started as the program under test: the code of a process and a death by SIGPIPE are seen from outside only.
package cliouttest

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// runMain carries the arguments of the command, a JSON list, to the process that runs it.
const runMain = "AKIT_TEST_RUN_MAIN"

// Main runs main instead of the tests in a process started by Check. Call it from an init of the test files.
func Main(main func()) {
	list := os.Getenv(runMain)
	if list == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(list), &args); err != nil {
		panic(err)
	}
	if err := os.Unsetenv(runMain); err != nil {
		panic(err)
	}
	os.Args = append(os.Args[:1:1], args...)
	main()
	os.Exit(0)
}

// Command is one call of a command that ends with code 0 when its answer is written.
type Command struct {
	Name   string // as the command calls itself on stderr
	Failed int    // the exit code of an answer not written
	Env    []string
	Args   []string
	Setup  func(home string) // before every run, in its HOME and working directory
}

// Write returns a Setup that writes text into the file name of the home.
func Write(t *testing.T, name, text string) func(home string) {
	return func(home string) {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Check runs c with the output kept, on a full disk and into a pipe nobody reads.
func Check(t *testing.T, c Command) {
	t.Helper()
	home := t.TempDir()
	code, _, stdout, stderr := c.run(t, home, nil)
	if code != 0 || stdout == "" {
		t.Fatalf("%s %q: code %d, stdout %q, stderr %q; want an answer and code 0", c.Name, c.Args, code, stdout, stderr)
	}

	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	code, _, _, stderr = c.run(t, home, full)
	if code != c.Failed || !strings.Contains(stderr, c.Name+": write output: write /dev/stdout: "+syscall.ENOSPC.Error()) {
		t.Errorf("%s %q on a full disk: code %d, stderr %q; want code %d and the reason", c.Name, c.Args, code, stderr, c.Failed)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	_, signal, _, stderr := c.run(t, home, w)
	if signal != syscall.SIGPIPE || strings.Contains(stderr, ": write ") {
		t.Errorf("%s %q into a pipe nobody reads: signal %v, stderr %q; want a silent SIGPIPE", c.Name, c.Args, signal, stderr)
	}
}

// run starts the test binary as the command; stdout nil keeps its output.
func (c Command) run(t *testing.T, home string, stdout *os.File) (code int, signal syscall.Signal, out, stderr string) {
	t.Helper()
	if c.Setup != nil {
		c.Setup(home)
	}
	args, err := json.Marshal(c.Args)
	if err != nil {
		t.Fatal(err)
	}
	// The arguments go through the environment; a binary whose init does not call Main runs no test and starts no copy.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Dir = home
	// The home of the user stays out of it, whatever variable names a part of it.
	cmd.Env = append(os.Environ(), runMain+"="+string(args), "HOME="+home, "TL_BACKEND=", "TL_CLICKHOUSE_URL=http://127.0.0.1:1")
	for _, name := range []string{"CONFIG", "STATE", "CACHE", "DATA"} {
		cmd.Env = append(cmd.Env, "XDG_"+name+"_HOME="+filepath.Join(home, strings.ToLower(name)))
	}
	cmd.Env = append(cmd.Env, c.Env...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	if stdout != nil {
		cmd.Stdout = stdout
	}
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("start %s: %v", c.Name, err)
	}
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		signal = status.Signal()
	}
	return cmd.ProcessState.ExitCode(), signal, outBuf.String(), errBuf.String()
}
