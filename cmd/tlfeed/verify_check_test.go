package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// checkHarnessResult runs the check; slept, when given, stands for a second between two looks at what is wrong.
func checkHarnessResult(t *testing.T, h *harness, slept ...func()) (bool, string) {
	t.Helper()
	var out bytes.Buffer
	c := &checker{srv: h.srv, db: "tq", home: h.home, out: &out, sleep: func(time.Duration) {
		for _, f := range slept {
			f()
		}
	}}
	ok, err := c.check()
	if err != nil {
		t.Fatal(err)
	}
	return ok, out.String()
}

func TestCheckRecheckAppendCaughtUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	first := sample(t, "claude.jsonl")
	write(t, path, first)
	l := h.loader(nil)
	second := sample(t, "claude.jsonl")
	h.fake.mu.Lock()
	h.fake.onQuery = func(q string) bool {
		if !strings.Contains(q, ".events WHERE ") || !strings.Contains(q, "GROUP BY file_id") {
			return false
		}
		h.fake.mu.Lock()
		h.fake.onQuery = nil
		h.fake.mu.Unlock()
		appendTo(t, path, second)
		if err := l.pass(false); err != nil {
			t.Errorf("load appended transcript: %v", err)
		}
		return true
	}
	h.fake.mu.Unlock()
	if ok, out := checkHarnessResult(t, h); !ok || !strings.HasSuffix(out, "check: 1 transcripts: ok=1 problems=0\n") {
		t.Fatalf("check after caught-up append: ok=%t\n%s", ok, out)
	}
}

func TestCheckAppendNotCaughtUpKeepsOriginalProblem(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	first := sample(t, "claude.jsonl")
	write(t, path, first)
	h.loader(nil)
	appendTo(t, path, sample(t, "claude.jsonl"))
	if ok, out := checkHarnessResult(t, h); ok || !strings.Contains(out, "ingested\t"+path+"\tfiles ") || !strings.Contains(out, "complete lines end at ") {
		t.Fatalf("check of lagging append: ok=%t\n%s", ok, out)
	}
}

func TestCheckDeletedAfterSnapshotIsGone(t *testing.T) {
	t.Parallel()
	for _, withRow := range []bool{false, true} {
		t.Run(fmt.Sprintf("files-row-%t", withRow), func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			write(t, path, sample(t, "claude.jsonl"))
			if withRow {
				h.loader(nil)
			}
			h.fake.mu.Lock()
			h.fake.onQuery = func(q string) bool {
				if !strings.Contains(q, ".events WHERE ") || !strings.Contains(q, "GROUP BY file_id") {
					return false
				}
				h.fake.mu.Lock()
				h.fake.onQuery = nil
				h.fake.mu.Unlock()
				if err := os.Remove(path); err != nil {
					t.Errorf("remove transcript: %v", err)
				}
				return true
			}
			h.fake.mu.Unlock()
			if ok, out := checkHarnessResult(t, h); !ok || out != "check: 1 transcripts: ok=0 problems=0 gone=1\n" {
				t.Fatalf("check after delete: ok=%t\n%s", ok, out)
			}
		})
	}
}

func TestCheckDeletedDuringRecheckIsGone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	data := sample(t, "claude.jsonl")
	write(t, path, data)
	h.loader(nil)
	appendTo(t, path, sample(t, "claude.jsonl")) // creates the first-pass ingested problem
	h.fake.mu.Lock()
	h.fake.onQuery = func(q string) bool {
		if !strings.Contains(q, " FINAL WHERE path IN ('") {
			return false
		}
		h.fake.mu.Lock()
		h.fake.onQuery = nil
		h.fake.mu.Unlock()
		if err := os.Remove(path); err != nil {
			t.Errorf("remove transcript during recheck: %v", err)
		}
		return true
	}
	h.fake.mu.Unlock()
	if ok, out := checkHarnessResult(t, h); !ok || !strings.Contains(out, "gone=1") || strings.Contains(out, "ingested\t") {
		t.Fatalf("check after recheck delete: ok=%t\n%s", ok, out)
	}
}

// What is wrong stays wrong however often it is looked at.
func TestCheckKeepsProblem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, kind string }{{"raw row lost", "raw"}, {"raw row too many", "raw"}, {"raw row of another line", "raw"}, {"no raw rows", "raw"}, {"event lost", "events"},
		{"event too many", "events"}, {"file cut", "ingested"}, {"no files row", "missing"}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			data := sample(t, "claude.jsonl")
			write(t, path, data)
			id := idString(h.same(h.loader(nil), path).id)
			h.fake.mu.Lock()
			own := func(table string, col int) int {
				return slices.IndexFunc(h.fake.rows[table], func(r []string) bool { return r[col] == id })
			}
			switch tc.name {
			case "raw row lost":
				i := own("raw", 0)
				h.fake.rows["raw"] = slices.Delete(h.fake.rows["raw"], i, i+1)
			case "raw row too many":
				row := slices.Clone(h.fake.rows["raw"][own("raw", 0)])
				row[1] = "1000"
				h.fake.rows["raw"] = append(h.fake.rows["raw"], row)
			case "raw row of another line":
				h.fake.rows["raw"][own("raw", 0)][1] = "1000"
			case "no raw rows":
				h.fake.rows["raw"] = nil
			case "event lost":
				i := own("events", 1)
				h.fake.rows["events"] = slices.Delete(h.fake.rows["events"], i, i+1)
			case "event too many":
				row := slices.Clone(h.fake.rows["events"][own("events", 1)])
				row[2] = "1000"
				h.fake.rows["events"] = append(h.fake.rows["events"], row)
			case "file cut":
				if err := os.WriteFile(path, data[:len(data)/2], 0o600); err != nil {
					t.Fatal(err)
				}
			case "no files row":
				h.fake.rows["files"] = nil
			}
			h.fake.mu.Unlock()
			seconds := 0
			ok, out := checkHarnessResult(t, h, func() { seconds++ })
			if ok || !strings.HasPrefix(out, tc.kind+"\t"+path) || !strings.HasSuffix(out, "\ncheck: 1 transcripts: ok=0 problems=1\n") {
				t.Errorf("ok=%t\n%s", ok, out)
			}
			if seconds != recheckRounds-1 {
				t.Errorf("%d seconds between looks, want %d", seconds, recheckRounds-1)
			}
		})
	}
}

// A loader that catches up some seconds later.
func TestCheckWaitsForLoader(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, sample(t, "claude.jsonl"))
	l := h.loader(nil)
	appendTo(t, path, sample(t, "claude.jsonl"))
	seconds := 0
	ok, out := checkHarnessResult(t, h, func() {
		if seconds++; seconds == 3 {
			h.pass(l)
		}
	})
	if !ok || out != "check: 1 transcripts: ok=1 problems=0\n" || seconds != 3 {
		t.Errorf("ok=%t after %d seconds\n%s", ok, seconds, out)
	}
}

func TestCheckDoesNotAcceptDirtyOrPartlyProcessedRows(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"dirty", "ev_lines"} {
		t.Run(field, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			write(t, path, sample(t, "claude.jsonl"))
			l := h.loader(nil)
			f := h.same(l, path)
			h.fake.mu.Lock()
			for _, row := range h.fake.rows["files"] {
				if row[fileCol["file_id"]] != idString(f.id) {
					continue
				}
				if field == "dirty" {
					row[fileCol[field]] = "1"
				} else {
					row[fileCol[field]] = strconv.Itoa(atoi(row[fileCol["lines"]]) - 1)
				}
			}
			h.fake.mu.Unlock()
			ok, out := checkHarnessResult(t, h)
			if ok || !strings.Contains(out, "state\t"+path+"\tdirty ") {
				t.Fatalf("check %s row: ok=%t\n%s", field, ok, out)
			}
		})
	}
}

// Of many wrong transcripts the first recheckFiles are looked at again, and one that goes meanwhile hides no other.
func TestCheckRechecksFirstOfManyProblems(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dir := filepath.Dir(claudePath(h.home))
	path := func(i int) string { return filepath.Join(dir, fmt.Sprintf("problem-%03d.jsonl", i)) }
	for i := range recheckFiles + 2 {
		write(t, path(i), sample(t, "claude.jsonl"))
	}
	h.fake.onQuery = func(q string) bool {
		if !strings.Contains(q, " FINAL WHERE path IN ('") {
			return false
		}
		for i, want := range map[int]bool{0: true, recheckFiles - 1: true, recheckFiles: false} {
			if strings.Contains(q, path(i)) != want {
				t.Errorf("file %d looked at again: %t, want %t", i, !want, want)
			}
		}
		for _, i := range []int{recheckFiles - 1, recheckFiles + 1} {
			if err := os.Remove(path(i)); err != nil {
				t.Error(err)
			}
		}
		return true
	}
	ok, out := checkHarnessResult(t, h)
	if ok || !strings.HasSuffix(out, "\ncheck: 202 transcripts: ok=0 problems=201 gone=1 not-rechecked=2\n") {
		t.Errorf("ok=%t\n%s", ok, out)
	}
}

func idString(id uint64) string { return strconv.FormatUint(id, 10) }
