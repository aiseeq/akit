package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/aiseeq/akit/v2/filelock"
	"github.com/aiseeq/akit/v2/pause"
	"github.com/aiseeq/akit/v2/pressure"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

const defaultDBSlots = 4

// loadedSlots are the slots of a loaded machine. With one, a call that sends hundreds of short queries in a row takes it
// again before the others look, and a search waits for the end of that call.
const loadedSlots = 2

var dbProcRoot = "/proc"

// One pool per user on this machine. All participating processes must use
// the same state directory and slot count. Change the count between runs.
// Never unlink or replace a slot: a query that holds the old file does not keep the new one busy.
type dbSlots struct {
	dir    string
	count  int
	limits pressure.Limits
	warned sync.Once
}

func newDBSlots() (*dbSlots, error) {
	n := defaultDBSlots
	if value, ok := os.LookupEnv("TL_DB_SLOTS"); ok {
		var err error
		n, err = strconv.Atoi(value)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("TL_DB_SLOTS: want a positive integer, got %q", value)
		}
	}
	dir, err := pressure.StatePath("db-slots")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("SQL slots: %w", err)
	}
	limits, err := pressure.UserLimits()
	if err != nil {
		return nil, err
	}
	return &dbSlots{dir: dir, count: n, limits: limits}, nil
}

// Only loadedSlots are available without a successful, below-limit CPU sample.
func (s *dbSlots) spareCPU() (bool, error) {
	la, err := pressure.ReadLoadAvg(dbProcRoot)
	if err != nil {
		return false, err
	}
	half, err := pressure.HalfPath()
	if err != nil {
		return false, err
	}
	until, err := pressure.ReadQuiet(half)
	if err != nil {
		return false, err
	}
	load := pressure.Load{Threads: runtime.NumCPU()}
	if until.After(time.Now()) {
		load.HalfUntil = until
	}
	limit := s.limits.RunnableLimit(load)
	return la.Avg1 >= 0 && la.Avg1 < limit && la.Running >= 0 && float64(la.Running) < limit, nil
}

func (s *dbSlots) acquire(ctx context.Context) (*os.File, error) {
	start := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var sampleErr error
		busy := 0
		for i := range s.count {
			if i == loadedSlots {
				var spare bool
				spare, sampleErr = s.spareCPU()
				if sampleErr != nil || !spare {
					break
				}
			}
			f, err := filelock.TryLock(filepath.Join(s.dir, strconv.Itoa(i)), filelock.Exclusive)
			if err == nil {
				return f, nil
			}
			if !errors.Is(err, filelock.ErrBusy) {
				return nil, fmt.Errorf("SQL slot: %w", err)
			}
			busy++
		}
		if time.Since(start) >= 30*time.Second {
			s.warned.Do(func() {
				reason := ""
				if sampleErr != nil {
					reason = fmt.Sprintf(", ошибка замера CPU: %v", sampleErr)
				} else if busy < s.count {
					reason = ", нагрузка достигла порога CPU"
				}
				fmt.Fprintf(os.Stderr, "tl: ждёт места SQL: %d заняты из %d, ожидание %s%s\n", busy, s.count, time.Since(start).Round(time.Second), reason)
			})
		}
		if err := pause.For(ctx, 180*time.Millisecond+rand.N(40*time.Millisecond)); err != nil {
			return nil, err
		}
	}
}

type dbTimeoutKey struct{}

// Carry the duration through helpers without starting a clock in the queue.
// The caller's cancellation and deadline still apply throughout.
func withDBTimeout(ctx context.Context, d time.Duration) context.Context {
	if outer, ok := ctx.Value(dbTimeoutKey{}).(time.Duration); ok {
		d = min(d, outer)
	}
	return context.WithValue(ctx, dbTimeoutKey{}, d)
}

type longReadKey struct{}

// longReadThreads is what a query of a long read gets where a slot has fewer: a week of --raw is one already, it takes
// a third less time for about the same CPU, and months take a fifth more CPU.
const longReadThreads = 8

func withLongRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, longReadKey{}, true)
}

func (s *dbSlots) admit(ctx context.Context, params url.Values) (context.Context, func(), error) {
	f, err := s.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	limit := max(1, runtime.NumCPU()/s.count)
	if ctx.Value(longReadKey{}) != nil {
		limit = max(limit, min(longReadThreads, runtime.NumCPU()))
	}
	if n, err := strconv.Atoi(params.Get("max_threads")); err != nil || n < 1 || n > limit {
		params.Set("max_threads", strconv.Itoa(limit)) // a query may ask for fewer threads, not for more
	}
	params.Set("cancel_http_readonly_queries_on_client_close", "1")
	var cancel context.CancelFunc
	if d, ok := ctx.Value(dbTimeoutKey{}).(time.Duration); ok {
		ctx, cancel = context.WithTimeout(ctx, d)
	} else {
		// Streaming requests (including restore raw and blob) have no total time limit.
		ctx, cancel = transcriptdb.WithReadTimeout(ctx, dbWaitStall, errWaitStalled)
	}
	return ctx, func() {
		cancel()
		filelock.Unlock(f)
	}, nil
}
