package proctest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInChildLeavesTheParentWhereItIs(t *testing.T) {
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(os.TempDir(), "in-child-mark")
	if os.Getenv(childEnv) == "" {
		dir := t.TempDir()
		t.Setenv("TMPDIR", dir)
		mark = filepath.Join(dir, "in-child-mark")
	}
	if InChild(t) {
		if os.Getenv(childEnv) == "" {
			t.Fatal("the body runs in the test process itself")
		}
		t.Chdir(t.TempDir())
		if err := os.WriteFile(mark, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("the body did not run in the child: %v", err)
	}
	if after, err := os.Getwd(); err != nil || after != before {
		t.Errorf("folder of the parent %q, %v; want %q", after, err, before)
	}
}
