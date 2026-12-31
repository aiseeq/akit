package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
	transcriptwaits "github.com/aiseeq/akit/v2/transcript/waits"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// waitCH is fakeCH with the queries of the wait forms: the files rows with sizes and generations, the commands, the
// completions and the stored lines.
type waitCH struct {
	*fakeCH
	mu sync.Mutex
	// row changes the files row n-th answered (from 1) to the query name.
	row func(name string, n int, f *chFile, r *waitFileRow)
	// answer replaces the answer to the n-th query name; false — the fake answers itself.
	answer func(name string, n int, w http.ResponseWriter, r *http.Request) bool
	// line changes a stored line.
	line func(f *chFile, line int, raw string) string
	// waits are the rows of wait_calls; nil — there is no such table.
	waits      map[uint64][]waitCallRow
	coverage   map[uint64]waitCoverageRow
	count      map[string]int
	at         map[string][]time.Time // when each query came
	read       []string               // files whose lines were read, in order
	rawChecked []string               // files whose wait-completed lines came from raw
	asked      []url.Values
	running    int
	most       int
}

type waitFileRow struct {
	lines, evLines, ingested, size int
	dirty                          int
	gen                            int
	gone                           bool
}

type waitCoverageRow struct {
	gen, lines, parserVersion int
}

func (s *waitCH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := strings.TrimPrefix(q.Get("log_comment"), "tl:")
	var body bytes.Buffer
	readBody := name == "wait-completed"
	if name == "wait-completed" {
		if _, err := body.ReadFrom(r.Body); err != nil {
			s.t.Error(err)
		}
		name = waitCallKind(name, body.String())
	}
	if name != "files" && name != "raw" && name != "raw_count" && !strings.HasPrefix(name, "wait-") {
		s.fakeCH.ServeHTTP(w, r)
		return
	}
	s.mu.Lock()
	s.count[name]++
	n := s.count[name]
	s.at[name] = append(s.at[name], time.Now())
	answer := s.answer
	s.asked = append(s.asked, q)
	if name == "raw" {
		s.running++
		s.most = max(s.most, s.running)
		defer func() {
			s.mu.Lock()
			s.running--
			s.mu.Unlock()
		}()
	}
	s.mu.Unlock()
	if q.Get("readonly") != "1" {
		s.t.Errorf("%s without readonly=1", name)
	}
	if answer != nil && answer(name, n, w, r) {
		return
	}
	if name == "files" {
		s.fakeCH.ServeHTTP(w, r)
		return
	}
	if !readBody {
		if _, err := body.ReadFrom(r.Body); err != nil {
			s.t.Error(err)
		}
	}
	var out bytes.Buffer
	row := func(values ...any) {
		for i, v := range values {
			if i > 0 {
				out.WriteByte('\t')
			}
			out.WriteString(tsvEscape(fmt.Sprint(v)))
		}
		out.WriteByte('\n')
	}
	if want := "SELECT file_id, lines, ev_lines, ingested, size, dirty, gen, toUnixTimestamp64Milli(first_ts) FROM files FINAL WHERE file_id IN {files:Array(UInt64)} FORMAT TabSeparated"; (name == "wait-files" || name == "wait-check") && body.String() != want {
		s.t.Errorf("%s: %s", name, body.String())
	}
	files := chArray(q.Get("param_files"))
	if slices.Contains(waitCallQueries, name) && !s.waitCalls(name, q, body.String(), w, row) {
		return
	}
	for _, f := range s.files {
		id := strconv.FormatUint(f.id, 10)
		if name == "raw" && q.Get("param_file_id") == id {
			s.mu.Lock()
			s.read = append(s.read, f.path)
			s.mu.Unlock()
			s.rawLines(&out, f, q.Get("param_lines"))
			continue
		}
		if name == "raw_count" && q.Get("param_file_id") == id {
			row(s.storedLines(f, q.Get("param_first"), q.Get("param_end")))
			continue
		}
		if !slices.Contains(files, id) {
			continue
		}
		switch name {
		case "wait-files", "wait-check":
			loaded := 0
			for _, l := range f.raw[:f.lines] {
				loaded += len(l) + 1
			}
			wr := waitFileRow{lines: f.lines, evLines: f.evLines, ingested: loaded, size: loaded, gen: waitGen}
			if s.row != nil {
				s.row(name, n, f, &wr)
			}
			if !wr.gone {
				first := f.first.UnixMilli()
				if f.first.IsZero() {
					first = 0
				}
				row(f.id, wr.lines, wr.evLines, wr.ingested, wr.size, wr.dirty, wr.gen, first)
			}
		case "wait-commands":
			s.commands(q, body.String(), f, row)
		case "wait-completions":
			s.completions(body.String(), f, row)
		case "wait-recorded", "wait-covered", "wait-early", "wait-completed", "wait-completed-mark", "wait-completed-old", "wait-completed-marked", "wait-completed-raw", "wait-records":
		default:
			s.t.Errorf("unknown query %s", name)
		}
	}
	_, _ = w.Write(out.Bytes())
}

func (s *waitCH) rawLines(out *bytes.Buffer, f *chFile, lines string) {
	n, err := strconv.Atoi(lines)
	if err != nil {
		s.t.Error(err)
	}
	for i, raw := range f.raw[:n] {
		if s.line != nil {
			raw = s.line(f, i+1, raw)
		}
		out.Write(binary.LittleEndian.AppendUint32(nil, uint32(i+1)))
		out.Write(binary.AppendUvarint(nil, uint64(len(raw))))
		out.WriteString(raw)
	}
}

// storedLines is how many lines from first to end of f the table holds.
func (s *waitCH) storedLines(f *chFile, first, end string) int {
	from, err := strconv.Atoi(first)
	if err != nil {
		s.t.Error(err)
	}
	to, err := strconv.Atoi(end)
	if err != nil {
		s.t.Error(err)
	}
	return max(0, min(to, len(f.raw))-from+1)
}

// commands answers what the statement of wait-commands selects.
func (s *waitCH) commands(q url.Values, sql string, f *chFile, row func(...any)) {
	for _, cond := range []string{"role = 'cmd'", "file_id IN {files:Array(UInt64)}", "who IN {tools:Array(String)}", "ts >= {since:DateTime64(3, 'UTC')}"} {
		if !strings.Contains(sql, cond) {
			s.t.Errorf("wait-commands lacks %s: %s", cond, sql)
		}
	}
	var eventLimit uint64 = ^uint64(0)
	if strings.Contains(sql, "{event_lines:Array(UInt64)}") {
		ids, limits := chArray(q.Get("param_files")), chArray(q.Get("param_event_lines"))
		if len(ids) != len(limits) {
			s.t.Errorf("wait-commands event limits: ids=%v limits=%v", ids, limits)
		} else {
			for i, id := range ids {
				if id == strconv.FormatUint(f.id, 10) {
					eventLimit, _ = strconv.ParseUint(limits[i], 10, 64)
					break
				}
			}
		}
	}
	until := q.Get("param_until")
	if (until != "") != strings.Contains(sql, "ts <= {until:DateTime64(3, 'UTC')}") {
		s.t.Errorf("wait-commands, until %q: %s", until, sql)
	}
	for _, e := range f.events {
		at := e.ev.Time.Truncate(time.Millisecond)
		if e.ev.Role != transcript.Cmd || uint64(e.ev.Line) > eventLimit || !slices.Contains(chArray(q.Get("param_tools")), e.ev.Who) ||
			at.Before(chParseTime(s.t, q.Get("param_since"))) || until != "" && at.After(chParseTime(s.t, until)) {
			continue
		}
		row(f.id, e.ev.Shown())
	}
}

// completions answers wait-completions as the server does; a line with a lone surrogate does not decode there.
func (s *waitCH) completions(sql string, f *chFile, row func(...any)) {
	const want = `SELECT DISTINCT file_id, if(position(raw, '"CommandExecution"') > 0, JSONExtractString(raw, 'payload', 'item', 'command', -1), '') ` +
		`FROM raw WHERE file_id IN {files:Array(UInt64)} AND line <= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0)) AND (position(raw, '"CommandExecution"') > 0 OR match(raw, '\\\\u00[4-7][0-9a-fA-F]')) FORMAT TabSeparated`
	if sql != want {
		s.t.Errorf("wait-completions: %s", sql)
	}
	escaped := regexp.MustCompile(`\\u00[4-7][0-9a-fA-F]`)
	for _, raw := range f.raw[:f.lines] {
		marked := strings.Contains(raw, `"CommandExecution"`)
		if !marked && !escaped.MatchString(raw) {
			continue
		}
		var rec struct {
			Payload struct {
				Item struct {
					Command []string `json:"command"`
				} `json:"item"`
			} `json:"payload"`
		}
		command := ""
		if marked && !strings.Contains(raw, `\ud83d`) && json.Unmarshal([]byte(raw), &rec) == nil && len(rec.Payload.Item.Command) > 0 {
			command = rec.Payload.Item.Command[len(rec.Payload.Item.Command)-1]
		}
		row(f.id, command)
	}
}

// waitRowsOf are the rows of three calls of a command from minute at, each delay seconds longer than the last.
func waitRowsOf(at, delay int, id, command string) []string {
	var rows []string
	for i := range 3 {
		stamp := func(sec int) string {
			return time.Date(2026, 10, 25, 10, at+i, sec, 0, time.UTC).Format(time.RFC3339)
		}
		rows = append(rows,
			fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"m%s%d","role":"assistant","content":[{"type":"tool_use","id":"%s%d","name":"Bash","input":{"command":%q}}]}}`,
				stamp(0), id, i, id, i, command),
			fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"%s%d","content":"ok"}]}}`,
				stamp(delay+i), id, i))
	}
	return rows
}

// waitRollout are the rows of a rollout whose calls say text and whose completions say ran.
func waitRollout(t *testing.T, delay int, id, text, ran string, change func(string) string) []string {
	t.Helper()
	rows := []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"` + id + `"}}`}
	for i := range 3 {
		at := time.Date(2026, 10, 25, 10, 10+i, 0, 0, time.UTC)
		end := at.Add(time.Duration(delay+i) * time.Second)
		rows = append(rows, codexExecRow(at.Format("15:04:05"), fmt.Sprintf("%s%d", id, i), fmt.Sprintf("await tools.exec_command({cmd:%q})", text)))
		if ran != "" {
			rows = append(rows, change(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["/bin/bash","-lc",%q],"exit_code":0,"aggregated_output":"ok"}}}`,
				end.Format(time.RFC3339), at.UnixMilli(), end.UnixMilli(), ran)))
		}
		rows = append(rows, codexExecOutput(t, end.Add(time.Second).Format("15:04:05"), fmt.Sprintf("%s%d", id, i), "ok\n"))
	}
	return rows
}

const waitProgram = "toolprog"

// The parser of the tracker finds the program in these commands, none has its name in the text.
var waitComposed = []string{`tool''prog q`, `tool"prog" q`, `"tool"prog q`, `tool\prog q`, `$'\x74oolprog' q`, "tool\\\nprog q"}

// waitCorpus is a home of transcripts by name; those of keep run waitProgram.
func waitCorpus(t *testing.T) (e env, files map[string]string, keep []string) {
	t.Helper()
	e = fakeHome(t)
	files, keep = writeWaits(t, e)
	return e, files, keep
}

// ownWaits is waitCorpus with its waitServer.
func ownWaits(t *testing.T) (e env, files map[string]string, keep []string, ch *waitCH) {
	t.Helper()
	e = fakeHome(t)
	files, keep = writeWaits(t, e)
	ch = newWaitCH(t, files)
	e.serve(t, ch)
	return e, files, keep, ch
}

func writeWaits(t *testing.T, e env) (files map[string]string, keep []string) {
	t.Helper()
	files = map[string]string{"fixture": filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")}
	claude := func(name string, n int, rows ...string) {
		files[name] = writeReviewClaude(t, e, "-home-x-proj", fmt.Sprintf("%08d-0000-4000-8000-000000000001", n), rows...)
	}
	rollout := func(name string, n int, rows []string) {
		files[name] = filepath.Join(e.home, ".local", "state", "worker", "t"+strconv.Itoa(n), "codex", "sessions", "2026", "10", "25",
			fmt.Sprintf("rollout-2026-10-25T10-00-00-%08d-0000-7000-8000-000000000001.jsonl", n))
		writeWorkFile(t, files[name], rows)
	}
	same := func(s string) string { return s }
	claude("plain", 11, waitRowsOf(1, 2, "plain", waitProgram+" run")...)
	claude("other", 12, waitRowsOf(1, 3, "other", "otherprog run")...)
	claude("early", 13, append(waitRowsOf(1, 4, "early", waitProgram+" run"), userRecord("2026-10-25T11:30:00.000Z", "later"))...)
	// the rows of early are moved before the window
	data, err := os.ReadFile(files["early"])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files["early"], bytes.ReplaceAll(data, []byte("2026-10-25T10:"), []byte("2026-10-25T05:")), 0o600); err != nil {
		t.Fatal(err)
	}
	// in its text the name is an argument: the file is not read
	claude("mention", 14, waitRowsOf(1, 5, "mention", "otherprog "+waitProgram)...)
	for i, command := range waitComposed {
		if strings.Contains(command, waitProgram) || !matchedWaitCommand(command, waitProgram, "") {
			t.Fatalf("%q does not compose %s", command, waitProgram)
		}
		claude(fmt.Sprintf("composed%d", i), 20+i, waitRowsOf(1, 6+3*i, fmt.Sprintf("c%d", i), command)...)
		keep = append(keep, fmt.Sprintf("composed%d", i))
	}
	rollout("rollout-plain", 31, waitRollout(t, 30, "rp", waitProgram+" run", "", nil))
	rollout("rollout-other", 32, waitRollout(t, 31, "ro", "otherprog run", "otherprog run", same))
	// the completion adds the program to the text of the call
	rollout("rollout-ran", 33, waitRollout(t, 32, "rr", "cd /work", "cd /work\n"+waitProgram+" run", same))
	// the server's JSON parser takes no lone surrogate
	rollout("rollout-undecoded", 34, waitRollout(t, 33, "ru", "cd /work", "cd /work\n"+waitProgram+" run", func(s string) string {
		return strings.Replace(s, `"aggregated_output":"ok"`, `"aggregated_output":"\ud83d"`, 1)
	}))
	rollout("rollout-escaped", 35, waitRollout(t, 34, "re", "cd /work", "cd /work\n"+waitProgram+" run", func(s string) string {
		return strings.Replace(s, `"CommandExecution"`, `"\u0043ommandExecution"`, 1)
	}))
	files["ext"] = filepath.Join(e.home, ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-00-00-00000036-0000-7000-8000-000000000001.jsonl")
	writeWorkFile(t, files["ext"], waitRollout(t, 35, "rx", waitProgram+" run", "", nil))
	// the first line is after --until, a later one is not
	claude("restarted", 41, append([]string{userRecord("2026-10-25T11:50:00.000Z", "start")}, waitRowsOf(1, 40, "restarted", waitProgram+" run")...)...)
	keep = append(keep, "plain", "rollout-plain", "rollout-ran", "rollout-undecoded", "rollout-escaped", "ext", "restarted")
	sub := filepath.Join(strings.TrimSuffix(files["plain"], ".jsonl"), "subagents", "agent-a1b2c3d4e5f6a7b8.jsonl")
	writeWorkFile(t, sub, waitRowsOf(20, 50, "sub", waitProgram+" run"))
	files["sub"] = sub
	keep = append(keep, "sub")
	return files, keep
}

func waitServer(t *testing.T, e *env, files map[string]string) *waitCH {
	t.Helper()
	ch := newWaitCH(t, files)
	e.serve(t, ch)
	return ch
}

// waitServerInMemory is waitServer for a synctest bubble: the clock of the bubble stands still while a socket is read.
func waitServerInMemory(t *testing.T, e *env, files map[string]string) *waitCH {
	t.Helper()
	ch := newWaitCH(t, files)
	serveInMemory(t, ch)
	e.connect = nil // the client of the environment takes chTransport
	return ch
}

func newWaitCH(t *testing.T, files map[string]string) *waitCH {
	t.Helper()
	paths := make([]string, 0, len(files))
	for _, path := range files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return &waitCH{fakeCH: newFakeCH(t, paths, nil), count: map[string]int{}, at: map[string][]time.Time{}}
}

// memoryListener hands the server ends of net.Pipe connections to http.Server.
type memoryListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *memoryListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *memoryListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *memoryListener) Addr() net.Addr { return &net.UnixAddr{Name: "memory", Net: "memory"} }

func (l *memoryListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// serveInMemory answers the database calls of the test with h over net.Pipe, which a synctest bubble can wait for.
func serveInMemory(t *testing.T, h http.Handler) {
	t.Helper()
	l := &memoryListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	var conns sync.WaitGroup // Close of the server does not wait for the goroutines of its connections
	srv := &http.Server{Handler: h, ConnState: func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			conns.Add(1)
		case http.StateClosed:
			conns.Done()
		}
	}}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	transport := &http.Transport{DialContext: l.dial, MaxIdleConnsPerHost: 16}
	chTransport = transport
	t.Cleanup(func() {
		chTransport = nil
		transport.CloseIdleConnections()
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		conns.Wait()
	})
	t.Setenv("TL_CLICKHOUSE_URL", "http://memory")
}

// setAnswer sets answer while the handler of a call that gave up may still run.
func (s *waitCH) setAnswer(answer func(name string, n int, w http.ResponseWriter, r *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

// times is how often the query was asked, read while the handler of a call that gave up may still run.
func (s *waitCH) times(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count[name]
}

// reset forgets what was asked.
func (s *waitCH) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count, s.at, s.read, s.rawChecked, s.asked, s.most = map[string]int{}, map[string][]time.Time{}, nil, nil, nil, 0
}

func (s *waitCH) readNames(files map[string]string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := []string{}
	for name, path := range files {
		if slices.Contains(s.read, path) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

var waitForms = [][]string{
	{"--all", "--codex", "--codex-ext", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram},
	{"--all", "--codex", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram, "--q", "95"},
	{"--all", "--codex", "--since", "2026-10-25T09:00:00Z", "--until", "2026-10-25T11:00:00Z", "--wait", waitProgram + " run"},
	{"--all", "--codex", "--since", "2026-10-25T10:02:00Z", "--until", "2026-10-25T10:12:00Z", "--wait", waitProgram},
	{"--all", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram},
	{"--all", "--codex", "--wait", waitProgram},
	{"--all", "--codex", "--since", "2026-10-25T09:00:00Z", "--wait", "noprog"},
	{"--all", "--codex", "--codex-ext", "--since", "2026-10-25T09:00:00Z", "--wait-all"},
	{"--all", "--since", "2026-10-25T09:00:00Z", "--until", "2026-10-25T11:00:00Z", "--wait-all"},
	{"--all", "--no-subagents", "--since", "2026-10-25T09:00:00Z", "--wait-all"},
	{"--all", "--codex", "--since", "2026-10-25T10:02:00Z", "--until", "2026-10-25T10:12:00Z", "--wait-all"},
	{"--all", "--codex", "--wait-all"},
	{"--all", "--codex", "--since", "2026-10-25T11:59:00Z", "--wait-all"},
	{"00000011-0000", "--wait", waitProgram},
	{"00000041-0000", "--until", "2026-10-25T11:00:00Z", "--wait", waitProgram},
	{"00000011-0000", "--subagents", "--wait-all"},
}

// expectedWait tracks all synthetic raw records independently of query planning,
// coverage checks, stored wait records, batching and retry logic.
func expectedWait(t *testing.T, e env, files []*chFile, args ...string) string {
	t.Helper()
	opts, err := parseArgs(args, e.now)
	if err != nil {
		t.Fatal(err)
	}
	filter, err := newFilter(opts)
	if err != nil {
		t.Fatal(err)
	}
	var res result
	for _, f := range files {
		raw := strings.Join(f.raw[:f.lines], "\n") + "\n"
		if opts.all {
			since := opts.since
			if since.IsZero() {
				since = e.now.Add(-sinceDefault)
			}
			if f.mtime.Before(since) || f.kind == "codex" && !opts.codex || f.kind == transcriptdb.KindCodexExt && !opts.codexExt || f.kind == "sub" && opts.noSubagents || transcript.StartsAfter(f.path, strings.NewReader(raw), opts.until) {
				continue
			}
		} else if !strings.Contains(filepath.Base(f.path), opts.args[0]) && !(opts.subagents && f.kind == "sub" && strings.HasPrefix(opts.args[0], f.parent)) {
			continue
		}
		events, err := readWaitEventsFrom(f.path, strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		waits, rows := filter.trackWaits(events, newWaitTracker(opts))
		res.waits = append(res.waits, waits...)
		res.waitRows = append(res.waitRows, rows...)
	}
	var out, diag bytes.Buffer
	code := reportWaitOutput(res, opts, &out, &diag)
	return fmt.Sprintf("exit %d\n%s%s", code, out.String(), diag.String())
}

func waitAnswer(t *testing.T, e env, args ...string) string {
	t.Helper()
	code, out, errs := runTL(t, e, args...)
	return fmt.Sprintf("exit %d\n%s%s", code, out, errs)
}

func TestDBWaitPartialTranscriptRequiresStoredRaw(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		change     func(*waitFileRow)
		wantRefuse bool
	}{
		{"disk needed", func(row *waitFileRow) { row.size++ }, true},
		{"raw complete despite event gap", func(row *waitFileRow) { row.evLines-- }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, files, _, ch := ownWaits(t)
			ch.row = func(_ string, _ int, f *chFile, row *waitFileRow) {
				if f.path == files["plain"] {
					tc.change(row)
				}
			}
			opened := watchTranscriptOpens(t, files["plain"])
			args := []string{"--all", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram}
			got := waitAnswer(t, e, args...)
			if tc.wantRefuse {
				if !strings.HasPrefix(got, "exit 2\n") || !strings.Contains(got, " refused: ") || !strings.Contains(got, "loaded in part") {
					t.Fatalf("db-only --wait with disk-needed transcript: %s", got)
				}
				if opened() {
					t.Fatal("db-only opened a transcript that NeedsDiskRead")
				}
				return
			}
			dbOpened := opened()
			if want := expectedWait(t, e, ch.files, args...); got != want {
				t.Fatalf("db-only wait from raw differs from expected:\n%s\nwant:\n%s", got, want)
			}
			if dbOpened || !slices.Contains(ch.readNames(files), "plain") {
				t.Fatalf("event gap did not use database raw: disk=%v reads=%v", opened(), ch.readNames(files))
			}
		})
	}
}

func TestDBOnlyWaitReadsLoadedLinesOfDirtyTranscript(t *testing.T) {
	t.Parallel()
	for _, form := range [][]string{
		{"--all", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram},
		{"--all", "--since", "2026-10-25T09:00:00Z", "--wait-all"},
	} {
		t.Run(form[len(form)-1], func(t *testing.T) {
			e, files, _, ch := ownWaits(t)
			var dirtyLine uint64
			ch.row = func(_ string, _ int, f *chFile, row *waitFileRow) {
				if f.path == files["plain"] {
					row.dirty = 1
					dirtyLine = uint64(row.evLines)
				}
			}
			tail := waitRowsOf(59, 1, "unloaded", waitProgram+" run")
			found := false
			for i := range ch.files {
				if ch.files[i].path == files["plain"] {
					ch.files[i].raw = append(ch.files[i].raw, tail...)
					found = true
					break
				}
			}
			if !found {
				t.Fatal("plain transcript not found in fake database")
			}
			for i := range ch.files {
				if ch.files[i].path == files["plain"] {
					ch.files[i].events = append(ch.files[i].events, chEvent{ev: transcript.Event{
						Line: int(dirtyLine + 1), Time: time.Date(2026, 10, 25, 10, 21, 0, 0, time.UTC),
						Role: transcript.Cmd, Who: "Bash", Text: waitProgram + " run",
					}, seq: 1})
					break
				}
			}
			f, err := os.OpenFile(files["plain"], os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := fmt.Fprintln(f, strings.Join(tail, "\n"))
			if err := errors.Join(writeErr, f.Close()); err != nil {
				t.Fatal(err)
			}
			through := time.Now().Add(-time.Minute).Truncate(time.Second)
			state := dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: through, Unread: []transcriptdb.UnreadFile{}, Home: e.home}
			data, _ := json.Marshal(state)
			statePath := dbStatePath(e.home)
			if err := os.WriteFile(statePath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			opened := watchTranscriptOpens(t, files["plain"])
			opts, err := parseArgs(form, e.now)
			if err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			code, err := runOutputDB(opts, e, nil, &out, &stderr)
			if err != nil || code >= exitUsage {
				t.Fatalf("dirty wait: %d %v %q", code, err, stderr.String())
			}
			if opened() {
				t.Fatal("db-only opened a dirty transcript instead of reading loaded lines")
			}
			if strings.Contains(out.String(), "unloaded") {
				t.Fatalf("dirty wait included a line past files.lines: %q", out.String())
			}
			if form[len(form)-1] == waitProgram {
				if !strings.Contains(stderr.String(), "wait event(s)") {
					t.Fatalf("dirty wait did not report its loaded command rows: %q", stderr.String())
				}
			}
			want := expectedWait(t, e, ch.files, form...)
			if !strings.HasPrefix(want, fmt.Sprintf("exit %d\n%s", code, out.String())) {
				t.Fatalf("loaded answer: %q, want %q", out.String(), want)
			}
			if form[len(form)-1] == waitProgram {
				count := regexp.MustCompile("tl: [0-9]+ wait event")
				if count.FindString(stderr.String()) != count.FindString(want) {
					t.Fatalf("loaded wait count: %q, want %q", stderr.String(), want)
				}
			}
			plainID := "00000011"
			if got := strings.Count(stderr.String(), plainID+": догружается, учтено строк "); got != 1 {
				t.Fatalf("dirty file notice count=%d stderr=%q", got, stderr.String())
			}
			at := through.Local().Format("15:04:05\n") // with the date past midnight
			if !strings.Contains(stderr.String(), "данные актуальны на ") || !strings.Contains(stderr.String(), at) {
				t.Fatalf("freshness did not use db_through %v: %q", through, stderr.String())
			}
		})
	}
}

func dirtyNamedWaitFixture(t *testing.T) (env, *waitCH, []string, int) {
	t.Helper()
	e, files, _ := waitCorpus(t)
	ch := newWaitCH(t, files)
	var finalLines int
	for _, f := range ch.files {
		if f.path == files["plain"] {
			f.dirty = 1 // resolving the session sees this earlier row.
			finalLines = f.lines - 1
		}
	}
	ch.row = func(name string, _ int, f *chFile, row *waitFileRow) {
		if f.path == files["plain"] && name == "wait-files" {
			row.dirty = 1
			row.lines-- // the answer snapshot advances/recedes after name resolution.
			row.evLines = min(row.evLines, row.lines)
		}
	}
	dbOnlyEnvironment(t, e, e.serve(t, ch).URL)
	return e, ch, []string{"00000011-0000", "--wait-all"}, finalLines
}

func TestDBOnlyNamedWaitWarnsForFinalSnapshot(t *testing.T) {
	e, _, args, finalLines := dirtyNamedWaitFixture(t)
	validationCalls := 0
	oldHook := validateDBOnlyDirtyHook
	validateDBOnlyDirtyHook = func() { validationCalls++ }
	t.Cleanup(func() { validateDBOnlyDirtyHook = oldHook })
	t.Setenv("GRAFT_THREADS", "1") // this process is the one that builds the answer.
	old := heavyThreshold
	heavyThreshold = 1
	t.Cleanup(func() { heavyThreshold = old })
	var out, stderr bytes.Buffer
	if code := start(args, e.now, &out, &stderr); code >= exitUsage {
		t.Fatalf("answer process failed: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	wantNotice := fmt.Sprintf("00000011: догружается, учтено строк %d", finalLines)
	if finalLines == 0 || !strings.Contains(stderr.String(), wantNotice) || strings.Count(stderr.String(), "догружается, учтено строк") != 1 {
		t.Fatalf("notice did not describe the answer snapshot exactly once: final lines=%d stdout=%q stderr=%q", finalLines, out.String(), stderr.String())
	}
	if validationCalls != 1 {
		t.Fatalf("dirty validation calls for answer snapshot = %d, want 1", validationCalls)
	}
}

func TestDBOnlyDirtyValidationWaitMatrix(t *testing.T) {
	fullID := "00000011-0000-4000-8000-000000000001"
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"named wait", []string{"00000011-0000", "--wait", waitProgram, "--q", "1"}},
		{"wait all", []string{"00000011-0000", "--wait-all"}},
		{"duplicate argument", []string{"00000011-0000", "00000011-0000", "--wait-all"}},
		{"prefix and full UUID", []string{"00000011-0000", fullID, "--wait", waitProgram, "--q", "1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, _, finalLines := dirtyNamedWaitFixture(t)
			validationCalls := 0
			oldHook := validateDBOnlyDirtyHook
			validateDBOnlyDirtyHook = func() { validationCalls++ }
			t.Cleanup(func() { validateDBOnlyDirtyHook = oldHook })
			t.Setenv("GRAFT_THREADS", "1")
			old := heavyThreshold
			heavyThreshold = 1
			t.Cleanup(func() { heavyThreshold = old })
			var out, stderr bytes.Buffer
			if code := start(tc.args, e.now, &out, &stderr); code >= exitUsage && code != exitFew {
				t.Fatalf("wait answer failed: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			if validationCalls != 1 {
				t.Fatalf("dirty validation calls for one answer file = %d, want 1; stdout=%q stderr=%q", validationCalls, out.String(), stderr.String())
			}
			warnings := strings.Count(stderr.String(), "догружается, учтено строк")
			want := fmt.Sprintf("00000011: догружается, учтено строк %d", finalLines)
			if warnings != 1 || !strings.Contains(stderr.String(), want) {
				t.Fatalf("want one warning %q, got stdout=%q stderr=%q", want, out.String(), stderr.String())
			}
		})
	}
}

func TestDBOnlyNamedWaitDefersDirtyValidationToFinalSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name        string
		finalDirty  int
		wantWarning bool
	}{
		{name: "zero to loaded", finalDirty: 1, wantWarning: true},
		{name: "zero to clean", finalDirty: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			ch := newWaitCH(t, files)
			var finalLines int
			for _, f := range ch.files {
				if f.path == files["plain"] {
					f.dirty, f.lines, f.evLines = 1, 0, 0 // name resolution sees a rewind.
					finalLines = len(f.raw)
				}
			}
			ch.row = func(name string, _ int, f *chFile, row *waitFileRow) {
				if f.path == files["plain"] && name == "wait-files" {
					row.dirty = tc.finalDirty
					row.lines = finalLines
					row.evLines = min(row.evLines, row.lines)
				}
			}
			dbOnlyEnvironment(t, e, e.serve(t, ch).URL)
			t.Setenv("GRAFT_THREADS", "1") // execute the answer in this process.
			old := heavyThreshold
			heavyThreshold = 1
			t.Cleanup(func() { heavyThreshold = old })
			var out, stderr bytes.Buffer
			code := start([]string{"00000011-0000", "--wait-all"}, e.now, &out, &stderr)
			if code >= exitUsage {
				t.Fatalf("final snapshot should determine dirty result: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			warnings := strings.Count(stderr.String(), "догружается, учтено строк")
			if tc.wantWarning {
				want := fmt.Sprintf("00000011: догружается, учтено строк %d", finalLines)
				if warnings != 1 || !strings.Contains(stderr.String(), want) {
					t.Fatalf("warning did not use final snapshot: want %q once, stderr=%q", want, stderr.String())
				}
			} else if warnings != 0 {
				t.Fatalf("clean final snapshot printed dirty warning: stderr=%q", stderr.String())
			}
		})
	}
}

func TestDBOnlyWaitAdmissionSnapshotMatrix(t *testing.T) {
	for _, tc := range []struct {
		name      string
		queueBody string
	}{
		{name: "zero snapshot", queueBody: "echo queued; exit 0"},
		{name: "rows loaded during queue wait", queueBody: "echo queued; printf 'four lines\\n'; exit 0"},
		{name: "queue returns 125", queueBody: "echo queued; exit 125"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			ch := newWaitCH(t, files)
			dbOnlyEnvironment(t, e, e.serve(t, ch).URL)
			ch.row = func(name string, _ int, f *chFile, row *waitFileRow) {
				if name == "wait-files" && f.path == files["plain"] {
					row.dirty, row.lines, row.evLines = 1, 0, 0
				}
			}
			queueDir := t.TempDir()
			marker := filepath.Join(queueDir, "called")
			graft := filepath.Join(queueDir, "graft")
			script := fmt.Sprintf("#!/bin/sh\ntouch %q\n%s\n", marker, tc.queueBody)
			if err := os.WriteFile(graft, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", queueDir+string(os.PathListSeparator)+"/usr/bin:/bin")
			unsetEnv(t, "GRAFT_THREADS")
			old := heavyThreshold
			heavyThreshold = 1
			t.Cleanup(func() { heavyThreshold = old })
			var out, stderr bytes.Buffer
			code := start([]string{"00000011-0000", "00000012-0000", "--wait-all"}, e.now, &out, &stderr)
			if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "transcript is loaded in part (dirty=1") {
				t.Fatalf("dirty snapshot was not refused before queue: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("queue ran before dirty snapshot refusal: stat error=%v", err)
			}
		})
	}
}

func TestDirtySnapshotPredicateAndValidatorThreshold(t *testing.T) {
	for _, tc := range []struct {
		lines    uint32
		wantFail bool
	}{
		{lines: 0, wantFail: true},
		{lines: 1, wantFail: false},
	} {
		t.Run(fmt.Sprintf("lines-%d", tc.lines), func(t *testing.T) {
			row := transcriptdb.File{ID: 1, Dirty: 1, Lines: tc.lines}
			if got := row.DirtyWithoutLines(); got != tc.wantFail {
				t.Fatalf("DirtyWithoutLines(lines=%d) = %v, want %v", tc.lines, got, tc.wantFail)
			}
			d := &dbPath{}
			err := d.validateDBOnlyDirty(row)
			if (err != nil) != tc.wantFail {
				t.Fatalf("validateDBOnlyDirty(lines=%d) error = %v, want failure %v", tc.lines, err, tc.wantFail)
			}

			e, files, _ := waitCorpus(t)
			ch := newWaitCH(t, files)
			dbOnlyEnvironment(t, e, e.serve(t, ch).URL)
			ch.row = func(name string, _ int, f *chFile, snapshot *waitFileRow) {
				if name == "wait-files" && f.path == files["plain"] {
					snapshot.dirty, snapshot.lines, snapshot.evLines = 1, int(tc.lines), 0
				}
			}
			queueDir := t.TempDir()
			marker := filepath.Join(queueDir, "called")
			graft := filepath.Join(queueDir, "graft")
			if err := os.WriteFile(graft, fmt.Appendf(nil, "#!/bin/sh\ntouch %q\necho queued\nexit 0\n", marker), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", queueDir+string(os.PathListSeparator)+"/usr/bin:/bin")
			unsetEnv(t, "GRAFT_THREADS")
			oldThreshold := heavyThreshold
			heavyThreshold = 1
			t.Cleanup(func() { heavyThreshold = oldThreshold })
			var out, stderr bytes.Buffer
			code := start([]string{"00000011-0000", "00000012-0000", "--wait-all"}, e.now, &out, &stderr)
			_, markerErr := os.Stat(marker)
			if tc.wantFail {
				if code != exitUsage || out.Len() != 0 || !os.IsNotExist(markerErr) {
					t.Fatalf("early refusal lines=%d: exit=%d stdout=%q queue stat=%v stderr=%q", tc.lines, code, out.String(), markerErr, stderr.String())
				}
			} else if code != 0 || markerErr != nil {
				t.Fatalf("queue admission lines=%d: exit=%d stdout=%q queue stat=%v stderr=%q", tc.lines, code, out.String(), markerErr, stderr.String())
			}
		})
	}
}

func TestDBOnlyQueuedWaitParentDoesNotWarn(t *testing.T) {
	e, _, args, _ := dirtyNamedWaitFixture(t)
	validationCalls := 0
	oldHook := validateDBOnlyDirtyHook
	validateDBOnlyDirtyHook = func() { validationCalls++ }
	t.Cleanup(func() { validateDBOnlyDirtyHook = oldHook })
	dir := t.TempDir()
	graft := filepath.Join(dir, "graft")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\necho queued\nexit 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	unsetEnv(t, "GRAFT_THREADS")
	old := heavyThreshold
	heavyThreshold = 1
	t.Cleanup(func() { heavyThreshold = old })
	var out, stderr bytes.Buffer
	if code := start(args, e.now, &out, &stderr); code != 5 || validationCalls != 0 || strings.Contains(stderr.String(), "догружается, учтено строк") {
		t.Fatalf("queued parent validated or printed a notice: exit=%d stdout=%q stderr=%q validations=%d", code, out.String(), stderr.String(), validationCalls)
	}
}

func TestDBOnlyWaitRefusesDirtyTranscriptWithNoLoadedLines(t *testing.T) {
	for _, tc := range []struct {
		name    string
		form    []string
		newFile bool
	}{
		{"rewind", []string{"--all", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram}, false},
		{"new dirty file", []string{"--all", "--since", "2026-10-25T09:00:00Z", "--wait-all"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			if tc.newFile {
				files["new dirty"] = writeReviewClaude(t, e, "-home-x-proj", "00009999-0000-4000-8000-000000000001", waitRowsOf(58, 1, "new", waitProgram+" run")...)
			}
			ch := newWaitCH(t, files)
			dbOnlyEnvironment(t, e, e.serve(t, ch).URL)
			ch.row = func(_ string, _ int, f *chFile, row *waitFileRow) {
				if f.path == files["plain"] || tc.newFile && f.path == files["new dirty"] {
					row.lines, row.evLines, row.dirty = 0, 0, 1
				}
			}
			var out, stderr bytes.Buffer
			code := start(tc.form, e.now, &out, &stderr)
			if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "transcript is loaded in part (dirty=1") {
				t.Fatalf("dirty zero-line wait: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
		})
	}
}

func TestWaitLoopExclusionsReported(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	var rows []string
	for i := range 3 {
		plain := waitRowsOf(i+1, 2, fmt.Sprintf("plain%d", i), "glint rules")
		mixed := waitRowsOf(i+4, 2, fmt.Sprintf("mixed%d", i), "glint rules; for x in a b; do glint rules; done")
		rows = append(rows, plain[:2]...)
		if i == 0 {
			rows = append(rows, mixed[:2]...)
		}
	}
	path := writeReviewClaude(t, e, "-home-x-proj", "00000011-0000-4000-8000-000000000001", rows...)
	files := map[string]string{"mixed": path}
	ch := waitServer(t, &e, files)
	ch.storeWaits(t)
	wantNotice := "tl: skipped 1 wait call(s): the same program ran inside and outside a loop, so its wait is ambiguous\n"
	forms := [][]string{
		{"--all", "--since", "2026-10-25T00:00:00Z", "--wait", "glint rules", "--q", "50"},
		{"--all", "--since", "2026-10-25T00:00:00Z", "--wait-all"},
	}
	for _, args := range forms {
		answer := waitAnswer(t, e, args...)
		if !strings.Contains(answer, wantNotice) {
			t.Errorf("%q lacks exclusion notice %q:\n%s", args, wantNotice, answer)
		}
	}
}

// A completion query that fails for any reason leaves the wait reading every transcript, so a rollout whose calls the
// stored events do not select is still found.
func TestDBWaitCompletionFailureReadsUnselectedRollout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, code, message string }{
		{"missing table", "60", "Code: 60. DB::Exception: Unknown table wait_complete_files"},
		{"missing table, code only", "60", "Code: 60. DB::Exception: Unknown table"},
		{"other table", "60", "Code: 60. DB::Exception: Unknown table other_table"},
		{"database", "81", "Code: 81. DB::Exception: Unknown database"},
		{"memory", "241", "Code: 241. Memory limit exceeded while reading wait_complete_files"},
		{"disconnect", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			rows := waitRollout(t, 1, "synthetic", "cd /work", "toolprog run; for x in a b; do toolprog run; done", func(s string) string { return s })
			writeWorkFile(t, files["rollout-ran"], rows)
			ch := waitServer(t, &e, files)
			ch.storeWaits(t)
			ch.setAnswer(func(name string, _ int, w http.ResponseWriter, _ *http.Request) bool {
				switch name {
				case "wait-completed-mark":
					if tc.code == "" {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Fatal(err)
						}
						_ = conn.Close()
						return true
					}
					w.Header().Set("X-ClickHouse-Exception-Code", tc.code)
					http.Error(w, tc.message, http.StatusInternalServerError)
					return true
				case "wait-commands", "wait-completions":
					return true // the stored events do not identify this synthetic rollout
				default:
					return false
				}
			})
			want := expectedWait(t, e, ch.files, waitForms[0]...)
			got := waitAnswer(t, e, waitForms[0]...)
			if got != want {
				t.Errorf("expected: %s\ndb: %s", want, got)
			}
		})
	}
}

func TestDBWaitAnswers(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("CET", 3600) // of the names of the rollouts; set before the server starts: its goroutines read the zone with the clock
	t.Cleanup(func() { time.Local = local })
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, &e, files)
	answers := map[string]bool{}
	data, err := expectedAnswers.ReadFile("testdata/waits.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	if len(expected) != len(waitForms) {
		t.Fatalf("expected %d forms, got %d", len(expected), len(waitForms))
	}
	for _, args := range waitForms {
		ch.reset()
		want := expected[strings.Join(args, " ")]
		got := waitAnswer(t, e, args...)
		if got != want {
			t.Errorf("%q:\nexpected: %s\ndb: %s", args, want, got)
		}
		if ch.count["wait-files"] != 1 || ch.count["wait-check"] != 1 {
			t.Errorf("%q: not answered by the database: %v", args, ch.count)
		}
		if ch.most > dbWaitStreams {
			t.Errorf("%q: %d streams at once", args, ch.most)
		}
		answers[got] = true
	}
	if len(answers) < len(waitForms)-3 {
		t.Errorf("the forms give only %d different answers of %d", len(answers), len(waitForms))
	}
}

// The answer does not open a transcript: it stays the same with the files emptied.
func TestDBWaitReadsNoTranscriptFiles(t *testing.T) {
	e, files, _ := waitCorpus(t)
	waitServer(t, &e, files)
	want := map[string]string{}
	for _, args := range waitForms {
		want[strings.Join(args, " ")] = waitAnswer(t, e, args...)
	}
	// nor are the lines kept in a temporary file
	t.Setenv("TMPDIR", filepath.Join(e.home, "missing"))
	for _, path := range files {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range waitForms {
		if got := waitAnswer(t, e, args...); got != want[strings.Join(args, " ")] {
			t.Errorf("%q changed with the files emptied:\n%s\nwas:\n%s", args, got, want[strings.Join(args, " ")])
		}
	}
}

// --wait PROG reads only the transcripts where a command of the window runs the program, whatever its text.
func TestDBWaitReadsTranscriptsOfTheProgram(t *testing.T) {
	t.Parallel()
	e, files, keep, ch := ownWaits(t)
	slices.Sort(keep)
	waitAnswer(t, e, waitForms[0]...)
	if got := ch.readNames(files); !slices.Equal(got, keep) {
		t.Errorf("read %v\nwant %v", got, keep)
	}
	every := []string{}
	for name := range files {
		every = append(every, name)
	}
	slices.Sort(every)
	for _, args := range [][]string{
		{"--all", "--codex", "--codex-ext", "--since", "2026-10-25T09:00:00Z", "--wait-all"},
		// events may lack the commands of these windows
		{"--all", "--codex", "--codex-ext", "--wait", waitProgram},
		{"--all", "--codex", "--codex-ext", "--since", "2026-07-28T11:59:59Z", "--wait", waitProgram},
	} {
		ch.reset()
		waitAnswer(t, e, args...)
		if got := ch.readNames(files); !slices.Equal(got, every) || ch.count["wait-commands"] != 0 {
			t.Errorf("%q read %v after %v", args, got, ch.count)
		}
	}
	ch.reset()
	waitAnswer(t, e, "--all", "--codex", "--since", "2026-07-28T12:00:00Z", "--wait", waitProgram)
	if ch.count["wait-commands"] != 1 || slices.Contains(ch.readNames(files), "other") {
		t.Errorf("a window within the retention is not narrowed: %v", ch.count)
	}
	ch.reset()
	waitAnswer(t, e, "00000012-0000", "--wait", waitProgram, "--since", "2026-10-25T09:00:00Z")
	if got := ch.readNames(files); !slices.Equal(got, []string{"other"}) {
		t.Errorf("a named session: read %v", got)
	}
}

// A command at the millisecond of --since is in the window though --since has a finer part of it.
func TestDBWaitSelectsCommandsOfTheFirstMillisecond(t *testing.T) {
	t.Parallel()
	e, files, _ := waitCorpus(t)
	var rows []string
	for i := range 3 {
		rows = append(rows, fmt.Sprintf(`{"type":"assistant","timestamp":"2026-10-25T10:00:00.0005Z","message":{"id":"ms%d","role":"assistant","content":[{"type":"tool_use","id":"ms%d","name":"Bash","input":{"command":"%s run"}}]}}`, i, i, waitProgram),
			fmt.Sprintf(`{"type":"user","timestamp":"2026-10-25T10:00:1%dZ","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"ms%d","content":"ok"}]}}`, i, i))
	}
	ms := writeReviewClaude(t, e, "-home-x-proj", "00000051-0000-4000-8000-000000000001", rows...)
	for name := range files {
		delete(files, name)
	}
	files["ms"] = ms
	waitServer(t, &e, files)
	args := []string{"--all", "--project", "-home-x-proj", "--since", "2026-10-25T10:00:00.0004Z", "--until", "2026-10-25T10:00:30Z", "--wait", waitProgram}
	opts, err := parseArgs(args, e.now)
	if err != nil {
		t.Fatal(err)
	}
	opts.since = time.Date(2026, 10, 25, 10, 0, 0, 400_000, time.UTC)
	var out, errs bytes.Buffer
	if code := run(opts, e, &out, &errs); code != 0 || !strings.Contains(errs.String(), "3 wait event(s)") {
		t.Errorf("exit %d: %s%s", code, out.String(), errs.String())
	}
}

// The transcripts are those on disk, modified in the window to the nanosecond.
func TestDBWaitTranscriptsAreThoseOnDisk(t *testing.T) {
	t.Parallel()
	e, files, _, ch := ownWaits(t)
	if err := os.Remove(files["other"]); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 10, 25, 9, 0, 0, 500_000_000, time.UTC)
	for name, at := range map[string]time.Time{"plain": since.Add(-time.Millisecond), "mention": since} {
		if err := os.Chtimes(files[name], at, at); err != nil {
			t.Fatal(err)
		}
		for _, f := range ch.files {
			if f.path == files[name] {
				f.mtime = at
			}
		}
	}
	args := []string{"--all", "--codex", "--since", "2026-10-25T09:00:00.5Z", "--wait-all"}
	if opts, err := parseArgs(args, e.now); err != nil || !opts.since.Equal(since) {
		t.Fatalf("--since = %s, %v", opts.since, err)
	}
	kept := slices.DeleteFunc(slices.Clone(ch.files), func(f *chFile) bool { return f.path == files["other"] })
	want, got := expectedWait(t, e, kept, args...), waitAnswer(t, e, args...)
	if got != want {
		t.Errorf("expected: %s\ndb: %s", want, got)
	}
	read := ch.readNames(files)
	if slices.Contains(read, "other") || slices.Contains(read, "plain") || !slices.Contains(read, "mention") {
		t.Errorf("read %v", read)
	}
}

// Without --since the window is the default one before now.
func TestDBWaitDefaultWindow(t *testing.T) {
	t.Parallel()
	e, files, _, ch := ownWaits(t)
	for name, at := range map[string]time.Time{"plain": e.now.Add(-sinceDefault + time.Minute), "mention": e.now.Add(-sinceDefault - time.Minute)} {
		if err := os.Chtimes(files[name], at, at); err != nil {
			t.Fatal(err)
		}
		for _, f := range ch.files {
			if f.path == files[name] {
				f.mtime = at
			}
		}
	}
	args := []string{"--all", "--codex", "--wait-all"}
	if want, got := expectedWait(t, e, ch.files, args...), waitAnswer(t, e, args...); got != want {
		t.Errorf("expected: %s\ndb: %s", want, got)
	}
	if read := ch.readNames(files); !slices.Contains(read, "plain") || slices.Contains(read, "mention") {
		t.Errorf("read %v", read)
	}
}

func waitRefusal(t *testing.T, e env, args ...string) string {
	t.Helper()
	code, out, errs := runTL(t, e, args...)
	if code != exitUsage || out != "" || !strings.Contains(errs, " refused: ") {
		t.Errorf("%q: expected refusal, got %d %q %q", args, code, out, errs)
	}
	return errs
}

func TestDBWaitRejectsChangedTranscripts(t *testing.T) {
	t.Parallel()
	e, files, _, ch := ownWaits(t)
	only := func(path string, change func(*waitFileRow)) func(string, int, *chFile, *waitFileRow) {
		return func(name string, _ int, f *chFile, r *waitFileRow) {
			if name == "wait-files" && f.path == path {
				change(r)
			}
		}
	}
	for name, tc := range map[string]struct {
		row  func(string, int, *chFile, *waitFileRow)
		want string
		asks int
	}{
		"gone":     {only(files["plain"], func(r *waitFileRow) { r.gone = true }), "is no longer in the database", 1},
		"rewound":  {func(name string, _ int, f *chFile, r *waitFileRow) { changeGen(name, f.path == files["plain"], r) }, "was loaded anew during the read", 1},
		"left out": {func(name string, _ int, f *chFile, r *waitFileRow) { changeGen(name, f.path == files["other"], r) }, "was loaded anew during the read", 1},
		"dropped": {func(name string, _ int, f *chFile, r *waitFileRow) {
			r.gone = name == "wait-check" && f.path == files["plain"]
		}, "was loaded anew during the read", 1},
		"dropped, never rewound": {func(name string, _ int, f *chFile, r *waitFileRow) {
			r.gen, r.gone = 0, name == "wait-check" && f.path == files["plain"]
		}, "was loaded anew during the read", 1},
	} {
		ch.reset()
		ch.row = tc.row
		if reason := waitRefusal(t, e, waitForms[0]...); !strings.Contains(reason, tc.want) {
			t.Errorf("%s: reason %q", name, reason)
		}
		if ch.count["wait-files"] != tc.asks {
			t.Errorf("%s: the rows were asked %d times", name, ch.count["wait-files"])
		}
	}
}

// Read only the loaded raw lines of a dirty or event-incomplete transcript.
func TestDBWaitReadsPartlyLoadedTranscripts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*waitFileRow)
		disk   bool
	}{
		"dirty":  {func(r *waitFileRow) { r.dirty, r.size = 1, 0 }, true},
		"unsent": {func(r *waitFileRow) { r.size++ }, true},
		"events": {func(*waitFileRow) {}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, files, _, ch := ownWaits(t)
			for _, f := range ch.files {
				if f.path != files["plain"] {
					continue
				}
				// The stored events and wait records omit a call.
				f.evLines = 0
				f.events = nil
				if tc.disk {
					f.lines -= 2
				}
			}
			ch.storeWaits(t)
			ch.row = func(_ string, _ int, f *chFile, r *waitFileRow) {
				if f.path == files["plain"] {
					tc.change(r)
				}
			}
			for _, args := range [][]string{waitForms[0], waitForms[7], {"00000011-0000", "--wait", waitProgram}} {
				ch.reset()
				if name == "unsent" {
					if reason := waitRefusal(t, e, args...); !strings.Contains(reason, "loaded in part") {
						t.Errorf("unsent: %s", reason)
					}
					continue
				}
				got := waitAnswer(t, e, args...)
				want := expectedWait(t, e, ch.files, args...)
				if name == "dirty" {
					const notice = "00000011: догружается, учтено строк 4\n"
					if strings.Count(got, notice) != 1 {
						t.Errorf("dirty notice: %s", got)
					}
					got = strings.Replace(got, notice, "", 1)
				}
				if got != want {
					t.Errorf("%q: got %s, want %s", args, got, want)
				}
				if !slices.Contains(ch.readNames(files), "plain") || ch.count["wait-files"] != 1 {
					t.Errorf("%q: read %v, asked %v", args, ch.readNames(files), ch.count)
				}
			}
		})
	}
}

func changeGen(name string, is bool, r *waitFileRow) {
	if name == "wait-check" && is {
		r.gen++
	}
}

// Only the lines of the snapshot are read: those loaded later may be half sent.
func TestDBWaitReadsTheLinesOfTheSnapshot(t *testing.T) {
	t.Parallel()
	e, files, _, ch := ownWaits(t)
	var cut int
	for _, f := range ch.files {
		if f.path == files["plain"] {
			f.lines -= 2
			f.evLines -= 2
			cut = f.lines
		}
	}
	got := waitAnswer(t, e, "00000011-0000", "--wait", waitProgram)
	if !strings.Contains(got, "2 wait event(s)") {
		t.Errorf("lines past the snapshot were read: %s", got)
	}
	last := ch.asked[len(ch.asked)-2]
	if last.Get("param_lines") != strconv.Itoa(cut) {
		t.Errorf("asked lines %q, want %d", last.Get("param_lines"), cut)
	}
}

func TestDBWaitReadErrorsRefuse(t *testing.T) {
	t.Parallel()
	e, _, _, ch := ownWaits(t)
	fail := func(code string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-ClickHouse-Exception-Code", code)
			http.Error(w, "Code: "+code+". DB::Exception: synthetic", http.StatusInternalServerError)
		}
	}
	for _, tc := range []struct {
		name, query string
		answer      func(http.ResponseWriter, *http.Request)
		want        string
		times       int
	}{
		{"sources", "files", fail("241"), "code 241", 1},
		{"busy sources", "files", fail("202"), "code 202", dbWaitAttempts},
		{"rows", "wait-files", fail("241"), "code 241", 1},
		{"commands", "wait-commands", fail("241"), "code 241", 1},
		{"completions", "wait-completions", fail("241"), "code 241", 1},
		{"check", "wait-check", fail("241"), "code 241", 1},
		{"lines", "raw", fail("241"), "code 241", 0},
		{"busy", "wait-commands", fail("202"), "code 202", dbWaitAttempts},
		{"row fields", "wait-files", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("1\t2\n")) }, "2 fields in a row", 1},
		{"row number", "wait-check", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("1\t2\t3\t4\t5\t6\tx\t8\n")) }, `"x"`, 1},
		{"text fields", "wait-commands", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("1\n")) }, "1 fields in a row", 1},
		{"text id", "wait-commands", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x\ty\n")) }, `file id "x"`, 1},
		{"no lines", "raw", func(http.ResponseWriter, *http.Request) {}, "cut after line 0", 0},
	} {
		ch.reset()
		ch.setAnswer(func(name string, _ int, w http.ResponseWriter, r *http.Request) bool {
			if name == tc.query {
				tc.answer(w, r)
			}
			return name == tc.query
		})
		if reason := waitRefusal(t, e, waitForms[0]...); !strings.Contains(reason, tc.want) {
			t.Errorf("%s: reason %q", tc.name, reason)
		}
		if tc.times > 0 && ch.count[tc.query] != tc.times {
			t.Errorf("%s: asked %d times, want %d", tc.name, ch.count[tc.query], tc.times)
		}
	}
	// a busy server is asked again
	ch.reset()
	ch.setAnswer(func(name string, n int, w http.ResponseWriter, r *http.Request) bool {
		if n < 3 && (name == "files" || name == "raw" || strings.HasPrefix(name, "wait-")) {
			fail("202")(w, r)
			return true
		}
		return false
	})
	if want, got := expectedWait(t, e, ch.files, waitForms[0]...), waitAnswer(t, e, waitForms[0]...); got != want {
		t.Errorf("after a busy server:\nexpected: %s\ndb: %s", want, got)
	}
}

// A server that stops sending lines does not hold the call.
func TestDBWaitStalledServerRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, files, _ := waitCorpus(t)
		ch := waitServerInMemory(t, &e, files)
		dbWaitStall = 200 * time.Millisecond
		t.Cleanup(func() { dbWaitStall = dbQueryTimeout })
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		for name, sent := range map[string]int{"headers": 0, "a line": 1} {
			ch.setAnswer(func(name string, _ int, w http.ResponseWriter, r *http.Request) bool {
				if name != "raw" {
					return false
				}
				if sent > 0 {
					var out bytes.Buffer
					for _, f := range ch.files {
						if strconv.FormatUint(f.id, 10) == r.URL.Query().Get("param_file_id") {
							ch.rawLines(&out, f, "1")
						}
					}
					_, _ = w.Write(out.Bytes())
					w.(http.Flusher).Flush()
				}
				select {
				case <-release:
				case <-time.After(20 * time.Second):
				}
				return true
			})
			start := time.Now()
			if reason := waitRefusal(t, e, "00000011-0000", "--wait", waitProgram); !strings.Contains(reason, errWaitStalled.Error()) {
				t.Errorf("after %s: reason %q", name, reason)
			}
			if took := time.Since(start); took != dbWaitStall {
				t.Errorf("after %s: held %s, want %s", name, took, dbWaitStall)
			}
		}
	})
}

// A slow read that keeps coming is not cut off.
func TestDBWaitSlowReadIsNotStalled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, files, _ := waitCorpus(t)
		ch := waitServerInMemory(t, &e, files)
		dbWaitStall = 400 * time.Millisecond
		t.Cleanup(func() { dbWaitStall = dbQueryTimeout })
		ch.setAnswer(func(name string, _ int, w http.ResponseWriter, r *http.Request) bool {
			if name != "raw" {
				return false
			}
			var out bytes.Buffer
			for _, f := range ch.files {
				if strconv.FormatUint(f.id, 10) == r.URL.Query().Get("param_file_id") {
					ch.rawLines(&out, f, r.URL.Query().Get("param_lines"))
				}
			}
			for part := range slices.Chunk(out.Bytes(), out.Len()/5+1) {
				time.Sleep(150 * time.Millisecond)
				_, _ = w.Write(part)
				w.(http.Flusher).Flush()
			}
			return true
		})
		args := []string{"00000011-0000", "--wait", waitProgram}
		if want, got := expectedWait(t, e, ch.files, args...), waitAnswer(t, e, args...); got != want {
			t.Errorf("expected: %s\ndb: %s", want, got)
		}
	})
}

// A changed stored line changes the answer.
func TestDBWaitAnswerComesFromTheStoredLines(t *testing.T) {
	t.Parallel()
	e, files, _, ch := ownWaits(t)
	ch.line = func(f *chFile, line int, raw string) string {
		if f.path == files["plain"] && line == 2 {
			return strings.Replace(raw, "10:01:02Z", "10:01:59Z", 1)
		}
		return raw
	}
	for _, args := range [][]string{waitForms[7], {"00000011-0000", "--wait", waitProgram}, {"00000011-0000", "--wait-all"}} {
		if want, got := expectedWait(t, e, ch.files, args...), waitAnswer(t, e, args...); got == want {
			t.Errorf("%q: the damaged line is not seen: %s", args, got)
		}
	}
}

// The read counts for the machine queue by the stored bytes of the transcripts it reads; the call run under the
// queue goes through the database and tells its freshness itself.
func TestDBWaitAdmission(t *testing.T) {
	e, files, keep := waitCorpus(t)
	ch := waitServer(t, &e, files)
	ran := []string{"rollout-ran", "rollout-undecoded", "rollout-escaped"} // known by the completions alone
	var rollouts, selected, every int64
	for name, path := range files {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		every += st.Size()
		if slices.Contains(keep, name) {
			selected += st.Size()
		}
		if waitrec.IsRollout(path) {
			rollouts += st.Size()
		}
		if slices.Contains(ran, name) || name == "rollout-other" {
			selected += st.Size() // searched for completions
		}
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	graft, selection := filepath.Join(dir, "graft"), filepath.Join(dir, "selection")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\necho \"queued $*\"\n"+
		"[ -z \"$TL_WAIT_SELECTION\" ] || mv \"$TL_WAIT_SELECTION\" "+dir+"/selection && touch \"$TL_WAIT_SELECTION\"\nexit 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	unsetEnv(t, "GRAFT_THREADS")
	old := heavyThreshold
	t.Cleanup(func() { heavyThreshold = old })
	for _, tc := range []struct {
		args      []string
		threshold int64
		queued    bool
		searches  int
		handed    bool
	}{
		{waitForms[0], rollouts, true, 0, false},
		{waitForms[0], rollouts + 1, true, 1, true},
		{waitForms[0], selected, true, 1, true},
		{waitForms[0], selected + 1, false, 1, false},
		{waitForms[7], every, true, 0, false},
		{waitForms[7], every + 1, false, 0, false},
	} {
		ch.reset()
		heavyThreshold = tc.threshold
		opts, err := parseArgs(tc.args, e.now)
		if err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		code := run(opts, e, &out, &errs)
		if queued := strings.HasPrefix(out.String(), "queued exec --heavy --local -- "); queued != tc.queued || queued != (code == 5) {
			t.Errorf("%q at %d: exit %d, %q", tc.args, tc.threshold, code, out.String())
		}
		if fresh := strings.Contains(errs.String(), "данные актуальны"); fresh == tc.queued {
			t.Errorf("%q at %d: stderr %q", tc.args, tc.threshold, errs.String())
		}
		if ch.count["wait-commands"] != tc.searches || ch.count["wait-completions"] != tc.searches || tc.queued && ch.count["raw"] > 0 {
			t.Errorf("%q at %d: asked %v", tc.args, tc.threshold, ch.count)
		}
		_, err = os.Stat(selection)
		if handed := err == nil; handed != tc.handed {
			t.Errorf("%q at %d: selection handed over: %v", tc.args, tc.threshold, err)
		}
		if left, err := filepath.Glob(filepath.Join(dir, "tl-wait-selection-*")); len(left) > 0 || err != nil {
			t.Errorf("%q at %d: left %q, %v", tc.args, tc.threshold, left, err)
		}
		if tc.handed {
			if err := os.Remove(selection); err != nil {
				t.Fatal(err)
			}
		}
	}
	// without the queue the call says so once, before or after the search
	t.Setenv("PATH", "/usr/bin:/bin")
	for _, threshold := range []int64{1, rollouts + 1} {
		heavyThreshold = threshold
		if got := waitAnswer(t, e, waitForms[0]...); strings.Count(got, "graft not in PATH") != 1 {
			t.Errorf("at %d without the queue: %s", threshold, got)
		}
	}
	// the call under the queue has no threshold and nothing to hand over
	t.Setenv("GRAFT_THREADS", "1")
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	for _, threshold := range []int64{1, rollouts + 1} {
		heavyThreshold = threshold
		if got := waitAnswer(t, e, waitForms[0]...); strings.Contains(got, "queue") {
			t.Errorf("at %d under the queue: %s", threshold, got)
		}
	}
}

// The call run under the queue searches only what its caller could not.
func TestDBWaitTakesTheSelectionOfItsCaller(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("CET", 3600) // of the names of the rollouts; set before the server starts: its goroutines read the zone with the clock
	t.Cleanup(func() { time.Local = local })
	e, files, keep := waitCorpus(t)
	ch := newWaitCH(t, files)
	srv := e.serve(t, ch)
	dir := t.TempDir()
	graft := filepath.Join(dir, "graft")
	selection := filepath.Join(dir, "selection")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\ncp \"$TL_WAIT_SELECTION\" "+selection+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	unsetEnv(t, "GRAFT_THREADS")
	old := heavyThreshold
	t.Cleanup(func() { heavyThreshold = old })
	var rollouts int64
	for _, f := range ch.files {
		if waitrec.IsRollout(f.path) {
			for _, l := range f.raw {
				rollouts += int64(len(l)) + 1
			}
		}
	}
	heavyThreshold = rollouts + 1
	hand := func(args ...string) {
		waitAnswer(t, e, args...)
		t.Setenv("GRAFT_THREADS", "1")
		t.Setenv(waitSelectionEnv, selection)
		ch.reset()
	}
	window := func(since, until string) []string {
		args := []string{"--all", "--codex", "--codex-ext", "--wait", waitProgram, "--since", since}
		if until != "" {
			args = append(args, "--until", until)
		}
		return args
	}
	searched := func() int {
		n := 0
		for _, q := range ch.asked {
			if q.Get("log_comment") == "tl:wait-commands" {
				n += len(chArray(q.Get("param_files")))
			}
		}
		return n
	}
	hand(window("2026-10-25T09:00:00Z", "2026-10-25T11:30:00Z")...)
	slices.Sort(keep)
	// the first line of restarted is after --until: it is not a transcript of such a window
	closed := slices.DeleteFunc(slices.Clone(keep), func(name string) bool { return name == "restarted" })
	for _, tc := range []struct {
		since, until string
		row          func(name string, n int, f *chFile, r *waitFileRow)
		searched     int
	}{
		{since: "2026-10-25T09:00:00Z", until: "2026-10-25T11:30:00Z"},
		{since: "2026-10-25T09:10:00Z", until: "2026-10-25T11:20:00Z"},
		{since: "2026-10-25T08:59:00Z", until: "2026-10-25T11:30:00Z", searched: len(files) - len(keep)},
		{since: "2026-10-25T09:00:00Z", until: "2026-10-25T11:31:00Z", searched: len(files) - len(keep)},
		{since: "2026-10-25T09:00:00Z", searched: len(files) - len(closed)},
		{since: "2026-10-25T09:00:00Z", until: "2026-10-25T11:30:00Z", searched: 1, row: func(_ string, _ int, f *chFile, r *waitFileRow) {
			if f.path == files["other"] {
				r.gen++
			}
		}},
		{since: "2026-10-25T09:00:00Z", until: "2026-10-25T11:30:00Z", searched: 1, row: func(_ string, _ int, f *chFile, r *waitFileRow) {
			if f.path == files["mention"] {
				r.lines--
				r.evLines--
			}
		}},
		// what runs the program is read whatever it got
		{since: "2026-10-25T09:00:00Z", until: "2026-10-25T11:30:00Z", row: func(_ string, _ int, f *chFile, r *waitFileRow) {
			if f.path == files["plain"] {
				r.gen++
			}
		}},
	} {
		args := window(tc.since, tc.until)
		ch.reset()
		ch.row = tc.row
		got := waitAnswer(t, e, args...)
		if n := searched(); n != tc.searched {
			t.Errorf("%q: %d transcripts searched, want %d", args, n, tc.searched)
		}
		want := keep
		if tc.until != "" {
			want = closed
		}
		if read := ch.readNames(files); !slices.Equal(read, want) {
			t.Errorf("%q: read %v\nwant %v", args, read, want)
		}
		if want := expectedWait(t, e, ch.files, args...); got != want {
			t.Errorf("%q:\nexpected: %s\ndb: %s", args, want, got)
		}
	}
	ch.row = nil
	// a window without an end is searched to the end of each transcript
	unsetEnv(t, "GRAFT_THREADS")
	unsetEnv(t, waitSelectionEnv)
	hand(window("2026-10-25T09:00:00Z", "")...)
	for _, until := range []string{"", "2026-10-25T11:30:00Z"} {
		ch.reset()
		waitAnswer(t, e, window("2026-10-25T09:00:00Z", until)...)
		if n := searched(); n != 0 {
			t.Errorf("until %q: %d transcripts searched", until, n)
		}
	}
	// a selection for another program, subcommand or database says nothing of this call
	t.Run("another database", func(t *testing.T) {
		e := e
		e.connect = func() (*chClient, error) { return newCHClient(srv.URL, "tr_other") }
		if reason := waitRefusal(t, e, waitForms[0]...); !strings.Contains(reason, `for "toolprog" of database "tr", the call for "toolprog" of "tr_other"`) {
			t.Errorf("reason %q", reason)
		}
	})
	for _, asked := range []string{waitProgram + " run", "otherprog"} {
		args := append(slices.Clone(waitForms[0][:len(waitForms[0])-1]), asked)
		if reason := waitRefusal(t, e, args...); !strings.Contains(reason, `for "toolprog" of database "tr", the call for "`+asked+`"`) {
			t.Errorf("%q: reason %q", args, reason)
		}
	}
	// a selection that does not read is refused
	for name, content := range map[string]string{"cut": "{", "empty": "", "none": "null", "no fields": "{}"} {
		if err := os.WriteFile(selection, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if reason := waitRefusal(t, e, waitForms[0]...); !strings.Contains(reason, "selection of the call") {
			t.Errorf("%s: reason %q", name, reason)
		}
	}
	if err := os.Remove(selection); err != nil {
		t.Fatal(err)
	}
	if reason := waitRefusal(t, e, waitForms[0]...); !strings.Contains(reason, "selection of the call") {
		t.Errorf("missing: reason %q", reason)
	}
}

// A rollout whose name tells a start after --until is neither asked for nor read, even when it has wait events.
func TestDBWaitLeavesOutLaterRollouts(t *testing.T) {
	t.Parallel()
	e, files, _ := waitCorpus(t)
	until := time.Date(2026, 10, 25, 11, 0, 0, 0, time.UTC)
	for name, at := range map[string]time.Time{"late": until.Add(time.Second), "last": until} {
		files[name] = filepath.Join(e.home, ".local", "state", "worker", "t7"+name, "codex", "sessions", "2026", "10", "25",
			"rollout-"+at.Local().Format("2006-01-02T15-04-05")+"-00000077-0000-7000-8000-000000000001.jsonl")
		writeWorkFile(t, files[name], waitRollout(t, 60, name, waitProgram+" run", "", nil))
	}
	ch := waitServer(t, &e, files)
	var late string
	for _, f := range ch.files {
		if f.path == files["late"] {
			late = strconv.FormatUint(f.id, 10)
		}
	}
	for _, args := range [][]string{
		{"--all", "--codex", "--since", "2026-10-25T09:00:00Z", "--until", until.Format(time.RFC3339), "--wait", waitProgram},
		{"--all", "--codex", "--since", "2026-10-25T09:00:00Z", "--until", until.Format(time.RFC3339), "--wait-all"},
	} {
		ch.reset()
		want, got := expectedWait(t, e, ch.files, args...), waitAnswer(t, e, args...)
		if got != want {
			t.Errorf("%q:\nexpected: %s\ndb: %s", args, want, got)
		}
		read := ch.readNames(files)
		if slices.Contains(read, "late") || !slices.Contains(read, "last") {
			t.Errorf("%q: read %v", args, read)
		}
		for _, q := range ch.asked {
			if strings.HasPrefix(q.Get("log_comment"), "tl:wait-") && slices.Contains(chArray(q.Get("param_files")), late) {
				t.Errorf("%q: %s asks for the later rollout", args, q.Get("log_comment"))
			}
		}
	}
}

// Every transcript left out of the reading is checked: rewritten, it could have got commands of the program.
func TestDBWaitChecksWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	e, files, keep, ch := ownWaits(t)
	for name, path := range files {
		if slices.Contains(keep, name) {
			continue
		}
		ch.row = func(query string, _ int, f *chFile, r *waitFileRow) { changeGen(query, f.path == path, r) }
		if reason := waitRefusal(t, e, waitForms[0]...); !strings.Contains(reason, "was loaded anew during the read") {
			t.Errorf("%s: reason %q", name, reason)
		}
	}
}

// slowWriter takes pause for a line that holds mark.
type slowWriter struct {
	mark  string
	pause time.Duration
	slept int
}

func (w *slowWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.mark) {
		w.slept++
		time.Sleep(w.pause)
	}
	return len(p), nil
}

// The work of the call between its queries does not count against the time of a query.
func TestDBWaitTimesQueriesOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, files, _ := waitCorpus(t)
		ch := waitServerInMemory(t, &e, files)
		dbWaitQuery = time.Second
		t.Cleanup(func() { dbWaitQuery = dbQueryTimeout })
		want := expectedWait(t, e, ch.files, waitForms[0]...)
		for _, after := range []string{"tl: db wait-files ", "tl: db wait-commands ", "wait read"} {
			trace := &slowWriter{mark: after, pause: dbWaitQuery + dbWaitQuery/4}
			e.dbTrace = trace
			if got := waitAnswer(t, e, waitForms[0]...); got != want || trace.slept == 0 {
				t.Errorf("%d pauses after %s:\nexpected: %s\ndb: %s", trace.slept, after, want, got)
			}
		}
	})
}

// A query that does not end sends the call to the files, and is not asked again.
func TestDBWaitQueryThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, files, _ := waitCorpus(t)
		ch := waitServerInMemory(t, &e, files)
		dbWaitQuery = 300 * time.Millisecond
		t.Cleanup(func() { dbWaitQuery = dbQueryTimeout })
		for _, query := range []string{"files", "wait-files", "wait-commands", "wait-completions", "wait-check"} {
			ch.reset()
			ch.setAnswer(func(name string, _ int, _ http.ResponseWriter, r *http.Request) bool {
				if name != query {
					return false
				}
				// the server sees the client leave once the body is read
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
				}
				select {
				case <-r.Context().Done():
				case <-time.After(20 * time.Second):
				}
				return true
			})
			start := time.Now()
			if reason := waitRefusal(t, e, waitForms[0]...); !strings.Contains(reason, "deadline exceeded") || time.Since(start) != dbWaitQuery {
				t.Errorf("%s: held %s, want %s, reason %q", query, time.Since(start), dbWaitQuery, reason)
			}
			if n := ch.times(query); n != 1 {
				t.Errorf("%s: asked %d times", query, n)
			}
		}
	})
}

// Each next attempt comes later than the last: repeating does not load a busy server more.
func TestDBWaitPausesBetweenAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, files, _ := waitCorpus(t)
		ch := waitServerInMemory(t, &e, files)
		short := dbWaitPause
		dbWaitPause = 20 * time.Millisecond
		t.Cleanup(func() { dbWaitPause = short })
		busy := func(query string) {
			ch.setAnswer(func(name string, _ int, w http.ResponseWriter, _ *http.Request) bool {
				if name != query {
					return false
				}
				w.Header().Set("X-ClickHouse-Exception-Code", "202")
				http.Error(w, "Code: 202. DB::Exception: synthetic", http.StatusInternalServerError)
				return true
			})
		}
		for _, tc := range []struct {
			name, query string
			args        []string
			set         func()
		}{
			{"busy files", "files", waitForms[0], func() { busy("files") }},
			{"busy commands", "wait-commands", waitForms[0], func() { busy("wait-commands") }},
			{"busy lines", "raw", []string{"00000011-0000", "--wait", waitProgram}, func() { busy("raw") }},
		} {
			ch.reset()
			tc.set()
			waitRefusal(t, e, tc.args...)
			at := ch.at[tc.query]
			if len(at) != dbWaitAttempts {
				t.Errorf("%s: %d attempts", tc.name, len(at))
			}
			for i := 1; i < len(at); i++ {
				if gap, want := at[i].Sub(at[i-1]), time.Duration(i)*dbWaitPause; gap != want {
					t.Errorf("%s: attempt %d after %s, want %s", tc.name, i+1, gap, want)
				}
			}
		}
	})
}

func TestWaitPauseEndsWithTheCall(t *testing.T) {
	short := dbWaitPause
	dbWaitPause = time.Hour
	t.Cleanup(func() { dbWaitPause = short })
	ctx, cancel := context.WithCancelCause(t.Context())
	stop := errors.New("the call ended")
	time.AfterFunc(20*time.Millisecond, func() { cancel(stop) })
	done := make(chan error, 1)
	go func() { done <- waitPause(ctx, 1) }()
	select {
	case err := <-done:
		if !errors.Is(err, stop) {
			t.Errorf("waitPause = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the pause outlasts the call")
	}
}

// keepsProgram checks that the text is not skipped for any program it runs.
func keepsProgram(t *testing.T, text string) (programs int) {
	t.Helper()
	calls, invalid := parseWaitCalls(text)
	for i := range calls {
		if name := calls[i].Name; matchedWaitCallData(calls, invalid, name, "") {
			programs++
			if !mayRunProgram(text, name) {
				t.Errorf("%q runs %q and is skipped", text, name)
			}
		}
	}
	return programs
}

// A command is skipped without a parse only when the parse would find no call of the program: in the ways to write a
// name the parser of commands is tested with, and in random commands put together from them.
func TestMayRunProgramSkipsNoCall(t *testing.T) {
	if testing.Short() {
		t.Skip("parser property sweep runs in graft test-heavy")
	}
	var pool []string
	tests, err := filepath.Glob("../../shellcmd/*_test.go")
	if err != nil || len(tests) == 0 {
		t.Fatalf("no tests of the parser: %v", err)
	}
	for _, path := range tests {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && len(lit.Value) < 400 {
				if text, err := strconv.Unquote(lit.Value); err == nil {
					pool = append(pool, text)
				}
			}
			return true
		})
	}
	programs := 0
	for _, text := range pool {
		programs += keepsProgram(t, text)
	}
	if programs < 500 {
		t.Errorf("%d commands of the parser's tests run %d programs", len(pool), programs)
	}
	parts := []string{"tool", "prog", "toolprog", "t", "ool", "'", "'", `"`, `"`, `\`, "\\\n", "\\\x00\r\n", "\n", "\r", "\t", " ", " ", ";", "&&", "|", "$", "$'", `$"`, "$p", "${p}", `"$p"`,
		"p=", "p+=", "export p=", "`", "$(", ")", "(", "{", "}", "/bin/", `\x74`, `\164`, `\0164`, `\u0074`, `\c@`, "printf ", "echo ", "echo -e ", "| bash", "eval ", "bash -c ", "env ", "timeout 5 ",
		"cat ", "head ", "cd /x", "<<E\n", "<<-E\n\t", "\nE\n", "IFS=x", "#", "&", "%s", "*", "~", ",", "+", "=", "-", "\x00", "\xff", "é"}
	rng := rand.New(rand.NewPCG(1, 2))
	words := []string{"my", "dir", " ", `\ `, ",", `\,`, "/", "/", `"`, `"`, "'", "'", "{", "}", `\}`, `\"`, "x", "..", "$p", "/to", "/tool", "/t"}
	programs = 0
	for range 20000 {
		var b strings.Builder
		for range 1 + rng.IntN(5) {
			b.WriteString(words[rng.IntN(len(words))])
		}
		programs += keepsProgram(t, "{"+b.String()+[]string{"", "/to", `"/to"`, `/t"`, "/to'"}[rng.IntN(5)]+",x}"+[]string{"olprog", "prog", "oolprog"}[rng.IntN(3)]+" x")
	}
	if programs < 7000 {
		t.Errorf("commands with braces run %d programs", programs)
	}
	programs = 0
	skipped := 0
	for range 60000 {
		var b strings.Builder
		for range 1 + rng.IntN(9) {
			b.WriteString(parts[rng.IntN(len(parts))])
		}
		text := b.String()
		programs += keepsProgram(t, text)
		if matched := matchedWaitCommand(text, waitProgram, ""); !mayRunProgram(text, waitProgram) {
			skipped++
			if matched {
				t.Errorf("%q runs %s and is skipped", text, waitProgram)
			}
		}
	}
	if programs < 5000 || skipped < 5000 {
		t.Errorf("random commands run %d programs, %d are skipped", programs, skipped)
	}
	for _, text := range append([]string{`$'\164oolprog'`, `$'\u0074oolprog'`, `$'\U00000074oolprog'`, `$"tool"prog`, "{tool,x}prog", "tool{p,}rog", "{{/bin/to,x},y}olprog", "t{o{o,x},y}lprog", `t{"oo",x}lprog`, "{ echo a; }; tool{p..s}rog", `{"my dir/to",x}olprog`, `{/some\ dir/to,x}olprog`, `{"my,dir/to",x}olprog`, `{my\,dir/to,x}olprog`, `{"it's,a/to",x}olprog`, `{"a}b/to",x}olprog`, `{'a"{b,/to',x}olprog`,
		`{\"/to,x}olprog`, `{\"\"" /to",x}olprog`, `{${p:-x,y}/to,x}olprog`, "tool\x00prog", "tool\\\x00\r\nprog", "p=to'ol'prog; $p x"}, waitComposed...) {
		if strings.Contains(text, waitProgram) || !matchedWaitCommand(text, waitProgram, "") {
			t.Errorf("%q does not compose %s", text, waitProgram)
		}
		if !mayRunProgram(text, waitProgram) {
			t.Errorf("%q is skipped", text)
		}
	}
	for _, text := range []string{"otherprog run", "grep -rn 'tool' \"$HOME\"", "tool prog", "$tool/prog", "{x,tool}pro", "t{x,y}ool prog", "{too l,x}prog", "{prog}tool", "tool{prog}", "too{l", "{ cd ..; ls x, y; }", "{\tcd ..;}", `sed 's/\.//' x`, "for f in a; do\n\techo $f\ndone"} {
		if mayRunProgram(text, waitProgram) {
			t.Errorf("%q is parsed", text)
		}
	}
	for _, prog := range []string{"a'b", "a b", "a\tb", "a$b", `a\b`, "a/b", ""} {
		if !mayRunProgram("x", prog) {
			t.Errorf("a command is skipped for %q", prog)
		}
	}
}

func TestHeadLinesKeepsTheFirstLines(t *testing.T) {
	for _, step := range []int{1, 2, 3, 100} {
		h := &headLines{left: 2}
		for part := range slices.Chunk([]byte("a\nbb\nccc\n"), step) {
			if n, err := h.Write(part); n != len(part) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		if got := h.text.String(); got != "a\nbb\n" {
			t.Errorf("by %d: %q", step, got)
		}
	}
}

// A call of CommandTools has a command and a call of any other tool has none, so their events are all the commands there are.
func TestToolsWithCommandsAreCommandTools(t *testing.T) {
	for _, who := range []string{"Bash", "exec", "exec_command", "shell", "shell_command", "local_shell", "Read", "Write", "write_stdin", "mcp__x__exec", "bash"} {
		r := waitrec.FromEvent(transcript.Event{Role: transcript.Cmd, Who: who, Text: "run it", Raw: json.RawMessage(`{"command":"run it"}`)})
		if got, want := r.Command != "", slices.Contains(transcriptwaits.CommandTools(), who); got != want {
			t.Errorf("%s has a command: %v, want %v", who, got, want)
		}
	}
	if got := transcriptwaits.CommandTools(); !slices.Equal(got, []string{"Bash", "exec", "exec_command", "local_shell", "shell", "shell_command"}) {
		t.Errorf("CommandTools = %q", got)
	}
}

// The timer runs only while a read waits for the server, not while the lines are parsed.
func TestStallReaderTimesReadsOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dbWaitStall = 50 * time.Millisecond
		t.Cleanup(func() { dbWaitStall = dbQueryTimeout })
		slotEnv(t, 1)
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintln(w, 1)
		}))
		err := slotClient(t).EachTSV(t.Context(), chQuery{Name: "slow-handler", SQL: "SELECT 1"}, func([]string) error {
			time.Sleep(4 * dbWaitStall)
			probeSlot(t, false)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

// A command of wrappers alone whose call runs inside and outside a loop is skipped by --wait-all as by --wait,
// while the rest of the answer stays the same.
func TestWaitAllSkipsWrapperCallInAndOutOfLoop(t *testing.T) {
	t.Parallel()
	answers := func(withMixed bool) map[string]string {
		e := fakeHome(t)
		var rows []string
		for i := range 2 {
			rows = append(rows, waitRowsOf(i+1, 2, fmt.Sprintf("plain%d", i), "echo hello")[:2]...)
			rows = append(rows, waitRowsOf(i+4, 3, fmt.Sprintf("other%d", i), "echo a; for x in a b; do echo b; done")[:2]...)
			// not counted for running two programs, which is not a loop ambiguity
			rows = append(rows, waitRowsOf(i+10, 4, fmt.Sprintf("two%d", i), "make; git status; echo x; for x in a b; do echo x; done")[:2]...)
			// a background call is not the waited one, inside the loop or outside it
			rows = append(rows, waitRowsOf(i+13, 6, fmt.Sprintf("bgout%d", i), "echo hello & for x in a; do echo hello; done")[:2]...)
			rows = append(rows, waitRowsOf(i+16, 7, fmt.Sprintf("bgin%d", i), "echo hello; for x in a; do echo hello & done")[:2]...)
			rows = append(rows, waitRowsOf(i+19, 8, fmt.Sprintf("bgtwice%d", i), "echo hello; echo hello; for x in a; do echo hello & done")[:2]...)
			if withMixed {
				rows = append(rows, waitRowsOf(i+7, 5, fmt.Sprintf("mixed%d", i), "echo hello; for x in a b; do echo hello; done")[:2]...)
			}
		}
		path := writeReviewClaude(t, e, "-home-x-proj", "00000011-0000-4000-8000-000000000002", rows...)
		ch := waitServer(t, &e, map[string]string{"mixed": path})
		ch.storeWaits(t)
		got := map[string]string{}
		for _, args := range [][]string{
			{"--all", "--since", "2026-10-25T00:00:00Z", "--wait", "echo hello", "--q", "50"},
			{"--all", "--since", "2026-10-25T00:00:00Z", "--wait-all"},
		} {
			got[strings.Join(args, " ")] = waitAnswer(t, e, args...)
		}
		return got
	}
	without, with := answers(false), answers(true)
	notice := "tl: skipped 2 wait call(s): the same program ran inside and outside a loop, so its wait is ambiguous\n"
	for form, answer := range with {
		if !strings.Contains(answer, notice) {
			t.Errorf("%s lacks the skip notice:\n%s", form, answer)
		}
		if rest := strings.Replace(answer, notice, "", 1); rest != without[form] {
			t.Errorf("%s: the skipped calls changed the answer:\nwith: %s\nwithout: %s", form, rest, without[form])
		}
	}
	for form, answer := range without {
		if strings.Contains(answer, "skipped") {
			t.Errorf("%s reports a skip with no ambiguous call:\n%s", form, answer)
		}
	}
	// the wrapper calls without the ambiguity are still counted
	all := without["--all --since 2026-10-25T00:00:00Z --wait-all"]
	for _, row := range []string{"\techo\thello\t4\t", "\techo\ta\t2\t"} {
		if !strings.Contains(all, row) {
			t.Errorf("--wait-all lacks the row %q:\n%s", row, all)
		}
	}
}

func TestWaitUnrecordedIncludesLastTranscriptLine(t *testing.T) {
	files := []waitFile{{row: transcriptdb.File{ID: 7, Lines: 12}}}
	first, unrecorded := waitUnrecorded(files, map[uint64]uint64{7: 12})
	if first != "[12]" || unrecorded != "[7]" {
		t.Fatalf("waitUnrecorded = (%q, %q), want ([12], [7])", first, unrecorded)
	}
}
