package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindEventsFromRoots(t *testing.T) {
	base := t.TempDir()
	roots := EventRoots{
		Claude: filepath.Join(base, ".claude", "projects"),
		Worker: filepath.Join(base, ".local", "state", "worker", "*", "codex", "sessions"),
		Codex:  []string{filepath.Join(base, ".codex", "sessions")},
	}
	claude := filepath.Join(roots.Claude, "project", "a1b2c3d4-0000-0000-0000-000000000001.jsonl")
	claudeCodexCollision := filepath.Join(roots.Claude, "project", "abcdef12-0000-0000-0000-000000000006.jsonl")
	agent := filepath.Join(roots.Claude, "project", "01234567-0000-0000-0000-000000000002", "subagents", "agent-89abcdef.jsonl")
	codex := filepath.Join(base, ".codex", "sessions", "2026", "01", "01", "rollout-fedcba98-0000-0000-0000-000000000003.jsonl")
	codexCollision := filepath.Join(base, ".codex", "sessions", "2026", "01", "01", "rollout-abcdef12-0000-0000-0000-000000000006.jsonl")
	duplicate1 := filepath.Join(roots.Claude, "project", "deadbe00-0000-0000-0000-000000000004.jsonl")
	duplicate2 := filepath.Join(roots.Claude, "project", "deadbe01-0000-0000-0000-000000000005.jsonl")
	for _, path := range []string{claude, claudeCodexCollision, agent, codex, codexCollision, duplicate1, duplicate2} {
		writeEventRefFixture(t, path, `{"type":"assistant","timestamp":"2026-01-05T10:00:00Z","message":{"content":[{"type":"text","text":"answer"}]}}`)
	}
	tests := []struct {
		name, ref, path string
		wantRole        Role
		wantErr         []string
	}{
		{name: "id prefix", ref: "id:a1b2c3:1", path: claude, wantRole: Agent},
		{name: "agent session", ref: "89abcd:1", path: agent, wantRole: Agent},
		{name: "Codex", ref: "fedcba:1", path: codex, wantRole: Agent},
		{name: "Claude takes precedence over Codex root", ref: "abcdef12:1", path: claudeCodexCollision, wantRole: Agent},
		{name: "ambiguous prefix", ref: "deadbe:1", wantErr: []string{"is ambiguous", "deadbe00-0000-0000-0000-000000000004", "deadbe01-0000-0000-0000-000000000005"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source, line, events, err := FindEvents(tt.ref, roots)
			if tt.wantErr != nil {
				if err == nil {
					t.Fatal("FindEvents returned nil error for an ambiguous prefix")
				}
				for _, want := range tt.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("FindEvents error = %v, want it to contain %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if source.Path != tt.path || line != 1 || len(events) != 1 || events[0].Role != tt.wantRole {
				t.Fatalf("FindEvents = (%+v, %d, %+v)", source, line, events)
			}
		})
	}
}

func TestEventRootsForHomeIncludesDefaultCodexRoot(t *testing.T) {
	home := t.TempDir()
	roots := EventRootsForHome(home)
	defaultRoot := filepath.Join(home, ".codex", "sessions")
	if len(roots.Codex) != 1 || roots.Codex[0] != defaultRoot {
		t.Fatalf("EventRootsForHome Codex roots = %v, want [%s]", roots.Codex, defaultRoot)
	}
	path := filepath.Join(defaultRoot, "2026", "01", "01", "rollout-98765432-0000-0000-0000-000000000007.jsonl")
	writeEventRefFixture(t, path, `{"type":"assistant","timestamp":"2026-01-05T10:00:00Z","message":{"content":[{"type":"text","text":"default Codex"}]}}`)
	source, _, events, err := FindEvents("987654:1", roots)
	if err != nil {
		t.Fatal(err)
	}
	if source.Path != path || len(events) != 1 || events[0].Role != Agent {
		t.Fatalf("FindEvents from default Codex root = (%+v, %+v)", source, events)
	}
}

func TestFindEventsReturnsOnlyHumanAskAnswer(t *testing.T) {
	roots := EventRoots{Claude: filepath.Join(t.TempDir(), ".claude", "projects")}
	path := filepath.Join(roots.Claude, "project", "12345678-0000-0000-0000-000000000001.jsonl")
	writeEventRefFixture(t, path,
		`{"type":"assistant","timestamp":"2026-01-05T10:00:00Z","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Which ← option?"}]}}]}}`,
		`{"type":"user","timestamp":"2026-01-05T10:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"ask-1","content":"The answer"}]},"toolUseResult":{"answers":{"Which ← option?":"The answer"}}}`)
	source, line, events, err := FindEvents("id:123456:2", roots)
	if err != nil {
		t.Fatal(err)
	}
	if source.Path != path || line != 2 || len(events) != 1 {
		t.Fatalf("FindEvents = (%+v, %d, %+v)", source, line, events)
	}
	if events[0].Role != Ask || events[0].Answer != "The answer" || strings.Contains(events[0].Answer, "←") || strings.Contains(events[0].Answer, "Which") {
		t.Fatalf("question answer event = %+v", events[0])
	}
}

func TestParseEventRef(t *testing.T) {
	id, line, ok, err := ParseEventRef("id:123456:27")
	if err != nil || !ok || id != "id:123456" || line != 27 {
		t.Fatalf("ParseEventRef = (%q, %d, %t, %v)", id, line, ok, err)
	}
	_, _, ok, err = ParseEventRef("id::2")
	if !ok || err == nil || !strings.Contains(err.Error(), "empty id") {
		t.Fatalf("ParseEventRef empty = (%t, %v)", ok, err)
	}
}

func writeEventRefFixture(t *testing.T, path string, records ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data := strings.Join(records, "\n") + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
