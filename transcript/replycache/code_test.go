package replycache

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aiseeq/akit/internal/buildcode"
)

// A go test build carries no cache code.
func TestMain(m *testing.M) {
	buildcode.Reply = "test"
	os.Exit(m.Run())
}

func setCode(t *testing.T, code string) {
	t.Helper()
	old := buildcode.Reply
	buildcode.Reply = code
	t.Cleanup(func() { buildcode.Reply = old })
}

func TestCodeSeparatesEntries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", home)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(code string) int64 {
		t.Helper()
		setCode(t, code)
		c := New()
		if events, _, ok, err := c.Events(path, false); err != nil || !ok || len(events) != 1 {
			t.Fatalf("code %q: events=%d ok=%v err=%v", code, len(events), ok, err)
		}
		return c.Misses.Load()
	}
	if n := read(""); n != 1 {
		t.Fatalf("read without a code: misses=%d", n)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("a build without a code wrote the cache: %v %v", entries, err)
	}
	for i, step := range []struct {
		code string
		want int64
	}{{"one", 1}, {"one", 0}, {"two", 1}, {"two", 0}, {"one", 0}, {"", 1}} {
		if got := read(step.code); got != step.want {
			t.Fatalf("step %d, code %q: misses=%d want %d", i, step.code, got, step.want)
		}
	}
	setCode(t, "")
	if New().Valid(path, false) {
		t.Fatal("a build without a code accepted an entry")
	}
}
