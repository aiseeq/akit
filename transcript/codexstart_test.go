package transcript_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

func TestCodexStart(t *testing.T) {
	const (
		tokens = `{"timestamp":"2026-03-01T10:00:00Z","type":"event_msg","payload":{"type":"token_count"}}` + "\n"
		meta   = `{"timestamp":"2026-03-01T10:00:05Z","type":"session_meta","payload":{"cwd":"/srv/demo"}}` + "\n"
		other  = `{"timestamp":"2026-03-01T10:00:06Z","type":"turn_context","payload":{"cwd":"/srv/other"}}` + "\n"
		bare   = `{"type":"event_msg","payload":{}}` + "\n"
	)
	first, second := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), time.Date(2026, 3, 1, 10, 0, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, text string
		at         time.Time
		cwd        string
	}{
		{"meta first", meta + tokens, second, "/srv/demo"},
		{"meta after the first record", tokens + meta, first, "/srv/demo"},
		{"no meta", tokens + other, first, ""},
		{"first record without a time", bare + meta, time.Time{}, "/srv/demo"},
		{"broken record between", tokens + "junk\n" + `{"timestamp":17,"type":"session_meta","payload":{"cwd":"/srv/demo"}}` + "\n" + other, first, "/srv/demo"},
		{"long first record", `{"timestamp":"2026-03-01T10:00:00Z","x":"` + strings.Repeat("x", 2<<20) + "\"}\n" + meta, first, "/srv/demo"},
		{"meta too far", strings.Repeat(tokens, 64) + meta, first, ""},
		{"empty", "", time.Time{}, ""},
	} {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
		at, cwd, err := transcript.CodexStart(path)
		if err != nil || !at.Equal(tc.at) || cwd != tc.cwd {
			t.Errorf("%s: %v, %q, %v; want %v, %q", tc.name, at, cwd, err, tc.at, tc.cwd)
		}
		if alone, err := transcript.CodexCWD(path); err != nil || alone != tc.cwd {
			t.Errorf("%s: CodexCWD %q, %v; want %q", tc.name, alone, err, tc.cwd)
		}
	}
	for name, text := range map[string]string{
		"no JSON":  "junk\n" + meta,
		"bad time": `{"timestamp":17,"type":"session_meta","payload":{"cwd":"/srv/demo"}}` + "\n",
	} {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if at, cwd, err := transcript.CodexStart(path); err == nil || !at.IsZero() || cwd != "/srv/demo" {
			t.Errorf("%s first: %v, %q, %v", name, at, cwd, err)
		}
		if cwd, err := transcript.CodexCWD(path); err != nil || cwd != "/srv/demo" {
			t.Errorf("%s first: CodexCWD %q, %v", name, cwd, err)
		}
	}
	tooLong := filepath.Join(t.TempDir(), "long.jsonl")
	if err := os.WriteFile(tooLong, []byte(strings.Repeat("x", 5<<20)+"\n"+meta), 0o600); err != nil {
		t.Fatal(err)
	}
	if at, cwd, err := transcript.CodexStart(tooLong); err == nil {
		t.Errorf("a first record too long to read: %v, %q", at, cwd)
	}
	if cwd, err := transcript.CodexCWD(tooLong); err != nil || cwd != "" {
		t.Errorf("a first record too long to read: CodexCWD %q, %v", cwd, err)
	}
	if _, _, err := transcript.CodexStart(filepath.Join(t.TempDir(), "missing.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
}

func ExampleCodexStart() {
	at, cwd, err := transcript.CodexStart("testdata/codex-start.jsonl")
	fmt.Println(at.Format(time.RFC3339), cwd, err)
	// Output: 2026-03-01T10:00:00Z /srv/demo <nil>
}
