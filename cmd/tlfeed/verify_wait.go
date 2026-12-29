package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
)

// waitCounts — what verifyWaits found over the files it was given.
type waitCounts struct {
	files, rows, bad int
	none, changed    int // files without rows of this version; files whose rows were being replaced during the look
}

// waitKey — the place of a wait_calls row in its file.
type waitKey struct {
	line int
	seq  string
	rec  string
}

// waitSelect — the columns verifyWaits reads; the times are in milliseconds, with their nanoseconds past them last.
// The generation is not compared: a row of another one is no problem, a reader leaves it out.
const waitSelect = "ver, line, seq, rec, toUnixTimestamp64Milli(ts), toUnixTimestamp64Milli(started), call_id, message_id, who, " +
	"sidechain, bg, poll, running, session, command, err_text, ts_ns, started_ns"

// waitSubMS — the place in waitSelect of ts_ns; started_ns follows it.
const waitSubMS = 16

// verifyWaits compares the wait_calls rows of one file, its lines up to evLines, with what transcript.Read makes of the
// lines raw has of it. Rows come only with the lines loaded since the table is there, so a file without rows of this
// version and the lines before its first such row are no problem, nor is a row stored in another version. Rows near the
// end of retention are left out on both sides. A file that got a new generation meanwhile is left out: its rows were
// being replaced.
func (c *checker) verifyWaits(n *waitCounts, id, path string, evLines int, gen string) error {
	now := c.waitNow()
	found, stored, err := c.waitProblems(id, path, evLines, now)
	if err != nil {
		return err
	}
	if stored == 0 {
		n.none++
		return nil
	}
	if len(found) > 0 {
		same, err := c.rows(fmt.Sprintf("SELECT count() FROM %s.files FINAL WHERE file_id = %s AND gen = %s", c.db, id, gen))
		if err != nil {
			return err
		}
		if len(same) == 0 || same[0][0] == "0" {
			n.changed++
			return nil
		}
	}
	n.files++
	n.rows += stored
	n.bad += len(found)
	for _, f := range found {
		c.problem("wait_calls\t%s\t%s", path, shorten(f, 400))
	}
	return nil
}

// waitNow — the time retention is counted from, to the second.
func (c *checker) waitNow() time.Time {
	now := time.Now()
	if c.now != nil {
		now = c.now()
	}
	return now.UTC().Truncate(time.Second)
}

// waitProblems — in order, how the wait_calls rows of one file, of every generation, its lines up to evLines and within retention
// as of now, differ from what raw gives; stored — the rows of this version compared, none when there are none to
// compare.
func (c *checker) waitProblems(id, path string, evLines int, now time.Time) (found []string, stored int, err error) {
	rows, err := c.rows(fmt.Sprintf("SELECT %s FROM %s.wait_calls WHERE file_id = %s AND line <= %d AND %s",
		waitSelect, c.db, id, evLines, eventWithinRetentionAt("ts", now, eventUsageRebuildDays)))
	if err != nil {
		return nil, 0, err
	}
	got, others := map[waitKey][]string{}, map[waitKey]bool{}
	first := evLines + 1
	for _, r := range rows {
		p := &fields{row: r}
		k := waitKey{line: p.int(1), seq: p.field(2), rec: p.field(3)}
		w := fmt.Sprintf("%s %s %q %q %q %s %s %s %s %q %q %q %s %s", p.field(4), p.field(5), p.field(6), p.field(7), p.field(8),
			p.field(9), p.field(10), p.field(11), p.field(12), p.field(13), p.field(14), p.field(15), p.field(waitSubMS), p.field(waitSubMS+1))
		if p.err != nil {
			return nil, 0, fmt.Errorf("wait_calls: %w", p.err)
		}
		if r[0] != strconv.Itoa(waitrec.Version) {
			others[k] = true
			continue
		}
		got[k] = append(got[k], w)
		first = min(first, k.line)
		stored++
	}
	if len(got) == 0 {
		return nil, 0, nil
	}
	want, err := c.rawWaits(id, path, evLines, now)
	if err != nil {
		return nil, 0, err
	}
	for k, w := range want {
		switch g := got[k]; {
		case len(g) > 0:
			slices.Sort(g)
			slices.Sort(w)
			if !slices.Equal(g, w) {
				found = append(found, fmt.Sprintf("line %d seq %s %s: rows %q, raw gives %q", k.line, k.seq, k.rec, g, w))
			}
		case k.line >= first && !others[k]:
			found = append(found, fmt.Sprintf("line %d seq %s %s: no row", k.line, k.seq, k.rec))
		}
	}
	for k := range got {
		if len(want[k]) == 0 {
			found = append(found, fmt.Sprintf("line %d seq %s %s: a row raw does not give", k.line, k.seq, k.rec))
		}
	}
	slices.Sort(found)
	return found, stored, nil
}

// rawWaits — the wait_calls rows the lines of raw up to evLines give, by place in the file, within retention as of now.
// It gives the fields of a record as the server prints them for waitSelect, without waitRow: that one is under the check.
func (c *checker) rawWaits(id, path string, evLines int, now time.Time) (map[waitKey][]string, error) {
	want := map[waitKey][]string{}
	ms := func(t time.Time) int64 { return min(max(t.UnixMilli(), 0), maxMS.UnixMilli()) } // a zero time is before the epoch too
	add := func(w waitrec.Record, seq int, rec string) {
		if w.Time.Truncate(time.Second).Add(time.Duration(eventUsageRebuildDays) * 24 * time.Hour).After(now) {
			k := waitKey{line: w.Line, seq: strconv.Itoa(min(seq, 65535)), rec: rec}
			want[k] = append(want[k], fmt.Sprintf("%d %d %q %q %q %t %t %t %t %q %q %q %d %d", ms(w.Time), ms(w.Started), w.CallID, w.MessageID, w.Who,
				w.Sidechain, w.BG, w.Poll, w.Running, w.Session, w.Command, w.ErrText, subMS(w.Time), subMS(w.Started)))
		}
	}
	line, seq := 0, 0
	event := func(e transcript.Event) {
		if e.Line != line {
			line, seq = e.Line, 0
		}
		if e.Role == transcript.Cmd || e.Role == transcript.Out {
			add(waitrec.FromEvent(e), seq, string(e.Role))
		}
		seq++
	}
	var done func(transcript.CodexCommandResult)
	if waitrec.IsRollout(path) {
		done = func(r transcript.CodexCommandResult) {
			if w, ok := waitrec.Stored(r); ok {
				add(w, 0, "done")
			}
		}
	}
	q := fmt.Sprintf("SELECT line, raw FROM %s.raw WHERE file_id = %s AND line <= %d ORDER BY line", c.db, id, evLines)
	raw := &rawLines{post: func(w io.Writer) error {
		return c.srv.eachTSV(context.Background(), q, 30*time.Minute, nil, func(row []string) error {
			if len(row) != 2 {
				return fmt.Errorf("raw row with %d fields", len(row))
			}
			_, err := io.WriteString(w, row[1]+"\n")
			return err
		})
	}}
	defer raw.close()
	if _, err := transcript.ReadReaderWithCodexCommandsDiscardOutput(path, raw, event, done); err != nil {
		return nil, fmt.Errorf("wait rows of file_id %s from raw: %w", id, err)
	}
	return want, nil
}

// rawLines reads the answer of a query as it comes. The reader of a rollout looks through its start, then reads it
// anew: for that the query is sent again, so no copy of the lines is kept.
type rawLines struct {
	post func(io.Writer) error
	pr   *io.PipeReader
}

func (r *rawLines) Read(p []byte) (int, error) {
	if r.pr == nil {
		pr, pw := io.Pipe()
		go r.send(pw)
		r.pr = pr
	}
	return r.pr.Read(p)
}

// send — an error of the query is the error of the next Read.
func (r *rawLines) send(pw *io.PipeWriter) error { return pw.CloseWithError(r.post(pw)) }

func (r *rawLines) Seek(offset int64, whence int) (int64, error) {
	if offset != 0 || whence == io.SeekEnd || whence == io.SeekCurrent && r.pr != nil {
		return 0, errors.New("raw lines: only to the start")
	}
	if whence == io.SeekStart {
		r.close()
	}
	return 0, nil
}

func (r *rawLines) close() {
	if r.pr != nil {
		_ = r.pr.Close() // the query ends at its next write
		r.pr = nil
	}
}
