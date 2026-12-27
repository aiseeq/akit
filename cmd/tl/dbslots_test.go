package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// TestMain gives every test an idle machine. With the real load average a busy machine leaves one SQL slot, the
// queries of a call wait for each other, and tests that measure time fail.
// It also takes the state of the user's own HOME away: a parallel test cannot set the environment, so what tl looks up
// by it (the half mode of the machine) comes from the empty home here, and the loader state from the home of the test.
func TestMain(m *testing.M) {
	// The live heap is small, and by default up to half of the CPU time goes to its collections.
	debug.SetGCPercent(400)
	debug.SetMemoryLimit(512 << 20) // past it the collector works as often as it has to
	dbWaitPause = time.Millisecond
	const shared = "TL_TEST_IDLE_PROC" // a test process started by a test may be killed: the directory is its parent's
	if dir := os.Getenv(shared); dir != "" {
		dbProcRoot = dir
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "tl-idle-proc-")
	if err == nil {
		err = dbtest.PinGo()
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "loadavg"), []byte("0.10 0.10 0.10 0/99 1"), 0o600)
	}
	if err == nil {
		err = errors.Join(os.Setenv(shared, dir), os.Setenv("HOME", dir), os.Unsetenv("XDG_STATE_HOME"))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "idle load average for tests:", err)
		os.Exit(1)
	}
	dbProcRoot = dir
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, "idle load average for tests:", err)
	}
	os.Exit(code)
}

func slotEnv(t *testing.T, n int) {
	t.Helper()
	dir := slotDir(t)
	t.Setenv("TL_DB_SLOTS", strconv.Itoa(n))
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	before := dbProcRoot
	dbProcRoot = dir
	t.Cleanup(func() { dbProcRoot = before })
}

// slotDir is a state and configuration directory of its own, with a load average below the limit.
func slotDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "akit", "db-slots"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{filepath.Join("akit", "pressure.yaml"): "runnable: 7\n", "loadavg": "1 2 3 2/99 1"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func setLoad(t *testing.T, s string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dbProcRoot, "loadavg"), []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// probeSlot takes slot 0 with a plain flock, as a tl of an earlier version does.
func probeSlot(t *testing.T, wantFree bool) *os.File {
	t.Helper()
	return flockSlot(t, 0, wantFree)
}

func holdSlot(t *testing.T, slot int) { t.Helper(); flockSlot(t, slot, true) }

func flockSlot(t *testing.T, slot int, wantFree bool) *os.File {
	t.Helper()
	path := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akit", "db-slots", strconv.Itoa(slot))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if wantFree && err != nil || !wantFree && !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("slot %d: want free=%v, flock error %v", slot, wantFree, err)
	}
	return f
}

func slotClient(t *testing.T) *chClient {
	t.Helper()
	c, err := newCHClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDBSlotWorker(t *testing.T) {
	if os.Getenv("TL_SLOT_WORKER") != "1" {
		return
	}
	dbProcRoot = os.Getenv("XDG_STATE_HOME")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	rows, err := slotClient(t).SelectTSV(ctx, chQuery{Name: "worktime", SQL: "SELECT 1"})
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %v err %v", rows, err)
	}
}

func slotWorker(t *testing.T, url string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDBSlotWorker$")
	cmd.Env = append(os.Environ(), "TL_SLOT_WORKER=1", "TL_CLICKHOUSE_URL="+url)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_, _ = proc.StopChild(cmd.Process.Pid, 0, nil)
			cmd.Wait()
		}
	})
	return cmd
}

func TestDBSlotProcesses(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 2} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			t.Parallel()
			dir := slotDir(t)
			env := []string{"TL_DB_SLOTS=" + strconv.Itoa(n), "XDG_STATE_HOME=" + dir, "XDG_CONFIG_HOME=" + dir}
			var active, peak, requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				now := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); now > old; old = peak.Load() {
					if peak.CompareAndSwap(old, now) {
						break
					}
				}
				// Returning the headers must not release the slot.
				w.(http.Flusher).Flush()
				time.Sleep(300 * time.Millisecond)
				fmt.Fprintln(w, 1)
			}))
			defer srv.Close()
			var workers []*exec.Cmd
			for range 4 {
				workers = append(workers, slotWorker(t, srv.URL, env...))
			}
			for _, cmd := range workers {
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
			}
			t.Logf("requests=%d peak=%d", requests.Load(), peak.Load())
			if requests.Load() != 4 || int(peak.Load()) != n {
				t.Errorf("expected four requests and peak %d", n)
			}
		})
	}
}

func TestDBSlotKill(t *testing.T) {
	slotEnv(t, 1)
	started := make(chan struct{})
	gone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(gone)
	}))
	t.Cleanup(srv.Close)
	cmd := slotWorker(t, srv.URL)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no request")
	}
	probeSlot(t, false)
	if _, err := proc.StopChild(cmd.Process.Pid, 0, nil); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	probeSlot(t, true)
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP request still active")
	}
}

func TestDBSlotLoad(t *testing.T) {
	for _, load := range []string{"7 1 1 1/99 1", "1 1 1 7/99 1", "broken"} {
		t.Run(load, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				slotEnv(t, loadedSlots+1)
				setLoad(t, load)
				serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, 1) }))
				c := slotClient(t)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				for i := range loadedSlots {
					if _, err := c.Select(ctx, "first", "SELECT 1", nil); err != nil {
						t.Fatal(err)
					}
					holdSlot(t, i)
				}
				if _, err := c.Select(ctx, "one more", "SELECT 1", nil); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("a slot past loadedSlots admitted: %v", err)
				}
				setLoad(t, "6.99 8 9 6/99 1")
				next, stop := context.WithTimeout(t.Context(), time.Second)
				defer stop()
				if _, err := c.Select(next, "third", "SELECT 1", nil); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// A call that takes slot 0 again and again must not keep the others waiting on a loaded machine.
func TestDBSlotLoadLeavesASecondSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, defaultDBSlots)
		setLoad(t, "99 99 99 99/99 1")
		holdSlot(t, 0)
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, 1) }))
		c := slotClient(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := c.Select(ctx, "second", "SELECT 1", nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDBSlotQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, 1)
		held := probeSlot(t, true)
		var calls atomic.Int32
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
		c := slotClient(t)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if _, err := c.Select(ctx, "cancel", "SELECT 1", nil); !errors.Is(err, context.Canceled) || calls.Load() != 0 {
			t.Fatalf("cancel: calls=%d err=%v", calls.Load(), err)
		}
		start := time.Now()
		time.AfterFunc(65*time.Second, func() { held.Close() })
		outer, stop := context.WithTimeout(t.Context(), 80*time.Second)
		defer stop()
		_, err := runDB(outer, c, options{all: true, worktime: true, grep: "example"}, env{now: start}, nil, io.Discard, io.Discard)
		if err != nil || time.Since(start) < 65*time.Second || calls.Load() != 1 {
			t.Fatalf("queued for %s, calls=%d err=%v", time.Since(start), calls.Load(), err)
		}
	})
}

func TestDBSlotRelease(t *testing.T) {
	slotEnv(t, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("max_threads") != strconv.Itoa(runtime.NumCPU()) || q.Get("cancel_http_readonly_queries_on_client_close") != "1" {
			t.Errorf("settings %v", q)
		}
		if q.Get("log_comment") == "tl:error" {
			http.Error(w, "failed", 500)
			return
		}
		fmt.Fprintln(w, 1)
	}))
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	c := slotClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := c.SelectTSV(ctx, chQuery{Name: "error", SQL: "SELECT 1", Settings: rawSettings}); err == nil {
		t.Fatal("missing server error")
	}
	probeSlot(t, true).Close()
	func() {
		defer func() {
			if recover() != "row" {
				t.Error("missing row panic")
			}
		}()
		_ = c.EachTSV(ctx, chQuery{Name: "rows", SQL: "SELECT 1"}, func([]string) error { probeSlot(t, false); panic("row") })
	}()
	probeSlot(t, true).Close()
	srv.Close()
	if _, err := c.Select(ctx, "closed", "SELECT 1", nil); err == nil {
		t.Fatal("missing transport error")
	}
	probeSlot(t, true)
}

func TestDBSlotShortRaw(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, 1)
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("log_comment") == "tl:raw_count" {
				fmt.Fprintln(w, 0)
			}
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		reader, err := slotClient(t).OpenLoaded(ctx, transcriptdb.File{ID: 1, Lines: 1})
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		probeSlot(t, false)
		if _, err := io.ReadAll(reader); !errors.Is(err, transcriptdb.ErrRawGap) {
			t.Fatalf("nested raw_count or incorrect gap: %v", err)
		}
	})
}

// Worktime uses EachTSV directly. All parts share the same pool and file
// snapshot, even if a part fails after earlier rows have arrived.
func TestDBSlotWorktime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, 1)
		var calls atomic.Int32
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("log_comment") != "tl:worktime" || q.Get("param_ev_lines") != "[12]" || q.Get("max_threads") != strconv.Itoa(runtime.NumCPU()) {
				t.Errorf("unexpected part %v", q)
			}
			calls.Add(1)
			if q.Get("param_files") == "[2]" {
				http.Error(w, "second part failed", 500)
				return
			}
			fmt.Fprintln(w, "1\t1000")
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		d := dbPath{c: slotClient(t), ctx: ctx, filesByID: map[uint64]*dbFile{1: {id: 1, evLines: 12}, 2: {id: 2, evLines: 12}}}
		got, err := d.worktimeRows([]uint64{1, 2}, map[uint64]source{1: {Path: "a"}, 2: {Path: "b"}}, false)
		var serverErr *chServerError
		if !errors.As(err, &serverErr) || got != nil || calls.Load() != 2 {
			t.Fatalf("partial result, retry or nested query: rows=%v calls=%d err=%v", got, calls.Load(), err)
		}
		probeSlot(t, true)
	})
}

func TestDBSlotTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, 1)
		held := probeSlot(t, true)
		sent := make(chan time.Time, 1)
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			sent <- time.Now()
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		start := time.Now()
		time.AfterFunc(65*time.Second, func() { held.Close() })
		ctx, cancel := context.WithTimeout(t.Context(), 140*time.Second)
		defer cancel()
		d := dbPath{c: slotClient(t), ctx: withDBTimeout(ctx, dbQueryTimeout)}
		_, err := d.query(chQuery{Name: "events", SQL: "SELECT 1"})
		if len(sent) != 1 || !errors.Is(err, context.DeadlineExceeded) || time.Since(<-sent) != dbQueryTimeout || time.Since(start) < 65*time.Second+dbQueryTimeout {
			t.Fatalf("query clock or nested admission: elapsed=%s err=%v", time.Since(start), err)
		}
		probeSlot(t, true)
	})
}

func TestDBSlotInvalidCount(t *testing.T) {
	slotEnv(t, 1)
	for _, value := range []string{"0", "-1", "invalid", ""} {
		t.Setenv("TL_DB_SLOTS", value)
		if _, err := newCHClient("http://example.invalid", "tr"); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
}

// The stdout consumer can itself be waiting for a query in the same pool.
func TestDBSlotBlockedRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, 1)
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			fmt.Fprintln(w, 1)
			if r.URL.Query().Get("log_comment") == "tl:first" {
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
		}))
		c := slotClient(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		out := make(chan string, 1)
		out <- "full"
		done := make(chan error, 1)
		go func() {
			done <- c.EachTSV(withDBTimeout(ctx, dbQueryTimeout), chQuery{Name: "first", SQL: "SELECT 1"}, func(row []string) error {
				out <- row[0]
				return nil
			})
		}()
		synctest.Wait()
		probeSlot(t, false)
		cancel()
		next, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		start := time.Now()
		_, err := c.Select(next, "second", "SELECT 1", nil)
		t.Logf("second SQL after cancellation: %s, %v", time.Since(start), err)
		if err != nil {
			t.Errorf("blocked row held slot: %v", err)
		}
		<-out
		if err := <-done; err == nil || len(out) != 1 {
			t.Fatalf("expected blocked callback and canceled query, output=%d err=%v", len(out), err)
		}
		probeSlot(t, true)
	})
}

func TestDBSlotBodyStall(t *testing.T) {
	for _, name := range []string{"raw", "blob", "rows", "error"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				slotEnv(t, 1)
				serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					io.Copy(io.Discard, r.Body)
					if r.URL.Query().Get("log_comment") == "tl:second" {
						fmt.Fprintln(w, 1)
						return
					}
					if name == "error" {
						w.WriteHeader(http.StatusInternalServerError)
					}
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				}))
				c := slotClient(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					if name == "rows" || name == "error" {
						_, err := c.Select(ctx, name, "SELECT 1", nil)
						done <- err
						return
					}
					f := restoreFile{path: name, open: func() (io.ReadCloser, error) {
						if name == "raw" {
							return c.OpenRaw(ctx, transcriptdb.File{ID: 1, Lines: 1})
						}
						return c.OpenBlob(ctx, transcriptdb.Blob{Path: name})
					}}
					_, _, err := copyFile(f, io.Discard)
					done <- err
				}()
				synctest.Wait()
				probeSlot(t, false)
				start := time.Now()
				next, stop := context.WithTimeout(t.Context(), dbQueryTimeout+time.Second)
				defer stop()
				_, err := c.Select(next, "second", "SELECT 1", nil)
				t.Logf("second SQL after headers: %s, %v", time.Since(start), err)
				if err != nil || time.Since(start) < dbQueryTimeout {
					t.Errorf("expected slot after idle timeout: %v", err)
				}
				cancel()
				if err := <-done; err == nil {
					t.Error("stalled response succeeded")
				}
				probeSlot(t, true)
			})
		})
	}
}

func TestDBSlotSlowBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, 1)
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.(http.Flusher).Flush()
			for _, b := range []byte("ok\n") {
				time.Sleep(dbQueryTimeout / 2)
				w.Write([]byte{b})
				w.(http.Flusher).Flush()
			}
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 2*dbQueryTimeout)
		defer cancel()
		rows, err := slotClient(t).Select(ctx, "slow", "SELECT 'ok'", nil)
		if err != nil || len(rows) != 1 || rows[0][0] != "ok" {
			t.Errorf("slow but active stream: %v, %v", rows, err)
		}
	})
}

func TestDBSlotsAdmitGivesLongReadsMoreThreads(t *testing.T) {
	cpus := runtime.NumCPU()
	for count, want := range map[int]int{1: cpus, 2 * cpus: min(longReadThreads, cpus)} {
		s := &dbSlots{dir: t.TempDir(), count: count}
		params := url.Values{}
		_, release, err := s.admit(withLongRead(t.Context()), params)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if got := params.Get("max_threads"); got != strconv.Itoa(want) {
			t.Errorf("%d slots: max_threads = %s, want %d", count, got, want)
		}
	}
}

func TestDBSlotsAdmitKeepsFewerThreads(t *testing.T) {
	limit := strconv.Itoa(runtime.NumCPU())
	for asked, want := range map[string]string{"": limit, "1": "1", "0": limit, "x": limit, "100000": limit} {
		s := &dbSlots{dir: t.TempDir(), count: 1}
		params := url.Values{}
		if asked != "" {
			params.Set("max_threads", asked)
		}
		_, release, err := s.admit(t.Context(), params)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if got := params.Get("max_threads"); got != want {
			t.Errorf("asked %q: max_threads = %s, want %s", asked, got, want)
		}
	}
}
