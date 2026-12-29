package graftjournal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeGraft puts a graft of the given shell script first in PATH.
func fakeGraft(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "graft"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestReadCountsWhatFnAndGraftLeaveOut(t *testing.T) {
	fakeGraft(t, `printf '{"n":1}\n\nbad\n{"n":2}\n{"n":3}'
echo 'graft: 4 line(s) without a readable time left out' >&2`)
	var got []string
	skipped, err := Read(t.Context(), Query{Journal: "stats", Since: time.Now()}, func(line []byte) error {
		if !strings.HasPrefix(string(line), "{") {
			return errors.New("not JSON")
		}
		got = append(got, strings.TrimSpace(string(line)))
		return nil
	})
	if want := []string{`{"n":1}`, `{"n":2}`, `{"n":3}`}; err != nil || skipped != 5 || !slices.Equal(got, want) {
		t.Errorf("%q, skipped %d, %v; want %q, 5", got, skipped, err, want)
	}
}

func TestReadAsksForTheWindow(t *testing.T) {
	dir := t.TempDir()
	fakeGraft(t, `pwd; echo "$@"`)
	since := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	for _, c := range []struct {
		until time.Time
		want  string
	}{
		{time.Time{}, "stats --journal admissions --since 2026-01-02T03:04:05.000000006Z"},
		{since.Add(time.Hour), "stats --journal admissions --since 2026-01-02T03:04:05.000000006Z --until 2026-01-02T04:04:05.000000006Z"},
	} {
		var got []string
		_, err := Read(t.Context(), Query{Journal: "admissions", Since: since, Until: c.until, Dir: dir}, func(line []byte) error {
			got = append(got, strings.TrimSpace(string(line)))
			return nil
		})
		if err != nil || !slices.Equal(got, []string{dir, c.want}) {
			t.Errorf("%q, %v; want %q in %s", got, err, c.want, dir)
		}
	}
}

func TestReadGivesTheStderrOfAFailure(t *testing.T) {
	fakeGraft(t, `echo '{"n":1}'; echo 'graft: no such journal' >&2; exit 3`)
	skipped, err := Read(t.Context(), Query{Journal: "stats"}, func([]byte) error { return errors.New("refused") })
	if err == nil || skipped != 0 || !strings.Contains(err.Error(), "exit status 3: graft: no such journal") {
		t.Errorf("skipped %d, %v", skipped, err)
	}
}

// What graft has said of its failure is kept when a descendant holds the output up to the deadline.
func TestReadGivesTheFailureBesideTheDeadline(t *testing.T) {
	fakeGraft(t, `echo 'graft: no journal' >&2; sleep 20 2>/dev/null & exit 3`)
	_, err := Read(t.Context(), Query{Journal: "stats", Timeout: 300 * time.Millisecond}, func([]byte) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "graft: no journal") {
		t.Errorf("%v", err)
	}
}

// A descendant of graft that lives on keeps stdout or stderr open: the reading ends all the same.
func TestReadEndsWhileADescendantHoldsTheOutput(t *testing.T) {
	for name, script := range map[string]string{
		"stdout": `echo '{"n":1}'; sleep 20 2>/dev/null & exit 0`,
		"stderr": `echo '{"n":1}'; sleep 20 >/dev/null & exit 0`,
		"both":   `echo '{"n":1}'; sleep 20 & exit 0`,
		"graft":  `echo '{"n":1}'; exec sleep 20`,
	} {
		t.Run(name, func(t *testing.T) {
			fakeGraft(t, script)
			start, n := time.Now(), 0
			_, err := Read(t.Context(), Query{Journal: "stats", Timeout: 300 * time.Millisecond}, func([]byte) error { n++; return nil })
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || n != 1 || took > 10*time.Second {
				t.Errorf("%d lines in %v, %v; want one and the deadline", n, took, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Read(ctx, Query{Journal: "stats"}, func([]byte) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled context: %v", err)
	}
}
