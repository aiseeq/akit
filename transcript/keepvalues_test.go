package transcript

import (
	"strings"
	"testing"
)

func TestKeepValues(t *testing.T) {
	keep := KeepValues("tool_use", "response_item", "human")
	for raw, want := range map[string]bool{
		`{"message":{"content":[{"type":"tool_use"}]}}`:               true,
		`{"message":{"content":[{"type" : "tool\u005fuse"}]}}`:        true,
		`{"type":"response\u005fitem"}`:                               true,
		`{"origin":{"kind": "human"}}`:                                true,
		`{"attachment":{"origin":{"kind":"\u0068uman"}}}`:             true,
		`{"type":"user","message":{"content":"a human, tool_use"}}`:   false,
		`{"type":"user","message":{"content":"\u043f\u0440"}}`:        false,
		`{"type":"user","message":{"content":"say \"human\" twice"}}`: false,
		`{"type":"human\u00`:                                          true, // cut in the escape: the parser decides
		"":                                                            false,
	} {
		if got := keep([]byte(raw)); got != want {
			t.Errorf("keep(%s) = %t", raw, got)
		}
	}
	if KeepValues()([]byte(`{"type":"user"}`)) {
		t.Error("no values keep a plain record")
	}
}

// JSON may write any character of a value with an escape, and some it must.
func TestKeepValuesOfAnyCharacters(t *testing.T) {
	for _, c := range []struct {
		value, raw string
		want       bool
	}{
		{"agent-name", `{"type":"agent-name"}`, true},
		{"agent-name", `{"type":"agent\u002dname"}`, true},
		{"agent-name", `{"type":"user","text":"a\nb"}`, false},
		{"turn.completed", `{"type":"turn\u002ecompleted"}`, true},
		{"а", `{"type":"\u0430"}`, true},
		{"a/b", `{"type":"a\/b"}`, true},
		{"a/b", `{"type":"other"}`, false},
		{`a"b`, `{"type":"a\"b"}`, true},
		{`a\b`, `{"type":"a\\b"}`, true},
		{"a\nb", `{"type":"a\nb"}`, true},
		{"a\nb", `{"type":"other"}`, false},
	} {
		if got := KeepValues(c.value)([]byte(c.raw)); got != c.want {
			t.Errorf("KeepValues(%q) of %s = %t", c.value, c.raw, got)
		}
	}
	for _, value := range []string{"a\nб", "б\na"} {
		if !KeepValues(value)([]byte(`{"type":"a\nb"}`)) {
			t.Errorf("KeepValues(%q) is less careful for the other character", value)
		}
	}
}

func TestReadReaderKeepsWhatTheValuesSelect(t *testing.T) {
	const input = `{"type":"user","origin": {"kind": "human"},"uuid":"u1","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"typed"}}
{"type":"user","uuid":"u2","timestamp":"2026-12-01T10:00:01Z","message":{"role":"user","content":"from a machine"}}
{"type":"assistant","timestamp":"2026-12-01T10:00:02Z","message":{"role":"assistant","content":[{"type":"tool\u005fuse","id":"c1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"assistant","timestamp":"2026-12-01T10:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"words"}]}}
{"type":"user","timestamp":"2026-12-01T10:00:04Z","message":{"role":"user","content":[{"type": "tool_result","tool_use_id":"c1","content":"file"}]}}
{"type":"attachment","timestamp":"2026-12-01T10:00:05Z","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind": "human"},"prompt":"queued"}}
`
	var got []string
	_, err := ReadReader("synthetic.jsonl", strings.NewReader(input), KeepValues("tool_use", "tool_result", "human"), func(e Event) {
		got = append(got, string(e.Role)+" "+e.Who+" "+e.Text+" "+e.CallID)
	})
	want := []string{"user  typed ", "cmd Bash ls c1", "out Bash file c1", "user  queued "}
	if err != nil || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s\n%v", strings.Join(got, "\n"), strings.Join(want, "\n"), err)
	}
}
