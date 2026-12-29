package oneshot

import (
	"context"
	"strings"
	"testing"
)

func TestCodexCommentaryIsNotAnAnswer(t *testing.T) {
	commentary, ok := ParseCodexEvent([]byte(`{"type":"item.completed","item":{"type":"agent_message","phase":"commentary","text":"Looking again."}}`))
	if !ok || IsCodexAnswer(commentary) {
		t.Fatalf("commentary accepted: %+v", commentary)
	}
	answer, ok := ParseCodexEvent([]byte(`{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":"Done."}}`))
	if !ok || !IsCodexAnswer(answer) {
		t.Fatalf("answer rejected: %+v", answer)
	}
	got, err := parseCodex([]byte(`{"type":"item.completed","item":{"type":"agent_message","phase":"commentary","text":"Looking again."}}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":"Done."}}`))
	if err != nil || got.msg != "Done." {
		t.Fatalf("parseCodex = %+v, %v", got, err)
	}
}

func TestNonJSONCLIOutputIsKeptOnFailure(t *testing.T) {
	for _, model := range []string{"opus", "sol"} {
		t.Run(model, func(t *testing.T) {
			cli := script(t, `printf '{"type":"thread.started"}\nplain diagnostic from stdout\n'; exit 1`)
			_, err := Ask(context.Background(), Request{Model: model, CLI: cli, Input: "x", Approved: approved(t)})
			if err == nil || !strings.HasSuffix(err.Error(), "exit status 1: plain diagnostic from stdout") {
				t.Fatalf("error lost stdout: %v", err)
			}
		})
	}
}

func TestLongPlainOutputKeepsItsStart(t *testing.T) {
	got := plainOutput([]byte("You've hit your session limit\n" + strings.Repeat("x", 400)))
	if !strings.HasPrefix(got, "You've hit your session limit\n") || !strings.HasSuffix(got, "x…") {
		t.Fatalf("plain output %q", got)
	}
}
