package main

import (
	"strings"
	"testing"
	"time"
)

func TestRawHint(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		args string
		want bool
	}{
		{"--all --raw x", true}, // the default window
		{"--all --since 30d --raw x --json", true},
		{"6a7b8c9d --since 8d --raw x", true},
		{"--all --since 6d --raw x", false},
		{"--all --since 30d --until 28d --raw x", false},
		{"6a7b8c9d --raw x", false},
		{"--all --raw x --grep y", false},
		{"--all --raw x --usage", false},
		{"--all --grep x", false},
	} {
		opts, err := parseArgs(strings.Fields(test.args), now)
		if err != nil {
			t.Fatalf("%s: %v", test.args, err)
		}
		if got := rawHint(opts, now) != ""; got != test.want {
			t.Errorf("%s: hint %v, want %v", test.args, got, test.want)
		}
	}
}

// The hint goes to stderr after the answer and changes neither the output nor the exit code.
func TestRawHintIsBesideTheAnswer(t *testing.T) {
	plainMask(t)
	e := fakeHome(t)
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000007",
		`{"type":"user","timestamp":"2026-10-25T10:00:01Z","message":{"content":"the marker"}}`)
	probeServe(t, &e, []string{path}, nil)
	shortCode, short, errOut := runTL(t, e, "--all", "--since", "2d", "--role", "all", "--raw", "marker")
	if shortCode != 0 || short == "" || errOut != "" {
		t.Fatalf("short window: exit %d, output %q, stderr %q", shortCode, short, errOut)
	}
	code, out, errOut := runTL(t, e, "--all", "--since", "30d", "--role", "all", "--raw", "marker")
	if code != 0 || out != short || errOut != rawHintText+"\n" {
		t.Errorf("exit %d, output %q, want %q, stderr %q", code, out, short, errOut)
	}
}
