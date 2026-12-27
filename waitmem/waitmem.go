// Package waitmem keeps a process small while it only waits: for a lock, a queue, a child, a time. The live heap of
// such a program is often under 1 MB, but the collector lets garbage grow to 4 MB before its first run, and the pages
// of what the program read before the wait stay with it for minutes.
//
// Only the process itself changes: GOGC of the environment stays, a child would inherit it. No limit of memory is set.
package waitmem

import (
	"os"
	"runtime/debug"
	"sync"
	"time"
)

const (
	delay            = 2 * time.Second // a shorter wait is not worth a collection
	waitingGCPercent = 25              // 10 gave no more in the measurements
)

var process = manager{setGC: debug.SetGCPercent, free: debug.FreeOSMemory}

type manager struct {
	mu     sync.Mutex
	waits  int
	active bool
	oldGC  int
	set    int // what the wait set
	setGC  func(int) int
	free   func()
}

// Start marks the beginning of a wait and returns the function that ends it, safe to call more than once. A wait longer
// than two seconds makes the collector run more often and gives the free memory back to the system once; the setting
// returns with the end of the last of the waits that overlap. A more frequent setting stays, and with the collector
// disabled nothing is done, not even one collection.
//
// A setting the program changes during a wait stays after it. One it changes only for a time must return within the
// wait too: debug.SetGCPercent answers with the setting of the wait, and put back later that one would stay for good.
//
//	defer waitmem.Start()()
func Start() func() {
	if os.Getenv("GOGC") == "off" {
		return func() {}
	}
	return process.start()
}

func (m *manager) start() func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waits++
	ended := false
	timer := time.AfterFunc(delay, func() {
		if m.collectMore(&ended) {
			m.free() // without the lock: with a large heap it takes a while, the end of the wait does not stand for it
		}
	})
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if ended {
			return
		}
		ended = true
		timer.Stop()
		m.waits--
		if m.waits == 0 && m.active {
			m.active = false
			if now := m.setGC(m.oldGC); now != m.set {
				m.setGC(now) // the program chose another setting during the wait
			}
		}
	}
}

// collectMore sets the collector for the wait, unless the wait has ended, another one has set it already, or the
// program disabled it.
func (m *manager) collectMore(ended *bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if *ended || m.active {
		return false
	}
	m.oldGC = m.setGC(waitingGCPercent)
	m.set = min(m.oldGC, waitingGCPercent)
	if m.set != waitingGCPercent {
		m.setGC(m.set) // disabled, or more frequent already
	}
	m.active = m.set >= 0
	return m.active
}
