package main

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// The fake records INSERTs, not parts. Estimate one NewPart per partition
// of each small input block, using the partition keys in ddl.go.
func inputParts(s sent) int {
	keys := map[string]bool{}
	for _, r := range s.rows {
		var key string
		switch s.table {
		case "events":
			key = r[0][:7] // month
		case "wait_calls":
			key = r[0] + "/" + r[5][:7] // parser version and month
		}
		keys[key] = true
	}
	return len(keys)
}

func TestBatchStream(t *testing.T) {
	for _, active := range []int{1, 24} {
		t.Run(fmt.Sprintf("active-%d", active), func(t *testing.T) {
			before := runBatchStream(t, active, 0)
			after := runBatchStream(t, active, 5*time.Second)
			if after >= before {
				t.Fatalf("inserts: %d before, %d after", before, after)
			}
		})
	}
}

// Over 100 virtual seconds grow either one rotating file or all files by
// 1, 2, 3, 4 lines in turn. A deadline tied with a tick fires first.
func runBatchStream(t *testing.T, active int, delay time.Duration) int {
	t.Helper()
	h := newHarness(t)
	var paths [24]string
	for i := range paths {
		paths[i] = filepath.Join(filepath.Dir(rolloutPath(h.home)), fmt.Sprintf("rollout-%02d.jsonl", i))
		write(t, paths[i], nil)
	}
	l := h.loader(nil)
	now := time.Now()
	l.now = func() time.Time { return now }
	l.cfg.batchDelay, l.cfg.logEvery = delay, logEvery
	data := waitRollout(waitBase)
	for sec := range 100 {
		if !l.batch.deadline.IsZero() && !now.Before(l.batch.deadline) {
			if err := l.settlePass(l.batch.through); err != nil {
				t.Fatal(err)
			}
		}
		for j := range active {
			i := (sec/4 + j) % len(paths)
			n := sec%4 + 1
			start := n * (n - 1) / 2
			appendTo(t, paths[i], data[cutAtLine(data, start):cutAtLine(data, start+n)])
		}
		h.pass(l)
		now = now.Add(time.Second)
	}
	if err := l.settlePass(l.batch.through); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		h.same(l, path)
		h.sameWaits(l, path)
	}
	counts := map[string]int{}
	var inserts, parts, small int
	for _, s := range h.fake.sentTo("") {
		if s.table == "usage_log" {
			continue
		}
		counts[s.table]++
		inserts++
		parts += inputParts(s)
		if len(s.rows) <= 4 {
			small++
		}
	}
	t.Logf("delay=%v raw=%d events=%d waits=%d INSERT=%d (<=4 rows: %d) estimated NewPart=%d %v",
		delay, l.rawRows, l.evRows, len(h.fake.rows["wait_calls"]), inserts, small, parts, counts)
	return inserts
}
