package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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

// left is blobs_left of the state, -1 for null.
func (h *harness) left(l *loader) int {
	l.st.mu.Lock()
	defer l.st.mu.Unlock()
	if l.st.blobsLeft == nil {
		return -1
	}
	return *l.st.blobsLeft
}

func sessionDir(home string) string { return strings.TrimSuffix(claudePath(home), ".jsonl") }

// Tool results and the metadata of subagents are stored byte for byte; nothing else of the session folder is.
func TestBlobsStored(t *testing.T) {
	t.Parallel()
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
	if h.left(l) != 0 || l.st.blobErr != "" {
		t.Fatalf("state: %d left, error %q", h.left(l), l.st.blobErr)
	}
	h.pass(l)
	h.pass(h.loader(nil)) // after a restart
	if n := h.blobRows(); n != len(want) {
		t.Fatalf("files that did not change are stored again: %d rows, want %d", n, len(want))
	}
}

// A file that appears while the loader runs is stored by the next pass, and stored again when it changes.
func TestBlobAppears(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	if l.st.blobErr == "" || h.left(l) != 1 || l.st.err != "" {
		t.Fatalf("state: %d left, blob error %q, error %q", h.left(l), l.st.blobErr, l.st.err)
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
	if l.st.blobErr != "" || h.left(l) != 0 {
		t.Fatalf("state after the retry: %d left, error %q", h.left(l), l.st.blobErr)
	}
}

// A file too large for an insert and one that cannot be read show in the state; the others are stored.
func TestBlobTooLarge(t *testing.T) {
	t.Parallel()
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
	if !strings.Contains(l.st.blobErr, large) || h.left(l) != 1 {
		t.Fatalf("state: %d left, error %q", h.left(l), l.st.blobErr)
	}
}

// One pass reads no more than its budget; the rest goes in the next ones.
func TestBlobBudget(t *testing.T) {
	t.Parallel()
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

// inotify finds a tool result without a listing, in a folder made after the start and in one that was there.
func TestBlobSeenByInotify(t *testing.T) {
	t.Parallel()
	for _, there := range []bool{false, true} {
		t.Run(fmt.Sprintf("folder there %t", there), func(t *testing.T) { blobSeenByInotify(t, there) })
	}
}

func blobSeenByInotify(t *testing.T, there bool) {
	h := newHarness(t)
	write(t, claudePath(h.home), sample(t, "claude.jsonl"))
	if there {
		write(t, filepath.Join(sessionDir(h.home), "tool-results", "old.txt"), []byte("old"))
	}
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

// blobs_left is null until the files are listed and counts them from then on: a zero means all are stored.
func TestBlobsLeftBeforeFirstPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	write(t, filepath.Join(sessionDir(h.home), "tool-results", "1.txt"), []byte("1"))
	l, _ := h.started(nil)
	if n := h.left(l); n != 1 {
		t.Fatalf("%d left after the listing, want 1", n)
	}
	if n := h.left(newLoader(l.cfg, h.srv, nil, &h.log, newStatus(""))); n != -1 {
		t.Fatalf("%d left before the listing, want null", n)
	}
}

// One file the server always refuses does not hold the others, neither in passes nor with --once.
func TestBlobPoison(t *testing.T) {
	t.Parallel()
	for _, once := range []bool{false, true} {
		h := newHarness(t)
		dir := filepath.Join(sessionDir(h.home), "tool-results")
		for i := range 20 {
			write(t, filepath.Join(dir, fmt.Sprintf("%02d.txt", i)), []byte("x"))
		}
		bad := filepath.Join(dir, "07.txt")
		h.fake.set(func(f *fakeCH) { f.poison = bad })
		l := h.loader(nil)
		if once {
			if err := l.listBlobs(); err != nil {
				t.Fatal(err)
			}
			if err := l.sendAllBlobs(); err == nil || !strings.Contains(err.Error(), "1 files not stored") {
				t.Fatalf("error of --once: %v", err)
			}
		} else {
			for range 3 {
				h.pass(l)
			}
		}
		if n := h.blobRows(); n != 19 || h.left(l) != 1 || l.st.blobErr == "" {
			t.Fatalf("once %t: %d rows, %d left, error %q", once, n, h.left(l), l.st.blobErr)
		}
	}
}

// While the server does not answer, files are not sent one by one: the whole insert waits for its time.
func TestBlobServerAway(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 3 {
		write(t, filepath.Join(sessionDir(h.home), "tool-results", fmt.Sprintf("%d.txt", i)), []byte("x"))
	}
	l := h.loader(nil)
	now := time.Now()
	l.now = func() time.Time { return now }
	if err := l.listBlobs(); err != nil {
		t.Fatal(err)
	}
	base := l.srv.base
	l.srv.base = "http://127.0.0.1:1/"
	if err := l.sendBlobs(blobPass); err != nil {
		t.Fatal(err)
	}
	l.srv.base = base
	if err := l.sendBlobs(blobPass); err != nil {
		t.Fatal(err)
	}
	if n := h.blobRows(); n != 0 || h.left(l) != 3 {
		t.Fatalf("%d rows, %d left before the time of the retry", n, h.left(l))
	}
	now = now.Add(blobRetry)
	if err := l.sendBlobs(blobPass); err != nil {
		t.Fatal(err)
	}
	if n := h.blobRows(); n != 3 || h.left(l) != 0 {
		t.Fatalf("%d rows, %d left after the retry", n, h.left(l))
	}
}

// An insert holds no more than blobBatch of files.
func TestBlobBatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 5 {
		write(t, filepath.Join(sessionDir(h.home), "tool-results", fmt.Sprintf("%d.txt", i)), make([]byte, blobBatch/2-1000))
	}
	l := h.loader(nil)
	h.pass(l)
	if len(h.fake.blobInserts) != 3 || slices.Max(h.fake.blobInserts) > blobBatch {
		t.Fatalf("inserts of %v bytes, want 3 of at most %d", h.fake.blobInserts, blobBatch)
	}
}

// Content of the same length is stored again when the time of the file moved.
func TestBlobSameLength(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := filepath.Join(sessionDir(h.home), "tool-results", "1.txt")
	write(t, path, []byte("one"))
	l := h.loader(nil)
	h.pass(l)
	write(t, path, []byte("two"))
	later := time.Now().Add(time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.stored(path, []byte("two"))
}

// A version stored after the clock was set back and the loader restarted is the newest all the same.
func TestBlobClockBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := filepath.Join(sessionDir(h.home), "tool-results", "1.txt")
	write(t, path, []byte("first"))
	ahead := time.Now().Add(24 * time.Hour)
	l := h.loader(nil)
	l.now = func() time.Time { return ahead }
	h.pass(l)
	write(t, path, []byte("second one"))
	h.pass(h.loader(nil))
	h.stored(path, []byte("second one"))
}

// What is read while the file changes is not stored; the file stays in the queue.
func TestBlobChangesWhileRead(t *testing.T) {
	t.Parallel()
	path, at := filepath.Join(t.TempDir(), "f"), time.Now().Add(-time.Hour)
	for name, change := range map[string]func() error{
		"grown": func() error { return os.WriteFile(path, []byte("first, longer"), 0o600) },
		"cut":   func() error { return os.Truncate(path, 2) },
		"rewritten": func() error {
			return errors.Join(os.WriteFile(path, []byte("other"), 0o600), os.Chtimes(path, time.Now(), time.Now().Add(time.Second)))
		},
		"replaced": func() error {
			return errors.Join(os.Rename(path, path+".old"), os.WriteFile(path, []byte("first"), 0o600), os.Chtimes(path, at, at))
		},
	} {
		write(t, path, []byte("first"))
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := change(); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if data, err := readWhole(f, st); !errors.Is(err, errBlobMoved) {
			t.Errorf("%s: read %q, error %v", name, data, err)
		}
		f.Close()
	}

	h := newHarness(t)
	moving := filepath.Join(sessionDir(h.home), "tool-results", "1.txt")
	write(t, moving, []byte("whole"))
	l := h.loader(nil)
	l.blobs.read = func(string, blobSeen, bool) ([]byte, blobSeen, error) { return nil, blobSeen{}, errBlobMoved }
	h.pass(l)
	if h.left(l) != 1 || l.st.blobErr != "" || h.blobRows() != 0 {
		t.Fatalf("%d left, error %q, %d rows", h.left(l), l.st.blobErr, h.blobRows())
	}
	l.blobs.read = readBlob
	h.pass(l)
	h.stored(moving, []byte("whole"))
}

// --once stores the files too.
func TestBlobsOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := filepath.Join(sessionDir(h.home), "tool-results", "1.txt")
	write(t, path, []byte("once"))
	l := newLoader(config{home: h.home, db: "tq", once: true, batch: 32 << 20}, h.srv, make(chan struct{}), &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	if err := l.once(); err != nil {
		t.Fatal(err)
	}
	h.stored(path, []byte("once"))
}

// A refused file goes in an insert of its own: new files on either side of it are not refused with it again.
func TestBlobRefusedGoesAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dir := filepath.Join(sessionDir(h.home), "tool-results")
	bad := filepath.Join(dir, "5.txt")
	write(t, bad, []byte("x"))
	write(t, filepath.Join(dir, "6.txt"), []byte("x"))
	h.fake.set(func(f *fakeCH) { f.poison = bad })
	l := h.loader(nil)
	h.pass(l) // both are refused together
	for _, name := range []string{"4.txt", "7.txt"} {
		write(t, filepath.Join(dir, name), []byte("x"))
	}
	if err := l.listBlobs(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		h.pass(l)
	}
	if got := h.fake.poisoned; !slices.Equal(got, []int{2, 1}) {
		t.Fatalf("files in the refused inserts: %v, want both and then the one", got)
	}
	if n := h.blobRows(); n != 3 || h.left(l) != 1 {
		t.Fatalf("%d rows, %d left", n, h.left(l))
	}
	// taken at last: the file after it must not join its insert
	write(t, filepath.Join(dir, "8.txt"), []byte("x"))
	if err := l.listBlobs(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(blobRetry + time.Minute)
	l.now = func() time.Time { return now }
	if err := l.sendBlobs(blobPass); err != nil {
		t.Fatal(err)
	}
	if got := h.fake.poisoned; !slices.Equal(got, []int{2, 1, 1}) {
		t.Fatalf("files in the refused inserts: %v", got)
	}
}

// cutBlobs sends the loader to a server that cuts every connection; it returns how many inserts it has got. Each takes
// blobTimeout of the loader's clock.
func cutBlobs(t *testing.T, l *loader, now *time.Time) *atomic.Int64 {
	t.Helper()
	var tries atomic.Int64 // the clock is counted from it: the server runs beside the test
	l.now = func() time.Time { return now.Add(time.Duration(tries.Load()) * blobTimeout) }
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		tries.Add(1)
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(srv.Close)
	l.srv.base = srv.URL + "/"
	return &tries
}

// --once ends after the first insert without an answer, however many files there are.
func TestBlobsOnceServerAway(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 8 {
		write(t, filepath.Join(sessionDir(h.home), "tool-results", fmt.Sprintf("%d.txt", i)), make([]byte, 9<<20))
	}
	l := h.loader(nil)
	now := time.Now()
	l.now = func() time.Time { return now }
	if err := l.listBlobs(); err != nil {
		t.Fatal(err)
	}
	tries := cutBlobs(t, l, &now)
	if err := l.sendAllBlobs(); err == nil || tries.Load() != 1 {
		t.Fatalf("%d tries, error %v", tries.Load(), err)
	}
}

// A file the server never answers on goes alone after the first time: those beside it are stored.
func TestBlobSilentGoesAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dir := filepath.Join(sessionDir(h.home), "tool-results")
	for i := range 5 {
		write(t, filepath.Join(dir, fmt.Sprintf("%d.txt", i)), []byte("x"))
	}
	h.fake.set(func(f *fakeCH) { f.silent = filepath.Join(dir, "2.txt") })
	l := h.loader(nil)
	now := time.Now()
	l.now = func() time.Time { return now }
	if err := l.listBlobs(); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		if err := l.sendBlobs(blobPass); err != nil {
			t.Fatal(err)
		}
		now = now.Add(blobRetry)
	}
	if n := h.blobRows(); n != 4 || h.left(l) != 1 {
		t.Fatalf("%d rows, %d left", n, h.left(l))
	}
}

// --once leaves a refused file to the next run, however long this one takes.
func TestBlobsOnceRefusedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dir := filepath.Join(sessionDir(h.home), "tool-results")
	for i := range 3 {
		write(t, filepath.Join(dir, fmt.Sprintf("%d.txt", i)), []byte("x"))
	}
	h.fake.set(func(f *fakeCH) { f.poison = filepath.Join(dir, "1.txt") })
	l := h.loader(nil)
	if err := l.listBlobs(); err != nil {
		t.Fatal(err)
	}
	now, calls := time.Now(), 0
	l.now = func() time.Time { // a slow run; it stands in the end, for a loader that tries again to end too
		if calls++; calls < 50 {
			now = now.Add(blobRetry)
		}
		return now
	}
	if err := l.sendAllBlobs(); err == nil {
		t.Fatal("no error for the refused file")
	}
	var refused []int
	h.fake.set(func(f *fakeCH) { refused = slices.Clone(f.poisoned) })
	if n := h.blobRows(); n != 2 || !slices.Equal(refused, []int{3, 1}) {
		t.Fatalf("%d rows, files in the refused inserts: %v, want all and then the one", n, refused)
	}
}

// A server that does not answer holds the transcripts for one insert in blobRetry, whatever the number of files; a
// file it never takes does not hold the others once it answers.
func TestBlobsHoldPassesOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dir := filepath.Join(sessionDir(h.home), "tool-results")
	for i := range 30 {
		write(t, filepath.Join(dir, fmt.Sprintf("%02d.txt", i)), []byte("x"))
	}
	l := h.loader(nil)
	now := time.Now()
	l.now = func() time.Time { return now }
	if err := l.listBlobs(); err != nil {
		t.Fatal(err)
	}
	base := l.srv.base
	tries := cutBlobs(t, l, &now)
	for begin := l.now(); l.now().Sub(begin) < time.Hour; now = now.Add(5 * time.Second) {
		if err := l.sendBlobs(blobPass); err != nil {
			t.Fatal(err)
		}
	}
	if n, limit := tries.Load(), int64(time.Hour/blobRetry)+1; n < 2 || n > limit {
		t.Fatalf("%d inserts of a minute in an hour, want 2 to %d", n, limit)
	}
	l.srv.base = base
	h.fake.set(func(f *fakeCH) { f.poison = filepath.Join(dir, "00.txt") })
	for range 5 {
		now = now.Add(blobRetry)
		if err := l.sendBlobs(blobPass); err != nil {
			t.Fatal(err)
		}
	}
	if n := h.blobRows(); n != 29 || h.left(l) != 1 {
		t.Fatalf("%d rows, %d left", n, h.left(l))
	}
}
