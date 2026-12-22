package transcript

import "testing"

func TestParseCodexItem(t *testing.T) {
	const at = "2026-12-01T10:00:00.000Z"
	for raw, want := range map[string]CodexItem{
		`{"type":"response_item","timestamp":"` + at + `","payload":{"type":"function_call","name":"shell","call_id":"c1","arguments":"{}"}}`:       {Type: "function_call", Timestamp: at, Name: "shell", CallID: "c1"},
		`{"type":"response_item","timestamp":"` + at + `","payload":{"type":"custom_tool_call","name":"exec","call_id":"c2","input":"a\nb"}}`:       {Type: "custom_tool_call", Timestamp: at, Name: "exec", CallID: "c2"},
		`{"type":"response_item","timestamp":"` + at + `","payload":{"type":"local_shell_call","id":"l1","action":{"command":["ls"]}}}`:             {Type: "local_shell_call", Timestamp: at, CallID: "l1"},
		`{"type":"response_item","timestamp":"` + at + `","payload":{"type":"unheard_of_call"}}`:                                                    {Type: "unheard_of_call", Timestamp: at},
		`{"type":"response_item","timestamp":"` + at + `","payload":{"type":"function_call_output","call_id":"c1","output":"ok"}}`:                  {Type: "function_call_output", Timestamp: at, CallID: "c1"},
		`{"type":"response_item","timestamp":"` + at + `","payload":{"type":"message","id":"m1","role":"assistant","content":[{"text":"a_call"}]}}`: {Type: "message", Timestamp: at},
		`{"type":"response_item","timestamp":"` + at + `","payload":{"type":"new_call","id":42,"name":{"tool":"x"},"call_id":[1]}}`:                 {Type: "new_call", Timestamp: at},
		`{"type":"response_item","timestamp":1730000000,"payload":{"type":"new_call"}}`:                                                             {Type: "new_call"},
	} {
		got, ok, err := ParseCodexItem([]byte(raw))
		if err != nil || !ok || got != want {
			t.Errorf("ParseCodexItem(%s) = %+v, %t, %v; want %+v", raw, got, ok, err, want)
		}
	}
	for kind, want := range map[string][2]bool{
		"function_call": {true, false}, "custom_tool_call": {true, false}, "local_shell_call": {true, false}, "unheard_of_call": {true, false},
		"function_call_output": {false, true}, "tool_search_output": {false, true}, "message": {}, "reasoning": {}, "": {},
	} {
		if item := (CodexItem{Type: kind}); item.Call() != want[0] || item.Output() != want[1] {
			t.Errorf("%q: call %t, output %t", kind, item.Call(), item.Output())
		}
	}
	if item, ok, err := ParseCodexItem([]byte(`{"type":"event_msg","payload":{"type":"function_call"}}`)); ok || err != nil || item != (CodexItem{}) {
		t.Errorf("an event record: %+v, %t, %v", item, ok, err)
	}
	if _, ok, err := ParseCodexItem([]byte(`{"type":"response_item","payl`)); ok || err == nil {
		t.Errorf("a cut line: %t, %v", ok, err)
	}
}
