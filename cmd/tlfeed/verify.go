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
	"strconv"
	"time"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
	"github.com/aiseeq/akit/transcriptdb"
)

// shownProblems — how many problem lines a check prints before it only counts them.
const shownProblems = 20

// The files a check finds wrong are looked at again, up to recheckFiles of them: a transcript grows and goes while
// the check walks the others. The loader is given recheckWaits seconds in all to catch up with them.
const (
	recheckFiles = 200
	recheckWaits = 60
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
	data, err := c.srv.query(context.Background(), q, 30*time.Minute)
	return tsvRows(data), err
}

// verify rebuilds n random files from raw and compares sha256 with the same bytes of the file on disk: the first
// ingested bytes, as a live file may have grown since. Their wait_calls rows are compared with what the same lines of
// raw give (verifyWaits), also when the file is gone from disk.
func (c *checker) verify(n int) (bool, error) {
	q := fmt.Sprintf("SELECT file_id, path, ingested, kind, ev_lines, gen FROM %s.files FINAL WHERE ingested > 0 ORDER BY cityHash64(file_id, %d) LIMIT %d FORMAT TabSeparated",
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
		if err := c.srv.post(context.Background(), fmt.Sprintf("SELECT raw FROM %s.raw WHERE file_id = %s ORDER BY line FORMAT LineAsString", c.db, id), nil, nil, h, 30*time.Minute); err != nil {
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
// complete line, raw holds each of its lines once, and events has as many events as transcript.Read gives for those
// lines. Codex roots that cannot be read fail the check: the loader would not see their transcripts either.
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
	files, err := c.rows("SELECT path, file_id, ingested, lines, dirty, ev_lines, kind FROM " + c.db + ".files FINAL FORMAT TabSeparated")
	if err != nil {
		return false, err
	}
	raw, err := c.rows("SELECT file_id, count(), max(line), uniqExact(line) FROM " + c.db + ".raw GROUP BY file_id FORMAT TabSeparated")
	if err != nil {
		return false, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	if c.now != nil {
		now = c.now().UTC().Truncate(time.Second)
	}
	events, err := c.rows("SELECT file_id, count() FROM " + c.db + ".events WHERE " + eventRetentionPredicateAt("ts", now) + " GROUP BY file_id FORMAT TabSeparated")
	if err != nil {
		return false, err
	}
	byPath := map[string][]string{}
	for _, r := range files {
		byPath[r[0]] = r
	}
	rawOf := map[string][2]string{}
	for _, r := range raw {
		rawOf[r[0]] = [2]string{r[1], r[2]}
		if r[1] != r[3] {
			c.problem("raw\tfile_id %s\t%s rows of %s lines: a line is there twice", r[0], r[1], r[3])
		}
	}
	evOf := map[string]string{}
	for _, r := range events {
		evOf[r[0]] = r[1]
	}
	var suspects []suspect
	gone := 0
	for _, s := range srcs {
		problem := ""
		if r, ok := byPath[s.Path]; ok {
			problem, err = checkFile(s.Path, r, rawOf[r[1]], evOf[r[1]], now)
		} else {
			problem = "missing\t" + s.Path
			_, err = os.Stat(s.Path)
		}
		switch {
		case errors.Is(err, os.ErrNotExist):
			gone++
		case err != nil:
			return false, err
		case problem != "":
			suspects = append(suspects, suspect{s.Path, problem})
		}
	}
	goneSince, err := c.recheckAll(suspects, now)
	if err != nil {
		return false, err
	}
	gone += goneSince
	fmt.Fprintf(c.out, "check: %d transcripts: ok=%d problems=%d", len(srcs), len(srcs)-c.bad-gone, c.bad)
	if gone > 0 {
		fmt.Fprintf(c.out, " gone=%d", gone)
	}
	if n := len(suspects) - recheckFiles; n > 0 {
		fmt.Fprintf(c.out, " not-rechecked=%d", n)
	}
	fmt.Fprintln(c.out)
	return c.bad == 0, nil
}

// suspect is a transcript whose first look found a problem.
type suspect struct{ path, problem string }

// recheckAll reports the problems that stay after a second look and returns how many of the files have gone from disk.
func (c *checker) recheckAll(suspects []suspect, now time.Time) (gone int, err error) {
	waits := recheckWaits
	for i, s := range suspects {
		if i < recheckFiles {
			s.problem, err = c.recheck(s.path, s.problem, &waits, now)
		}
		switch {
		case errors.Is(err, os.ErrNotExist):
			gone++
		case err != nil:
			return 0, err
		case s.problem != "":
			c.problem("%s", s.problem)
		}
	}
	return gone, nil
}

// recheck looks again at a transcript with a problem and returns the problem that stays, "" for none. The end of the
// file is taken before its files row, and raw and events only up to the lines of the row: neither a line written nor
// one loaded meanwhile makes a difference.
func (c *checker) recheck(path, problem string, waits *int, now time.Time) (string, error) {
	for {
		end, err := lastLineEnd(path)
		if err != nil {
			return unreadable(path, err)
		}
		files, err := c.rows("SELECT path, file_id, ingested, lines, dirty, ev_lines, kind FROM " + c.db + ".files FINAL WHERE path = " +
			transcriptdb.Quote(path) + " FORMAT TabSeparated")
		if err != nil {
			return "", err
		}
		if len(files) == 1 && stateProblem(path, files[0], end) == "" {
			r := files[0]
			lines := " WHERE file_id = " + r[1] + " AND line <= " + r[3]
			raw, err := c.rows("SELECT count(), max(line) FROM " + c.db + ".raw" + lines + " FORMAT TabSeparated")
			if err != nil {
				return "", err
			}
			events, err := c.rows("SELECT count() FROM " + c.db + ".events" + lines + " AND " + eventRetentionPredicateAt("ts", now) + " FORMAT TabSeparated")
			if err != nil {
				return "", err
			}
			return contentProblem(path, r, [2]string{raw[0][0], raw[0][1]}, events[0][0], now)
		}
		if *waits == 0 {
			return problem, nil
		}
		*waits--
		if c.sleep != nil {
			c.sleep(time.Second)
		} else {
			time.Sleep(time.Second)
		}
	}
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
	q := "SELECT count(), any(latest_fail_reason) FROM system.mutations WHERE database = '" + c.db + "' AND table = 'events' AND NOT is_done FORMAT TabSeparated"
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

// checkFile — one transcript against its files row r, its raw rows (count, max line) and its event count: its problem,
// "" for none, or os.ErrNotExist when its file is gone.
func checkFile(path string, r []string, raw [2]string, events string, now time.Time) (string, error) {
	end, err := lastLineEnd(path)
	if err != nil {
		return unreadable(path, err)
	}
	if problem := stateProblem(path, r, end); problem != "" {
		return problem, nil
	}
	return contentProblem(path, r, raw, events, now)
}

// stateProblem — what the files row r lacks of the transcript whose last complete line ends at end.
func stateProblem(path string, r []string, end int64) string {
	p := &fields{row: r}
	lines, dirty, evLines := p.int(3), p.int(4), p.int(5)
	switch {
	case p.err != nil:
		return fmt.Sprintf("state\t%s\tfiles: %v", path, p.err)
	case dirty != 0 || evLines < lines:
		return fmt.Sprintf("state\t%s\tdirty %d, events loaded up to line %d of %d", path, dirty, evLines, lines)
	case strconv.FormatInt(end, 10) != r[2]:
		return fmt.Sprintf("ingested\t%s\tfiles %s, complete lines end at %d", path, r[2], end)
	}
	return ""
}

// contentProblem compares the raw rows and the events of the lines the files row r counts with the transcript.
func contentProblem(path string, r []string, raw [2]string, events string, now time.Time) (string, error) {
	lines, err := strconv.Atoi(r[3])
	if err != nil {
		return "", fmt.Errorf("files: %w", err)
	}
	if lines > 0 && raw != [2]string{r[3], r[3]} {
		return fmt.Sprintf("raw\t%s\t%d lines, raw has %s rows up to line %s", path, lines, raw[0], raw[1]), nil
	}
	n := 0
	if _, err := transcript.Read(path, nil, func(e transcript.Event) {
		if e.Line <= lines && eventRetained(e.Time, r[6], string(e.Role), now) {
			n++
		}
	}); err != nil {
		return unreadable(path, err)
	}
	if events == "" {
		events = "0"
	}
	if events != strconv.Itoa(n) {
		return fmt.Sprintf("events\t%s\tevents %s, transcript.Read %d", path, events, n), nil
	}
	return "", nil
}
