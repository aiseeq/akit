package dbtest

import (
	"path/filepath"
	"slices"
	"testing"
)

// Besides the Go files: a library's embedded table, a file for another system, the versions of the dependencies.
func TestSourcesOfTlfeed(t *testing.T) {
	root := moduleRoot(t)
	files := readSources(t, root) // a changed set of sources must not get the remembered result
	for _, want := range []string{"cmd/tlfeed/main.go", "transcript/claude.go", "price/prices.tsv", "cmd/tlfeed/watch_other.go", "go.mod", "go.sum"} {
		if !slices.Contains(files, filepath.Join(root, want)) {
			t.Errorf("%s is not among the sources", want)
		}
	}
	if slices.Contains(files, filepath.Join(root, "cmd/tk/main.go")) {
		t.Error("a file tlfeed does not take is among the sources")
	}
}
