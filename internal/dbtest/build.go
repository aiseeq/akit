package dbtest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// readSources opens the sources of tlfeed, which it returns, and lists their folders: a new file is a new input too.
func readSources(t testing.TB, root string) []string {
	t.Helper()
	folders := map[string]bool{}
	files := tlfeedSources(t, root)
	for _, path := range files {
		if _, err := os.ReadFile(path); err != nil {
			t.Fatalf("read the sources of tlfeed: %v", err)
		}
		if folder := filepath.Dir(path); !folders[folder] {
			folders[folder] = true
			if _, err := os.ReadDir(folder); err != nil {
				t.Fatalf("read the sources of tlfeed: %v", err)
			}
		}
	}
	return files
}

// tlfeedSources names every file of the module that a build of cmd/tlfeed takes.
func tlfeedSources(t testing.TB, root string) []string {
	t.Helper()
	list := exec.Command("go", "list", "-deps", "-json=Dir,Module,GoFiles,CgoFiles,CFiles,HFiles,SFiles,EmbedFiles,IgnoredGoFiles", "./cmd/tlfeed")
	list.Dir = root
	out, err := list.Output()
	if err != nil {
		t.Fatalf("list the packages of tlfeed: %v", err)
	}
	files := []string{filepath.Join(root, "go.mod"), filepath.Join(root, "go.sum")}
	for packages := json.NewDecoder(bytes.NewReader(out)); packages.More(); {
		var p struct {
			Dir                                                   string
			Module                                                *struct{ Main bool }
			GoFiles, CgoFiles, CFiles, HFiles, SFiles, EmbedFiles []string
			IgnoredGoFiles                                        []string // a changed build tag brings them in
		}
		if err := packages.Decode(&p); err != nil {
			t.Fatalf("packages of tlfeed: %v", err)
		}
		if p.Module == nil || !p.Module.Main {
			continue
		}
		for _, name := range slices.Concat(p.GoFiles, p.CgoFiles, p.CFiles, p.HFiles, p.SFiles, p.EmbedFiles, p.IgnoredGoFiles) {
			files = append(files, filepath.Join(p.Dir, name))
		}
	}
	return files
}
