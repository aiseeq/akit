package main

import (
	"bytes"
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
)

// The files Claude Code keeps beside its transcripts and deletes with them: large tool results and the metadata of
// subagents. They are stored whole (table blobs), so that tl restore brings back a session as it was.
const (
	blobBatch = 16 << 20  // file bytes of one insert; a larger file goes alone
	blobPass  = 64 << 20  // file bytes read in one pass: transcripts wait no longer than that
	blobMax   = 256 << 20 // a larger file is not loaded: insert memory on the server
	blobRows  = 1000      // files of one insert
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
	text string
	at   time.Time
}

// blobs — the state of the files stored whole.
type blobs struct {
	known  map[string]blobSeen
	queue  map[string]bool // to look at
	failed map[string]blobFailure
}

func newBlobs() blobs {
	return blobs{known: map[string]blobSeen{}, queue: map[string]bool{}, failed: map[string]blobFailure{}}
}

func (b *blobs) done(path string) {
	delete(b.queue, path)
	delete(b.failed, path)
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
		data, err := l.srv.query(context.Background(), fmt.Sprintf(
			"SELECT path, argMax(size, ver), argMax(toUnixTimestamp64Milli(mtime), ver) FROM %s.blobs GROUP BY path FORMAT TabSeparated", l.cfg.db), time.Minute)
		rows = tsvRows(data)
		return err
	}); err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) != 3 {
			return fmt.Errorf("blobs row with %d fields", len(r))
		}
		p := &fields{row: r}
		seen := blobSeen{size: int64(p.uint(1)), mtimeMS: int64(p.uint(2))}
		if p.err != nil {
			return fmt.Errorf("blobs row: %w", p.err)
		}
		l.blobs.known[r[0]] = seen
	}
	return nil
}

// listBlobs queues every file there is: the pass finds those the database does not hold as they are.
func (l *loader) listBlobs() error {
	for _, pat := range blobPatterns(l.cfg.home) {
		paths, err := filepath.Glob(pat)
		if err != nil {
			return fmt.Errorf("list %s: %w", pat, err)
		}
		for _, p := range paths {
			l.blobs.queue[p] = true
		}
	}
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
	data = make([]byte, 0, st.Size()+1)
	buf := bytes.NewBuffer(data)
	if _, err := io.Copy(buf, io.LimitReader(f, st.Size()+1)); err != nil {
		return nil, seen, fmt.Errorf("read: %w", err)
	}
	after, err := f.Stat()
	if err != nil {
		return nil, seen, fmt.Errorf("stat: %w", err)
	}
	if int64(buf.Len()) != st.Size() || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) || !os.SameFile(st, after) {
		return nil, seen, errBlobMoved
	}
	return buf.Bytes(), seen, nil
}

// sendBlobs stores the queued files, at most budget bytes of them. A failure does not stop the loading of
// transcripts: the file waits for blobRetry and shows in the state file.
func (l *loader) sendBlobs(budget int64) error {
	defer func() { l.st.setBlobs(len(l.blobs.queue), l.blobs.problem()) }()
	var b blobInsert
	for _, path := range slices.Sorted(maps.Keys(l.blobs.queue)) {
		select {
		case <-l.stop:
			return errStopped
		default:
		}
		if budget <= 0 {
			break
		}
		if fail, ok := l.blobs.failed[path]; ok && l.now().Sub(fail.at) < blobRetry {
			continue
		}
		stored, known := l.blobs.known[path]
		data, seen, err := readBlob(path, stored, known)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			l.blobs.done(path)
			continue
		case errors.Is(err, errBlobMoved):
			continue
		case err != nil:
			l.blobFailed(err, path)
			continue
		case data == nil:
			l.blobs.done(path)
			continue
		}
		budget -= int64(len(data))
		if len(b.paths) > 0 && (b.body.Len()+len(data) > blobBatch || len(b.paths) == blobRows) && !l.storeBlobs(&b) {
			return nil // the server refuses or is away: the next pass goes on with the other files
		}
		b.add(path, data, seen, l.nextVer())
	}
	if len(b.paths) > 0 && !l.storeBlobs(&b) {
		return nil // the files wait in the queue, the failure is in the state
	}
	return nil
}

// sendAllBlobs stores the whole queue, for --once: a file that fails or grows is left to the next run.
func (l *loader) sendAllBlobs() error {
	for before := math.MaxInt; len(l.blobs.queue) < before; {
		before = len(l.blobs.queue)
		if err := l.sendBlobs(math.MaxInt64); err != nil {
			return err
		}
	}
	if n := len(l.blobs.queue); n > 0 {
		l.logf("%d tool results and subagent metadata files are not stored", n)
	}
	return nil
}

// blobFailed keeps the files for another try and logs an error not seen on the first of them before.
func (l *loader) blobFailed(err error, paths ...string) {
	text := err.Error()
	for _, p := range paths {
		if l.blobs.failed[p].text != text {
			l.logf("%v (again in %s)", err, blobRetry)
			break
		}
	}
	for _, p := range paths {
		l.blobs.failed[p] = blobFailure{text: text, at: l.now()}
	}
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
		l.blobFailed(fmt.Errorf("insert blobs: %w", err), b.paths...)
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
