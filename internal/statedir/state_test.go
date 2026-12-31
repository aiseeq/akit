package statedir

import (
	"path/filepath"
	"testing"
)

func TestStateDirectory(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "/sample-home")
	want := filepath.Join("/sample-home", ".local", "state")
	if got := ForHome("/sample-home"); got != want {
		t.Fatalf("ForHome = %q", got)
	}
	if got, err := Default(); err != nil || got != want {
		t.Fatalf("Default = %q, %v", got, err)
	}
	t.Setenv("HOME", "")
	if got, err := Default(); err == nil {
		t.Fatalf("Default without a home folder = %q, want an error", got)
	}
	t.Setenv("XDG_STATE_HOME", "/state")
	if got := ForHome("/sample-home"); got != "/state" {
		t.Fatalf("ForHome with XDG = %q", got)
	}
	got, err := Default()
	if err != nil || got != "/state" {
		t.Fatalf("Default = %q, %v", got, err)
	}
}
