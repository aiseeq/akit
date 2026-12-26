package sessionname

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMapping(t *testing.T) {
	home := t.TempDir()
	for _, p := range []string{"git/Old", "work/alias", "work/river", "git/Mixed"} {
		if err := os.MkdirAll(filepath.Join(home, p), 0755); err != nil {
			t.Fatal(err)
		}
	}
	table, err := Parse(strings.NewReader("# comment\n~/git/Old\tother-master\n~/work/alias\triver-master\n~/git/Old\tnew-master\n"), "names", home)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"git/Old": "new-master", "git/Mixed": "mixed-master", "work/alias": "river-master", "work/river": "river-master", "work/river/deep": "", ".": "lead", "git": "git-admin"} {
		if got := For(filepath.Join(home, path), home, table); got != want {
			t.Errorf("%s: got %q want %q", path, got, want)
		}
	}
	dirs, err := Dirs("RIVER-master", home, table)
	if err != nil || len(dirs) != 2 || dirs[0] != filepath.Join(home, "work/river") {
		t.Fatalf("dirs: %v %v", dirs, err)
	}
	dirs, err = Dirs("old-master", home, table)
	if err != nil || len(dirs) != 0 {
		t.Fatalf("old mapping: %v %v", dirs, err)
	}
	if err := os.Symlink(filepath.Join(home, "work/alias"), filepath.Join(home, "alias")); err != nil {
		t.Fatal(err)
	}
	if got := For(filepath.Join(home, "alias"), home, table); got != "river-master" {
		t.Fatalf("symlink: %q", got)
	}
	if err := os.MkdirAll(filepath.Join(home, "git/river"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Dirs("river-master", home, table); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("ambiguity: %v", err)
	}
}

func TestMalformed(t *testing.T) {
	for _, input := range []string{"broken", "~/folder\t", "\tname", "folder\tname"} {
		if _, err := Parse(strings.NewReader("# comment\n"+input), "table", "/home/example"); err == nil || !strings.Contains(err.Error(), "table:2") {
			t.Errorf("%q: %v", input, err)
		}
	}
}

// A caller may give a path with the links resolved, or the link itself.
func TestLinkedSpace(t *testing.T) {
	home, store := t.TempDir(), t.TempDir()
	for _, dir := range []string{"git/app", "elsewhere"} {
		if err := os.MkdirAll(filepath.Join(store, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for from, to := range map[string]string{filepath.Join(home, "git"): "git", filepath.Join(store, "git", "linked"): "elsewhere"} {
		if err := os.Symlink(filepath.Join(store, to), from); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		filepath.Join(store, "git", "app"): "app-master", filepath.Join(home, "git", "app") + "/": "app-master",
		filepath.Join(home, "git", "linked"): "linked-master", filepath.Join(store, "git"): "git-admin", store: "",
	} {
		if got := For(path, home, nil); got != want {
			t.Errorf("For(%s) = %q, want %q", path, got, want)
		}
	}
}

// The table may list a link, and a link elsewhere may lead to a project.
func TestLinkedProject(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := func(name string) string { return filepath.Join(home, name) }
	for _, dir := range []string{"git/app", "data"} {
		if err := os.MkdirAll(path(dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"shortcut": "git/app", "listed": "data"} {
		if err := os.Symlink(path(to), path(link)); err != nil {
			t.Fatal(err)
		}
	}
	table := map[string]string{path("listed"): "keeper"}
	if got := For(path("data"), home, table); got != "keeper" {
		t.Errorf("a folder listed by its link: %q", got)
	}
	if got := For(path("shortcut"), home, table); got != "app-master" {
		t.Errorf("a link to a project: %q", got)
	}
}

func TestAdmin(t *testing.T) {
	for path, want := range map[string]string{
		"/h/git": "git-admin", "/h/git/app/deep": "git-admin", "/h/work/app": "work-admin", "/h": "", "/h/workshop": "", "/h/.cache/app": "", "/": "",
	} {
		if got := Admin(path, "/h"); got != want {
			t.Errorf("Admin(%s) = %q, want %q", path, got, want)
		}
	}
}
