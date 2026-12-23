package edit

import (
	"path/filepath"
	"testing"
)

func TestRelativeNamesTheFilesFromTheFolder(t *testing.T) {
	dir := t.TempDir()
	given := Edit{Files: []string{filepath.Join(dir, "sub", "a.go"), "b.go"}, Old: "x", Want: 1}
	got := given.Relative(dir)
	if got.Files[0] != filepath.Join("sub", "a.go") || got.Files[1] != "b.go" || got.Old != "x" || got.Want != 1 {
		t.Errorf("got %+v", got)
	}
	if !filepath.IsAbs(given.Files[0]) {
		t.Error("the caller's edit changed")
	}
}

func TestApplyReplacesAsManyAsWanted(t *testing.T) {
	if got := string(Edit{Old: "a", New: "b", Want: 2}.Apply([]byte("a a a"))); got != "b b a" {
		t.Errorf("got %q", got)
	}
}
