package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
)

// CodexItem is a response item of a Codex rollout as it is written: one item for one line, also for a call whose
// commands are several events and for a type the event parser does not know.
type CodexItem struct {
	Type      string // the payload type
	Timestamp string // of the record, as written; empty when it is not a string
	Name      string // the tool; empty when the record does not name it with a string
	CallID    string // empty likewise
}

// Call tells whether the model called a tool. An unknown type of call is a call too.
func (i CodexItem) Call() bool { return strings.HasSuffix(i.Type, "_call") }

// Output tells whether the item is the output of a call.
func (i CodexItem) Output() bool { return strings.HasSuffix(i.Type, "_output") }

// ParseCodexItem reads a rollout line. A record of another kind is ok=false without an error.
func ParseCodexItem(raw []byte) (item CodexItem, ok bool, err error) {
	var rec struct {
		Type      string          `json:"type"`
		Timestamp json.RawMessage `json:"timestamp"`
		Payload   struct {
			Type   string          `json:"type"`
			Name   json.RawMessage `json:"name"`
			ID     json.RawMessage `json:"id"`
			CallID json.RawMessage `json:"call_id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return CodexItem{}, false, fmt.Errorf("transcript: not a JSON record: %w", err)
	}
	if rec.Type != "response_item" {
		return CodexItem{}, false, nil
	}
	item = CodexItem{Type: rec.Payload.Type, Timestamp: jsonText(rec.Timestamp), Name: jsonText(rec.Payload.Name), CallID: jsonText(rec.Payload.CallID)}
	if item.CallID == "" && item.Call() {
		item.CallID = jsonText(rec.Payload.ID) // Codex pairs the output by id when the call has no call_id
	}
	return item, true, nil
}

// jsonText is the string raw holds, empty for any other value.
func jsonText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}
