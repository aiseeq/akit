package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/proc"
	"github.com/aiseeq/akit/session"
	"golang.org/x/sys/unix"
)

func TestDBOnlyRefusesTranscriptReads(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, map[string]int{paths[1]: 1})
	ch.fail = map[string]bool{"events": true}
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	meta := strings.TrimSuffix(paths[2], ".jsonl") + ".meta.json"
	opened := watchTranscriptOpens(t, append(slices.Clone(paths), meta)...)
	tail := len(ch.files[1].raw)
	id := dbOtherSession[:8]
	tailRef := fmt.Sprintf("%s:%d", id, tail)
	for _, tc := range []struct {
		name, reason string
		args         []string
	}{
		{"query failure", "synthetic query failure", []string{"--all", "--since", "2026-10-25", "--grep", "needle"}},
		{"unloaded tail", "beyond the loaded event boundary", []string{tailRef}},
		{"range with unloaded tail", "beyond the loaded event boundary", []string{fmt.Sprintf("%s:%d-%d", id, tail-1, tail)}},
		{"usage with context", "--usage with -C", []string{"--usage", "-C", "2", "--all", "--grep", "needle"}},
		{"masked key in the form", "--usage with -C", []string{"--usage", "-C", "2", "--all", "--grep", dbOnlySyntheticKey}},
		{"retention", "predate retained events", []string{"--all", "--since", "2026-01-01", "--until", "2026-01-02", "--grep", "needle"}},
		{"direct subagent", "needs metadata", []string{paths[2]}},
		{"all with reference", "REF combined with --all", []string{"--all", id + ":2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertDBOnlyRefusal(t, e.now, tc.reason, tc.args...)
			if opened() {
				t.Error("db-only opened a transcript or subagent metadata")
			}
		})
	}
	if !slices.Contains(ch.requests(), "events") {
		t.Fatalf("the fallback test did not reach the events query: %v", ch.requests())
	}
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_SHADOW_RATE", "0")
	t.Setenv("TL_FALLBACK_CHILD", "")
	var out, stderr bytes.Buffer
	if code := start([]string{tailRef}, e.now, &out, &stderr); code != 0 || out.Len() == 0 || !opened() {
		t.Fatalf("db control did not read the fixture tail: exit=%d stderr=%q", code, stderr.String())
	}
}

func TestDBOnlyLiveReferenceSkipsTranscriptAndShadow(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	info := session.Info{Pid: os.Getpid(), SessionID: dbOtherSession, ProcStart: stat.Start, Name: "active-fixture"}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	registry := session.ForHome(e.home).Dir
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", info.Pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := watchTranscriptOpens(t, paths[1])
	before := shadowStarts.Load()
	var out, stderr bytes.Buffer
	if code := start([]string{info.Name + ":2"}, e.now, &out, &stderr); code != 0 || out.Len() == 0 {
		t.Fatalf("db-only live reference: exit=%d stderr=%q", code, stderr.String())
	}
	if opened() || shadowStarts.Load() != before {
		t.Fatal("db-only opened the live transcript or started a shadow repeat")
	}
}

func TestDBOnlyWaitRejectsPartlyLoadedTranscript(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.row = func(_ string, _ int, f *chFile, row *waitFileRow) {
		if f.path == files["plain"] {
			row.size++
		}
	}
	dbOnlyEnvironment(t, e, os.Getenv("TL_CLICKHOUSE_URL"))
	opened := watchTranscriptOpens(t, files["plain"])
	assertDBOnlyRefusal(t, e.now, "loaded in part", "00000011-0000", "--wait", waitProgram)
	if opened() {
		t.Fatal("db-only opened a partly loaded wait transcript")
	}
}

func dbOnlyEnvironment(t *testing.T, e env, url string) {
	t.Helper()
	keepMask(t)
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", url)
	t.Setenv("TL_BACKEND", backendDBOnly)
	t.Setenv("TL_SHADOW_RATE", "1")
	t.Setenv("TL_FALLBACK_CHILD", "1")
	t.Setenv("TL_DB_TRACE", "1")
}

// dbOnlySyntheticKey is a made-up token of a form the secret mask hides.
var dbOnlySyntheticKey = "sk-" + strings.Repeat("a1B", 12)

func assertDBOnlyRefusal(t *testing.T, now time.Time, reason string, args ...string) {
	t.Helper()
	var out, stderr bytes.Buffer
	code := start(args, now, &out, &stderr)
	line := stderr.String()
	form, _ := hide(strings.Join(args, " "))
	if code != exitUsage || out.Len() != 0 || strings.Count(line, "\n") != 1 ||
		!strings.Contains(line, form) || strings.Contains(line, dbOnlySyntheticKey) ||
		!strings.Contains(line, "needs transcript files") || !strings.Contains(line, reason) {
		t.Fatalf("db-only refusal: exit=%d stdout bytes=%d stderr=%q", code, out.Len(), line)
	}
}

func watchTranscriptOpens(t *testing.T, paths ...string) func() bool {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	for _, path := range paths {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN); err != nil {
			t.Fatal(err)
		}
	}
	return func() bool {
		t.Helper()
		var events [4096]byte
		n, err := unix.Read(fd, events[:])
		if err != nil && !errors.Is(err, unix.EAGAIN) {
			t.Fatal(err)
		}
		return n > 0
	}
}
