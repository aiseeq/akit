package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// shownProblems — how many problem lines a check prints before it only counts them.
const shownProblems = 20

// The first recheckFiles transcripts a check finds wrong are looked at again, up to recheckRounds times a second apart:
// a transcript grows and goes while the check walks the others. One that agrees once is right.
const (
	recheckFiles  = 200
	recheckRounds = 10
)

type checker struct {
	srv   *server
	db    string
	home  string
	out   io.Writer
	now   func() time.Time
	sleep func(time.Duration) // nil — time.Sleep
	shown int
	bad   int
}

func (c *checker) problem(format string, args ...any) {
	c.bad++
	if c.shown < shownProblems {
		fmt.Fprintf(c.out, format+"\n", args...)
		c.shown++
	}
}

func (c *checker) rows(q string) ([][]string, error) {
	return c.srv.selectTSV(context.Background(), q, 30*time.Minute, nil)
}

// verify rebuilds n random files from raw and compares sha256 with the same bytes of the file on disk: the first
// ingested bytes, as a live file may have grown since. Their wait_calls rows are compared with what the same lines of
// raw give (verifyWaits), also when the file is gone from disk.
func (c *checker) verify(n int) (bool, error) {
	q := fmt.Sprintf("SELECT file_id, path, ingested, kind, ev_lines, gen FROM %s.files FINAL WHERE ingested > 0 AND cut_lines = 0 ORDER BY cityHash64(file_id, %d) LIMIT %d",
		c.db, rand.Uint32(), n)
	rows, err := c.rows(q)
	if err != nil {
		return false, err
	}
	ok, gone := 0, 0
	var waits waitCounts
	h, sum := sha256.New(), make([]byte, 0, sha256.Size)
	for _, r := range rows {
		id, path := r[0], r[1]
		p := &fields{row: r}
		ingested, evLines := int64(p.uint(2)), p.int(4)
		if p.err != nil {
			return false, fmt.Errorf("files: %w", p.err)
		}
		if err := c.verifyWaits(&waits, id, path, evLines, r[5]); err != nil {
			return false, err
		}
		disk, err := fileSum(path, ingested)
		if errors.Is(err, os.ErrNotExist) {
			gone++
			continue
		}
		if err != nil {
			c.problem("DIFF\t%s\t%s: %v", r[3], path, err)
			continue
		}
		h.Reset()
		if err := c.srv.eachTSV(context.Background(), fmt.Sprintf("SELECT line, raw FROM %s.raw WHERE file_id = %s ORDER BY line", c.db, id), 30*time.Minute, nil, func(row []string) error {
			if len(row) != 2 {
				return fmt.Errorf("raw row with %d fields", len(row))
			}
			_, err := io.WriteString(h, row[1]+"\n")
			return err
		}); err != nil {
			return false, err
		}
		if sum = h.Sum(sum[:0]); !bytes.Equal(sum, disk) {
			c.problem("DIFF\t%s\t%d bytes\t%s", r[3], ingested, path)
			continue
		}
		ok++
	}
	fmt.Fprintf(c.out, "verify: %d files rebuilt from raw: ok=%d diff=%d gone=%d\n", len(rows), ok, c.bad-waits.bad, gone)
	fmt.Fprintf(c.out, "verify: wait_calls of version %d: %d rows of %d files compared with raw: problems=%d, %d files without rows, %d changed meanwhile\n",
		waitrec.Version, waits.rows, waits.files, waits.bad, waits.none, waits.changed)
	return c.bad == 0, nil
}

func fileSum(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("sum: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyN(h, f, n); err != nil {
		return nil, fmt.Errorf("sum %s: %w", path, err)
	}
	return h.Sum(nil), nil
}

// check — completeness: every transcript tl --all --codex --codex-ext reads has its files row, loaded up to its last
// complete line, raw holds each of its lines once, events has as many events as transcript.Read gives for those
// lines, and event_lines the lines of events once it is filled for the file. Codex roots that cannot be read fail the check: the loader would not see their transcripts either.
func (c *checker) check() (bool, error) {
	srcs, err := transcript.AllSources(c.home, time.Time{}, "", true, true)
	if err != nil {
		return false, err
	}
	roots, err := transcript.CodexRoots(c.home)
	if err != nil {
		return false, err
	}
	ext, err := transcript.CodexRootSources(roots, time.Time{}, time.Time{}, "")
	if err != nil {
		return false, err
	}
	srcs = append(srcs, ext...)
	now := time.Now().UTC().Truncate(time.Second)
	if c.now != nil {
		now = c.now().UTC().Truncate(time.Second)
	}
	loaded, err := c.loaded("", now)
	if err != nil {
		return false, err
	}
	for id, r := range loaded.raw {
		if r[1] != r[3] {
			c.problem("raw\tfile_id %s\t%s rows of %s lines: a line is there twice", id, r[1], r[3])
		}
	}
	paths := make([]string, len(srcs))
	for i, s := range srcs {
		paths[i] = s.Path
	}
	found, gone, err := loaded.look(paths)
	if err != nil {
		return false, err
	}
	again, rest := found[:min(len(found), recheckFiles)], found[min(len(found), recheckFiles):]
	sleep := c.sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	for round := 0; round < recheckRounds && len(again) > 0; round++ {
		if round > 0 {
			sleep(time.Second)
		}
		var n int
		if again, n, err = c.recheck(again, now); err != nil {
			return false, err
		}
		gone += n
	}
	for _, w := range slices.Concat(again, rest) {
		c.problem("%s", w.problem)
	}
	fmt.Fprintf(c.out, "check: %d transcripts: ok=%d problems=%d", len(srcs), len(srcs)-c.bad-gone, c.bad)
	if gone > 0 {
		fmt.Fprintf(c.out, " gone=%d", gone)
	}
	if len(rest) > 0 {
		fmt.Fprintf(c.out, " not-rechecked=%d", len(rest))
	}
	fmt.Fprintln(c.out)
	return c.bad == 0, nil
}

// wrong is a transcript the database does not hold as it is on disk.
type wrong struct{ path, problem string }

// recheck looks again at transcripts found wrong.
func (c *checker) recheck(found []wrong, now time.Time) ([]wrong, int, error) {
	paths, quoted := make([]string, len(found)), make([]string, len(found))
	for i, w := range found {
		paths[i], quoted[i] = w.path, transcriptdb.Quote(w.path)
	}
	loaded, err := c.loaded(" WHERE path IN ("+strings.Join(quoted, ",")+")", now)
	if err != nil {
		return nil, 0, err
	}
	return loaded.look(paths)
}

// loadedFiles is what the database holds of transcripts: the files rows by path; the raw rows (file_id, count, max
// line, distinct lines) and the event counts by file id.
type loadedFiles struct {
	files, raw map[string][]string
	events     map[string]string
	lined      map[string][]string // files whose event_lines are not the lines of events: how many each has
	now        time.Time
}

// loaded reads what the database holds of the transcripts the condition where on files picks.
func (c *checker) loaded(where string, now time.Time) (loadedFiles, error) {
	l := loadedFiles{files: map[string][]string{}, raw: map[string][]string{}, events: map[string]string{}, lined: map[string][]string{}, now: now}
	rows, err := c.rows("SELECT path, file_id, ingested, lines, dirty, ev_lines, kind FROM " + c.db + ".files FINAL" + where)
	if err != nil {
		return l, err
	}
	for _, r := range rows {
		l.files[r[0]] = r
	}
	rawWhere, eventsWhere := "", " WHERE "+eventRetentionPredicateAt("ts", now)
	if where != "" {
		rawWhere = " WHERE file_id IN (SELECT file_id FROM " + c.db + ".files FINAL" + where + ")"
		eventsWhere = rawWhere + " AND (" + eventRetentionPredicateAt("ts", now) + ")"
	}
	rows, err = c.rows("SELECT file_id, count(), max(line), uniqExact(line) FROM " + c.db + ".raw" + rawWhere + " GROUP BY file_id")
	if err != nil {
		return l, err
	}
	for _, r := range rows {
		l.raw[r[0]] = r
	}
	rows, err = c.rows("SELECT file_id, count() FROM " + c.db + ".events" + eventsWhere + " GROUP BY file_id")
	if err != nil {
		return l, err
	}
	for _, r := range rows {
		l.events[r[0]] = r[1]
	}
	if rows, err = c.rows(linedQuery(c.db, where, now)); err != nil {
		return l, err
	}
	for _, r := range rows {
		l.lined[r[0]] = r
	}
	return l, nil
}

// look compares transcripts with what the database holds of them: those found wrong and how many have gone from disk.
func (l loadedFiles) look(paths []string) (found []wrong, gone int, err error) {
	for _, path := range paths {
		problem, err := l.checkFile(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			gone++
		case err != nil:
			return nil, 0, err
		case problem != "":
			found = append(found, wrong{path, problem})
		}
	}
	return found, gone, nil
}

// checkFile — the problem of one transcript, "" for none; os.ErrNotExist when its file is gone.
func (l loadedFiles) checkFile(path string) (string, error) {
	end, err := lastLineEnd(path)
	if err != nil {
		return unreadable(path, err)
	}
	r, ok := l.files[path]
	if !ok {
		return "missing\t" + path, nil
	}
	p := &fields{row: r}
	lines, dirty, evLines := p.int(3), p.int(4), p.int(5)
	switch {
	case p.err != nil:
		return "", fmt.Errorf("files: %w", p.err)
	case dirty != 0 || evLines < lines:
		return fmt.Sprintf("state\t%s\tdirty %d, events loaded up to line %d of %d", path, dirty, evLines, lines), nil
	case strconv.FormatInt(end, 10) != r[2]:
		return fmt.Sprintf("ingested\t%s\tfiles %s, complete lines end at %d", path, r[2], end), nil
	}
	id := r[1]
	raw, ok := l.raw[id]
	if !ok {
		raw = []string{id, "", ""}
	}
	if lines > 0 && (raw[1] != r[3] || raw[2] != r[3]) {
		return fmt.Sprintf("raw\t%s\t%d lines, raw has %s rows up to line %s", path, lines, raw[1], raw[2]), nil
	}
	n := 0
	if _, err := transcript.Read(path, nil, func(e transcript.Event) {
		if e.Line <= lines && eventRetained(e.Time, r[6], string(e.Role), l.now) {
			n++
		}
	}); err != nil {
		return unreadable(path, err)
	}
	events, ok := l.events[id]
	if !ok {
		events = "0"
	}
	if events != strconv.Itoa(n) {
		return fmt.Sprintf("events\t%s\tevents %s, transcript.Read %d", path, events, n), nil
	}
	if r, ok := l.lined[id]; ok {
		return fmt.Sprintf("event_lines\t%s\t%s lines, events has %s", path, r[1], r[2]), nil
	}
	return "", nil
}

// unreadable is the problem of a file that cannot be read; a file gone from disk is an error instead.
func unreadable(path string, err error) (string, error) {
	if errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return fmt.Sprintf("unreadable\t%s: %v", path, err), nil
}

// lastLineEnd — the offset after the last '\n' of the file, read from its end.
func lastLineEnd(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("last line: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("last line: %w", err)
	}
	buf := make([]byte, 64<<10)
	for end := st.Size(); end > 0; {
		from := max(end-int64(len(buf)), 0)
		b := buf[:end-from]
		if _, err := f.ReadAt(b, from); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			return from + int64(i) + 1, nil
		}
		end = from
	}
	return 0, nil
}

// materialize builds the text index of the events after a first load, waiting for the mutation to finish.
func (c *checker) materialize() error {
	ctx := context.Background()
	start := time.Now()
	if _, err := c.srv.query(ctx, "ALTER TABLE "+c.db+".events MATERIALIZE INDEX hay_ng", time.Minute); err != nil {
		return err
	}
	q := "SELECT count(), any(latest_fail_reason) FROM system.mutations WHERE database = '" + c.db + "' AND table = 'events' AND NOT is_done"
	for {
		rows, err := c.rows(q)
		if err != nil {
			return err
		}
		if len(rows) == 1 && rows[0][0] == "0" {
			break
		}
		if len(rows) == 1 && rows[0][1] != "" {
			return fmt.Errorf("materialize index: %s", shorten(rows[0][1], 300))
		}
		time.Sleep(5 * time.Second)
	}
	fmt.Fprintf(c.out, "materialize: index hay_ng of %s.events built in %s\n", c.db, time.Since(start).Round(time.Second))
	return nil
}
