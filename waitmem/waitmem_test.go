package waitmem

import (
	"runtime"
	"runtime/debug"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func testManager() (*manager, *int, *int) {
	percent, frees := 100, 0
	return &manager{setGC: func(n int) int { old := percent; percent = n; return old }, free: func() { frees++ }}, &percent, &frees
}

func TestShortAndLongWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, percent, frees := testManager()
		end := m.start()
		time.Sleep(delay - time.Nanosecond)
		end()
		time.Sleep(delay)
		synctest.Wait()
		if *percent != 100 || *frees != 0 {
			t.Fatalf("short wait: GC=%d, releases=%d", *percent, *frees)
		}
		end = m.start()
		time.Sleep(delay)
		synctest.Wait()
		if *percent != waitingGCPercent || *frees != 1 {
			t.Fatalf("long wait: GC=%d, releases=%d", *percent, *frees)
		}
		end()
		end()
		if *percent != 100 || *frees != 1 {
			t.Fatalf("finished wait: GC=%d, releases=%d", *percent, *frees)
		}
	})
}

func TestNestedAndConcurrentWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, percent, frees := testManager()
		outer := m.start()
		time.Sleep(delay)
		synctest.Wait()
		inner := m.start()
		const n = 10
		ends := make([]func(), n)
		var group sync.WaitGroup
		for i := range ends {
			group.Go(func() { ends[i] = m.start() })
		}
		group.Wait()
		time.Sleep(delay)
		synctest.Wait()
		if *percent != waitingGCPercent || *frees != 1 {
			t.Fatalf("overlapping long waits: GC=%d, releases=%d", *percent, *frees)
		}
		outer()
		inner()
		if *percent != waitingGCPercent {
			t.Fatalf("restored before concurrent waits ended: %d", *percent)
		}
		for _, end := range ends[:n-1] {
			group.Go(end)
		}
		group.Wait()
		if *percent != waitingGCPercent || *frees != 1 {
			t.Fatalf("remaining waiter: GC=%d, releases=%d", *percent, *frees)
		}
		ends[n-1]()
		ends[n-1]()
		if *percent != 100 || *frees != 1 {
			t.Fatalf("last waiter: GC=%d, releases=%d", *percent, *frees)
		}
	})
}

func TestPreserveLowerAndDisabledGC(t *testing.T) {
	for _, initial := range []int{10, -1} {
		synctest.Test(t, func(t *testing.T) {
			m, percent, frees := testManager()
			*percent = initial
			end := m.start()
			time.Sleep(delay)
			synctest.Wait()
			if *percent != initial || (*frees != 1 && initial >= 0) || (*frees != 0 && initial < 0) {
				t.Fatalf("initial %d: GC=%d, releases=%d", initial, *percent, *frees)
			}
			end()
			if *percent != initial {
				t.Fatalf("initial %d: restored GC=%d", initial, *percent)
			}
		})
	}
}

func TestEndCountsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, percent, frees := testManager()
		first, second := m.start(), m.start()
		time.Sleep(delay)
		synctest.Wait()
		first()
		first()
		if *percent != waitingGCPercent {
			t.Fatalf("one wait ended twice stands for two: GC=%d", *percent)
		}
		second()
		end := m.start()
		time.Sleep(delay)
		synctest.Wait()
		if *percent != waitingGCPercent || *frees != 2 {
			t.Fatalf("the next long wait: GC=%d, releases=%d", *percent, *frees)
		}
		end()
	})
}

func TestSettingOfTheProgramStays(t *testing.T) {
	for _, chosen := range []int{50, 10, -1} {
		synctest.Test(t, func(t *testing.T) {
			m, percent, _ := testManager()
			end := m.start()
			time.Sleep(delay)
			synctest.Wait()
			*percent = chosen
			end()
			if *percent != chosen {
				t.Fatalf("chosen %d during the wait, after it %d", chosen, *percent)
			}
		})
	}
}

// The process itself: two seconds, the collector of the runtime, one forced collection.
func TestStart(t *testing.T) {
	t.Setenv("GOGC", "")
	setting := func() int {
		n := debug.SetGCPercent(100)
		debug.SetGCPercent(n)
		return n
	}
	forced := func() uint32 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.NumForcedGC
	}
	defer debug.SetGCPercent(debug.SetGCPercent(100))
	synctest.Test(t, func(t *testing.T) {
		before := forced()
		end := Start()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if n, f := setting(), forced()-before; n != 25 || f != 1 {
			t.Errorf("in the wait: GC=%d, forced collections %d", n, f)
		}
		end()
		if n := setting(); n != 100 {
			t.Errorf("after the wait: GC=%d", n)
		}
	})
}

func TestEnvironmentDisablesWaitGC(t *testing.T) {
	t.Setenv("GOGC", "off")
	synctest.Test(t, func(t *testing.T) {
		end := Start()
		time.Sleep(delay)
		synctest.Wait()
		if process.waits != 0 || process.active {
			t.Error("GOGC=off started wait collection")
		}
		end()
	})
}
