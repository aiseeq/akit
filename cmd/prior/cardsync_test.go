package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The cards are reconciled again only when the last clean reconcile is old or another program made it.
func TestCardsAreSyncedOnceInAWhile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(dir, "cache"))
	inventory, runs := filepath.Join(dir, "inventory"), filepath.Join(dir, "runs")
	program := func(end string) {
		t.Helper()
		write(t, inventory, "#!/bin/sh\necho >> '"+runs+"'\n"+end+"\n")
		if err := os.Chmod(inventory, 0o755); err != nil {
			t.Fatal(err)
		}
		made := time.Now().Add(-time.Hour)
		if err := os.Chtimes(inventory, made, made); err != nil {
			t.Fatal(err)
		}
	}
	age := func(path string, d time.Duration) {
		t.Helper()
		if err := os.Chtimes(path, time.Now().Add(d), time.Now().Add(d)); err != nil {
			t.Fatal(err)
		}
	}
	stamp := cachePath(cardSyncStamp)
	synced := func(what string, want bool) {
		t.Helper()
		write(t, runs, "")
		syncCards(io.Discard, inventory)
		info, err := os.Stat(runs)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Size() > 0; got != want {
			t.Errorf("%s: reconciled %v, want %v", what, got, want)
		}
	}
	program("exit 7")
	synced("first search", true)
	synced("after a failure", true)
	program("echo card rebuilt")
	synced("another program", true)
	synced("after a remark", true)
	program("")
	synced("after a remark, quiet now", true)
	synced("right after a clean one", false)
	age(stamp, -cardSyncEvery+time.Minute)
	synced("a clean one not old yet", false)
	age(stamp, -cardSyncEvery)
	synced("an old clean one", true)
	age(stamp, time.Hour)
	synced("a stamp of the future", true)
	age(inventory, time.Second)
	synced("a newer program", true)
	program("sleep 0.05; touch '" + inventory + "'; sleep 0.05")
	age(stamp, -cardSyncEvery)
	synced("a program replaced while it runs", true)
	synced("after the replacement", true)
}
