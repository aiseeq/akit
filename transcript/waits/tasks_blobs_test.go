package waits

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A picture is cut before the decoding, everything the tracker takes stays.
func TestCutBlobs(t *testing.T) {
	picture := strings.Repeat("iVBORw0KGgo+/A8=", 1000)
	for name, tc := range map[string]struct {
		line string
		cut  bool
	}{
		"picture":           {`{"content":[{"type":"image","source":{"data":"` + picture + `"}}],"id":"a"}`, true},
		"two pictures":      {`{"a":"` + picture + `","b":"` + picture + `","c":""}`, true},
		"short":             {`{"data":"` + picture[:blobMin-1] + `","id":"a"}`, false},
		"text":              {`{"data":"<` + picture + `","id":"a"}`, false},
		"in a quoted text":  {`{"data":"{\"a\":\"` + picture + `\"}"}`, false},
		"end of the text":   {`{"data":"see \"` + picture + `"}`, false},
		"start of the text": {`{"data":"` + picture + `\n"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			var want, got any
			if err := json.Unmarshal([]byte(strings.ReplaceAll(tc.line, picture, picture[:blobKept])), &want); err != nil {
				t.Fatal(err)
			}
			cut := string(cutBlobs([]byte(tc.line)))
			if err := json.Unmarshal([]byte(cut), &got); err != nil {
				t.Fatal(err)
			}
			if !tc.cut && cut != tc.line {
				t.Errorf("cut to %q", cut)
			}
			if a, b := asJSON(t, got), asJSON(t, want); tc.cut && a != b {
				t.Errorf("got %s, want %s", a, b)
			}
		})
	}
}

// The answer that starts a task may hold a picture, and the command of a task may be one word of base64.
func TestTaskBesidePicture(t *testing.T) {
	picture := strings.Repeat("iVBORw0KGgo+/A8=", 1000)
	s := NewTasks(time.Time{})
	feedTaskTest(t, s, `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"tool_use","id":"a","name":"Bash","input":{"command":"`+picture+`"}}]}}`)
	feedTaskTest(t, s, `{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"image","source":{"data":"`+picture+`"}}]}]},"toolUseResult":{"image":"`+picture+`","backgroundTaskId":"job"}}`)
	active, err := s.Active(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := Task{ID: "job", Tool: "Bash", Description: picture[:60] + "…"}
	if len(active) != 1 || active[0] != want {
		t.Errorf("active %+v, want %+v", active, want)
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}
