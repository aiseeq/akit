package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The daily merge is due once between two mergeHours, however often the loader restarts, and a day slept through at
// that hour keeps it.
func TestFilesMergeIsDueOnceADay(t *testing.T) {
	at := func(day, hour, minute int) time.Time { return time.Date(2030, 3, day, hour, minute, 0, 0, time.UTC) }
	path := filepath.Join(t.TempDir(), "state.json")
	for i, step := range []struct {
		now time.Time
		due bool
	}{
		{at(1, 12, 0), true}, // never merged
		{at(1, 12, 0).Add(5 * time.Second), false},
		{at(1, 23, 59), false},
		{at(2, mergeHour-1, 59), false},
		{at(2, mergeHour, 0), true},
		{at(2, mergeHour, 1), false},
		{at(3, mergeHour-1, 59), false},
		{at(3, 14, 0), true}, // asleep at the hour
		{at(4, mergeHour, 0), true},
		{at(9, 1, 0), true}, // off for days, awake before the hour: one merge for all of them
		{at(9, mergeHour, 0), true},
		{at(9, mergeHour, 1), false},
		{at(8, 0, 0), true}, // the clock was ahead and is set back
		{at(8, 0, 1), false},
	} {
		s := newStatus(path) // a restart before every look
		if got := s.takeFilesMerge(step.now); got != step.due {
			t.Errorf("step %d, %s: due %t, want %t", i, step.now, got, step.due)
		}
		if s.takeFilesMerge(step.now) {
			t.Errorf("step %d, %s: due twice in one run", i, step.now)
		}
		if err := s.write(step.now); err != nil {
			t.Fatal(err)
		}
	}
	if s := newStatus(""); s.takeFilesMerge(at(1, 12, 0)) {
		t.Error("a loader that cannot keep the time of a merge starts one")
	}
}

// The day turns by the local clock: the slot of the first hours of a day is that of the day before.
func TestMergeSlotIsLocal(t *testing.T) {
	zone := time.FixedZone("east", 9*3600)
	for _, tc := range []struct{ now, want time.Time }{
		{time.Date(2030, 1, 1, mergeHour-1, 59, 59, 0, zone), time.Date(2029, 12, 31, mergeHour, 0, 0, 0, zone)},
		{time.Date(2030, 1, 1, mergeHour, 0, 0, 0, zone), time.Date(2030, 1, 1, mergeHour, 0, 0, 0, zone)},
	} {
		if got := mergeSlot(tc.now); !got.Equal(tc.want) {
			t.Errorf("slot at %s: %s, want %s", tc.now, got, tc.want)
		}
	}
}

// lockedLog is a log the loader and its merge write to at once.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// waitFor fails the test when ok does not come true.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited too long for %s", what)
		}
	}
}

// A following loader asks for one merge and keeps its time before the server has it; lines written while the merge
// hangs are loaded, its failure is in the log and is no error of the loading.
func TestFollowMergesFilesBesideLoading(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			h := newHarness(t)
			path := rolloutPath(h.home)
			write(t, path, waitRollout(waitBase))
			state := filepath.Join(t.TempDir(), "state.json")
			var mu sync.Mutex
			var asked []string
			arrived, release := make(chan struct{}), make(chan struct{})
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if !strings.HasPrefix(string(body), "OPTIMIZE ") {
					r.Body = io.NopCloser(bytes.NewReader(body))
					h.fake.ServeHTTP(w, r)
					return
				}
				kept, _ := os.ReadFile(state)
				mu.Lock()
				asked = append(asked, fmt.Sprintf("%s noop error %s, time kept %t", body, r.URL.Query().Get("optimize_throw_if_noop"),
					strings.Contains(string(kept), `"merged_at":"2`)))
				first := len(asked) == 1
				mu.Unlock()
				if first {
					close(arrived)
				}
				<-release
				if refused {
					http.Error(w, "Code: 388. DB::Exception: cannot merge", http.StatusInternalServerError)
				}
			}))
			defer front.Close()
			finish := sync.OnceFunc(func() { close(release) })
			defer finish() // Close waits for the hanging merge
			srv, err := newServer(front.URL)
			if err != nil {
				t.Fatal(err)
			}
			stop := make(chan struct{})
			log := &lockedLog{}
			l := newLoader(config{home: h.home, db: "tq", tick: time.Millisecond, idle: time.Hour, sweep: time.Millisecond, rescan: time.Hour, batch: 32 << 20},
				srv, stop, log, newStatus(state))
			l.dirs.w = noWatch{}
			done := make(chan error, 1)
			go func() { done <- l.follow() }()
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				t.Fatalf("no merge asked: %s", log.String())
			}
			before := len(h.fake.sentTo("raw"))
			appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
			waitFor(t, "lines written during the merge", func() bool { return len(h.fake.sentTo("raw")) > before })
			finish()
			want := "files merged in "
			if refused {
				want = "merge of files failed, the next try is in a day: clickhouse: HTTP 500"
			}
			waitFor(t, want, func() bool { return strings.Contains(log.String(), want) })
			close(stop)
			if err := <-done; err != nil && !errors.Is(err, errStopped) {
				t.Fatal(err)
			}
			l.st.mu.Lock()
			loadErr := l.st.err
			l.st.mu.Unlock()
			if loadErr != "" {
				t.Errorf("the merge is an error of the loading: %s", loadErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) != 1 || asked[0] != "OPTIMIZE TABLE tq.files FINAL noop error 1, time kept true" {
				t.Errorf("merges asked: %q", asked)
			}
		})
	}
}

// A merge whose time cannot be kept is not started: a loader that restarts would start it again each time.
func TestNoMergeWithoutItsTimeKept(t *testing.T) {
	log := &lockedLog{}
	asked := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked <- struct{}{} }))
	defer srv.Close()
	s, err := newServer(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(config{db: "tq"}, s, nil, log, newStatus(filepath.Join(t.TempDir(), "absent", "state.json")))
	l.startFilesMerge()
	l.startFilesMerge()
	select {
	case <-asked:
		t.Error("the merge is started")
	case <-time.After(50 * time.Millisecond):
	}
	if got := strings.Count(log.String(), "merge of files put off for a day: state file: "); got != 1 {
		t.Errorf("log %q, want the reason once", log.String())
	}
}

// Against a live server: the merge leaves one row a file in one part, past the merge cap of the table.
func TestLiveFilesMerge(t *testing.T) {
	srv, db := liveServer(t)
	h := newHarness(t)
	write(t, rolloutPath(h.home), waitRollout(waitBase))
	l := h.liveLoader(srv, db)
	insert := func(from int) {
		t.Helper()
		scalar(t, srv, fmt.Sprintf("INSERT INTO %s.files (file_id, path, ver) SELECT number, hex(randomString(200)), %d FROM numbers(3000)", db, from))
	}
	insert(1)
	insert(2)
	insert(3)
	parts := "SELECT count(), sum(rows) FROM system.parts WHERE active AND table = 'files' AND database = '" + db + "'"
	if got := scalar(t, srv, parts); strings.HasPrefix(got, "1\t") {
		t.Fatalf("one part before the merge: %q", got)
	}
	l.mergeFiles()
	if got := scalar(t, srv, parts); got != "1\t3001" || !strings.Contains(h.log.String(), "files merged in ") {
		t.Errorf("parts and rows %q, want 1 and 3001; log %q", got, h.log.String())
	}
	if got := scalar(t, srv, "SELECT min(ver) FROM "+db+".files WHERE file_id < 3000"); got != "3" {
		t.Errorf("oldest version %s, want 3", got)
	}
}
