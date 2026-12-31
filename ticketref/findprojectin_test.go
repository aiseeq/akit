package ticketref

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindProjectIn(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, "work", "sample")
	if err := os.MkdirAll(want, 0o700); err != nil {
		t.Fatal(err)
	}
	got, ok, err := FindProjectIn(home, "sample")
	if err != nil || !ok || got != want {
		t.Fatalf("FindProjectIn = %q, %v, %v", got, ok, err)
	}
	if got, ok, err := FindProjectIn(home, "missing"); err != nil || ok || got != "" {
		t.Fatalf("missing = %q, %v, %v", got, ok, err)
	}
}
