package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// usage_log (ddl.go) is kept by reconciling: for each key (session, reply_id, request_id) whose lines came since the
// last time, the target — the row of usage with the most out_tok, a tie decided by (out_tok, in_tok, cache_read,
// cache_write, ts, file_id) — minus what the log already sums for the key, by label set. A set whose difference is not
// zero becomes a row: a repeat or a copy gives nothing, a key whose labels changed gives a minus with the old labels and
// a plus with the new ones, a key gone from usage (a rewound file) gives the minus. All rows of one reconcile go in one
// insert with one seq, larger than every seq before it.

const (
	// logFiles and logLines bound one reconcile: the files it lists (its query names each) and the lines whose keys it
	// looks up; a file with more lines goes alone.
	logFiles = 500
	logLines = 50000
	// logEvery — the least time between two reconciles of the loader that follows the files. A reconcile costs about the
	// same for two files and for ten, and the readers of usage_log come every few minutes.
	logEvery = 2 * time.Minute
	// logDays — the keys of replies older than this are left alone: usage_log keeps its rows 100 days from when
	// they were written, and a reply older than that may have none left to take back.
	logDays = 99
	// logSlack — how far from the times of the keys of a reconcile their other rows may lie: the rows of one reply
	// and its copies keep its time, the parts of one reply are seconds apart.
	logSlack = "INTERVAL 2 HOUR"
)

// logColumns — the columns a reconcile writes, the rest take their defaults.
const logColumns = "seq, kind, file_id, line, ts, session, reply_id, request_id, model, fast, geo, cwd, account, prompt_id, " +
	"d_in, d_out, d_cr, d_cw, d_cw5m, d_cw1h, used1, win1, reset1, used2, win2, reset2, plan"

// logLabels — what tells two rows of one key apart in the log: a minus carries the labels of the plus it takes back.
const logLabels = "session, reply_id, request_id, ts, file_id, line, model, fast, geo, cwd, account, prompt_id"

// logPending — the files whose lines usage_log has not taken all of, or that were loaded anew.
func (l *loader) logPending() []*file {
	var out []*file
	for _, f := range l.all {
		if f.id != 0 && (f.ulLines < f.evLines || f.ulSweep) {
			out = append(out, f)
		}
	}
	return out
}

// logPortion — the first files of fs one reconcile takes.
func logPortion(fs []*file) []*file {
	n, lines := 0, 0
	for n < len(fs) && n < logFiles {
		add := fs[n].evLines - min(fs[n].ulLines, fs[n].evLines)
		if n > 0 && lines+add > logLines {
			break
		}
		lines += add
		n++
	}
	return fs[:n]
}

// settle sends the batch and, once logEvery has passed since the last time, brings usage_log up to the loaded
// lines: the first portion goes with the batch, so its clean files rows record it; the rest record theirs in rows of
// their own.
func (l *loader) settle() error {
	if l.now().Sub(l.logAt) < l.cfg.logEvery {
		return l.flush()
	}
	pending := l.logPending()
	if len(pending) == 0 {
		return l.flush()
	}
	l.logAt = l.now()
	first := logPortion(pending)
	l.batch.log = first
	if err := l.flush(); err != nil {
		return err
	}
	for rest := pending[len(first):]; len(rest) > 0; {
		part := logPortion(rest)
		rest = rest[len(part):]
		if err := l.reconcile(part); err != nil {
			return err
		}
		if err := l.storeFilesKeepSize(part, gensOf(part)); err != nil {
			return err
		}
		for _, f := range part {
			f.commit()
		}
	}
	return nil
}

// reconcileBatch reconciles the files settle gave the batch, after its events, and adds them to the batch for its clean
// files rows. It comes after the dirty rows: a file of the reconcile alone has nothing past its stored lines to delete
// at a start.
func (l *loader) reconcileBatch() error {
	b := &l.batch
	if len(b.log) == 0 {
		return nil
	}
	if err := l.reconcile(b.log); err != nil {
		return err
	}
	for _, f := range b.log {
		b.touch(f)
	}
	return nil
}

// reconcile writes the changes of the keys of the lines of fs past ulLines, and of every key the log has for the
// files loaded anew; then the files have their lines taken. The insert has a token of its seq: a repeat the server
// already took is dropped.
func (l *loader) reconcile(fs []*file) error {
	if len(fs) == 0 {
		return nil
	}
	seq := l.nextVer()
	keys, limits := fileKeys(l.cfg.db, fs)
	if err := l.write("reconcile usage_log", reconcileSQL(l.cfg.db, seq, keys, limits), logSettings(seq)); err != nil {
		return err
	}
	for _, f := range fs {
		f.ulLines, f.ulSweep = f.evLines, false
	}
	return nil
}

// logSettings — the settings of a reconcile of seq: its token, and one insert thread, so its rows come in one block.
func logSettings(seq uint64) url.Values {
	return url.Values{"insert_deduplication_token": {fmt.Sprintf("ulog:v%d", seq)}, "async_insert": {"0"},
		"max_insert_threads": {"1"}}
}

// fileKeys — the keys of a reconcile of fs, as a query of (session, reply_id, request_id, ts), and the condition on
// events of the Codex rate limit points it copies: the lines past ulLines, and every key the log has for a file
// loaded anew. For multiple ranges, keeping the key condition on file_id and checking the line bounds against a tuple
// array avoids expanding the primary-key condition into a large OR tree.
func fileKeys(db string, fs []*file) (keys, limits string) {
	var ranges, tuples, ids, sweep []string
	seenIDs := make(map[uint64]bool)
	for _, f := range fs {
		if from := min(f.ulLines, f.evLines); from < f.evLines {
			ranges = append(ranges, fmt.Sprintf("(file_id = %d AND line > %d AND line <= %d)", f.id, from, f.evLines))
			tuples = append(tuples, fmt.Sprintf("(%d, %d, %d)", f.id, from, f.evLines))
			if !seenIDs[f.id] {
				seenIDs[f.id] = true
				ids = append(ids, strconv.FormatUint(f.id, 10))
			}
		}
		if f.ulSweep {
			sweep = append(sweep, strconv.FormatUint(f.id, 10))
		}
	}
	lines := "0"
	if len(ranges) == 1 {
		lines = strings.Join(ranges, " OR ")
	} else if len(ranges) > 1 {
		lines = fmt.Sprintf("file_id IN (%s) AND arrayExists(x -> file_id = x.1 AND line > x.2 AND line <= x.3, [%s])",
			strings.Join(ids, ", "), strings.Join(tuples, ", "))
	}
	keys = fmt.Sprintf("SELECT usage_session AS session, reply_id, request_id, ts FROM %s.events "+
		"WHERE (reply_id != '' OR request_id != '') AND (%s) AND ts > since", db, lines)
	if len(sweep) > 0 {
		keys += fmt.Sprintf(" UNION ALL SELECT session, reply_id, request_id, ts FROM %s.usage_log "+
			"WHERE file_id IN (%s) AND (reply_id != '' OR request_id != '') AND ts > since", db, strings.Join(sweep, ","))
	}
	return keys, lines
}

// reconcileSQL — the insert of one reconcile under seq: keys gives (session, reply_id, request_id, ts) and may use
// since, the oldest reply time it takes; limits — the condition on events of the rate limit points it copies.
// It writes nothing once the log has a row of seq or a later one: a repeat of it whose first try the server took, or a
// reconcile of a stopped loader that reaches the server after the next start wrote its own — its rows would come
// after a reader has passed their seq. The keys are read once, into an array: the window of reply times and both
// lookups take them from it. Every column of its first SELECT has a name of its own: the outer SELECT * takes
// the columns of the union by name, and two of one name would both take the first.
func reconcileSQL(db string, seq uint64, keys, limits string) string {
	inKeys := "(session, reply_id, request_id) IN (SELECT (x.1, x.2, x.3) FROM (SELECT arrayJoin(keys) AS x)) AND ts BETWEEN win.1 AND win.2"
	return fmt.Sprintf(`INSERT INTO %[1]s.usage_log (%[2]s)
WITH now() - INTERVAL %[3]d DAY AS since,
    (SELECT groupArray((session, reply_id, request_id, ts)) FROM (%[4]s)) AS keys,
    (arrayMin(x -> x.4, keys) - %[5]s, arrayMax(x -> x.4, keys) + %[5]s) AS win,
    (SELECT count() FROM %[1]s.usage_log WHERE seq >= %[6]d) = 0 AS latest
SELECT * FROM (
    SELECT %[6]d AS seq, 'usage' AS kind, file_id, line, ts, session, reply_id, request_id, model, fast, geo, cwd, account, prompt_id,
        sum(i) AS d_in, sum(o) AS d_out, sum(cr) AS d_cr, sum(cw) AS d_cw, sum(w5) AS d_cw5m, sum(w1) AS d_cw1h,
        toFloat32(0) AS used1, toUInt32(0) AS win1, toDateTime(0) AS reset1, toFloat32(0) AS used2, toUInt32(0) AS win2,
        toDateTime(0) AS reset2, '' AS plan
    FROM (
        SELECT session, reply_id, request_id, r.1 AS ts, r.2 AS file_id, r.3 AS line, r.4 AS model, r.5 AS fast, r.6 AS geo,
            r.7 AS cwd, r.8 AS account, r.9 AS prompt_id, toInt64(r.10) AS i, toInt64(r.11) AS o, toInt64(r.12) AS cr,
            toInt64(r.13) AS cw, toInt64(r.14) AS w5, toInt64(r.15) AS w1
        FROM (
            SELECT session, reply_id, request_id,
                argMax((ts, file_id, line, model, fast, geo, cwd, account, prompt_id,
                        in_tok, out_tok, cache_read, cache_write, cache_write_5m, cache_write_1h),
                    (out_tok, in_tok, cache_read, cache_write, ts, file_id)) AS r
            FROM %[1]s.usage
            WHERE %[7]s
            GROUP BY session, reply_id, request_id
        )
        WHERE ts > since
        UNION ALL
        SELECT %[8]s, -sum(d_in), -sum(d_out), -sum(d_cr), -sum(d_cw), -sum(d_cw5m), -sum(d_cw1h)
        FROM %[1]s.usage_log
        WHERE %[7]s AND ts > since
        GROUP BY %[8]s
    )
    GROUP BY %[8]s
    HAVING d_in != 0 OR d_out != 0 OR d_cr != 0 OR d_cw != 0 OR d_cw5m != 0 OR d_cw1h != 0
    UNION ALL
    SELECT %[6]d, 'limit', file_id, line, ts, usage_session, '', '', model, fast, geo, cwd, account, prompt_id, 0, 0, 0, 0, 0, 0,
        toFloat32OrZero(p[1]), toUInt32OrZero(p[2]), toDateTime(toUInt32OrZero(p[3])),
        toFloat32OrZero(p[4]), toUInt32OrZero(p[5]), toDateTime(toUInt32OrZero(p[6])), arrayStringConcat(arraySlice(p, 7), '|')
    FROM (SELECT *, splitByChar('|', limits) AS p FROM %[1]s.events WHERE limits != '' AND (%[9]s))
)
WHERE latest`, db, logColumns, logDays, keys, logSlack, seq, inKeys, logLabels, limits)
}

// fillLog reconciles every key of usage within logDays, an hour of reply times at a time from the oldest, at most
// rate hours a second: the log of the lines loaded before it. It runs under the loader lock, so no reconcile of a
// loader runs beside it; the events of those lines have no rate limits, so it copies no limit points.
func (l *loader) fillLog(rate int) (hours int, err error) {
	if err := l.lock(); err != nil {
		return 0, err
	}
	if err := l.ensureSchema(); err != nil {
		return 0, err
	}
	if err := l.loadKnown(); err != nil {
		return 0, err
	}
	now := l.now().UTC()
	from := now.Add(-logDays * 24 * time.Hour)
	var oldest int64
	if err := l.retry("read the oldest reply", func() error {
		data, err := l.srv.query(context.Background(), fmt.Sprintf("SELECT toUnixTimestamp(min(ts)) FROM %s.usage WHERE ts > now() - INTERVAL %d DAY",
			l.cfg.db, logDays), 10*time.Minute)
		if err != nil {
			return err
		}
		oldest, err = strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		return err
	}); err != nil {
		return 0, err
	}
	if t := time.Unix(oldest, 0).UTC(); t.After(from) {
		from = t
	}
	for at := from.Truncate(time.Hour); at.Before(now); at = at.Add(time.Hour) {
		began := time.Now()
		keys := fmt.Sprintf("SELECT session, reply_id, request_id, ts FROM %s.usage "+
			"WHERE ts >= toDateTime64('%s', 3, 'UTC') AND ts < toDateTime64('%s', 3, 'UTC') AND ts > since",
			l.cfg.db, at.Format(time.DateTime), at.Add(time.Hour).Format(time.DateTime))
		seq := l.nextVer()
		if err := l.write("fill usage_log", reconcileSQL(l.cfg.db, seq, keys, "0"), logSettings(seq)); err != nil {
			return hours, err
		}
		hours++
		select {
		case <-l.stop:
			return hours, errStopped
		case <-time.After(time.Until(began.Add(time.Second / time.Duration(max(rate, 1))))):
		}
	}
	return hours, nil
}

// readLogSeq raises the write order of the loader above every seq in usage_log: a reconcile of this run comes after
// every one before it even if the clock went back.
func (l *loader) readLogSeq() error {
	q := fmt.Sprintf("SELECT max(seq) FROM %s.usage_log", l.cfg.db)
	return l.retry("read the last seq of usage_log", func() error {
		data, err := l.srv.query(context.Background(), q, 10*time.Minute)
		if err != nil {
			return err
		}
		seq, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		if err != nil {
			return fmt.Errorf("max(seq) %q: %w", strings.TrimSpace(string(data)), err)
		}
		l.ver = max(l.ver, seq)
		return nil
	})
}
