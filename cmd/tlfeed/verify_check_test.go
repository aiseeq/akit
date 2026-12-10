package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func checkHarnessResult(t *testing.T, h *harness) (bool, string) {
	t.Helper()
	var out bytes.Buffer
	c := &checker{srv: h.srv, db: "tq", home: h.home, out: &out, sleep: func(time.Duration) {}}
	ok, err := c.check()
	if err != nil {
		t.Fatal(err)
	}
	return ok, out.String()
}

func TestCheckRecheckAppendCaughtUp(t *testing.T) {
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

// The loader writes new lines between the look at the files row and at the raw rows.
func TestCheckRecheckWhileLoading(t *testing.T) {
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, sample(t, "claude.jsonl"))
	l := h.loader(nil)
	appended := false
	h.fake.mu.Lock()
	h.fake.onQuery = func(q string) bool {
		if strings.Contains(q, ".events WHERE ") && strings.Contains(q, "GROUP BY file_id") {
			appendTo(t, path, sample(t, "claude.jsonl"))
			appended = true
			return false
		}
		if appended && strings.Contains(q, " WHERE path = '") {
			appended = false
			if err := l.pass(false); err != nil {
				t.Errorf("load appended transcript: %v", err)
			}
			return false
		}
		if !strings.HasPrefix(q, "SELECT count(), max(line) FROM ") {
			return false
		}
		appendTo(t, path, sample(t, "claude.jsonl"))
		if err := l.pass(false); err != nil {
			t.Errorf("load appended transcript: %v", err)
		}
		return true
	}
	h.fake.mu.Unlock()
	if ok, out := checkHarnessResult(t, h); !ok || out != "check: 1 transcripts: ok=1 problems=0\n" {
		t.Fatalf("check while loading: ok=%t\n%s", ok, out)
	}
}

func TestCheckAppendNotCaughtUpKeepsOriginalProblem(t *testing.T) {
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
	h := newHarness(t)
	path := claudePath(h.home)
	data := sample(t, "claude.jsonl")
	write(t, path, data)
	h.loader(nil)
	appendTo(t, path, sample(t, "claude.jsonl")) // creates the first-pass ingested problem
	h.fake.mu.Lock()
	h.fake.onQuery = func(q string) bool {
		if !strings.Contains(q, " WHERE path = '") {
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

func TestCheckRecheckFindsRawEventsAndTruncation(t *testing.T) {
	for _, mode := range []string{"raw", "events", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			data := sample(t, "claude.jsonl")
			write(t, path, data)
			l := h.loader(nil)
			f := h.same(l, path)
			switch mode {
			case "raw":
				h.fake.mu.Lock()
				for i, row := range h.fake.rows["raw"] {
					if row[0] == idString(f.id) {
						h.fake.rows["raw"] = append(h.fake.rows["raw"][:i], h.fake.rows["raw"][i+1:]...)
						break
					}
				}
				h.fake.mu.Unlock()
			case "events":
				h.fake.mu.Lock()
				for i, row := range h.fake.rows["events"] {
					if row[1] == idString(f.id) {
						h.fake.rows["events"] = append(h.fake.rows["events"][:i], h.fake.rows["events"][i+1:]...)
						break
					}
				}
				h.fake.mu.Unlock()
			case "truncated":
				if err := os.WriteFile(path, data[:len(data)/2], 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ok, out := checkHarnessResult(t, h)
			want := mode + "\t" + path + "\t"
			if mode == "truncated" {
				want = "ingested\t" + path + "\t"
			}
			if ok || !strings.Contains(out, want) || !strings.Contains(out, "check: 1 transcripts: ok=0 problems=1\n") {
				t.Fatalf("check %s mismatch: ok=%t\n%s", mode, ok, out)
			}
			if mode == "truncated" {
				h.fake.mu.Lock()
				queries := 0
				for _, q := range h.fake.statements {
					if strings.Contains(q, " WHERE path = ") {
						queries++
					}
				}
				h.fake.mu.Unlock()
				if queries < 2 {
					t.Fatalf("short file row was queried %d times, want retry before reporting", queries)
				}
			}
		})
	}
}

func TestCheckDoesNotAcceptDirtyOrPartlyProcessedRows(t *testing.T) {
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

func TestCheckRechecksOnlyFirstTwoHundredProblems(t *testing.T) {
	h := newHarness(t)
	data := sample(t, "claude.jsonl")
	dir := filepath.Dir(claudePath(h.home))
	paths := make([]string, 0, recheckFiles+2)
	for i := range recheckFiles + 2 {
		path := filepath.Join(dir, fmt.Sprintf("problem-%03d.jsonl", i))
		paths = append(paths, path)
		write(t, path, data)
	}
	sort.Strings(paths)
	gonePath := paths[len(paths)-1]
	h.fake.mu.Lock()
	h.fake.onQuery = func(q string) bool {
		if !strings.Contains(q, ".events WHERE ") || !strings.Contains(q, "GROUP BY file_id") {
			return false
		}
		h.fake.mu.Lock()
		h.fake.onQuery = nil
		h.fake.mu.Unlock()
		if err := os.Remove(gonePath); err != nil {
			t.Errorf("remove untracked transcript: %v", err)
		}
		return true
	}
	h.fake.mu.Unlock()
	var out bytes.Buffer
	c := &checker{srv: h.srv, db: "tq", home: h.home, out: &out, sleep: func(time.Duration) {}}
	if ok, err := c.check(); err != nil || ok {
		t.Fatalf("check with too many missing rows: ok=%t err=%v", ok, err)
	}
	if !strings.Contains(out.String(), "not-rechecked=1\n") {
		t.Fatalf("check lacks un-rechecked count:\n%s", out.String())
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	queries := 0
	for _, q := range h.fake.statements {
		if strings.Contains(q, " WHERE path = ") {
			queries++
		}
	}
	if queries < recheckFiles || queries > recheckFiles+recheckWaits {
		t.Fatalf("fresh files query count %d, want a bounded nonzero count", queries)
	}
}

func idString(id uint64) string { return strconv.FormatUint(id, 10) }
