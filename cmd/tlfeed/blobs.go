package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

// The files Claude Code keeps beside its transcripts and deletes with them: large tool results and the metadata of
// subagents. They are stored whole (table blobs) for tl restore. Other files of a session folder, such as its title, are
// not stored.
const (
	blobBatch = 16 << 20  // file bytes of one insert; a larger file goes alone
	blobPass  = 64 << 20  // file bytes read in one pass: transcripts wait no longer than that
	blobMax   = 256 << 20 // a larger file is not loaded: insert memory on the server
	// blobRetry — a file that cannot be read or stored is tried again after it; the others go on
	blobRetry   = 5 * time.Minute
	blobTimeout = time.Minute // of one insert: passes over transcripts wait for it
)

const blobColumns = "path, sha256, size, mtime, data, ver"

// blobPatterns — the files stored whole, as patterns of their paths.
func blobPatterns(home string) []string {
	session := filepath.Join(home, ".claude", "projects", "*", "*")
	return []string{filepath.Join(session, "tool-results", "*"), filepath.Join(session, "subagents", "*.meta.json")}
}

// blobSeen — what the database holds of a path.
type blobSeen struct{ size, mtimeMS int64 }

type blobFailure struct {
	text  string
	at    time.Time // of the try; zero — try again at once
	alone bool      // an insert with other files was refused: it goes in one of its own, not to hold them
}

// blobs — the state of the files stored whole.
type blobs struct {
	known  map[string]blobSeen
	queue  map[string]bool // to look at
	failed map[string]blobFailure
	moves  int       // files stored or failed so far: --once ends when a round moves none
	away   time.Time // an insert got no answer then: none is sent until blobRetry has passed
	once   bool      // --once: what failed is left to the next run
	read   func(path string, stored blobSeen, known bool) ([]byte, blobSeen, error)
}

func newBlobs() blobs {
	return blobs{known: map[string]blobSeen{}, queue: map[string]bool{}, failed: map[string]blobFailure{}, read: readBlob}
}

// waits reports whether it is too early to try again what failed at.
func (b *blobs) waits(at, now time.Time) bool {
	return !at.IsZero() && (b.once || now.Sub(at) < blobRetry)
}

// order gives the queue with the files that failed last at its end: one that always fails does not hold the others.
func (b *blobs) order() []string {
	return slices.SortedFunc(maps.Keys(b.queue), func(x, y string) int {
		return cmp.Or(b.failed[x].at.Compare(b.failed[y].at), cmp.Compare(x, y))
	})
}

func (b *blobs) done(path string) {
	delete(b.queue, path)
	delete(b.failed, path)
	b.moves++
}

// problem — the first failure by path and how many there are; empty when none.
func (b *blobs) problem() string {
	if len(b.failed) == 0 {
		return ""
	}
	path := slices.Min(slices.Collect(maps.Keys(b.failed)))
	return fmt.Sprintf("%d files not stored, first: %s", len(b.failed), b.failed[path].text)
}

// loadKnownBlobs reads what the database holds: the newest version of every path.
func (l *loader) loadKnownBlobs() error {
	var rows [][]string
	if err := l.retry("read blobs", func() error {
		var err error
		rows, err = l.srv.selectTSV(context.Background(), fmt.Sprintf(
			"SELECT path, argMax(size, ver), argMax(toUnixTimestamp64Milli(mtime), ver), max(ver) FROM %s.blobs GROUP BY path", l.cfg.db), time.Minute, nil)
		return err
	}); err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) != 4 {
			return fmt.Errorf("blobs row with %d fields", len(r))
		}
		p := &fields{row: r}
		seen := blobSeen{size: int64(p.uint(1)), mtimeMS: int64(p.uint(2))}
		ver := p.uint(3)
		if p.err != nil {
			return fmt.Errorf("blobs row: %w", p.err)
		}
		l.blobs.known[strings.Clone(r[0])] = seen // r[0] is a part of the whole answer
		l.ver = max(l.ver, ver)                   // a clock set back must not make the next version older
	}
	return nil
}

// listBlobs queues every file there is: the pass finds those the database does not hold as they are.
func (l *loader) listBlobs() error {
	for _, pat := range blobPatterns(l.cfg.home) {
		paths, unread, err := transcript.ExpandPattern(pat)
		l.noteUnreadFolders(unread)
		if err != nil {
			return fmt.Errorf("list %s: %w", pat, err)
		}
		for _, p := range paths {
			l.blobs.queue[p] = true
		}
	}
	l.st.setBlobs(len(l.blobs.queue), l.blobs.problem())
	return nil
}

// errBlobMoved — the file changed while it was read: the next pass reads it again.
var errBlobMoved = errors.New("changed while read")

// readBlob reads a file that differs from the one stored; nil data — there is nothing to store.
func readBlob(path string, stored blobSeen, known bool) (data []byte, seen blobSeen, err error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, seen, fmt.Errorf("stat: %w", err)
	}
	seen = blobSeen{size: st.Size(), mtimeMS: max(st.ModTime().UnixMilli(), 0)}
	if !st.Mode().IsRegular() || known && seen == stored {
		return nil, seen, nil
	}
	if st.Size() > blobMax {
		return nil, seen, fmt.Errorf("%s: %d bytes, more than %d", path, st.Size(), blobMax)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, seen, fmt.Errorf("read: %w", err)
	}
	defer f.Close()
	data, err = readWhole(f, st)
	return data, seen, err
}

// readWhole reads a file that is still the one of st when it ends.
func readWhole(f *os.File, st fs.FileInfo) ([]byte, error) {
	data := make([]byte, st.Size()+1) // a byte more: to see that the file has grown
	n, err := io.ReadFull(f, data)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("read: %w", err)
	}
	after, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	if int64(n) != st.Size() || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) || !os.SameFile(st, after) {
		return nil, errBlobMoved
	}
	return data[:n], nil
}

// sendBlobs stores the queued files, at most budget bytes of them. A failure does not stop the loading of
// transcripts: the file waits for blobRetry and shows in the state file.
func (l *loader) sendBlobs(budget int64) error {
	defer func() { l.st.setBlobs(len(l.blobs.queue), l.blobs.problem()) }()
	if l.blobs.waits(l.blobs.away, l.now()) {
		return nil // every try may hold the transcripts for blobTimeout
	}
	var b blobInsert
	for _, path := range l.blobs.order() {
		select {
		case <-l.stop:
			return errStopped
		default:
		}
		if budget <= 0 {
			break
		}
		fail := l.blobs.failed[path]
		if l.blobs.waits(fail.at, l.now()) {
			continue
		}
		stored, known := l.blobs.known[path]
		data, seen, err := l.blobs.read(path, stored, known)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			l.blobs.done(path)
			continue
		case errors.Is(err, errBlobMoved):
			continue
		case err != nil:
			l.blobFailed(err, blobFailure{at: l.now()}, path)
			continue
		case data == nil:
			l.blobs.done(path)
			continue
		}
		budget -= int64(len(data))
		if len(b.paths) > 0 && (fail.alone || b.body.Len()+len(data) > blobBatch) && !l.storeBlobs(&b) {
			return nil // the server refuses or is away: the next pass goes on with the other files
		}
		b.add(path, data, seen, l.nextVer())
		if fail.alone && !l.storeBlobs(&b) {
			return nil
		}
	}
	if len(b.paths) > 0 && !l.storeBlobs(&b) {
		return nil // the files wait in the queue, the failure is in the state
	}
	return nil
}

// sendAllBlobs stores the whole queue, for --once. A file that grows is left to the next run; one that fails is an
// error after the others are stored. No file is tried again after it failed alone, so the rounds end; a server that
// does not answer ends them at once.
func (l *loader) sendAllBlobs() error {
	l.blobs.once = true
	for before := -1; l.blobs.moves != before; {
		before = l.blobs.moves
		if err := l.sendBlobs(math.MaxInt64); err != nil {
			return err
		}
	}
	if text := l.blobs.problem(); text != "" {
		return fmt.Errorf("tool results and subagent metadata: %s", text)
	}
	if n := len(l.blobs.queue); n > 0 {
		l.logf("%d tool results and subagent metadata files changed while read and are not stored", n)
	}
	return nil
}

// blobFailed keeps the files for another try and logs an error not seen on the first of them before.
func (l *loader) blobFailed(err error, fail blobFailure, paths ...string) {
	fail.text = err.Error()
	if l.blobs.failed[paths[0]].text != fail.text {
		l.logf("%v (again in %s)", err, blobRetry)
	}
	for _, p := range paths {
		l.blobs.failed[p] = fail
	}
	l.blobs.moves++
}

// blobInsert — the rows of one insert in RowBinary.
type blobInsert struct {
	body  bytes.Buffer
	paths []string
	seen  []blobSeen
}

func (b *blobInsert) add(path string, data []byte, seen blobSeen, ver uint64) {
	sum := sha256.Sum256(data)
	b.body.Grow(len(path) + len(data) + 128)
	b.str([]byte(path))
	b.str([]byte(hex.EncodeToString(sum[:])))
	b.num(uint64(len(data)))
	b.num(uint64(seen.mtimeMS)) // DateTime64(3): a signed count of milliseconds
	b.str(data)
	b.num(ver)
	b.paths, b.seen = append(b.paths, path), append(b.seen, seen)
}

func (b *blobInsert) num(n uint64) { b.body.Write(binary.LittleEndian.AppendUint64(nil, n)) }

func (b *blobInsert) str(s []byte) {
	b.body.Write(binary.AppendUvarint(nil, uint64(len(s))))
	b.body.Write(s)
}

// storeBlobs sends the batch once and empties it; false — it was not taken, its files are tried again later. An
// insert whose answer was lost is sent again: the same content at the same path is one row.
func (l *loader) storeBlobs(b *blobInsert) bool {
	q := fmt.Sprintf("INSERT INTO %s.blobs (%s) FORMAT RowBinary", l.cfg.db, blobColumns)
	err := l.srv.post(context.Background(), q, bytes.NewReader(b.body.Bytes()),
		url.Values{"query_id": {l.queryID()}, "async_insert": {"0"}, "wait_end_of_query": {"1"}}, nil, blobTimeout)
	if err != nil {
		fail := blobFailure{at: l.now(), alone: true}
		var refused *chError
		if !errors.As(err, &refused) {
			l.blobs.away = fail.at
		} else if len(b.paths) > 1 {
			fail.at = time.Time{}
		}
		l.blobFailed(fmt.Errorf("insert blobs: %w", err), fail, b.paths...)
	} else {
		for i, p := range b.paths {
			l.blobs.known[p] = b.seen[i]
			l.blobs.done(p)
		}
	}
	*b = blobInsert{}
	return err == nil
}

// isBlob — path is a file to store whole.
func (d *dirs) isBlob(path string) bool {
	dir := filepath.Base(filepath.Dir(path))
	if dir != "tool-results" && (dir != "subagents" || !strings.HasSuffix(path, ".meta.json")) {
		return false
	}
	return slices.ContainsFunc(d.blobs, func(pat string) bool {
		ok, err := filepath.Match(pat, path)
		return ok && err == nil
	})
}
