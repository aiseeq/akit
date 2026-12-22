package dbtest

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// BuildTlfeed builds cmd/tlfeed of this tree and returns the binary. The sources of the module are read first: go test
// caches a result by the files the test process itself has opened, and would not see that a program built by a child
// process has changed.
func BuildTlfeed(t testing.TB) string {
	t.Helper()
	root := moduleRoot(t)
	readSources(t, root)
	bin := filepath.Join(t.TempDir(), "tlfeed")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/tlfeed")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build tlfeed: %v\n%s", err, out)
	}
	return bin
}

func moduleRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test")
		}
		dir = parent
	}
}

// readSources opens every file a build of the module can take: all but tests, their data and hidden folders.
func readSources(t testing.TB, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "docs" || d.Name() == "bin") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		_, err = os.ReadFile(path)
		return err
	})
	if err != nil {
		t.Fatalf("read the sources of tlfeed: %v", err)
	}
}
