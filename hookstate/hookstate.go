// Package hookstate reads what the chooks hooks record about a Claude Code session: its state and the background work
// it had at the end of its last turn. What a value means for a session is the caller's decision.
package hookstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// State is the recorded state of a session.
type State struct {
	Text    string    // the word as written, without the spaces around it; empty for an empty file
	Written time.Time // the modification time of the record
}

// Task is a background task of a session.
type Task struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	Description string    `json:"description"`
	Since       time.Time `json:"since"`
}

// Agent tells whether agents of the session's own work in the task, unlike a shell or a monitor.
func (t Task) Agent() bool { return t.Type == "subagent" || t.Type == "workflow" }

// ArtifactMonitor tells whether the task is the monitor Claude Code itself starts on every Artifact publication: it
// waits for edits of the page and does no work of the session.
func (t Task) ArtifactMonitor() bool {
	return t.Type == "monitor" && strings.HasPrefix(t.Description, "live updates for artifact ")
}

// Background is the background work of a session at the end of its last turn.
type Background struct {
	Tasks     []Task `json:"tasks"`
	Crons     int    `json:"crons"`               // one-time wakeups
	Schedules int    `json:"schedules,omitempty"` // recurring ones
}

// StatePath is the state record of a session in dir, the hooks' folder of sessions.
func StatePath(dir, sessionID string) (string, error) {
	// The session id comes from outside and must not lead out of dir.
	id := filepath.Base(strings.TrimSpace(sessionID))
	if id == "." || id == ".." || id == string(filepath.Separator) {
		return "", fmt.Errorf("invalid session id %q: %w", sessionID, os.ErrInvalid)
	}
	return filepath.Join(dir, id), nil
}

// BackgroundPath is the background work record of a session in dir.
func BackgroundPath(dir, sessionID string) (string, error) {
	path, err := StatePath(dir, sessionID)
	if err != nil {
		return "", err
	}
	return path + ".tasks", nil
}

// ReadState reads the state of a session. No record is ok=false without an error.
func ReadState(dir, sessionID string) (state State, ok bool, err error) {
	path, err := StatePath(dir, sessionID)
	if err != nil {
		return State{}, false, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, fmt.Errorf("session state: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return State{}, false, fmt.Errorf("session state: %w", err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return State{}, false, fmt.Errorf("session state: %w", err)
	}
	return State{Text: strings.TrimSpace(string(data)), Written: info.ModTime()}, true, nil
}

// ReadBackground reads the background work of a session. No record is ok=false without an error: the session had none.
// A record that does not parse is an error with ok=true.
func ReadBackground(dir, sessionID string) (background Background, ok bool, err error) {
	path, err := BackgroundPath(dir, sessionID)
	if err != nil {
		return Background{}, false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Background{}, false, nil
	}
	if err != nil {
		return Background{}, false, fmt.Errorf("background tasks: %w", err)
	}
	if err := json.Unmarshal(data, &background); err != nil {
		return Background{}, true, fmt.Errorf("background tasks %s: %w", path, err)
	}
	return background, true, nil
}
