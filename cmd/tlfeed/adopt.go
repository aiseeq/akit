package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript/waitrec"
)

// adoptBudget — how long one pass compares wait_calls rows of other generations with raw: files are taken while it
// lasts, one at least, so the passes that follow the new lines stay short.
var adoptBudget = 500 * time.Millisecond

// A reader takes the wait_calls rows of the generation of the file only. Rows of another one are left by a loader that
// wrote no generation (the column default), or kept by a purge after a stop in the middle of a batch: their lines may
// say other things now. The loader compares such rows with what raw gives, as --verify does, and copies those that
// agree into the generation of the file; then the rows of other generations of the file go. A file whose rows
// disagree keeps only the rows of its generation, and a reader reads its lines. The rows of other generations go in one
// delete once the queue is empty: a delete costs the server about as much for one file as for hundreds. A run stopped
// before it leaves them beside the copies; the next start queues the file again, finds each row twice, and drops those
// of other generations, the copies staying.

// findAdopt queues the files that have wait_calls rows of another generation than their files row, the newest first.
func (l *loader) findAdopt() error {
	var rows [][]string
	if err := l.retry("find wait_calls rows of other generations", func() error {
		data, err := l.srv.query(context.Background(), fmt.Sprintf("SELECT file_id, gen, count() FROM %s.wait_calls GROUP BY file_id, gen FORMAT TabSeparated", l.cfg.db), 10*time.Minute)
		rows = tsvRows(data)
		return err
	}); err != nil {
		return err
	}
	byID := make(map[uint64]*file, len(l.all))
	for _, f := range l.all {
		byID[f.id] = f
	}
	queued := map[uint64]bool{}
	unknown := 0
	for _, r := range rows {
		p := &fields{row: r}
		id, gen, n := p.uint(0), p.uint(1), p.int(2)
		if p.err != nil {
			return fmt.Errorf("wait_calls generations: %w", p.err)
		}
		f := byID[id]
		switch {
		case f == nil:
			unknown += n
		case gen != f.gen && !queued[id]:
			queued[id] = true
			l.adopt = append(l.adopt, f)
		}
	}
	slices.SortStableFunc(l.adopt, func(a, b *file) int { return b.last.Compare(a.last) })
	if len(l.adopt) > 0 || unknown > 0 {
		l.logf("wait_calls: %d file(s) have rows of another generation, compared with raw for %s a pass; %d row(s) of no known file", len(l.adopt), adoptBudget, unknown)
	}
	return nil
}

// adoptWaits takes the queued files in turn while budget lasts (0: all of them): rows that agree with raw
// get the generation of the file; once the queue is empty the rows of other generations of the files taken go. A file
// whose rows cannot be compared (the server did not give them or raw) keeps them until the next start.
func (l *loader) adoptWaits(budget time.Duration) error {
	if len(l.adopt) == 0 {
		return nil
	}
	start := l.now()
	c := &checker{srv: l.srv, db: l.cfg.db, home: l.cfg.home, out: io.Discard, now: l.now}
	now := c.waitNow()
	var agree, all []*file
	var spent int64
	for taken := 0; len(l.adopt) > 0 && (budget <= 0 || taken == 0 || l.now().Sub(start) < budget); taken++ {
		select {
		case <-l.stop:
			return errStopped
		default:
		}
		f := l.adopt[0]
		l.adopt = l.adopt[1:]
		spent += f.ack.ingested
		found, _, err := c.waitProblems(strconv.FormatUint(f.id, 10), f.src.Path, f.ack.evLines, now)
		switch {
		case err != nil:
			l.logf("wait_calls of %s: rows of another generation kept till the next start: %v", f.src.Path, err)
			continue
		case len(found) > 0:
			l.logf("wait_calls of %s: %d row(s) disagree with raw, rows of another generation dropped; first: %s", f.src.Path, len(found), shorten(found[0], 300))
		default:
			agree = append(agree, f)
		}
		all = append(all, f)
	}
	for part := range slices.Chunk(agree, filesBatch) { // each file adds its id, generation and lines to the query
		l.beforeAdoptWrite("copy")
		if err := l.write("copy wait_calls rows into the generation of their file", l.adoptCopy(part, now), url.Values{
			"insert_deduplication_token": {adoptToken(part, start)}, "async_insert": {"0"}}); err != nil {
			return err
		}
	}
	l.adopted = append(l.adopted, all...)
	l.logf("wait_calls: %d file(s) of %d MiB compared in %.3fs: %d agree, %d dropped; %d left", len(all), spent>>20,
		l.now().Sub(start).Seconds(), len(agree), len(all)-len(agree), len(l.adopt))
	if len(l.adopt) > 0 || len(l.adopted) == 0 {
		return nil
	}
	start = l.now()
	n := len(l.adopted)
	for len(l.adopted) > 0 {
		part := l.adopted[:min(len(l.adopted), filesBatch)]
		l.beforeAdoptWrite("delete")
		if err := l.write("delete wait_calls rows of other generations", fmt.Sprintf("DELETE FROM %s.wait_calls WHERE %s AND %s",
			l.cfg.db, adoptOther(part), l.genIs(part...)), nil); err != nil {
			return err
		}
		l.adopted = l.adopted[len(part):]
	}
	l.logf("wait_calls: rows of other generations of %d file(s) deleted in %.3fs", n, l.now().Sub(start).Seconds())
	return nil
}

// adoptOther — the condition of the rows of files of another generation than theirs.
func adoptOther(files []*file) string {
	ids, gens := make([]string, len(files)), make([]string, len(files))
	for i, f := range files {
		ids[i], gens[i] = strconv.FormatUint(f.id, 10), strconv.FormatUint(f.gen, 10)
	}
	list := strings.Join(ids, ",")
	return fmt.Sprintf("file_id IN (%s) AND gen != transform(file_id, [%s], [%s], toUInt64(0))", list, list, strings.Join(gens, ","))
}

// adoptCopy — the insert of the rows of files compared: of this version, of their lines up to evLines, within retention
// as of now, as the generation of their file.
func (l *loader) adoptCopy(files []*file, now time.Time) string {
	ids, lines := make([]string, len(files)), make([]string, len(files))
	for i, f := range files {
		ids[i], lines[i] = strconv.FormatUint(f.id, 10), strconv.Itoa(f.ack.evLines)
	}
	columns := strings.Split(waitColumns, ", ")
	selected := slices.Clone(columns)
	gens := make([]string, len(files))
	for i, f := range files {
		gens[i] = strconv.FormatUint(f.gen, 10)
	}
	selected[slices.Index(selected, "gen")] = fmt.Sprintf("transform(file_id, [%s], [%s], toUInt64(0))", strings.Join(ids, ","), strings.Join(gens, ","))
	return fmt.Sprintf("INSERT INTO %s.wait_calls (%s) SELECT %s FROM %s.wait_calls WHERE %s AND ver = %d AND line <= transform(file_id, [%s], [%s], toUInt64(0)) AND %s AND %s",
		l.cfg.db, waitColumns, strings.Join(selected, ", "), l.cfg.db, adoptOther(files), waitrec.Version, strings.Join(ids, ","), strings.Join(lines, ","),
		eventWithinRetentionAt("ts", now, eventUsageRebuildDays), l.genIs(files...))
}

// adoptToken — the same copy sent again is one insert; a copy of a later pass is another one, of the same files too.
func adoptToken(files []*file, at time.Time) string {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d;", at.UnixNano())
	for _, f := range files {
		fmt.Fprintf(h, "%d:%d:%d,", f.id, f.gen, f.ack.evLines)
	}
	return fmt.Sprintf("adopt:%x", h.Sum64())
}

func (l *loader) beforeAdoptWrite(stmt string) {
	if l.adoptHook != nil {
		l.adoptHook(stmt)
	}
}
