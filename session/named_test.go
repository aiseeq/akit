package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	parentID = "11111111-2222-3333-4444-555555555555"
	forkID   = "aaaaaaaa-2222-3333-4444-555555555555"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func record(folder string) string {
	return `{"attachment":{"scratchpadDirectory":"` + folder + `/scratchpad"}}` + "\n"
}

func namedFolders(t *testing.T, n *NamedScratchpads, projects, id string) []string {
	t.Helper()
	named, err := n.Read(projects, id)
	if err != nil {
		t.Fatal(err)
	}
	var folders []string
	for _, pad := range named[strings.ToLower(id)] {
		folders = append(folders, pad.Folder)
	}
	return folders
}

func TestNamedScratchpadsTakesTheGrowth(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	path := filepath.Join(projects, "-p", forkID+".jsonl")
	first, second, third := "/tmp/claude-1/s/000000000001", "/tmp/claude-1/-p/"+parentID, "/tmp/claude-1/s/000000000003"
	text := record(first) + strings.Repeat("x", 3<<20) + "\n"
	put(t, path, text)
	put(t, filepath.Join(projects, "-p", forkID, "subagents", "agent-1.jsonl"), record(second))
	put(t, filepath.Join(projects, "-p", parentID+".jsonl"), record("/tmp/claude-1/s/000000000009"))
	var reader NamedScratchpads
	if got := namedFolders(t, &reader, projects, strings.ToUpper(forkID)); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("folders = %q", got)
	}

	// The reader of the next process: what stands before the mark is not read again.
	data, err := json.Marshal(&reader)
	if err != nil {
		t.Fatal(err)
	}
	var next NamedScratchpads
	if err := json.Unmarshal(data, &next); err != nil {
		t.Fatal(err)
	}
	half := len(record(third)) / 2
	hidden := strings.Replace(text, record(first), strings.Repeat("y", len(record(first))-1)+"\n", 1)
	put(t, path, hidden+record(third)[:half])
	if got := namedFolders(t, &next, projects, forkID); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("folders after half a record = %q", got)
	}
	put(t, path, hidden+record(third))
	if got := namedFolders(t, &next, projects, forkID); !slices.Equal(got, []string{first, third, second}) {
		t.Fatalf("folders after the growth = %q", got)
	}

	put(t, path, record(third)) // rewritten: what it named before does not count
	if got := namedFolders(t, &next, projects, forkID); !slices.Equal(got, []string{third, second}) {
		t.Fatalf("folders of the rewritten transcript = %q", got)
	}
	if got := namedFolders(t, &next, projects, "bbbbbbbb-2222-3333-4444-555555555555"); got != nil {
		t.Fatalf("folders of a session without a transcript = %q", got)
	}
	if data, err = json.Marshal(&next); err != nil || strings.Contains(string(data), forkID) {
		t.Fatalf("a session the last Read did not ask for is kept: %s, %v", data, err)
	}
}

func TestNamedScratchpadsErrors(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	path := filepath.Join(projects, "-p", forkID+".jsonl")
	put(t, path, record("/tmp/claude-1/s/000000000001"))
	stop := errors.New("stop")
	reader := NamedScratchpads{Before: func() error { return stop }}
	if _, err := reader.Read(projects, forkID); !errors.Is(err, stop) {
		t.Errorf("Before: %v", err)
	}
	if _, err := new(NamedScratchpads).Read(filepath.Join(projects, "none"), forkID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no projects: %v", err)
	}
	if _, err := new(NamedScratchpads).Read(projects, "main"); err == nil {
		t.Error("a name was taken for an ID")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := new(NamedScratchpads).Read(projects, forkID); !errors.Is(err, os.ErrPermission) {
		t.Errorf("unreadable transcript: %v", err)
	}
	var old NamedScratchpads
	if err := json.Unmarshal([]byte(`{"version":0,"files":{"/x":{}}}`), &old); err != nil || old.files != nil {
		t.Errorf("another version: %v, %v", old.files, err)
	}
}

func TestScratchpadRootsAndFolders(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	base := "claude-" + strconv.Itoa(os.Getuid())
	set := filepath.Join(home, "set")
	put(t, filepath.Join(home, ".claude", "settings.json"), `{"env":{"CLAUDE_CODE_TMPDIR":"`+set+`"}}`)
	numbered := filepath.Join(set, base, "s", ScratchpadNumber(parentID))
	older := filepath.Join(other, base, "-p", parentID)
	put(t, filepath.Join(numbered, "f"), "")
	put(t, filepath.Join(older, "f"), "")
	put(t, filepath.Join(other, base, "-p", forkID), "a file, not a folder")
	link := filepath.Join(home, "link")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_TMPDIR", link)
	roots, err := ScratchpadRoots(home, other, filepath.Join(home, "none"))
	if err != nil || len(roots) < 2 || !slices.Equal(roots[:2], []string{filepath.Join(other, base), filepath.Join(set, base)}) {
		t.Fatalf("roots = %q, %v", roots, err)
	}
	folders, err := ScratchpadFolders(roots[:2], strings.ToUpper(parentID))
	if err != nil || !slices.Equal(folders, []string{older, numbered}) {
		t.Errorf("folders = %q, %v", folders, err)
	}
	if folders, err := ScratchpadFolders(roots[:2], forkID); err != nil || folders != nil {
		t.Errorf("folders of the fork = %q, %v", folders, err)
	}
	put(t, filepath.Join(home, ".claude", "settings.json"), `{`)
	if _, err := ScratchpadRoots(home); err == nil {
		t.Error("broken settings are not told of")
	}
}

func TestLiveness(t *testing.T) {
	t.Parallel()
	reg := Registry{ProcRoot: t.TempDir()}
	writeProc(t, reg.ProcRoot, "10", "500")
	put(t, filepath.Join(reg.ProcRoot, "12", "stat"), "broken")
	for _, tc := range []struct {
		pid   int
		start string
		want  Liveness
	}{{10, "500", Alive}, {10, "501", Dead}, {11, "500", Dead}, {12, "500", Unknown}, {10, "", Unknown}, {0, "500", Unknown}} {
		if got := reg.Liveness(tc.pid, tc.start); got != tc.want {
			t.Errorf("Liveness(%d, %q) = %s, want %s", tc.pid, tc.start, got, tc.want)
		}
	}
}

func TestNamedScratchpadsReadsThePathAsJSON(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	put(t, filepath.Join(projects, "-p", forkID+".jsonl"),
		`{"scratchpadDirectory":"/tmp/\u0436 \"a\\b\"/claude-1/s/000000000001/scratchpad"}`+"\n")
	want := []string{`/tmp/ж "a\b"/claude-1/s/000000000001`}
	if got := namedFolders(t, new(NamedScratchpads), projects, forkID); !slices.Equal(got, want) {
		t.Errorf("folders = %q, want %q", got, want)
	}
}
