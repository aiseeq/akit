package cliout

import (
	"io"
	"os"
	"strings"
	"testing"
)

// exitOn is the exit code and the stderr of a command that writes to file and ends with code; 2 is its code of an error.
func exitOn(t *testing.T, file *os.File, code int) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = file, w
	var out Writer
	_, _ = io.WriteString(&out, "first")
	_, _ = io.WriteString(&out, "second")
	got := out.Exit("tool", code, 2)
	os.Stdout, os.Stderr = oldOut, oldErr
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return got, string(text)
}

func TestExit(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	kept, err := os.Create(t.TempDir() + "/out")
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	const lost = "no space left on device; the output is lost, the command itself ended with code "
	for _, test := range []struct {
		name       string
		file       *os.File
		code, want int
		stderr     string
	}{
		{"written", kept, 0, 0, ""},
		{"lost answer", full, 0, 2, lost + "0\n"},
		{"the code carries an answer of its own", full, 1, 1, lost + "1\n"},
		{"the same code for findings", full, 2, 2, lost + "2\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, stderr := exitOn(t, test.file, test.code)
			if code != test.want || !strings.HasSuffix(stderr, test.stderr) || (test.stderr == "") != (stderr == "") || strings.Count(stderr, "\n") > 1 {
				t.Errorf("code %d, stderr %q; want %d, %q", code, stderr, test.want, test.stderr)
			}
		})
	}
}
