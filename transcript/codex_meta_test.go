package transcript

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMetaCodexFromSessionMeta(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		want       bool
	}{
		{"codex", `{"type":"session_meta","payload":{"id":"x","cwd":"/tmp"}}`, true},
		{"codex with spaces", `{"type": "session_meta", "payload": {"id": "x"}}`, true},
		{"codex without session_meta", `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"\"type\":\"session_meta\""}]}}`, false},
		{"claude text", `{"type":"user","message":{"content":"session_meta"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			if err := os.WriteFile(path, []byte(tc.line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			meta, err := Read(path, nil, func(Event) {})
			if err != nil || meta.Codex != tc.want {
				t.Fatalf("Read meta = %+v, %v", meta, err)
			}
		})
	}
}
