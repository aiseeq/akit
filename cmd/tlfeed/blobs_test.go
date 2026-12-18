package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// blobRowsOf reads the RowBinary rows of an insert into blobs: path, sha256, size, mtime, data, ver.
func blobRowsOf(body []byte) (rows [][]string, err error) {
	short := errors.New("RowBinary row cut")
	str := func() string {
		n, w := binary.Uvarint(body)
		if w <= 0 || uint64(len(body)-w) < n {
			err, body = short, nil
			return ""
		}
		s := string(body[w : w+int(n)])
		body = body[w+int(n):]
		return s
	}
	num := func() string {
		if len(body) < 8 {
			err, body = short, nil
			return ""
		}
		n := binary.LittleEndian.Uint64(body)
		body = body[8:]
		return strconv.FormatUint(n, 10)
	}
	for len(body) > 0 {
		rows = append(rows, []string{str(), str(), num(), num(), str(), num()})
	}
	return rows, err
}

// latestBlobs — the row of the largest ver of every path.
func (f *fakeCH) latestBlobs() map[string][]string {
	out := map[string][]string{}
	for _, row := range f.rows["blobs"] {
		if old := out[row[0]]; old == nil || atouint(row[5]) >= atouint(old[5]) {
			out[row[0]] = row
		}
	}
	return out
}

// stored checks that the newest row of path holds data, its size and its sum.
func (h *harness) stored(path string, data []byte) {
	h.t.Helper()
	h.fake.mu.Lock()
	row := h.fake.latestBlobs()[path]
	h.fake.mu.Unlock()
	if row == nil {
		h.t.Fatalf("%s is not stored", path)
	}
	sum := sha256.Sum256(data)
	if row[4] != string(data) || row[1] != hex.EncodeToString(sum[:]) || row[2] != strconv.Itoa(len(data)) {
		h.t.Fatalf("%s: stored %d bytes, size %s, sum %s; want %d bytes", path, len(row[4]), row[2], row[1], len(data))
	}
}

func (h *harness) blobRows() int {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	return len(h.fake.rows["blobs"])
}

func sessionDir(home string) string { return strings.TrimSuffix(claudePath(home), ".jsonl") }

// Tool results and the metadata of subagents are stored byte for byte; nothing else of the session folder is.
func TestBlobsStored(t *testing.T) {
	h := newHarness(t)
	dir := sessionDir(h.home)
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	want := map[string][]byte{
		filepath.Join(dir, "tool-results", "b1.txt"):              []byte("one\ttwo\\n\n"),
		filepath.Join(dir, "tool-results", "page.pdf"):            all,
		filepath.Join(dir, "tool-results", "empty.txt"):           {},
		filepath.Join(dir, "subagents", "agent-a1.meta.json"):     []byte(`{"agentType":"x"}`),
		filepath.Join(dir, "tool-results", "large.txt"):           []byte(strings.Repeat("0123456789abcdef", blobBatch/16+1)),
		filepath.Join(dir, "tool-results", "after-the-large.txt"): []byte("z"),
	}
	for p, data := range want {
		write(t, p, data)
	}
	write(t, filepath.Join(dir, "custom-title.json"), []byte("{}"))
	write(t, filepath.Join(dir, "tool-results", "folder", "x.txt"), []byte("no"))
	if err := os.Symlink(claudePath(h.home), filepath.Join(dir, "tool-results", "link.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, claudePath(h.home), sample(t, "claude.jsonl"))
	l := h.loader(nil)
	h.pass(l)
	for p, data := range want {
		h.stored(p, data)
	}
	if n := h.blobRows(); n != len(want) {
		t.Fatalf("%d rows, want %d", n, len(want))
	}
	h.same(l, claudePath(h.home))
	if l.st.blobsLeft != 0 || l.st.blobErr != "" {
		t.Fatalf("state: %d left, error %q", l.st.blobsLeft, l.st.blobErr)
	}
	h.pass(l)
	h.pass(h.loader(nil)) // after a restart
	if n := h.blobRows(); n != len(want) {
		t.Fatalf("files that did not change are stored again: %d rows, want %d", n, len(want))
	}
}

// A file that appears while the loader runs is stored by the next pass, and stored again when it changes.
func TestBlobAppears(t *testing.T) {
	h := newHarness(t)
	write(t, claudePath(h.home), sample(t, "claude.jsonl"))
	l := h.loader(nil)
	h.pass(l)
	path := filepath.Join(sessionDir(h.home), "tool-results", "b2.txt")
	write(t, path, []byte("first"))
	h.pass(l)
	h.stored(path, []byte("first"))
	write(t, path, []byte("second one"))
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.stored(path, []byte("second one"))
	if n := h.blobRows(); n != 2 {
		t.Fatalf("%d rows: the first content is to stay beside the second", n)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.stored(path, []byte("second one"))
}

// A server that refuses the files does not hold the transcripts; the files are tried again after blobRetry, and the
// failure shows in the state until then.
func TestBlobFailureDoesNotHoldTranscripts(t *testing.T) {
	h := newHarness(t)
	data := sample(t, "claude.jsonl")
	write(t, claudePath(h.home), data[:len(data)/2])
	path := filepath.Join(sessionDir(h.home), "tool-results", "b3.txt")
	write(t, path, []byte("kept"))
	l := h.loader(nil)
	now := time.Now()
	l.now = func() time.Time { return now }
	h.fake.set(func(f *fakeCH) { f.fail["blobs"] = 1 })
	h.pass(l)
	if l.st.blobErr == "" || l.st.blobsLeft != 1 || l.st.err != "" {
		t.Fatalf("state: %d left, blob error %q, error %q", l.st.blobsLeft, l.st.blobErr, l.st.err)
	}
	appendTo(t, claudePath(h.home), data[len(data)/2:])
	other := filepath.Join(sessionDir(h.home), "tool-results", "b4.txt")
	write(t, other, []byte("other"))
	now = now.Add(blobRetry - time.Second)
	h.pass(l)
	h.same(l, claudePath(h.home))
	h.stored(other, []byte("other"))
	if n := h.fake.triedFailing("blobs"); n != 1 || h.blobRows() != 1 {
		t.Fatalf("the refused file went again before its time: %d refused, %d rows", n, h.blobRows())
	}
	now = now.Add(time.Second)
	h.pass(l)
	h.stored(path, []byte("kept"))
	if l.st.blobErr != "" || l.st.blobsLeft != 0 {
		t.Fatalf("state after the retry: %d left, error %q", l.st.blobsLeft, l.st.blobErr)
	}
}

// A file too large for an insert and one that cannot be read show in the state; the others are stored.
func TestBlobTooLarge(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Join(sessionDir(h.home), "tool-results")
	large, small := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	write(t, large, nil)
	if err := os.Truncate(large, blobMax+1); err != nil {
		t.Fatal(err)
	}
	write(t, small, []byte("small"))
	l := h.loader(nil)
	h.pass(l)
	h.stored(small, []byte("small"))
	if !strings.Contains(l.st.blobErr, large) || l.st.blobsLeft != 1 {
		t.Fatalf("state: %d left, error %q", l.st.blobsLeft, l.st.blobErr)
	}
}

// One pass reads no more than its budget; the rest goes in the next ones.
func TestBlobBudget(t *testing.T) {
	h := newHarness(t)
	for i := range 5 {
		write(t, filepath.Join(sessionDir(h.home), "tool-results", fmt.Sprintf("%d.txt", i)), make([]byte, 100))
	}
	l := h.loader(nil)
	var rows []int
	for range 3 {
		if err := l.sendBlobs(200); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, h.blobRows())
	}
	if !slices.Equal(rows, []int{2, 4, 5}) {
		t.Fatalf("rows after each pass: %v", rows)
	}
}

// inotify finds a tool result in a folder made after the start without a listing.
func TestBlobSeenByInotify(t *testing.T) {
	h := newHarness(t)
	write(t, claudePath(h.home), sample(t, "claude.jsonl"))
	l, paths := h.started(nil)
	w, err := newWatcher(l.logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.close)
	l.dirs = newDirs(h.home, l.logf)
	l.dirs.w = w
	l.dirs.watchClaude()
	if err := l.visitAll(paths); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	path := filepath.Join(sessionDir(h.home), "tool-results", "b5.txt")
	write(t, path, []byte("new"))
	h.pass(l)
	h.stored(path, []byte("new"))
	write(t, path, []byte("changed in place"))
	h.pass(l)
	h.stored(path, []byte("changed in place"))
}
