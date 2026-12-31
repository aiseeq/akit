package oneshot

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"

	"github.com/aiseeq/akit/v2/price"
)

// maxCodexLine is the longest event line that is read.
const maxCodexLine = 64 << 20

// CodexEvent is one line of `codex exec --json`, whatever its type. Payload is of the lines codex copies from its
// session log (response_item, event_msg).
type CodexEvent struct {
	Type      string       `json:"type"`
	Timestamp string       `json:"timestamp"`
	ThreadID  string       `json:"thread_id"`
	Message   string       `json:"message"` // of an error event
	Reason    string       `json:"reason"`
	Error     CodexError   `json:"error"` // of turn.failed
	Item      CodexItem    `json:"item"`
	Usage     CodexUsage   `json:"usage"` // of turn.completed
	Payload   CodexPayload `json:"payload"`
}

// CodexError is why a turn failed.
type CodexError struct {
	Message string `json:"message"`
}

// CodexItem is a step of a turn: a message, a reasoning, a command, an error.
type CodexItem struct {
	Type    string `json:"type"`
	Phase   string `json:"phase"`
	Text    string `json:"text"`
	Message string `json:"message"`
}

// IsCodexAnswer reports whether an event carries a final agent message rather than commentary.
func IsCodexAnswer(e CodexEvent) bool {
	return e.Type == "item.completed" && e.Item.Type == "agent_message" && e.Item.Phase != "commentary"
}

// LastCodexAnswer returns the text of a non-empty final answer event, or the previous answer otherwise.
func LastCodexAnswer(answer string, e CodexEvent) string {
	if IsCodexAnswer(e) && e.Item.Text != "" {
		return e.Item.Text
	}
	return answer
}

// CodexPayload is a record of the session log inside an event.
type CodexPayload struct {
	Type  string     `json:"type"`
	Usage CodexUsage `json:"usage"`
}

// CodexUsage is token usage as codex counts it: Input includes CachedInput, Output includes Reasoning.
type CodexUsage struct {
	Input       int64  `json:"input_tokens"`
	CachedInput int64  `json:"cached_input_tokens"`
	Output      int64  `json:"output_tokens"`
	Reasoning   int64  `json:"reasoning_output_tokens"`
	MaxOutput   *int64 `json:"max_output_tokens"`
}

// Price returns the usage with the cached input apart, as price.Cost takes it.
func (u CodexUsage) Price() price.Usage {
	return price.Usage{Input: u.Input - u.CachedInput, CacheRead: u.CachedInput, Output: u.Output}
}

// ParseCodexEvent reads one line of `codex exec --json`; ok is false for a line that is not an event. A field of an
// unexpected shape stays empty and does not cost the event.
func ParseCodexEvent(line []byte) (e CodexEvent, ok bool) {
	var shape *json.UnmarshalTypeError
	if err := json.Unmarshal(line, &e); err != nil && !errors.As(err, &shape) {
		return CodexEvent{}, false
	}
	return e, e.Type != ""
}

// CodexEvents reads the output of `codex exec --json` and yields every event, of unknown types too; lines that are not
// events are skipped. A read error comes last, with an empty event.
func CodexEvents(r io.Reader) iter.Seq2[CodexEvent, error] {
	return func(yield func(CodexEvent, error) bool) {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64<<10), maxCodexLine)
		for sc.Scan() {
			if e, ok := ParseCodexEvent(sc.Bytes()); ok && !yield(e, nil) {
				return
			}
		}
		if err := sc.Err(); err != nil {
			yield(CodexEvent{}, fmt.Errorf("oneshot: read codex output: %w", err))
		}
	}
}
