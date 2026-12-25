package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The next run writes to the same log and has grown to the old length by the next check: its last line stands where the
// old one stood, and it is new.
func TestNewSeesARestartInTheSameFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, start := range []struct {
		name  string
		isNew bool
		after int
	}{{"--new", true, 0}, {"--after", false, 3}} {
		write("start 10:01\nbuild\nexit 0\n")
		c, err := newLineCond("^exit 0", path, start.isNew, start.after)
		if err != nil {
			t.Fatal(err)
		}
		if found, err := c.check(t.Context()); found || err != nil {
			t.Fatalf("%s: an old line is taken for a new one: %v, %v", start.name, found, err)
		}
		write("start 10:02\nbuild\nexit 0\n")
		if found, err := c.check(t.Context()); !found || err != nil {
			t.Fatalf("%s: the line of the next run is not seen: %v, %v", start.name, found, err)
		}
	}
}
