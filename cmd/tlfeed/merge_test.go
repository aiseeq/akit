package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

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

// A following loader asks for one merge, whatever the number of its passes; lines written while the merge hangs are
// loaded, its failure is in the log and is no error of the loading, and a loader told to stop does not wait for it.
func TestFollowMergesFilesBesideLoading(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"done", "files merged in "},
		{"refused", "merge of files failed, the next try is at the next start: clickhouse: HTTP 500"},
		{"stopped", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			path := rolloutPath(h.home)
			write(t, path, waitRollout(waitBase))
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
				mu.Lock()
				asked = append(asked, fmt.Sprintf("%s noop error %s, skip merged %s", body, r.URL.Query().Get("optimize_throw_if_noop"),
					r.URL.Query().Get("optimize_skip_merged_partitions")))
				first := len(asked) == 1
				mu.Unlock()
				if first {
					close(arrived)
				}
				<-release
				if tc.name == "refused" {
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
				srv, stop, log, newStatus(""))
			l.dirs.w = noWatch{}
			done := make(chan error, 1)
			go func() { done <- l.follow() }()
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				t.Fatalf("no merge asked: %s", log.String())
			}
			for i := range 3 { // the first may go with the start, the last comes after a whole pass
				before := len(h.fake.sentTo("raw"))
				appendTo(t, path, waitRollout(waitBase.Add(time.Duration(i+1)*time.Hour)))
				waitFor(t, "lines written during the merge", func() bool { return len(h.fake.sentTo("raw")) > before })
			}
			if tc.want != "" {
				finish()
				waitFor(t, tc.want, func() bool { return strings.Contains(log.String(), tc.want) })
			}
			close(stop)
			select {
			case err := <-done:
				if err != nil && !errors.Is(err, errStopped) {
					t.Fatal(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the loader waits for the merge")
			}
			if tc.want == "" && strings.Contains(log.String(), "merge") {
				t.Errorf("a stop is logged as a merge: %s", log.String())
			}
			l.st.mu.Lock()
			loadErr := l.st.err
			l.st.mu.Unlock()
			if loadErr != "" {
				t.Errorf("the merge is an error of the loading: %s", loadErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) != 1 || asked[0] != "OPTIMIZE TABLE tq.files FINAL noop error 1, skip merged 1" {
				t.Errorf("merges asked: %q", asked)
			}
		})
	}
}

// A single load does not merge: it ends when its lines are in.
func TestOnceDoesNotMerge(t *testing.T) {
	h := newHarness(t)
	write(t, rolloutPath(h.home), waitRollout(waitBase))
	l := newLoader(config{home: h.home, db: "tq", once: true, batch: 32 << 20}, h.srv, make(chan struct{}), &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	if err := l.once(); err != nil {
		t.Fatal(err)
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	for _, q := range h.fake.statements {
		if strings.HasPrefix(q, "OPTIMIZE ") {
			t.Errorf("asked for %q", q)
		}
	}
}

// Against a live server: the merge leaves one row a file in one part, past the merge cap of the table. The next one
// finds that part and leaves it, without an error; one row more makes it a merge again.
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
	l.mergeFiles(context.Background())
	if got := scalar(t, srv, parts); got != "1\t3001" || !strings.Contains(h.log.String(), "files merged in ") {
		t.Errorf("parts and rows %q, want 1 and 3001; log %q", got, h.log.String())
	}
	if got := scalar(t, srv, "SELECT min(ver) FROM "+db+".files WHERE file_id < 3000"); got != "3" {
		t.Errorf("oldest version %s, want 3", got)
	}
	name := "SELECT name FROM system.parts WHERE active AND table = 'files' AND database = '" + db + "'"
	merged := scalar(t, srv, name)
	h.log.Reset()
	l.mergeFiles(context.Background())
	if got := scalar(t, srv, name); got != merged || !strings.Contains(h.log.String(), "files merged in ") {
		t.Errorf("a merged table is rewritten: part %s, then %s; log %q", merged, got, h.log.String())
	}
	scalar(t, srv, fmt.Sprintf("INSERT INTO %s.files (file_id, path, ver) VALUES (1, 'new', 4)", db))
	l.mergeFiles(context.Background())
	if got := scalar(t, srv, parts); got != "1\t3001" || scalar(t, srv, name) == merged {
		t.Errorf("parts and rows %q after a new version, want 1 and 3001", got)
	}
}
