package waits

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTasksLifecycle(t *testing.T) {
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := since.Add(time.Minute).Format(time.RFC3339)
	use := func(id, name, input string) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}}`, at, id, name, input)
	}
	result := func(id, content, result string) string {
		return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]},"toolUseResult":%s}`, at, id, content, result)
	}
	notice := func(kind, body string) string {
		text := "<task-notification>" + body + "</task-notification>"
		if kind == "attachment" {
			return fmt.Sprintf(`{"type":"attachment","timestamp":%q,"attachment":{"commandMode":"task-notification","content":%q}}`, at, text)
		}
		if kind == "user" {
			return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":%q}}`, at, text)
		}
		return fmt.Sprintf(`{"type":%q,"timestamp":%q,"content":%q}`, kind, at, text)
	}
	start := func(call, id string) []string {
		return []string{use(call, "Agent", `{"description":"work"}`), result(call, "started", fmt.Sprintf(`{"isAsync":true,"agentId":%q}`, id))}
	}
	lines := []string{use("old", "Bash", `{}`), result("old", "", `{"backgroundTaskId":"old"}`)}
	lines[0] = strings.Replace(lines[0], at, "2025-01-01T00:00:00Z", 1)
	lines = append(lines, start("a", "agent")...)
	lines = append(lines, notice("queue-operation", `<task-id>agent</task-id><status>completed</status><summary>Agent is waiting on its own background work</summary>`))
	lines = append(lines, use("m", "Monitor", `{}`), result("m", "Monitor started (task mon, expires in 30m)", `null`), notice("attachment", `<task-id>mon</task-id><event>event</event>`))
	lines = append(lines, start("b", "done")...)
	lines = append(lines, notice("user", `<task-id>done</task-id><status>failed</status>`))
	lines = append(lines, start("c", "stop")...)
	lines = append(lines, use("s", "TaskStop", `{"task_id":"stop"}`), result("s", "<tool_use_error>No task found with ID: stop</tool_use_error>", `"error"`))
	lines = append(lines, start("d", "again")...)
	lines = append(lines, use("s2", "TaskStop", `{"task_id":"again"}`), result("s2", "<tool_use_error>Task again is not running (status: killed)</tool_use_error>", `"error"`), use("resume", "SendMessage", `{}`), result("resume", "", `{"resumedAgentId":"again"}`))
	lines = append(lines, use("x", "Monitor", `{}`), result("x", "Monitor started (task expired, expires in 5m)", `null`))
	lines = append(lines, use("m2", "Monitor", `{}`), result("m2", "Monitor started (task notified, expires in 30m)", `null`), notice("attachment", `<task-id>notified</task-id><event>[Monitor expired after 5m]</event>`))
	lines = append(lines, start("e", "success")...)
	lines = append(lines, use("s3", "TaskStop", `{"task_id":"success"}`), result("s3", "ok", `{"message":"Successfully stopped task", "task_id":"success"}`))
	lines = append(lines, start("f", "finished")...)
	lines = append(lines, notice("queue-operation", `<task-id>finished</task-id><status>completed</status><summary>Agent is waiting on its own background work</summary>`), notice("queue-operation", `<task-id>finished</task-id><status>completed</status><summary>Agent finished</summary><result>is waiting on its own background work</result>`))
	lines = append(lines, start("g", "untouched")...)
	lines = append(lines, use("s4", "TaskStop", `{"task_id":"other"}`), result("s4", "<tool_use_error>No task found with ID: other</tool_use_error>", `"error"`), use("s5", "TaskStop", `{"task_id":"untouched"}`), result("s5", "<tool_use_error>Permission denied</tool_use_error>", `"error"`))
	lines = append(lines, use("resume2", "SendMessage", `{"summary":"continue"}`), result("resume2", "", `{"resumedAgentId":"new-agent"}`), notice("user", `<task-id>new-agent</task-id><status>completed</status>`))
	lines = append(lines, use("bash", "Bash", `{"command":"make"}`), result("bash", "", `{"backgroundTaskId":"command"}`), notice("user", `<task-id>command</task-id><status>completed</status>`))
	run := func(split int) []Task {
		t.Helper()
		s := NewTasks(since)
		for i, line := range lines {
			if i == split {
				raw, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				var restored Tasks
				if err = json.Unmarshal(raw, &restored); err != nil {
					t.Fatal(err)
				}
				s = &restored
			}
			if err := s.FeedLine([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.Active(since.Add(10 * time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := []string{"again", "agent", "mon", "untouched"}
	baseline := run(-1)
	var ids []string
	for _, task := range baseline {
		ids = append(ids, task.ID)
		if task.Agent != (task.ID != "mon") {
			t.Errorf("task %s agent = %t", task.ID, task.Agent)
		}
	}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("active %v, want %v", ids, want)
	}
	for i := range lines {
		if got := run(i); !reflect.DeepEqual(got, baseline) {
			t.Fatalf("split %d: %v", i, got)
		}
	}
	var bad Tasks
	for _, raw := range []string{`{}`, `{"version":1,"calls":null,"items":{},"closed":{}}`, `{"version":1,"calls":{},"items":{"x":{}},"closed":{}}`, `null`, `{`} {
		if json.Unmarshal([]byte(raw), &bad) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestTaskOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "output")
	s := NewTasks(time.Time{})
	s.Items["b"] = Task{ID: "b", OutputPath: path}
	check := func(want int) {
		t.Helper()
		got, err := s.Active(time.Now())
		if err != nil || len(got) != want {
			t.Fatalf("active=%v err=%v want=%d", got, err, want)
		}
	}
	check(0)
	if err := os.WriteFile(path, []byte("running\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check(1)
	for _, mark := range []string{"[killed]", "[exited with code 1]"} {
		if err := os.WriteFile(path, []byte("output\n"+mark+"\nmore\n"), 0600); err != nil {
			t.Fatal(err)
		}
		check(0)
	}
}
