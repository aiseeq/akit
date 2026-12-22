package hookstate

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadState(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for id, text := range map[string]string{"done": " done\n", "new": "unheard of", "empty": "\n"} {
		write(t, filepath.Join(dir, id), text)
		if err := os.Chtimes(filepath.Join(dir, id), at, at); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]string{"done": "done", "new": "unheard of", "empty": "", "/elsewhere/done": "done"} {
		state, ok, err := ReadState(dir, id)
		if err != nil || !ok || state.Text != want || !state.Written.Equal(at) {
			t.Errorf("ReadState(%q) = %+v, %t, %v; want %q written %s", id, state, ok, err, want, at)
		}
	}
	if state, ok, err := ReadState(dir, "absent"); err != nil || ok || state != (State{}) {
		t.Errorf("no record: %+v, %t, %v", state, ok, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadState(dir, "folder"); err == nil || ok {
		t.Errorf("an unreadable record: %t, %v", ok, err)
	}
}

func TestReadBackground(t *testing.T) {
	dir := t.TempDir()
	want := Background{Crons: 2, Schedules: 1, Tasks: []Task{
		{ID: "a", Type: "shell", Description: "wait", Since: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}, {ID: "b", Type: "subagent"}}}
	const data = `{"tasks":[{"id":"a","type":"shell","description":"wait","since":"2026-12-01T10:00:00Z"},{"id":"b","type":"subagent","description":"","since":"0001-01-01T00:00:00Z"}],"crons":2,"schedules":1}`
	write(t, filepath.Join(dir, "one.tasks"), data)
	write(t, filepath.Join(dir, "none.tasks"), "{}")
	write(t, filepath.Join(dir, "cut.tasks"), data[:len(data)/2])
	if got, ok, err := ReadBackground(dir, "one"); err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("ReadBackground = %+v, %t, %v; want %+v", got, ok, err, want)
	}
	if got, ok, err := ReadBackground(dir, "none"); err != nil || !ok || !reflect.DeepEqual(got, Background{}) {
		t.Errorf("an empty record: %+v, %t, %v", got, ok, err)
	}
	if got, ok, err := ReadBackground(dir, "absent"); err != nil || ok || !reflect.DeepEqual(got, Background{}) {
		t.Errorf("no record: %+v, %t, %v", got, ok, err)
	}
	if got, ok, err := ReadBackground(dir, "cut"); err == nil || !ok || !reflect.DeepEqual(got, Background{}) {
		t.Errorf("a cut record: %+v, %t, %v", got, ok, err)
	}
}

func TestInvalidSessionID(t *testing.T) {
	for _, id := range []string{"", " ", ".", "..", "/", "a/.."} {
		if _, ok, err := ReadState(t.TempDir(), id); !errors.Is(err, os.ErrInvalid) || ok {
			t.Errorf("ReadState(%q): %t, %v", id, ok, err)
		}
		if _, ok, err := ReadBackground(t.TempDir(), id); !errors.Is(err, os.ErrInvalid) || ok {
			t.Errorf("ReadBackground(%q): %t, %v", id, ok, err)
		}
	}
}

func TestTaskKinds(t *testing.T) {
	const watch = "live updates for artifact https://example.org/a"
	for _, c := range []struct {
		task           Task
		agent, monitor bool
	}{
		{task: Task{Type: "monitor", Description: watch + " (auto-armed on publish)"}, monitor: true},
		{task: Task{Type: "monitor", Description: watch}, monitor: true},
		{task: Task{Type: "monitor", Description: "tail of a log"}},
		{task: Task{Type: "shell", Description: watch}},
		{task: Task{Type: "subagent"}, agent: true},
		{task: Task{Type: "workflow"}, agent: true},
		{task: Task{}},
	} {
		if c.task.Agent() != c.agent || c.task.ArtifactMonitor() != c.monitor {
			t.Errorf("%+v: agent %t, artifact monitor %t", c.task, c.task.Agent(), c.task.ArtifactMonitor())
		}
	}
}
