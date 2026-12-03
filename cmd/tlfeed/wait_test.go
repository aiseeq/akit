package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
)

var waitBase = time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)

func rolloutPath(home string) string {
	return filepath.Join(home, ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-00-00-0199abcd-1111-7000-8000-000000000001.jsonl")
}

// waitRollout — a rollout with commands, their outputs, a command left running and polled, and the results of the
// commands, one of them without an end time.
func waitRollout(base time.Time) []byte {
	at := func(sec int) string {
		return base.Add(time.Duration(sec) * time.Second).Format("2006-01-02T15:04:05.000Z")
	}
	done := func(sec, start, end int, command string) string {
		ms := func(s int) int64 {
			if s == 0 {
				return 0
			}
			return base.Add(time.Duration(s) * time.Second).UnixMilli()
		}
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["sh","-lc",%q],"exit_code":0}}}`,
			at(sec), ms(start), ms(end), command)
	}
	item := func(sec int, payload string) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":%s}`, at(sec), payload)
	}
	return []byte(strings.Join([]string{
		fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":"synthetic","cwd":"/work/repo"}}`, at(0)),
		item(1, `{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"await exec_command({cmd: 'make build'})"}`),
		done(3, 1, 3, "make build"),
		item(4, `{"type":"custom_tool_call_output","call_id":"c1","output":"Script completed\nOutput:\nok"}`),
		item(5, `{"type":"function_call","name":"exec_command","call_id":"c2","arguments":"{\"cmd\":\"printf 'a\\tb\\\\n'; sleep 90\"}"}`),
		item(6, `{"type":"function_call_output","call_id":"c2","output":"Process running with session ID 7"}`),
		item(7, `{"type":"function_call","name":"write_stdin","call_id":"c3","arguments":"{\"session_id\":7,\"chars\":\"\"}"}`),
		done(90, 5, 0, "never ended"),
		done(95, 5, 95, "printf 'a\tb\\n'; sleep 90"),
		item(96, `{"type":"function_call_output","call_id":"c3","output":"Process exited with code 0"}`),
	}, "\n") + "\n")
}

// waitClaude — a Claude transcript with two calls in one reply, one of them in the background, and a failed one.
func waitClaude(base time.Time) []byte {
	at := func(sec int) string {
		return base.Add(time.Duration(sec) * time.Second).Format("2006-01-02T15:04:05.000Z")
	}
	return []byte(strings.Join([]string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"go"}}`, at(0)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"m1","content":[{"type":"text","text":"now"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make test"}},{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"serve","run_in_background":true}}]}}`, at(1)),
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"failed\twith\nlines"},{"type":"tool_result","tool_use_id":"t2","content":"started"}]}}`, at(9)),
	}, "\n") + "\n")
}

// waitRows — the rows wait_calls has of the file, as rec, place and fields, in order.
func (f *fakeCH) waitRows(id uint64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rows["wait_calls"] {
		if r[1] == strconv.FormatUint(id, 10) {
			out = append(out, fmt.Sprintf("%6s/%s/%s v%s %q", r[2], r[3], r[4], r[0], r[5:]))
		}
	}
	slices.Sort(out)
	return out
}

func ranAt(t time.Time) bool { return t.UTC().Year() >= 2000 && t.UTC().Year() < 2100 }

// readWaits — the same of the first n lines of a file as transcript reads it whole.
func readWaits(t *testing.T, path string, lines int) []string {
	t.Helper()
	var out []string
	add := func(w waitrec.Record, seq int, rec string) {
		if w.Line > lines {
			return
		}
		fields := []string{msTime(w.Time), msTime(w.Started), w.CallID, w.MessageID, w.Who, strconv.FormatBool(w.Sidechain), strconv.FormatBool(w.BG),
			strconv.FormatBool(w.Poll), strconv.FormatBool(w.Running), w.Session, w.Command, w.ErrText}
		out = append(out, fmt.Sprintf("%6d/%d/%s v%d %q", w.Line, seq, rec, waitrec.Version, fields))
	}
	line, seq := 0, 0
	if _, err := transcript.ReadWithCodexCommandsDiscardOutput(path, func(e transcript.Event) {
		if e.Line != line {
			line, seq = e.Line, 0
		}
		if e.Role == transcript.Cmd || e.Role == transcript.Out {
			add(waitrec.FromEvent(e), seq, string(e.Role))
		}
		seq++
	}, func(r transcript.CodexCommandResult) {
		if !strings.HasPrefix(filepath.Base(path), "rollout-") || !ranAt(r.Started) {
			return
		}
		w := waitrec.Record{Time: r.Completed, Started: r.Started, Line: r.Line, Command: r.Command}
		if !ranAt(r.Completed) {
			w.Time, w.Running = r.Started, true
		}
		add(w, 0, "done")
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// sameWaits: wait_calls has each wait record of the lines loaded, once, and a cmd or out row for each of events.
func (h *harness) sameWaits(l *loader, path string) {
	h.t.Helper()
	f := l.files[path]
	if f == nil {
		h.t.Fatalf("%s not followed", path)
	}
	got, want := h.fake.waitRows(f.id), readWaits(h.t, path, f.evLines)
	if !slices.Equal(got, want) {
		h.t.Fatalf("wait_calls:\n%s\ntranscript:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	var events, waits []string
	for _, r := range h.fake.rows["events"] {
		if r[1] == strconv.FormatUint(f.id, 10) && (r[7] == "cmd" || r[7] == "out") {
			events = append(events, strings.Join([]string{r[5], r[6], r[7], r[0]}, "/"))
		}
	}
	for _, r := range h.fake.rows["wait_calls"] {
		if r[1] == strconv.FormatUint(f.id, 10) && r[4] != "done" {
			waits = append(waits, strings.Join(r[2:6], "/"))
		}
	}
	slices.Sort(events)
	slices.Sort(waits)
	if len(events) == 0 || !slices.Equal(events, waits) {
		h.t.Fatalf("cmd and out rows of events %v, of wait_calls %v", events, waits)
	}
}

// A file loaded whole, a line a pass, with every line in its own insert, and by a loader started anew halfway: the same
// rows each time.
func TestWaitRowsInPieces(t *testing.T) {
	for name, data := range map[string][]byte{"rollout": waitRollout(waitBase), "claude": waitClaude(waitBase)} {
		for _, mode := range []string{"whole", "lines", "inserts", "restart"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				h := newHarness(t)
				path := claudePath(h.home)
				if name == "rollout" {
					path = rolloutPath(h.home)
				}
				lines := bytes.SplitAfter(data, []byte{'\n'})
				first := data
				if mode != "whole" {
					first = lines[0]
				}
				write(t, path, first)
				l := h.loader(nil)
				switch mode {
				case "lines", "restart":
					for _, line := range lines[1:] {
						appendTo(t, path, line)
						if mode == "restart" {
							l = h.loader(nil)
						} else {
							h.pass(l)
						}
					}
				case "inserts":
					l.cfg.batch = 1
					appendTo(t, path, bytes.Join(lines[1:], nil))
					h.pass(l)
				}
				h.same(l, path)
				h.sameWaits(l, path)
			})
		}
	}
}

// The fixtures hold every kind of record, so the tests that compare rows with them compare something.
func TestWaitFixtureHasAllKinds(t *testing.T) {
	dir := t.TempDir()
	rollout, claude := filepath.Join(dir, "rollout-x.jsonl"), filepath.Join(dir, "x.jsonl")
	write(t, rollout, waitRollout(waitBase))
	write(t, claude, waitClaude(waitBase))
	all := strings.Join(append(readWaits(t, rollout, 100), readWaits(t, claude, 100)...), "\n")
	if n := strings.Count(all, "/done v"); n != 3 {
		t.Errorf("%d done records, want 3: the one without an end too\n%s", n, all)
	}
	for _, want := range []string{"/1/cmd v", "/2/cmd v", "/1/out v", `"true" "false" "false" "" "serve"`, `"true" "false" "7"`, `"true" "7"`, `"\"failed\\twith\\nlines\""`, "a\\tb"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %s in\n%s", want, all)
		}
	}
}

// The results of commands are only those of rollouts, as tl takes them.
func TestWaitDoneOnlyOfRollouts(t *testing.T) {
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, append(waitClaude(waitBase), waitRollout(waitBase)...))
	l := h.loader(nil)
	for _, r := range h.fake.waitRows(l.files[path].id) {
		if strings.Contains(r, "/done ") {
			t.Fatalf("a done row of a transcript that is no rollout: %s", r)
		}
	}
}

// Times no server column holds: a result with such an end is kept without one, as tl takes it, one with such a start
// not at all, and an event past the last time of DateTime64 gets that time. Each row is one the server can take.
func TestWaitImpossibleTimes(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	ms := waitBase.UnixMilli()
	far := []int64{ms * 1000, ms / 1000, -1, 0, maxMS.UnixMilli() + 1, 1<<63 - 1, -1 << 63}
	result := func(start, end int64) string {
		return fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["x"],"exit_code":0}}}`+"\n", start, end)
	}
	data := waitRollout(waitBase)
	for _, n := range far {
		data = append(data, result(ms, n)+result(n, ms)...)
	}
	data = append(data, `{"timestamp":"9999-12-31T23:59:59-01:00","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c9","arguments":"{\"cmd\":\"late\"}"}}`+"\n"...)
	write(t, path, data)
	l := h.loader(nil)
	h.sameWaits(l, path)
	kept := 0
	h.fake.mu.Lock()
	for _, r := range h.fake.rows["wait_calls"] {
		for _, at := range r[5:7] {
			if len(at) != len("2006-01-02 15:04:05.000") || at > "2299-12-31 23:59:59.999" {
				t.Errorf("time %q in %q", at, r)
			}
		}
		if n, _ := strconv.Atoi(r[2]); n > 10 && r[4] == "done" {
			kept++
			if r[5] != "2026-10-25 10:00:00.000" || r[6] != r[5] || r[13] != "true" {
				t.Errorf("a result without an end: %q", r)
			}
		}
	}
	h.fake.mu.Unlock()
	if kept != len(far) {
		t.Errorf("%d results kept, want %d", kept, len(far))
	}
	f := l.files[path]
	c := &checker{srv: h.srv, db: "tq", out: &h.log, now: func() time.Time { return waitBase.Add(24 * time.Hour) }}
	var n waitCounts
	if err := c.verifyWaits(&n, strconv.FormatUint(f.id, 10), path, f.evLines, strconv.FormatUint(f.gen, 10)); err != nil {
		t.Fatal(err)
	}
	if n.bad != 0 || n.rows != 9+len(far)+1 {
		t.Errorf("verify %+v: %s", n, h.log.String())
	}
}

// Lines past the stored ones whose wait_calls insert comes before the files row that moves ev_lines, under a dirty row,
// also when the insert has rows of no other table.
func TestWaitRowsBeforeEvLines(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	l.cfg.batch = 1
	if err := l.reloadEvents(l.files[path]); err != nil { // raw stays, so a result line is alone in its insert
		t.Fatal(err)
	}
	h.pass(l)
	h.sameWaits(l, path)
	alone := false
	var dirty string
	evLines, before := 0, ""
	for _, s := range h.fake.sentTo("") {
		switch s.table {
		case "files":
			dirty = s.rows[0][fileCol["dirty"]]
			evLines, _ = strconv.Atoi(s.rows[0][fileCol["ev_lines"]])
		case "wait_calls":
			alone = alone || before == "files"
			for _, r := range s.rows {
				if line, _ := strconv.Atoi(r[2]); dirty != "1" || line <= evLines {
					t.Fatalf("wait row of line %d sent after a files row with ev_lines %d, dirty %s", line, evLines, dirty)
				}
			}
		}
		before = s.table
	}
	if !alone {
		t.Fatal("no insert of wait_calls rows alone")
	}
}

// A repeat of an insert whose answer was lost adds no row; a refused one is sent again.
func TestWaitInsertRepeated(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	lines := bytes.SplitAfter(waitRollout(waitBase), []byte{'\n'})
	write(t, path, bytes.Join(lines[:5], nil))
	h.fake.lose["wait_calls"], h.fake.fail["wait_calls"] = 2, 0
	l := h.loader(nil)
	h.sameWaits(l, path)
	h.fake.set(func(f *fakeCH) { f.fail["wait_calls"] = 3 })
	appendTo(t, path, bytes.Join(lines[5:], nil))
	h.pass(l)
	h.sameWaits(l, path)
	if sent := h.fake.sentTo("wait_calls"); len(sent) != 4 || sent[0].token != sent[2].token || sent[3].token != part(l.files[path], 6) {
		t.Fatalf("wait_calls inserts %+v", sent)
	}
}

// Two files in one insert: the token names both.
func TestWaitTokenNamesEveryFile(t *testing.T) {
	h := newHarness(t)
	a, b := rolloutPath(h.home), filepath.Join(filepath.Dir(rolloutPath(h.home)), "rollout-second.jsonl")
	write(t, a, waitRollout(waitBase))
	write(t, b, waitRollout(waitBase))
	l := h.loader(nil)
	want := part(l.files[a], 2) + "," + part(l.files[b], 2)
	if sent := h.fake.sentTo("wait_calls"); len(sent) != 1 || sent[0].token != want {
		t.Fatalf("wait_calls inserts %+v, want one with token %s", sent, want)
	}
}

// Another loader took the file on: the insert the server turned away is an error, and no clean row claims its lines.
func TestWaitInsertOfOldGeneration(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	f := l.files[path]
	lines := f.lines
	p := h.fake.pauseNext("wait_calls")
	appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
	failed := make(chan error, 1)
	go func() { failed <- l.pass(false) }()
	select {
	case <-p.arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("no wait_calls insert came")
	}
	other := *f
	other.gen++
	var row bytes.Buffer
	fileRow(&row, &other, l.nextVer(), false)
	h.fake.set(func(f *fakeCH) { f.rows["files"] = append(f.rows["files"], tsvRows(row.Bytes())...) })
	close(p.release)
	if err := <-failed; err == nil || !strings.Contains(err.Error(), "insert wait_calls: the server wrote 0 of ") {
		t.Fatalf("pass: %v", err)
	}
	if f.ack.evLines != lines {
		t.Fatalf("%d lines confirmed, want %d", f.ack.evLines, lines)
	}
}

func TestWaitRowsAfterRewind(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	h.sameWaits(l, path)
	write(t, path, append(waitRollout(waitBase.Add(time.Minute)), waitRollout(waitBase.Add(time.Hour))...)) // other bytes, longer
	h.pass(l)
	h.sameWaits(l, path)
	write(t, path, waitRollout(waitBase.Add(2 * time.Minute))[:900]) // shorter than loaded
	h.pass(l)
	h.sameWaits(l, path)
	if !strings.Contains(h.log.String(), "rewind") {
		t.Fatalf("log %q", h.log.String())
	}
}

// The events of a rollout are made again once it begins to write message events; so are its wait rows.
func TestWaitRowsAfterMessageEventsBegan(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	appendTo(t, path, []byte(`{"timestamp":"2026-10-25T10:51:00.000Z","type":"event_msg","payload":{"type":"user_message","message":"second question","images":[]}}`+"\n"))
	h.pass(l)
	h.same(l, path)
	h.sameWaits(l, path)
	if !strings.Contains(h.log.String(), "message events appeared") {
		t.Fatalf("log %q", h.log.String())
	}
}

// Rows past ev_lines go whatever the version that wrote them; those up to it and those of other files stay.
func TestPurgeWaitRows(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	f := l.files[path]
	f.evLines = 3
	id := strconv.FormatUint(f.id, 10)
	h.fake.set(func(c *fakeCH) {
		c.rows["wait_calls"] = [][]string{{"1", id, "2"}, {"2", id, "3"}, {"1", id, "4"}, {"2", id, "9"}, {"1", "77", "9"}}
	})
	if err := l.purge(f, "synthetic", false); err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(h.fake.rows["wait_calls"]), fmt.Sprint([][]string{{"1", id, "2"}, {"2", id, "3"}, {"1", "77", "9"}}); got != want {
		t.Fatalf("kept %s, want %s", got, want)
	}
}

// A purge of a loader whose file another one has taken on leaves the rows of that one.
func TestPurgeWaitRowsOfNewerGeneration(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	f := l.files[path]
	n := len(h.fake.waitRows(f.id))
	f.gen, f.evLines = f.gen+1, 0
	_ = l.purge(f, "synthetic", false) // its files row is turned away
	if got := len(h.fake.waitRows(f.id)); got != n || n == 0 {
		t.Fatalf("%d wait rows, were %d", got, n)
	}
}

// Files known before the table: their earlier lines get no rows, the new ones do.
func TestWaitRowsOnlyForward(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	h.loader(nil)
	h.fake.set(func(f *fakeCH) { f.rows["wait_calls"] = nil })
	l := h.loader(nil)
	if got := h.fake.waitRows(l.files[path].id); len(got) != 0 {
		t.Fatalf("a start sent rows of loaded lines: %v", got)
	}
	appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
	h.pass(l)
	got, want := h.fake.waitRows(l.files[path].id), readWaits(t, path, 100)
	want = slices.DeleteFunc(want, func(r string) bool {
		n, _ := strconv.Atoi(strings.Fields(strings.ReplaceAll(r, "/", " "))[0])
		return n <= 10
	})
	if !slices.Equal(got, want) {
		t.Fatalf("wait_calls:\n%s\nwant the rows past line 10:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// wait_calls rows expire with the cmd and out rows of events, and nothing merges rows of one key.
func TestWaitTableInSchema(t *testing.T) {
	for _, role := range []transcript.Role{transcript.Cmd, transcript.Out} {
		for _, kind := range []string{"claude", "sub", "codex", "codex-ext"} {
			if transcript.EventKeptForever(kind, role) {
				t.Errorf("%s of %s is kept forever in events, wait_calls drops it", role, kind)
			}
		}
	}
	i := slices.IndexFunc(statements("synthetic"), func(s string) bool { return strings.Contains(s, "EXISTS synthetic.wait_calls") })
	if i < 0 {
		t.Fatal("no wait_calls in the schema")
	}
	ddl := statements("synthetic")[i]
	for _, want := range []string{"ENGINE = MergeTree\n", "ORDER BY (file_id, line, seq, rec)\n", "TTL toDateTime(ts) + INTERVAL 90 DAY DELETE\n", "non_replicated_deduplication_window = 10000"} {
		if !strings.Contains(ddl, want) {
			t.Errorf("wait_calls DDL without %q:\n%s", want, ddl)
		}
	}
}

// verifyWaits sees what is in wait_calls but not in raw and the reverse, and takes what forward loading leaves out for
// no problem.
func TestVerifyWaits(t *testing.T) {
	cell := func(i int, v string) func([][]string) [][]string {
		return func(rows [][]string) [][]string {
			rows[2][i] = v
			return rows
		}
	}
	cases := map[string]struct {
		change func([][]string) [][]string
		want   string // in the output
		bad    int
		ok     waitCounts
	}{
		"as loaded":      {change: func(r [][]string) [][]string { return r }, ok: waitCounts{files: 1, rows: 9}},
		"no rows":        {change: func([][]string) [][]string { return nil }, ok: waitCounts{none: 1}},
		"start later":    {change: func(r [][]string) [][]string { return r[4:] }, ok: waitCounts{files: 1, rows: 5}},
		"row lost":       {change: func(r [][]string) [][]string { return slices.Delete(r, 2, 3) }, want: "line 4 seq 0 out: no row", bad: 1},
		"last row lost":  {change: func(r [][]string) [][]string { return r[:8] }, want: "no row", bad: 1},
		"row twice":      {change: func(r [][]string) [][]string { return append(r, r[2]) }, want: "line 4 seq 0 out: rows [", bad: 1},
		"another ver":    {change: cell(0, "65000"), ok: waitCounts{files: 1, rows: 8}},
		"all other vers": {change: func(r [][]string) [][]string { return [][]string{append([]string{"65000"}, r[2][1:]...)} }, ok: waitCounts{none: 1}},
		"line moved":     {change: cell(2, "3"), want: "line 3 seq 0 out: a row raw does not give", bad: 2},
		"seq":            {change: cell(3, "1"), want: "a row raw does not give", bad: 2},
		"ts":             {change: cell(5, "2026-10-25 10:00:04.001"), want: "rows [", bad: 1},
		"started":        {change: cell(6, "2026-10-25 10:00:04.001"), want: "rows [", bad: 1},
		"past ev_lines":  {change: func(r [][]string) [][]string { return append(r, append([]string{r[0][0], r[0][1], "99"}, r[0][3:]...)) }, ok: waitCounts{files: 1, rows: 9}},
		"expired":        {change: cell(5, "2026-01-01 10:00:04.000"), want: "no row", bad: 1},
	}
	for i, name := range strings.Split(waitColumns, ", ")[7:] {
		v := "x"
		if i := i + 7; i >= 10 && i <= 13 {
			v = "true"
		}
		cases["column "+name] = struct {
			change func([][]string) [][]string
			want   string
			bad    int
			ok     waitCounts
		}{change: cell(i+7, v), want: "line 4 seq 0 out: rows [", bad: 1}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			path := rolloutPath(h.home)
			write(t, path, waitRollout(waitBase))
			l := h.loader(nil)
			f := l.files[path]
			h.fake.set(func(c *fakeCH) {
				slices.SortFunc(c.rows["wait_calls"], func(a, b []string) int {
					x, _ := strconv.Atoi(a[2])
					y, _ := strconv.Atoi(b[2])
					return x - y
				})
				c.rows["wait_calls"] = tc.change(c.rows["wait_calls"])
			})
			var out bytes.Buffer
			c := &checker{srv: h.srv, db: "tq", out: &out, now: func() time.Time { return waitBase.Add(24 * time.Hour) }}
			var n waitCounts
			if err := c.verifyWaits(&n, strconv.FormatUint(f.id, 10), path, f.evLines, strconv.FormatUint(f.gen, 10)); err != nil {
				t.Fatal(err)
			}
			if n.bad != tc.bad || c.bad != tc.bad || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("%+v, %d problems, want %d with %q: %s", n, c.bad, tc.bad, tc.want, out.String())
			}
			if tc.bad == 0 && n != tc.ok {
				t.Fatalf("%+v, want %+v: %s", n, tc.ok, out.String())
			}
		})
	}
}

// Rows near the end of retention are no part of the comparison, whichever side still has them.
func TestVerifyWaitsNearRetention(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, append(waitRollout(waitBase), waitRollout(waitBase.Add(-time.Hour))...))
	l := h.loader(nil)
	f := l.files[path]
	// the rows up to line 4 and those past line 10 are 89 days old, the others are not yet
	c := &checker{srv: h.srv, db: "tq", out: &h.log, now: func() time.Time { return waitBase.Add(89*24*time.Hour + 4*time.Second) }}
	var n waitCounts
	for range 2 {
		n = waitCounts{}
		if err := c.verifyWaits(&n, strconv.FormatUint(f.id, 10), path, f.evLines, strconv.FormatUint(f.gen, 10)); err != nil {
			t.Fatal(err)
		}
		if want := (waitCounts{files: 1, rows: 6}); n != want {
			t.Fatalf("%+v, want %+v: %s", n, want, h.log.String())
		}
		h.fake.set(func(c *fakeCH) { // the server has merged them away
			c.rows["wait_calls"] = slices.DeleteFunc(c.rows["wait_calls"], func(r []string) bool {
				line, _ := strconv.Atoi(r[2])
				return line <= 4 || line > 10
			})
		})
	}
}

// The two parts of verify count their problems apart.
func TestVerifyCounts(t *testing.T) {
	h := newHarness(t)
	a, b := rolloutPath(h.home), claudePath(h.home)
	write(t, a, waitRollout(waitBase))
	write(t, b, waitClaude(waitBase))
	l := h.loader(nil)
	h.fake.set(func(c *fakeCH) { // two rows of a lost
		c.rows["wait_calls"] = slices.DeleteFunc(c.rows["wait_calls"], func(r []string) bool {
			return r[1] == strconv.FormatUint(l.files[a].id, 10) && (r[2] == "4" || r[2] == "5")
		})
	})
	changed := bytes.Replace(waitClaude(waitBase), []byte("go"), []byte("no"), 1)
	if err := os.WriteFile(b, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := &checker{srv: h.srv, db: "tq", out: &out, now: func() time.Time { return waitBase.Add(24 * time.Hour) }}
	ok, err := c.verify(10)
	if err != nil || ok {
		t.Fatalf("verify of changed files: %t, %v", ok, err)
	}
	for _, want := range []string{"2 files rebuilt from raw: ok=1 diff=1 gone=0", "problems=2, 0 files without rows"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, out.String())
		}
	}
}

// Rollouts are read from raw without a copy on disk: the query is sent again for the second look.
func TestRawLinesAgain(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(dir, "none")) // a spool would fail
	sent := 0
	r := &rawLines{post: func(w io.Writer) error {
		sent++
		_, err := w.Write(waitRollout(waitBase))
		return err
	}}
	n := 0
	if _, err := transcript.ReadReaderWithCodexCommandsDiscardOutput("rollout-x.jsonl", r, func(transcript.Event) {}, func(transcript.CodexCommandResult) { n++ }); err != nil || n != 3 || sent < 2 {
		t.Fatalf("%d results, sent %d times: %v", n, sent, err)
	}
	for _, at := range []struct {
		offset int64
		whence int
	}{{1, io.SeekStart}, {0, io.SeekEnd}, {0, io.SeekCurrent}} {
		if _, err := r.Seek(at.offset, at.whence); err == nil {
			t.Errorf("seek %v taken", at)
		}
	}
	r.close()
	failing := &rawLines{post: func(w io.Writer) error {
		if _, err := w.Write(waitRollout(waitBase)); err != nil {
			return err
		}
		return errors.New("refused")
	}}
	if _, err := io.ReadAll(failing); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a query that failed midway read as whole: %v", err)
	}
}

// A file that took a new generation during the look is left out; raw that cannot be read is an error.
func TestVerifyWaitsChangedMeanwhile(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	f := l.files[path]
	h.fake.set(func(c *fakeCH) { c.rows["wait_calls"] = c.rows["wait_calls"][:3] })
	c := &checker{srv: h.srv, db: "tq", out: &h.log, now: func() time.Time { return waitBase.Add(24 * time.Hour) }}
	var n waitCounts
	if err := c.verifyWaits(&n, strconv.FormatUint(f.id, 10), path, f.evLines, strconv.FormatUint(f.gen+1, 10)); err != nil {
		t.Fatal(err)
	}
	if want := (waitCounts{changed: 1}); n != want || c.bad != 0 {
		t.Fatalf("%+v, %d problems, want %+v", n, c.bad, want)
	}
	h.fake.set(func(c *fakeCH) { c.refuseRaw = true })
	if err := c.verifyWaits(&n, strconv.FormatUint(f.id, 10), path, f.evLines, strconv.FormatUint(f.gen, 10)); err == nil {
		t.Fatal("no error though raw was not read")
	}
}

// Against a live server: rows of wait_calls are those of raw and of events through growth, a rewind and a restart after
// a stop, verify finds a row lost and a row twice, and a table of another database stays as it is.
func TestLiveWaitRows(t *testing.T) {
	srv, db := liveServer(t)
	h := &harness{t: t, home: t.TempDir()}
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	path, claude := rolloutPath(h.home), claudePath(h.home)
	data := waitRollout(base)
	write(t, path, data[:900])
	write(t, claude, waitClaude(base))
	l := h.liveLoader(srv, db)
	same := func(rows string) {
		t.Helper()
		verifyAll(t, srv, db, h.home)
		q := func(table, where string) string {
			return scalar(t, srv, fmt.Sprintf("SELECT arrayStringConcat(arraySort(groupArray(concat(toString(file_id), '/', toString(line), '/', toString(seq), '/', toString(%s), '/', toString(ts)))), ' ') FROM %s.%s WHERE %s",
				map[string]string{"events": "role", "wait_calls": "rec"}[table], db, table, where))
		}
		ev, waits := q("events", "role IN ('cmd', 'out')"), q("wait_calls", "rec != 'done'")
		if ev == "" || ev != waits {
			t.Fatalf("events %s\nwait_calls %s", ev, waits)
		}
		if got := scalar(t, srv, "SELECT count() FROM "+db+".wait_calls"); got != rows {
			t.Fatalf("%s wait_calls rows, want %s", got, rows)
		}
	}
	same(strconv.Itoa(len(readWaits(t, path, bytes.Count(data[:900], []byte{'\n'}))) + 4))
	appendTo(t, path, data[900:])
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	same("12")
	write(t, path, append(waitRollout(base.Add(time.Minute)), waitRollout(base.Add(time.Hour))...))
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	same("20")
	if err := l.reloadEvents(l.files[path]); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	same("20")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	verify := func() (bool, string) {
		t.Helper()
		var out bytes.Buffer
		ok, err := (&checker{srv: srv, db: db, home: h.home, out: &out}).verify(100)
		if err != nil {
			t.Fatal(err)
		}
		return ok, out.String()
	}
	if ok, out := verify(); !ok || !strings.Contains(out, "20 rows of 2 files compared with raw: problems=0, 0 files without rows, 0 changed meanwhile") {
		t.Fatalf("verify: %t %s", ok, out)
	}
	scalar(t, srv, fmt.Sprintf("DELETE FROM %s.wait_calls WHERE line = 14", db))
	scalar(t, srv, fmt.Sprintf("INSERT INTO %s.wait_calls SELECT * FROM %s.wait_calls WHERE rec = 'done' AND line = 13", db, db))
	if ok, out := verify(); ok || !strings.Contains(out, "line 14 seq 0 out: no row") || !strings.Contains(out, "line 13 seq 0 done: rows [") || !strings.Contains(out, "diff=0 gone=0") {
		t.Fatalf("verify of a row lost and a row twice: %t %s", ok, out)
	}
}
