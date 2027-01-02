package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ulog builds synthetic Claude transcripts: turns with streamed replies (the parts of one reply share its id and
// grow its output) at times relative to now, so the replies fall inside the days usage_log takes.
type ulog struct {
	base time.Time
	n    int
}

func (u *ulog) at(minutes int) string {
	return u.base.Add(time.Duration(minutes) * time.Minute).Format("2006-01-02T15:04:05.000Z")
}

func (u *ulog) prompt(id string, minutes int) string {
	return fmt.Sprintf(`{"parentUuid":null,"isSidechain":false,"promptId":%q,"type":"user","timestamp":%q,"cwd":"/w/a","message":{"role":"user","content":"q"}}`+"\n",
		id, u.at(minutes))
}

// part — one record of reply id: its model and tokens so far.
func (u *ulog) part(id, model string, minutes, in, out, cr, cw int) string {
	u.n++
	return fmt.Sprintf(`{"type":"assistant","requestId":"req-%s","timestamp":%q,"cwd":"/w/a","message":{"id":%q,"model":%q,"content":[{"type":"text","text":"t%d"}],`+
		`"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":0}}}}`+"\n",
		id, u.at(minutes), id, model, u.n, in, out, cr, cw, cw)
}

// logGroups — the rows of usage_log by key and labels whose sums are not zero, as text, in order.
func logGroups(t *testing.T, srv *server, db string) string {
	t.Helper()
	return query(t, srv, fmt.Sprintf(`SELECT %[2]s, sum(d_in) a, sum(d_out) b, sum(d_cr) c, sum(d_cw) d, sum(d_cw5m) e, sum(d_cw1h) f
FROM %[1]s.usage_log WHERE kind = 'usage' GROUP BY %[2]s HAVING a != 0 OR b != 0 OR c != 0 OR d != 0 OR e != 0 OR f != 0
ORDER BY ALL FORMAT TabSeparated`, db, logLabels))
}

// usageTargets — the row of usage the rule gives each key (the most out_tok, a tie by the tuple), with the labels of
// logGroups, its tokens not all zero, as text, in order.
func usageTargets(t *testing.T, srv *server, db string) string {
	t.Helper()
	return query(t, srv, fmt.Sprintf(`SELECT session, reply_id, request_id, r.1, r.2, r.3, r.4, r.5, r.6, r.7, r.8, r.9,
    toInt64(r.10) a, toInt64(r.11) b, toInt64(r.12) c, toInt64(r.13) d, toInt64(r.14) e, toInt64(r.15) f
FROM (SELECT session, reply_id, request_id,
        argMax((ts, file_id, line, model, fast, geo, cwd, account, prompt_id, in_tok, out_tok, cache_read, cache_write, cache_write_5m, cache_write_1h),
            (out_tok, in_tok, cache_read, cache_write, ts, file_id)) AS r
    FROM %s.usage GROUP BY session, reply_id, request_id)
WHERE a != 0 OR b != 0 OR c != 0 OR d != 0 OR e != 0 OR f != 0
ORDER BY ALL FORMAT TabSeparated`, db))
}

// dayModel — the sums of the log and of usage under the rule by (day, model), the form of the acceptance check. A day
// and model whose log sums are all zero — a key added and then cut — has no row, as in usage.
func dayModel(t *testing.T, srv *server, db string) (log, usage string) {
	t.Helper()
	log = query(t, srv, fmt.Sprintf(`SELECT toDate(ts) d, model, sum(d_in) a, sum(d_out) b, sum(d_cr) c, sum(d_cw) e, sum(d_cw5m) f, sum(d_cw1h) g
FROM %s.usage_log WHERE kind = 'usage' GROUP BY d, model HAVING a != 0 OR b != 0 OR c != 0 OR e != 0 OR f != 0 OR g != 0
ORDER BY d, model FORMAT TabSeparated`, db))
	usage = query(t, srv, fmt.Sprintf(`SELECT toDate(r.1) d, r.2 model, sum(r.3), sum(r.4), sum(r.5), sum(r.6), sum(r.7), sum(r.8)
FROM (SELECT argMax((ts, model, toInt64(in_tok), toInt64(out_tok), toInt64(cache_read), toInt64(cache_write), toInt64(cache_write_5m), toInt64(cache_write_1h)),
        (out_tok, in_tok, cache_read, cache_write, ts, file_id)) AS r
    FROM %s.usage GROUP BY session, reply_id, request_id)
GROUP BY d, model ORDER BY d, model FORMAT TabSeparated`, db))
	return log, usage
}

func query(t *testing.T, srv *server, q string) string {
	t.Helper()
	out, err := srv.query(context.Background(), q, time.Minute)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return string(out)
}

// logMatches: every key sums in the log to its row in usage under the rule, by the labels of that row, and no other
// label set of the key sums to anything; the sums by (day, model) agree; the hourly view sums the log.
func logMatches(t *testing.T, srv *server, db, step string) {
	t.Helper()
	if got, want := logGroups(t, srv, db), usageTargets(t, srv, db); got != want {
		t.Fatalf("%s: the log by key and labels\n%s\nusage under the rule\n%s", step, got, want)
	}
	if log, usage := dayModel(t, srv, db); log != usage || log == "" {
		t.Fatalf("%s: the log by day and model\n%s\nusage\n%s", step, log, usage)
	}
	hourly := scalar(t, srv, fmt.Sprintf("SELECT sum(d_out), sum(d_in) FROM %s.usage_hourly", db))
	if rows := scalar(t, srv, fmt.Sprintf("SELECT sum(d_out), sum(d_in) FROM %s.usage_log", db)); hourly != rows {
		t.Fatalf("%s: usage_hourly %s, usage_log %s", step, hourly, rows)
	}
}

// logRows — the usage rows of the log, and the limit points told apart by (account, ts): a limit point of lines
// reconciled again repeats, its reader takes one of each.
func logRows(t *testing.T, srv *server, db string) string {
	t.Helper()
	return scalar(t, srv, fmt.Sprintf("SELECT countIf(kind = 'usage'), uniqExactIf((account, ts), kind = 'limit') FROM %s.usage_log", db))
}

// On synthetic events, the OR ranges and the compact multi-range predicate select the same rows, including both
// interval boundaries and gaps within one file.
func TestLiveFileKeysLineConditionMatchesORRanges(t *testing.T) {
	t.Parallel()
	srv, db := liveServer(t)
	h := &harness{t: t, home: t.TempDir()}
	h.liveLoader(srv, db) // creates the test database tables through the normal test helper

	var ranges []*file
	add := func(id uint64, from, to int) {
		ranges = append(ranges, &file{id: id, ulLines: from, evLines: to})
	}
	add(701, 10, 12)
	add(701, 20, 22) // a second interval for the same file
	for i := range 500 {
		from := 1000 + i*3
		add(702, from, from+2)
	}

	var values strings.Builder
	addRow := func(id uint64, line int, n int) {
		if values.Len() != 0 {
			values.WriteString(",")
		}
		fmt.Fprintf(&values, recent("('2026-12-19 12:00:00.000'")+",%d,%d,'out','usage','reply-%d','')", id, line, n)
	}
	row := 0
	// Lower and upper boundaries, an interior line, and lines just outside each range.
	for _, line := range []int{9, 10, 11, 12, 13, 19, 20, 21, 22, 23} {
		addRow(701, line, row)
		row++
	}
	for i := range 500 {
		from := 1000 + i*3
		for _, line := range []int{from, from + 1, from + 2, from + 3} {
			addRow(702, line, row)
			row++
		}
	}
	if _, err := srv.query(context.Background(), fmt.Sprintf("INSERT INTO %s.events (ts,file_id,line,role,kind,reply_id,request_id) VALUES %s", db, values.String()), time.Minute); err != nil {
		t.Fatal(err)
	}

	legacy := make([]string, 0, len(ranges))
	for _, f := range ranges {
		legacy = append(legacy, lineRange(f, f.ulLines, f.evLines))
	}
	_, compact := fileKeys(db, ranges)
	selectRows := func(condition string) string {
		t.Helper()
		return query(t, srv, fmt.Sprintf("SELECT file_id, line FROM %s.events WHERE (reply_id != '' OR request_id != '') AND (%s) ORDER BY file_id, line FORMAT TabSeparated", db, condition))
	}
	gotOld := selectRows(strings.Join(legacy, " OR "))
	gotNew := selectRows(compact)
	if gotOld != gotNew {
		t.Fatalf("OR ranges and compact condition selected different rows: old=%d bytes new=%d bytes\nold:\n%s\nnew:\n%s",
			len(gotOld), len(gotNew), gotOld, gotNew)
	}
}

// Against a live server, the acceptance of usage_log on synthetic transcripts: the sums of the log by (day, model)
// equal those of usage where each (session, reply_id, request_id) counts by its row with the most out_tok, and by key
// and labels too, through growth of a reply between passes, a copy of replies in a subagent, a rewind that raises one
// reply, lowers another and changes the model of a third, a cut file, a restart and a repeat of every batch.
func TestLiveUsageLogMatchesUsage(t *testing.T) {
	t.Parallel()
	srv, db := liveServer(t)
	h := &harness{t: t, home: t.TempDir()}
	u := &ulog{base: time.Now().UTC().Add(-50 * time.Hour).Truncate(time.Minute)}
	path := claudePath(h.home)
	sub := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-a1b2c3d4e5f60718.jsonl")

	// day 1 and day 2, two models; r2 streams in three parts, r3 begins in the first pass and ends in the next
	r2last := u.part("r2", "claude-test-opus", 3, 20, 30, 200, 0)
	head := u.prompt("p1", 0) + u.part("r1", "claude-test-opus", 1, 10, 5, 100, 7) +
		u.part("r2", "claude-test-opus", 2, 20, 1, 200, 0) + u.part("r2", "claude-test-opus", 2, 20, 9, 200, 0) + r2last +
		u.prompt("p2", 26*60) + u.part("r4", "claude-test-sonnet", 26*60+1, 3, 4, 0, 50) + u.part("r3", "claude-test-sonnet", 26*60+2, 8, 2, 0, 0)
	write(t, path, []byte(head))
	write(t, sub, []byte(u.prompt("s1", 30)+u.part("r1", "claude-test-opus", 1, 10, 5, 100, 7)+u.part("x1", "claude-test-haiku", 31, 1, 1, 1, 1)))
	rollout := filepath.Join(h.home, ".local", "state", "worker", "job1", "codex", "sessions", "2026", "10", "25",
		"rollout-2026-10-25T10-47-55-01a172ac-0000-7000-8000-000000000001.jsonl")
	write(t, rollout, []byte(strings.Join([]string{
		fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":"01a172ac-0000-7000-8000-000000000001","cwd":"/w/c","creator_account_id":"acc-1"}}`, u.at(60)),
		fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"cwd":"/w/c","model":"gpt-test-model"}}`, u.at(60)),
		fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":7,"total_tokens":107},"last_token_usage":{"input_tokens":50,"cached_input_tokens":20,"output_tokens":2,"total_tokens":52}},"rate_limits":{"primary":{"used_percent":31.5,"window_minutes":300,"resets_at":1793082766},"secondary":null,"plan_type":"pro"}}}`, u.at(61)),
	}, "\n")+"\n"))
	l := h.liveLoader(srv, db)
	logMatches(t, srv, db, "first load")
	// the rate limits of the token count, and its reply under the account of the rollout
	limits := query(t, srv, fmt.Sprintf(`SELECT used1, win1, toUnixTimestamp(reset1), used2, win2, plan, account, d_out FROM %s.usage_log
WHERE file_id = (SELECT file_id FROM %s.files FINAL WHERE kind = 'codex') ORDER BY kind FORMAT TabSeparated`, db, db))
	if want := "31.5\t300\t1793082766\t0\t0\tpro\tacc-1\t0\n0\t0\t0\t0\t0\t\tacc-1\t2\n"; limits != want {
		t.Fatalf("rows of the rollout:\n%s\nwant\n%s", limits, want)
	}

	// r3 ends with more output; a new turn
	tail := u.part("r3", "claude-test-sonnet", 26*60+3, 8, 40, 0, 0) + u.prompt("p3", 27*60) + u.part("r5", "claude-test-opus", 27*60+1, 1, 2, 3, 4)
	appendTo(t, path, []byte(tail))
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	logMatches(t, srv, db, "growth")
	before := logRows(t, srv, db)

	// a restart reads nothing new and writes nothing; a reconcile of every line again writes nothing either
	l = h.liveLoader(srv, db)
	for _, f := range l.all {
		f.ulLines, f.ulSweep = 0, true
	}
	if err := l.settle(); err != nil {
		t.Fatal(err)
	}
	if after := logRows(t, srv, db); after != before {
		t.Fatalf("a repeat of every batch: %s rows, before it %s", after, before)
	}

	// the loaded bytes change: r1 more output, r2 less (its last part goes), r4 another model
	rewritten := strings.Replace(head, r2last, "", 1)
	rewritten = strings.Replace(rewritten, `"output_tokens":5,"cache_read_input_tokens":100`, `"output_tokens":6,"cache_read_input_tokens":100`, 1)
	rewritten = strings.Replace(rewritten, `"id":"r4","model":"claude-test-sonnet"`, `"id":"r4","model":"claude-test-opus"`, 1)
	write(t, path, []byte(rewritten+tail))
	later := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.log.String(), "rewind") {
		t.Fatalf("no rewind: %s", h.log.String())
	}
	logMatches(t, srv, db, "rewind")
	// the minus of r4 carries the labels of its plus: the old model, its line and turn
	minus := query(t, srv, fmt.Sprintf(`SELECT model, line, prompt_id, cwd, d_out FROM %s.usage_log WHERE reply_id = 'r4' ORDER BY seq, d_out FORMAT TabSeparated`, db))
	if want := "claude-test-sonnet\t7\tp2\t/w/a\t4\nclaude-test-sonnet\t7\tp2\t/w/a\t-4\nclaude-test-opus\t6\tp2\t/w/a\t4\n"; minus != want {
		t.Fatalf("rows of r4:\n%s\nwant\n%s", minus, want)
	}

	// cut: the last turn goes
	write(t, path, []byte(rewritten+u.part("r3", "claude-test-sonnet", 26*60+3, 8, 40, 0, 0)))
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	logMatches(t, srv, db, "cut")
	if got := scalar(t, srv, fmt.Sprintf("SELECT sum(d_out) FROM %s.usage_log WHERE reply_id = 'r5'", db)); got != "0" {
		t.Fatalf("r5 of the cut turn sums to %s", got)
	}

	// --fill-log over a log that lost its rows writes them again, and a second run nothing
	if _, err := srv.query(context.Background(), "TRUNCATE TABLE "+db+".usage_log", time.Minute); err != nil {
		t.Fatal(err)
	}
	fill := newLoader(config{home: h.home, db: db}, srv, make(chan struct{}), &h.log, newStatus(""))
	fill.dirs.w = noWatch{}
	if _, err := fill.fillLog(1000); err != nil {
		t.Fatal(err)
	}
	logMatches(t, srv, db, "fill")
	before = logRows(t, srv, db)
	if _, err := fill.fillLog(1000); err != nil {
		t.Fatal(err)
	}
	if after := logRows(t, srv, db); after != before {
		t.Fatalf("a second fill: %s rows, before it %s", after, before)
	}
}

// heldLog passes requests to a server; while hold is on, the first reconcile waits in it until released, as a
// request of a loader that has stopped can reach the server late.
type heldLog struct {
	proxy    *httputil.ReverseProxy
	mu       sync.Mutex
	hold     bool
	arrived  chan struct{}
	release  chan struct{}
	lostOnce bool // the answer of the next reconcile is lost after the server ran it
}

func (p *heldLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if bytes.Contains(body, []byte(".usage_log (seq,")) {
		p.mu.Lock()
		hold, lose := p.hold, p.lostOnce
		p.hold, p.lostOnce = false, false
		p.mu.Unlock()
		if hold {
			close(p.arrived)
			<-p.release
		}
		if lose {
			p.proxy.ServeHTTP(&discard{header: http.Header{}}, r)
			http.Error(w, "answer lost", http.StatusBadGateway)
			return
		}
	}
	p.proxy.ServeHTTP(w, r)
}

type discard struct{ header http.Header }

func (d *discard) Header() http.Header         { return d.header }
func (d *discard) Write(b []byte) (int, error) { return len(b), nil }
func (d *discard) WriteHeader(int)             {}

// Against a live server: a reconcile of a stopped loader that reaches the server after the next start wrote its own
// adds no row: a reader that has read the last seq misses nothing. A reconcile whose answer was lost is tried again
// and adds nothing twice.
func TestLiveLateReconcileAddsNothingBehindTheCursor(t *testing.T) {
	t.Parallel()
	direct, db := liveServer(t)
	target, _ := url.Parse(direct.base)
	p := &heldLog{proxy: httputil.NewSingleHostReverseProxy(target), arrived: make(chan struct{}), release: make(chan struct{})}
	ts := httptest.NewServer(p)
	t.Cleanup(ts.Close)
	srv, err := newServer(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, home: t.TempDir()}
	u := &ulog{base: time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Minute)}
	path := claudePath(h.home)
	write(t, path, []byte(u.prompt("p1", 0)+u.part("r1", "claude-test-opus", 1, 1, 1, 1, 1)))
	l1 := h.liveLoader(srv, db)

	// the first part of r2 is loaded; the reconcile of it waits on the way to the server
	appendTo(t, path, []byte(u.part("r2", "claude-test-opus", 2, 5, 1, 0, 0)))
	p.mu.Lock()
	p.hold = true
	p.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- l1.pass(false) }()
	select {
	case <-p.arrived:
	case err := <-done:
		t.Fatalf("the pass ended before its reconcile was held: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("no reconcile in a minute")
	}

	// the next start takes it all; r2 then ends with more output, loaded but not reconciled yet
	l2, paths := (&harness{t: t, home: h.home}).liveStarted(srv, db)
	if err := l2.visitAll(paths); err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, []byte(u.part("r2", "claude-test-opus", 3, 5, 70, 0, 0)))
	l2.cfg.logEvery, l2.logAt = time.Hour, time.Now()
	if err := l2.pass(false); err != nil {
		t.Fatal(err)
	}
	cursor := scalar(t, direct, "SELECT max(seq) FROM "+db+".usage_log")
	behind := func() string {
		return scalar(t, direct, fmt.Sprintf("SELECT count(), sum(d_out) FROM %s.usage_log WHERE seq <= %s", db, cursor))
	}
	read := behind()

	// the late reconcile runs now: r2 has 69 more output than the log, under a seq below the cursor
	close(p.release)
	// the stopped loader's files row is turned away: its file has the generation of the next start
	if err := <-done; err == nil || !strings.Contains(err.Error(), "another loader works") {
		t.Fatalf("the stopped loader's pass: %v", err)
	}
	if got := behind(); got != read {
		t.Fatalf("rows up to the read seq %s: %s, read %s", cursor, got, read)
	}

	// the next reconcile writes the change past the cursor; one whose answer is lost is not written twice
	p.mu.Lock()
	p.lostOnce = true
	p.mu.Unlock()
	l2.logAt = time.Time{}
	if err := l2.pass(false); err != nil {
		t.Fatal(err)
	}
	logMatches(t, direct, db, "after the late reconcile")
}

// liveStarted — a loader of the live harness, started, its paths not yet visited.
func (h *harness) liveStarted(srv *server, db string) (*loader, []string) {
	h.t.Helper()
	cfg := config{home: h.home, db: db, tick: time.Second, idle: time.Hour, sweep: time.Second, rescan: time.Hour, batch: 32 << 20}
	l := newLoader(cfg, srv, make(chan struct{}), &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	paths, err := l.start()
	if err != nil {
		h.t.Fatal(err)
	}
	return l, paths
}
