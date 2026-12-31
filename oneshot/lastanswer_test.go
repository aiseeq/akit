package oneshot_test

import (
	"fmt"
	"testing"

	"github.com/aiseeq/akit/v2/oneshot"
)

func TestLastCodexAnswer(t *testing.T) {
	const (
		one        = `{"type":"item.completed","item":{"type":"agent_message","text":"one"}}`
		two        = `{"type":"item.completed","item":{"type":"agent_message","text":"two"}}`
		empty      = `{"type":"item.completed","item":{"type":"agent_message","text":""}}`
		begun      = `{"type":"item.started","item":{"type":"agent_message","text":"draft"}}`
		commentary = `{"type":"item.completed","item":{"type":"agent_message","phase":"commentary","text":"aside"}}`
		reasoning  = `{"type":"item.completed","item":{"type":"reasoning","text":"thought"}}`
	)
	for _, tc := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"none", nil, ""},
		{"only begun", []string{begun}, ""},
		{"last of two", []string{one, two}, "two"},
		{"empty after an answer", []string{one, empty}, "one"},
		{"only empty", []string{empty}, ""},
		{"other items after an answer", []string{one, begun, commentary, reasoning}, "one"},
	} {
		answer := ""
		for _, line := range tc.lines {
			e, ok := oneshot.ParseCodexEvent([]byte(line))
			if !ok {
				t.Fatalf("%s: not an event", line)
			}
			answer = oneshot.LastCodexAnswer(answer, e)
		}
		if answer != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, answer, tc.want)
		}
	}
}

func ExampleLastCodexAnswer() {
	answer := ""
	for _, line := range []string{
		`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":""}}`,
	} {
		if e, ok := oneshot.ParseCodexEvent([]byte(line)); ok {
			answer = oneshot.LastCodexAnswer(answer, e)
		}
	}
	fmt.Println(answer)
	// Output: done
}
