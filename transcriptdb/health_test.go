package transcriptdb

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// CheckComplete refuses a state in which anything waits to be stored, though the database may be read then.
func TestCheckComplete(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "")
	path := filepath.Join(home, ".local", "state", "akit", "tlfeed", "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	stamp := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339Nano) }
	type fields = map[string]any
	whole := fields{"heartbeat": stamp(0), "db_through": stamp(0), "home": home, "error": "", "lag_bytes": 0, "blobs_left": 0, "blob_error": "", "unread": []any{}}
	absent := struct{}{}
	for _, tc := range []struct {
		name    string
		change  fields
		want    string // in the refusal; empty: complete
		healthy bool
	}{
		{"complete", nil, "", true},
		{"lines wait", fields{"lag_bytes": 7}, "lag_bytes is 7", true},
		{"a file waits", fields{"blobs_left": 1}, "blobs_left is 1", true},
		{"files not counted", fields{"blobs_left": nil}, "blobs_left", true},
		{"a file failed", fields{"blob_error": "disk full"}, "disk full", true},
		{"an error", fields{"error": "no server"}, "no server", false},
		{"no lag_bytes", fields{"lag_bytes": absent}, "lag_bytes", true},
		{"no error", fields{"error": absent}, "no error field", true},
		{"no blob_error", fields{"blob_error": absent}, "blob_error", true},
		{"no blobs_left", fields{"blobs_left": absent}, "blobs_left", true},
		{"no unread", fields{"unread": absent}, "unread", true},
		{"a transcript does not read", fields{"unread": []any{fields{"path": "/a.jsonl", "since": stamp(0), "error": "denied"}}}, "/a.jsonl", true},
		{"almost old", fields{"heartbeat": stamp(9 * time.Minute)}, "", true},
		{"old", fields{"heartbeat": stamp(11 * time.Minute)}, stamp(11 * time.Minute), false},
		{"clocks apart", fields{"heartbeat": stamp(-50 * time.Second)}, "", true},
		{"from the future", fields{"heartbeat": stamp(-2 * time.Minute)}, "heartbeat", false},
		{"no heartbeat", fields{"heartbeat": absent}, "heartbeat", false},
		{"another home, an old boundary", fields{"home": "/elsewhere", "db_through": stamp(time.Hour)}, "", false},
	} {
		state := maps.Clone(whole)
		maps.Copy(state, tc.change)
		maps.DeleteFunc(state, func(_ string, v any) bool { return v == absent })
		data, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		err = CheckComplete(path, now)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if _, err := CheckHealth(home); (err == nil) != tc.healthy {
			t.Errorf("%s: CheckHealth: %v", tc.name, err)
		}
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if CheckComplete(path, now) == nil || CheckComplete(path+".none", now) == nil {
		t.Error("a state that cannot be read passes for a complete one")
	}
}
