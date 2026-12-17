package main

import (
	"bytes"
	"os"
	"path/filepath"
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

func TestBatchReload(t *testing.T) {
	for _, mode := range []string{"rewind", "events"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			path := rolloutPath(h.home)
			data := waitRollout(waitBase)
			write(t, path, data)
			l := h.loader(nil)
			l.cfg.batchDelay = 5 * time.Second
			now := time.Now()
			l.now = func() time.Time { return now }
			l.completePass(now.Add(-time.Second))
			f := l.files[path]
			gen := f.gen
			if len(h.fake.events(f.id)) == 0 || len(h.fake.waitRows(f.id)) == 0 {
				t.Fatal("missing initial events or waits")
			}
			if mode == "rewind" {
				appendTo(t, path, []byte("{}\n"))
				h.pass(l)
				now = now.Add(l.cfg.batchDelay / 2)
				if !now.Before(l.batch.deadline) {
					t.Fatal("expected a pending batch")
				}
				write(t, path, data[:cutAtLine(data, 4)])
			} else {
				appendTo(t, path, []byte(`{"timestamp":"2026-10-25T10:51:00.000Z","type":"event_msg","payload":{"type":"user_message","message":"question","images":[]}}`+"\n"))
			}
			h.pass(l)
			if len(h.fake.events(f.id)) == 0 || len(h.fake.waitRows(f.id)) == 0 {
				t.Error("committed events or waits disappeared after reload")
			}
			if f.gen == gen || !l.st.dbThrough.Equal(now) {
				t.Errorf("generation %d -> %d, through %v, want %v", gen, f.gen, l.st.dbThrough, now)
			}
			h.same(l, path)
			h.sameWaits(l, path)
			h.sameGen(l, path)
			appendTo(t, path, []byte("{}\n"))
			h.pass(l)
			if l.batch.rawRows != 1 {
				t.Fatal("ordinary append after reload should start a new batch")
			}
		})
	}
}

func TestBatchReusePath(t *testing.T) {
	for _, mode := range []string{"next pass", "during drain", "empty first"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			write(t, path, waitClaude(waitBase.Add(time.Hour)))
			l := h.loader(nil)
			l.cfg.batchDelay, l.cfg.logEvery = 5*time.Second, logEvery
			now := time.Now()
			l.now = func() time.Time { return now }
			old := l.files[path]
			appendTo(t, path, []byte("{}\n"))
			h.pass(l)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
			replace := func() { write(t, path, waitClaude(waitBase)) }
			if mode == "during drain" {
				l.dirs.w = &passWatcher{events: []watchEvent{{dir: filepath.Dir(path), name: filepath.Base(path)}}, during: replace}
				h.pass(l)
			} else {
				h.pass(l)
				if l.files[path] != nil || old.ack.lines != 4 {
					t.Errorf("removed file still followed or pending: ack=%d", old.ack.lines)
				}
				now = now.Add(time.Second)
				if mode == "empty first" {
					write(t, path, nil)
					if err := l.pass(true); err != nil {
						t.Fatal(err)
					}
					now = now.Add(time.Second)
				}
				replace()
				if err := l.pass(true); err != nil {
					t.Fatal(err)
				}
			}
			current := l.files[path]
			if current == nil || current.id == old.id {
				t.Fatal("expected a new file id")
			}
			if !l.st.dbThrough.Equal(now) || len(l.batch.touched) != 0 {
				t.Errorf("replacement still pending: touched=%d through=%v", len(l.batch.touched), l.st.dbThrough)
			}
			// Readers compare versions in milliseconds. Check immediately,
			// after the original deadline and after usage_log reconciliation.
			for _, step := range []time.Duration{0, 5 * time.Second, logEvery} {
				if step != 0 {
					now = now.Add(step)
					h.pass(l)
				}
				prior, latest := h.fileRow(old.id), h.fileRow(current.id)
				for _, row := range [][]string{prior, latest} {
					if row[fileCol["path"]] != path || row[fileCol["dirty"]] != "0" {
						t.Fatalf("unexpected files row: %v", row)
					}
				}
				if ver(latest)/1e6 <= ver(prior)/1e6 {
					t.Errorf("ambiguous path: previous ver=%d current ver=%d", ver(prior), ver(latest))
				}
			}
			h.same(l, path)
			h.sameWaits(l, path)
		})
	}
}

func TestBatchRename(t *testing.T) {
	h := newHarness(t)
	l, path, _ := pendingRollout(t, h, nil)
	id := l.files[path].id
	moved := filepath.Join(filepath.Dir(path), "rollout-00.jsonl")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	if h.same(l, moved).id != id || h.fake.latestFiles()[0][fileCol["path"]] != moved {
		t.Fatal("rename did not move the original file")
	}
	h.sameWaits(l, moved)
}

func TestBatchMoveAfterRemoval(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	l.cfg.batchDelay = time.Hour
	parked := filepath.Join(h.home, "parked")
	if err := os.Rename(path, parked); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	moved := filepath.Join(filepath.Dir(path), "rollout-00.jsonl")
	if err := os.Rename(parked, moved); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	appendTo(t, moved, []byte("{}\n"))
	h.pass(l)
	write(t, path, waitRollout(waitBase.Add(time.Hour)))
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	if l.batch.rawRows != 11 {
		t.Fatal("a moved file still reserved its old path")
	}
}

func TestBatchReuseFailure(t *testing.T) {
	h := newHarness(t)
	stop := make(chan struct{})
	path := claudePath(h.home)
	write(t, path, waitClaude(waitBase))
	l := h.loader(stop)
	l.cfg.batchDelay, l.cfg.logEvery = time.Hour, time.Hour
	appendTo(t, path, []byte("{}\n"))
	h.pass(l)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	write(t, path, waitClaude(waitBase.Add(time.Hour)))
	h.fake.set(func(f *fakeCH) { f.fail["usage_log"] = 1 })
	close(stop) // stop retrying after the first failed request
	if err := l.visit(path); err != errStopped || l.files[path] != nil {
		t.Fatalf("replacement after failed reconcile: err=%v file=%v", err, l.files[path])
	}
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

func TestBatchStop(t *testing.T) {
	for _, mode := range []string{"between files", "between passes"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			stop := make(chan struct{})
			path := rolloutPath(h.home)
			write(t, path, nil)
			l := h.loader(stop)
			l.cfg.batchDelay, l.cfg.tick = time.Hour, time.Hour
			now := time.Now()
			l.now = func() time.Time { return now }
			appendTo(t, path, waitRollout(waitBase))
			h.pass(l)
			boundary := now
			now = now.Add(time.Second)
			close(stop)
			if mode == "between files" {
				if err := l.pass(false); err != errStopped {
					t.Fatalf("stop during pass: %v", err)
				}
				if !l.st.dbThrough.IsZero() {
					t.Fatal("published an incomplete pass")
				}
			} else {
				if err := l.followChanges(); err != nil {
					t.Fatal(err)
				}
				if !l.st.dbThrough.Equal(boundary) {
					t.Fatalf("on stop through %v, want %v", l.st.dbThrough, boundary)
				}
			}
			h.same(l, path)
			h.sameWaits(l, path)
		})
	}
}

func TestBatchThrough(t *testing.T) {
	t.Run("lines", func(t *testing.T) {
		h := newHarness(t)
		stop := make(chan struct{})
		l, path, now := pendingRollout(t, h, stop)
		old := now.Add(-6*time.Second + time.Nanosecond)
		if !l.st.dbThrough.Equal(old) || l.st.lag == 0 {
			t.Fatalf("buffered: through %v, lag %d", l.st.dbThrough, l.st.lag)
		}
		checkBatchAck(t, h, l, path, stop, now, 2)
	})
	t.Run("metadata", func(t *testing.T) {
		h := newHarness(t)
		stop := make(chan struct{})
		path := claudePath(h.home)
		write(t, path, waitClaude(waitBase))
		l := h.loader(stop)
		l.cfg.batchDelay = 5 * time.Second
		now := time.Now()
		l.now = func() time.Time { return now }
		appendTo(t, path, []byte("{"))
		h.pass(l)
		if len(l.batch.touched) != 1 || l.st.lag != 0 || !l.st.dbThrough.IsZero() {
			t.Fatalf("metadata pending: touched %d, lag %d, through %v", len(l.batch.touched), l.st.lag, l.st.dbThrough)
		}
		checkBatchAck(t, h, l, path, stop, &now, 1)
	})
}

func checkBatchAck(t *testing.T, h *harness, l *loader, path string, stop chan struct{}, now *time.Time, cleanInsert int) {
	t.Helper()
	old := l.st.dbThrough
	// No tick before the deadline. Pause the final files insert, after all
	// the data is on the server but before the commit is acknowledged.
	l.cfg.tick = time.Hour
	boundary := *now
	*now = l.batch.deadline.Add(time.Second)
	arrived, release := make(chan struct{}), make(chan struct{})
	files := 0
	h.fake.set(func(f *fakeCH) {
		f.onQuery = func(q string) bool {
			if m := insertRe.FindStringSubmatch(q); m != nil && m[1] == "files" {
				files++
				if files == cleanInsert {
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
