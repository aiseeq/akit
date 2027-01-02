//go:build windows

package filelock

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The Windows locks are LockFileEx and not a stub: the second open file of the same path must be refused while the first
// one holds the lock, and must be taken at once after Unlock.
func TestExclusiveLockRefusesSecondHolderUntilUnlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, err := TryLock(path, Exclusive)
	if err != nil {
		t.Fatalf("TryLock first: %v", err)
	}
	second, err := TryLock(path, Exclusive)
	if !errors.Is(err, ErrBusy) {
		first.Close()
		t.Fatalf("second TryLock: want ErrBusy, got %v", err)
	}
	if second != nil {
		second.Close()
	}
	Unlock(first)
	third, err := TryLock(path, Exclusive)
	if err != nil {
		t.Fatalf("TryLock after Unlock: %v", err)
	}
	Unlock(third)
}

func TestSharedLockAllowsSecondSharedHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, err := TryLock(path, Shared)
	if err != nil {
		t.Fatalf("TryLock shared first: %v", err)
	}
	defer Unlock(first)
	second, err := TryLock(path, Shared)
	if err != nil {
		t.Fatalf("TryLock shared second: want it to pass, got %v", err)
	}
	Unlock(second)
}

// Lock waits for a held lock and takes it when the holder lets go: this is what the journal of a tool relies on.
func TestLockWaitsForHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	held, err := TryLock(path, Exclusive)
	if err != nil {
		t.Fatalf("TryLock: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	taken := make(chan *struct{}, 1)
	go func() {
		defer wg.Done()
		f, err := Lock(context.Background(), path, Exclusive)
		if err == nil {
			taken <- nil
			Unlock(f)
		}
	}()
	select {
	case <-taken:
		held.Close()
		t.Fatal("Lock took a lock that is held")
	case <-time.After(150 * time.Millisecond):
	}
	Unlock(held)
	select {
	case <-taken:
	case <-time.After(5 * time.Second):
		t.Fatal("Lock did not take the lock after Unlock")
	}
	wg.Wait()
}

// LockFile ends with the error of ctx when the lock is held for longer than ctx has left.
func TestLockFileEndsWithContextError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	held, err := TryLock(path, Exclusive)
	if err != nil {
		t.Fatalf("TryLock: %v", err)
	}
	defer Unlock(held)
	f, err := TryLockExisting(path, Exclusive)
	if err == nil || !errors.Is(err, ErrBusy) || f != nil {
		t.Fatalf("TryLockExisting: want ErrBusy and no file, got %v, %v", f, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	opened, err := openForTest(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer opened.Close()
	if err := LockFile(ctx, opened, Exclusive); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LockFile: want context.DeadlineExceeded, got %v", err)
	}
}
