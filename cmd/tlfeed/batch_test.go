package main

import (
	"bytes"
	"slices"
	"testing"
	"time"
)

func TestBatchDelayFlag(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want time.Duration
	}{
		{nil, 5 * time.Second},
		{[]string{"--batch-delay=0"}, 0},
		{[]string{"--batch-delay=250ms"}, 250 * time.Millisecond},
	} {
		o, err := parse(tc.args)
		if err != nil || o.cfg.batchDelay != tc.want {
			t.Fatalf("parse(%v): delay %v, err %v", tc.args, o.cfg.batchDelay, err)
		}
	}
	if _, err := parse([]string{"--batch-delay=-1s"}); err == nil {
		t.Fatal("accepted a negative delay")
	}
}

// A committed header, two increments in different passes and a partial line.
func pendingRollout(t *testing.T, h *harness, stop chan struct{}) (*loader, string, *time.Time) {
	t.Helper()
	path := rolloutPath(h.home)
	data := waitRollout(waitBase)
	first, mid := cutAtLine(data, 1), cutAtLine(data, 4)
	write(t, path, data[:first])
	l := h.loader(stop)
	l.cfg.batchDelay = 5 * time.Second
	now := time.Now()
	l.now = func() time.Time { return now }
	l.completePass(now.Add(-time.Second))
	appendTo(t, path, data[first:mid])
	h.pass(l)
	now = now.Add(5*time.Second - time.Nanosecond)
	appendTo(t, path, data[mid:len(data)-1])
	h.pass(l)
	if l.files[path].ack.lines != 1 || len(h.fake.sentTo("raw")) != 1 {
		t.Fatal("sent rows before the first deadline")
	}
	return l, path, &now
}

func TestBatchDeadlineAndOrder(t *testing.T) {
	h := newHarness(t)
	l, path, now := pendingRollout(t, h, nil)
	before := len(h.fake.sentTo(""))
	appendTo(t, path, []byte{'\n'})
	*now = now.Add(time.Nanosecond)
	h.pass(l)
	sent := h.fake.sentTo("")[before:]
	var tables []string
	for _, s := range sent {
		tables = append(tables, s.table)
	}
	want := []string{"files", "raw", "events", "wait_calls", "wait_complete_files", "usage_log", "files"}
	if !slices.Equal(tables, want) {
		t.Fatalf("at deadline sent %v, want %v", tables, want)
	}
	dirty, clean := sent[0].rows[0], sent[len(sent)-1].rows[0]
	if dirty[fileCol["dirty"]] != "1" || dirty[fileCol["lines"]] != "1" ||
		clean[fileCol["dirty"]] != "0" || clean[fileCol["lines"]] != "10" {
		t.Fatalf("files before and after: %v, %v", dirty, clean)
	}
	h.same(l, path)
	h.sameWaits(l, path)
	appendTo(t, path, waitRollout(waitBase.Add(time.Minute)))
	h.pass(l)
	if l.files[path].ack.lines != 10 {
		t.Fatal("the next batch inherited an expired deadline")
	}
}

func TestBatchLineLimit(t *testing.T) {
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, nil)
	l := h.loader(nil)
	l.cfg.batchDelay = time.Hour
	appendTo(t, path, bytes.Repeat([]byte("{}\n"), 999))
	h.pass(l)
	if len(h.fake.sentTo("raw")) != 0 {
		t.Fatal("sent 999 lines early")
	}
	appendTo(t, path, []byte("{}\n"))
	h.pass(l)
	if got := h.fake.sentTo("raw"); len(got) != 1 || len(got[0].rows) != 1000 {
		t.Fatalf("want one insert of 1000 lines, got %d inserts", len(got))
	}
	h.same(l, path)
}

func TestBatchRewindAtDeadline(t *testing.T) {
	h := newHarness(t)
	l, path, now := pendingRollout(t, h, nil)
	gen := l.files[path].gen
	data := waitRollout(waitBase.Add(time.Hour))
	write(t, path, data[:cutAtLine(data, 4)])
	*now = now.Add(time.Nanosecond)
	h.pass(l)
	if l.files[path].gen == gen || !l.st.dbThrough.Equal(*now) {
		t.Fatalf("after rewind: generation %d, through %v", l.files[path].gen, l.st.dbThrough)
	}
	h.same(l, path)
	h.sameWaits(l, path)
	h.sameGen(l, path)
}

func TestBatchRecovery(t *testing.T) {
	for _, fail := range []string{"before flush", "raw", "events", "wait_calls", "wait_complete_files", "usage_log", "files"} {
		t.Run(fail, func(t *testing.T) {
			h := newHarness(t)
			stop := make(chan struct{})
			l, path, now := pendingRollout(t, h, stop)
			appendTo(t, path, []byte{'\n'})
			h.pass(l)
			if fail != "before flush" {
				h.fake.set(func(f *fakeCH) {
					f.fail[fail] = 1
					f.pass["files"] = 1
				})
				*now = now.Add(time.Nanosecond)
				close(stop) // retry stops on the first failure
				through := l.st.dbThrough
				if err := l.settlePass(*now); err != errStopped || h.fake.triedFailing(fail) != 1 {
					t.Fatalf("expected a stop at %s, got %v", fail, err)
				}
				if l.st.dbThrough != through || l.files[path].ack.lines != 1 {
					t.Fatal("advanced through a failed insert")
				}
			}
			again := h.loader(nil)
			h.same(again, path)
			h.sameWaits(again, path)
		})
	}
}

func TestBatchThrough(t *testing.T) {
	h := newHarness(t)
	stop := make(chan struct{})
	l, path, now := pendingRollout(t, h, stop)
	old := now.Add(-6*time.Second + time.Nanosecond)
	if !l.st.dbThrough.Equal(old) || l.st.lag == 0 {
		t.Fatalf("buffered: through %v, lag %d", l.st.dbThrough, l.st.lag)
	}
	// No tick before the deadline. Pause the final files insert, after all
	// the data is on the server but before the commit is acknowledged.
	l.cfg.tick = time.Hour
	boundary := *now
	*now = now.Add(time.Second)
	arrived, release := make(chan struct{}), make(chan struct{})
	files := 0
	h.fake.set(func(f *fakeCH) {
		f.onQuery = func(q string) bool {
			if m := insertRe.FindStringSubmatch(q); m != nil && m[1] == "files" {
				files++
				if files == 2 {
					close(arrived)
					<-release
					return true
				}
			}
			return false
		}
	})
	done := make(chan error, 1)
	go func() { done <- l.followChanges() }()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		close(release)
		close(stop)
		<-done
		t.Fatal("timer did not reach the clean insert")
	}
	l.st.mu.Lock()
	got := l.st.dbThrough
	l.st.mu.Unlock()
	close(release)
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !got.Equal(old) || !l.st.dbThrough.Equal(boundary) || l.st.lag != 0 {
		t.Fatalf("before ack %v, after %v (want %v), lag %d", got, l.st.dbThrough, boundary, l.st.lag)
	}
	h.same(l, path)
}

func TestBatchMetadataThrough(t *testing.T) {
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, waitClaude(waitBase))
	l := h.loader(nil)
	l.cfg.batchDelay = time.Hour
	appendTo(t, path, []byte("{"))
	h.pass(l)
	if len(l.batch.touched) != 1 || l.st.lag != 0 || !l.st.dbThrough.IsZero() {
		t.Fatalf("metadata pending: touched %d, lag %d, through %v", len(l.batch.touched), l.st.lag, l.st.dbThrough)
	}
}
