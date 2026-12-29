package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/aiseeq/akit/v2/atomicfile"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// stateFile — what a supervisor reads to tell a working loader from a stuck one. Rewritten atomically.
type stateFile struct {
	Heartbeat string `json:"heartbeat"`   // when this file was written
	DBThrough string `json:"db_through"`  // start of the last successful pass with no unconfirmed complete lines
	Home      string `json:"home"`        // transcript home this loader follows
	LastRowAt string `json:"last_row_at"` // when the loader last inserted a line, by its own clock; empty — never
	LagBytes  int64  `json:"lag_bytes"`   // bytes of complete lines in known files the server has not confirmed
	Files     int    `json:"files"`       // files followed
	CutLines  int    `json:"cut_lines"`   // lines stored without the files inside them: too long
	Error     string `json:"error"`       // the last error, empty when the last attempt succeeded
	WaitError string `json:"wait_error"`  // the last refusal of an insert into wait_complete_files, empty when it goes in
	BlobsLeft *int   `json:"blobs_left"`  // files stored whole that wait to be looked at or stored; null until they are listed
	BlobError string `json:"blob_error"`  // files stored whole that the last try did not store, empty when none
	PID       int    `json:"pid"`
	// Unread are the files whose last read failed, lag_bytes does not count what was not read; null until the first pass.
	Unread []transcriptdb.UnreadFile `json:"unread"`
}

const stampFormat = "2006-01-02T15:04:05.000Z07:00"

// status is shared by the loader and the writer of the state file.
type status struct {
	mu        sync.Mutex
	path      string
	pid       int
	lastRow   time.Time
	lag       int64
	files     int
	cutLines  int
	err       string
	waitErr   string
	blobsLeft *int
	blobErr   string
	dbThrough time.Time
	home      string
	unread    []transcriptdb.UnreadFile
}

// newStatus keeps the last row time of a previous run, a restart is not a load, and its boundary with the files unread then.
func newStatus(path string) *status {
	s := &status{path: path, pid: os.Getpid()}
	if path == "" {
		return s
	}
	if data, err := os.ReadFile(path); err == nil {
		// a state file that does not parse is replaced by the first write; last_row_at starts empty then
		var old stateFile
		if json.Unmarshal(data, &old) == nil {
			if at, err := time.Parse(stampFormat, old.LastRowAt); err == nil {
				s.lastRow = at
			}
			if at, err := time.Parse(stampFormat, old.DBThrough); err == nil {
				s.dbThrough = at
			}
			s.home, s.unread = old.Home, old.Unread
		}
	}
	return s
}

func (s *status) setError(text string) {
	s.mu.Lock()
	s.err = text
	s.mu.Unlock()
}

// setWaitError reports whether the text is a new one.
func (s *status) setWaitError(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := s.waitErr != text
	s.waitErr = text
	return changed
}

// setBlobs records the queue of the files stored whole and their failure.
func (s *status) setBlobs(left int, text string) {
	s.mu.Lock()
	s.blobsLeft, s.blobErr = &left, text
	s.mu.Unlock()
}

func (s *status) forHome(home string) {
	s.mu.Lock()
	if filepath.Clean(s.home) != filepath.Clean(home) {
		s.dbThrough, s.unread = time.Time{}, nil
	}
	s.home = home
	s.mu.Unlock()
}

func (s *status) rowsLoaded(at time.Time) {
	s.mu.Lock()
	s.lastRow = at
	s.mu.Unlock()
}

func (s *status) set(lag int64, files, cutLines int) {
	s.mu.Lock()
	s.lag, s.files, s.cutLines = lag, files, cutLines
	s.mu.Unlock()
}

func (s *status) setUnread(files map[string]transcriptdb.UnreadFile) {
	list := make([]transcriptdb.UnreadFile, 0, len(files))
	for _, path := range slices.Sorted(maps.Keys(files)) {
		list = append(list, files[path])
	}
	s.mu.Lock()
	s.unread = list
	s.mu.Unlock()
}

func (s *status) unreadByPath() map[string]transcriptdb.UnreadFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	files := make(map[string]transcriptdb.UnreadFile, len(s.unread))
	for _, f := range s.unread {
		files[f.Path] = f
	}
	return files
}

func (s *status) completedPass(start time.Time, lag int64) {
	if lag != 0 {
		return
	}
	s.mu.Lock()
	s.dbThrough = start
	s.mu.Unlock()
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(stampFormat)
}

// write replaces the state file.
func (s *status) write(now time.Time) error {
	if s.path == "" {
		return nil
	}
	s.mu.Lock()
	st := stateFile{Heartbeat: stamp(now), DBThrough: stamp(s.dbThrough), Home: s.home, LastRowAt: stamp(s.lastRow), LagBytes: s.lag, Files: s.files, CutLines: s.cutLines, Error: s.err, WaitError: s.waitErr,
		BlobsLeft: s.blobsLeft, BlobError: s.blobErr, PID: s.pid, Unread: s.unread}
	s.mu.Unlock()
	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("state file: %w", err)
	}
	if err := atomicfile.Write(s.path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("state file: %w", err)
	}
	return nil
}

// beat writes the state file every period until stop, idle or not, and once more at the end.
func (s *status) beat(period time.Duration, stop <-chan struct{}, done chan<- struct{}, now func() time.Time, logf func(string, ...any)) {
	defer close(done)
	t := time.NewTicker(period)
	defer t.Stop()
	failed := false
	for {
		err := s.write(now())
		if err != nil && !failed {
			logf("%v", err)
		}
		failed = err != nil
		select {
		case <-stop:
			if err := s.write(now()); err != nil {
				logf("%v", err)
			}
			return
		case <-t.C:
		}
	}
}

// defaultStatePath — $XDG_STATE_HOME/akit/tlfeed/state.json, the state folder defaulting to ~/.local/state.
func defaultStatePath(home string) string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "akit", "tlfeed", "state.json")
}
