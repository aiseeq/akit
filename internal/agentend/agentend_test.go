package agentend

import (
	"slices"
	"strings"
	"testing"
)

func TestCutKeepsTheEndAndTheQuestionsAboveIt(t *testing.T) {
	short := "Is it short?"
	if questions, end := Cut(short); questions != nil || end != short {
		t.Errorf("short message: %q, %q", questions, end)
	}
	tail := strings.Repeat("я", Runes)
	questions, end := Cut("First?\nno question\n  Second?  \ncut in the middle?" + tail)
	if end != tail || !slices.Equal(questions, []string{"First?", "Second?"}) {
		t.Errorf("questions %q, end of %d bytes, want %d", questions, len(end), len(tail))
	}
	long := strings.Repeat("a", 400) + "?"
	if got := Before([]rune(long + "\n")); len(got) != 1 || len(got[0]) != 300 || !strings.HasSuffix(got[0], "?") {
		t.Errorf("a long question: %q", got)
	}
	if got := After([]rune("tail?\n" + strings.Repeat("One?\n", 7))); len(got) != 5 || got[0] != "One?" {
		t.Errorf("questions below: %q", got)
	}
}
