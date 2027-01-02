package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
)

var waitBase = time.Date(2026, 10, 25+daysOn, 10, 0, 0, 0, time.UTC)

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

// waitRows — the rows wait_calls has of the file, as rec, place and fields but the generation, in order.
func (f *fakeCH) waitRows(id uint64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rows["wait_calls"] {
		if r[1] == strconv.FormatUint(id, 10) {
			out = append(out, fmt.Sprintf("%6s/%s/%s v%s %q", r[2], r[3], r[4], r[0], r[5:len(r)-1]))
		}
	}
	slices.Sort(out)
	return out
}

// waitGens — the generations of the rows wait_calls has of the file.
func (f *fakeCH) waitGens(id uint64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rows["wait_calls"] {
		if r[1] == strconv.FormatUint(id, 10) && !slices.Contains(out, r[len(r)-1]) {
			out = append(out, r[len(r)-1])
		}
	}
	slices.Sort(out)
	return out
}

// sameGen: the rows of the file are all of its generation.
func (h *harness) sameGen(l *loader, path string) {
	h.t.Helper()
	f := l.files[path]
	if got, want := h.fake.waitGens(f.id), []string{strconv.FormatUint(f.gen, 10)}; !slices.Equal(got, want) {
		h.t.Fatalf("generations of the wait rows %v, of the file %v", got, want)
	}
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
			strconv.FormatBool(w.Poll), strconv.FormatBool(w.Running), w.Session, w.Command, w.ErrText,
			strconv.FormatUint(subMS(w.Time), 10), strconv.FormatUint(subMS(w.Started), 10)}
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
	t.Parallel()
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
				h.sameGen(l, path)
			})
		}
	}
}

// The fixtures hold every kind of record, so the tests that compare rows with them compare something.
func TestWaitFixtureHasAllKinds(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	ms := waitBase.UnixMilli()
	far := []int64{ms * 1000, ms / 1000, -1, 0, maxMS.UnixMilli() + 1, 1<<63 - 1, -1 << 63}
	result := func(start, end int64) string {
		return fmt.Sprintf(recent(`{"timestamp":"2026-10-25T10:00:00Z"`)+`,"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["x"],"exit_code":0}}}`+"\n", start, end)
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
			if r[5] != recent("2026-10-25 10:00:00.000") || r[6] != r[5] || r[13] != "true" {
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
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	l.cfg.batch = 1
	if err := l.reloadEvents(l.files[path], "message events appeared"); err != nil { // raw stays, so a result line is alone in its insert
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	h.sameWaits(l, path)
	write(t, path, append(waitRollout(waitBase.Add(time.Minute)), waitRollout(waitBase.Add(time.Hour))...)) // other bytes, longer
	was := l.files[path].gen
	h.pass(l)
	h.sameWaits(l, path)
	h.sameGen(l, path)
	if l.files[path].gen == was {
		t.Fatal("a rewind kept the generation")
	}
	write(t, path, waitRollout(waitBase.Add(2 * time.Minute))[:900]) // shorter than loaded
	h.pass(l)
	h.sameWaits(l, path)
	h.sameGen(l, path)
	if !strings.Contains(h.log.String(), "rewind") {
		t.Fatalf("log %q", h.log.String())
	}
}

// Times finer than a millisecond keep the rest in their own columns; verify compares it.
func TestWaitSubMillisecond(t *testing.T) {
	t.Parallel()
	data := strings.Replace(string(waitClaude(waitBase)), `01.000Z"`, `01.000250Z"`, 1)
	data = strings.Replace(data, `09.000Z"`, `09.000999999Z"`, 1)
	for name, change := range map[string]func(r []string){"as loaded": func([]string) {}, "ts_ns": func(r []string) { r[17] = "250001" }, "started_ns": func(r []string) { r[18] = "1" }} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			write(t, path, []byte(data))
			l := h.loader(nil)
			h.sameWaits(l, path)
			rows := strings.Join(h.fake.waitRows(l.files[path].id), "\n")
			for _, want := range []string{`"t1" "m1" "Bash" "false" "false" "false" "false" "" "make test" "" "250000" "0"`, `"" "999999" "0"`} {
				if !strings.Contains(rows, want) {
					t.Errorf("no %s in\n%s", want, rows)
				}
			}
			f := l.files[path]
			h.fake.set(func(c *fakeCH) {
				for _, r := range c.rows["wait_calls"] {
					if r[2] == "2" && r[3] == "1" {
						change(r)
					}
				}
			})
			var out bytes.Buffer
			c := &checker{srv: h.srv, db: "tq", out: &out, now: func() time.Time { return waitBase.Add(24 * time.Hour) }}
			var n waitCounts
			if err := c.verifyWaits(&n, strconv.FormatUint(f.id, 10), path, f.evLines, strconv.FormatUint(f.gen, 10)); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 0, false: 1}[name == "as loaded"]; n.bad != want {
				t.Errorf("%d problems, want %d: %s", n.bad, want, out.String())
			}
		})
	}
}

// The events of a rollout are made again once it begins to write message events; so are its wait rows.
func TestWaitRowsAfterMessageEventsBegan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	appendTo(t, path, []byte(recent(`{"timestamp":"2026-10-25T10:51:00.000Z","type":"event_msg","payload":{"type":"user_message","message":"second question","images":[]}}`+"\n")))
	h.pass(l)
	h.same(l, path)
	h.sameWaits(l, path)
	if !strings.Contains(h.log.String(), "message events appeared") {
		t.Fatalf("log %q", h.log.String())
	}
}

// Rows past ev_lines go whatever the version that wrote them; those up to it and those of other files stay.
func TestPurgeWaitRows(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	if !strings.Contains(strings.Join(statements("synthetic"), "\n"), "EXISTS synthetic.wait_complete_files") {
		t.Fatal("no wait_complete_files coverage table in the schema")
	}
}

func TestWaitCompletionCoverageOnlyAfterFullLoad(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	f := l.files[path]
	rows := h.fake.rows["wait_complete_files"]
	if len(rows) != 1 || rows[0][0] != strconv.FormatUint(f.id, 10) || rows[0][1] != strconv.FormatUint(f.gen, 10) || rows[0][2] != strconv.Itoa(f.lines) || rows[0][3] != strconv.Itoa(waitrec.Version) {
		t.Fatalf("full load coverage %v, want file %d generation %d through line %d", rows, f.id, f.gen, f.lines)
	}
	restarted, _ := h.started(nil)
	if restarted.files[path] == nil || !restarted.files[path].waitFull {
		t.Fatal("restart did not restore exact full-file wait coverage")
	}
	appendTo(t, path, []byte(recent(`{"timestamp":"2026-10-25T10:00:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[]}}`+"\n")))
	h.pass(restarted)
	if got := h.fake.rows["wait_complete_files"]; len(got) != 2 || got[1][0] != strconv.FormatUint(f.id, 10) || got[1][1] != strconv.FormatUint(f.gen, 10) || got[1][2] != strconv.Itoa(restarted.files[path].lines) || got[1][3] != strconv.Itoa(waitrec.Version) {
		t.Fatalf("incremental load did not extend full-file coverage after restart: %v, file has %d lines", got, restarted.files[path].lines)
	}
	h.fake.mu.Lock()
	var latest []string
	for _, row := range h.fake.rows["files"] {
		if row[fileCol["file_id"]] == strconv.FormatUint(f.id, 10) && (latest == nil || ver(row) > ver(latest)) {
			latest = row
		}
	}
	latest[fileCol["lines"]] = strconv.Itoa(restarted.files[path].lines + 1)
	latest[fileCol["ver"]] = strconv.FormatUint(ver(latest)+1, 10)
	h.fake.mu.Unlock()
	incomplete, _ := h.started(nil)
	if incomplete.files[path] == nil || incomplete.files[path].waitFull {
		t.Fatal("restart trusted a coverage watermark behind the files row")
	}
}

// An insert of the coverage the server refuses for good does not hold the transcripts up, and is seen in the state.
func TestWaitCoverageRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	more := []byte(recent(`{"timestamp":"2026-10-25T10:00:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[]}}` + "\n"))
	h.fake.set(func(f *fakeCH) { f.refuse["wait_complete_files"] = 2 })
	l := h.loader(nil)
	appendTo(t, path, more)
	h.pass(l)
	h.same(l, path)
	if n := h.fake.tried["wait_complete_files"]; n != 2 {
		t.Errorf("%d inserts of the coverage, want one a pass", n)
	}
	if l.st.err != "" || !strings.Contains(l.st.waitErr, "HTTP 400") {
		t.Errorf("state error %q, wait error %q", l.st.err, l.st.waitErr)
	}
	if n := strings.Count(h.log.String(), "left out"); n != 1 {
		t.Errorf("the refusal logged %d times\n%s", n, h.log.String())
	}
	// a server that is down is waited for, and so is a refusal of any other table
	h.fake.set(func(f *fakeCH) { f.fail["wait_complete_files"], f.refuse["raw"] = 2, 2 })
	appendTo(t, path, more)
	h.pass(l)
	if l.st.waitErr != "" || len(h.fake.rows["wait_complete_files"]) != 1 {
		t.Errorf("after the refusals: wait error %q, coverage %v", l.st.waitErr, h.fake.rows["wait_complete_files"])
	}
}

// verifyWaits sees what is in wait_calls but not in raw and the reverse, and takes what forward loading leaves out for
// no problem.
func TestVerifyWaits(t *testing.T) {
	t.Parallel()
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
		"ts":             {change: cell(5, recent("2026-10-25 10:00:04.001")), want: "rows [", bad: 1},
		"started":        {change: cell(6, recent("2026-10-25 10:00:04.001")), want: "rows [", bad: 1},
		"past ev_lines":  {change: func(r [][]string) [][]string { return append(r, append([]string{r[0][0], r[0][1], "99"}, r[0][3:]...)) }, ok: waitCounts{files: 1, rows: 9}},
		"expired":        {change: cell(5, "2026-01-01 10:00:04.000"), want: "no row", bad: 1},
		// a reader leaves out a row of another generation; for verify it is none of its business
		"gen": {change: cell(len(strings.Split(waitColumns, ", "))-1, "5"), ok: waitCounts{files: 1, rows: 9}},
	}
	for i, name := range strings.Split(waitColumns, ", ")[7:] {
		if name == "gen" {
			continue
		}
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
		// A refused insert of the marks stops no load: it is seen here alone. Only a rollout is marked, once its last
		// line has an end.
		if l.st.waitErr != "" {
			t.Fatalf("the insert into wait_complete_files: %s", l.st.waitErr)
		}
		f, want := l.files[path], ""
		if f.ingested == f.size {
			want = fmt.Sprintf("%d\t%d\t%d\t%d", f.id, f.gen, f.lines, waitrec.Version)
		}
		if got := scalar(t, srv, "SELECT file_id, gen, lines, parser_ver FROM "+db+".wait_complete_files FINAL"); got != want {
			t.Fatalf("wait_complete_files %q, want %q", got, want)
		}
	}
	// the rows the lines loaded give: a result without an end among them, as Stored keeps it
	rows := func(lines int) string {
		return strconv.Itoa(len(readWaits(t, path, lines)) + len(readWaits(t, claude, 100)))
	}
	same(rows(bytes.Count(data[:900], []byte{'\n'})))
	appendTo(t, path, data[900:])
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	same(rows(100))
	write(t, path, append(waitRollout(base.Add(time.Minute)), waitRollout(base.Add(time.Hour))...))
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	both := rows(100)
	same(both)
	if err := l.reloadEvents(l.files[path], "message events appeared"); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	same(both)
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
	if ok, out := verify(); !ok || !strings.Contains(out, both+" rows of 2 files compared with raw: problems=0, 0 files without rows, 0 changed meanwhile") {
		t.Fatalf("verify: %t %s", ok, out)
	}
	scalar(t, srv, fmt.Sprintf("DELETE FROM %s.wait_calls WHERE line = 14", db))
	scalar(t, srv, fmt.Sprintf("INSERT INTO %s.wait_calls SELECT * FROM %s.wait_calls WHERE rec = 'done' AND line = 13", db, db))
	if ok, out := verify(); ok || !strings.Contains(out, "line 14 seq 0 out: no row") || !strings.Contains(out, "line 13 seq 0 done: rows [") || !strings.Contains(out, "diff=0 gone=0") {
		t.Fatalf("verify of a row lost and a row twice: %t %s", ok, out)
	}
}

// Rows of a loader that wrote no generation get the column default: those that agree with raw are taken into the
// generation of their file, a few files a pass, the newest first; a file whose rows say what its lines no longer do
// keeps none of them. A loader started later finds nothing to take.
func TestWaitRowsOfOtherGenerations(t *testing.T) {
	h := newHarness(t)
	rollout, claude := rolloutPath(h.home), claudePath(h.home)
	changed := filepath.Join(filepath.Dir(claude), "00000000-0000-4000-8000-0000000000c2.jsonl")
	write(t, rollout, waitRollout(waitBase.Add(2*time.Hour)))
	write(t, claude, waitClaude(waitBase.Add(time.Hour)))
	write(t, changed, waitClaude(waitBase))
	l := h.loader(nil)
	ids := map[string]string{}
	for _, p := range []string{rollout, claude, changed} {
		ids[strconv.FormatUint(l.files[p].id, 10)] = p
	}
	h.fake.set(func(c *fakeCH) {
		for _, r := range c.rows["wait_calls"] {
			r[len(r)-1] = "18446744073709551615"
			if ids[r[1]] == changed {
				r[7] += "x" // each of its rows: the problems are told in order
			}
		}
	})
	defer func(was time.Duration) { adoptBudget = was }(adoptBudget)
	adoptBudget = time.Nanosecond // one file a pass
	l = h.loader(nil)
	f := l.files[changed]
	for range 8 { // a map gives its keys in an order of its own each time
		var out bytes.Buffer
		c := &checker{srv: h.srv, db: "tq", out: &out, now: func() time.Time { return waitBase.Add(24 * time.Hour) }}
		var n waitCounts
		if err := c.verifyWaits(&n, strconv.FormatUint(f.id, 10), changed, f.evLines, strconv.FormatUint(f.gen, 10)); err != nil {
			t.Fatal(err)
		}
		if told := strings.Split(strings.TrimSpace(out.String()), "\n"); n.bad != 4 || len(told) != 4 || !slices.IsSorted(told) {
			t.Fatalf("verify %+v, told not in order:\n%s", n, out.String())
		}
	}
	// lines that come after: their rows are of the generation of the file already
	at := waitBase.Add(time.Hour + time.Minute).Format("2006-01-02T15:04:05.000Z")
	appendTo(t, claude, fmt.Appendf(nil, `{"type":"assistant","timestamp":%q,"message":{"id":"m2","content":[{"type":"tool_use","id":"t3","name":"Bash","input":{"command":"make lint"}}]}}`+"\n"+
		`{"type":"user","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t3","content":"ok"}]}}`+"\n", at, at))
	var queued []string
	for _, f := range l.adopt {
		queued = append(queued, f.src.Path)
	}
	if want := []string{rollout, claude, changed}; !slices.Equal(queued, want) {
		t.Fatalf("queued %v, want %v", queued, want)
	}
	deleted := func() int { // the deletes of rows of other generations so far
		h.fake.mu.Lock()
		defer h.fake.mu.Unlock()
		return strings.Count(strings.Join(h.fake.deletes, " "), "wait_calls:other")
	}
	for left := 2; left >= 0; left-- {
		h.pass(l)
		if len(l.adopt) != left {
			t.Fatalf("%d files left, want %d", len(l.adopt), left)
		}
		want := 0 // one delete, once the queue is empty
		if left == 0 {
			want = 1
		}
		if deleted() != want {
			t.Fatalf("%d files left, %d deletes, want %d", left, deleted(), want)
		}
	}
	for _, p := range []string{rollout, claude} {
		h.sameWaits(l, p)
		h.sameGen(l, p)
	}
	if rows := h.fake.waitRows(l.files[changed].id); len(rows) != 0 {
		t.Errorf("rows that disagree with the lines kept: %v", rows)
	}
	if !strings.Contains(h.log.String(), "disagree with raw") {
		t.Errorf("no word of the rows dropped: %s", h.log.String())
	}
	if l = h.loader(nil); len(l.adopt) != 0 {
		t.Errorf("%d files queued again", len(l.adopt))
	}
	defaultGen := func() {
		h.fake.set(func(c *fakeCH) {
			for _, r := range c.rows["wait_calls"] {
				r[len(r)-1] = "18446744073709551615"
			}
		})
	}
	// a run stopped with the copy of rollout made and its rows of before kept: the next start finds both and keeps the
	// copy; a budget that lasts takes the files in one pass
	defaultGen()
	l = h.loader(nil)
	h.pass(l)
	if gens := h.fake.waitGens(l.files[rollout].id); len(gens) != 2 {
		t.Fatalf("rollout rows of generations %v, want the copy and the rows of before", gens)
	}
	adoptBudget = time.Hour
	l = h.loader(nil)
	if n := len(l.adopt); n != 2 {
		t.Fatalf("%d files queued, want 2", n)
	}
	h.pass(l)
	if len(l.adopt) != 0 {
		t.Fatalf("%d files left after a pass of an hour's budget", len(l.adopt))
	}
	for _, p := range []string{rollout, claude} {
		h.sameWaits(l, p)
		h.sameGen(l, p)
	}
	// --once takes them all whatever the budget; the same files at the same generation and lines are a copy of their own
	adoptBudget = time.Nanosecond
	defaultGen()
	l = newLoader(config{home: h.home, db: "tq", once: true, batch: 32 << 20}, h.srv, h.stopOnUnknown(), &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	if err := l.once(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{rollout, claude} {
		h.sameWaits(l, p)
		h.sameGen(l, p)
	}
}

// A file whose rows cannot be compared keeps its rows of another generation for the next start, and with no file
// compared the empty queue sends no delete.
func TestAdoptWaitsKeepsRowsWhenRawHasInBandError(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	claude := claudePath(h.home)
	write(t, claude, waitClaude(waitBase))
	h.loader(nil)
	h.fake.set(func(c *fakeCH) {
		for _, r := range c.rows["wait_calls"] {
			r[len(r)-1] = "18446744073709551615"
		}
	})
	l := h.loader(nil)
	h.fake.set(func(c *fakeCH) { c.exceptionRaw = true }) // the raw answer ends with a ClickHouse exception
	err := l.adoptWaits(time.Hour)
	h.fake.set(func(c *fakeCH) { c.exceptionRaw = false })
	if err != nil {
		t.Fatal(err)
	}
	if len(l.adopt) != 0 || len(l.adopted) != 0 || !strings.Contains(h.log.String(), "kept till the next start") {
		t.Fatalf("queued %d, compared %d:\n%s", len(l.adopt), len(l.adopted), h.log.String())
	}
	if gens := h.fake.waitGens(l.files[claude].id); !slices.Equal(gens, []string{"18446744073709551615"}) {
		t.Errorf("rows of generations %v, want those of before", gens)
	}
	if _, err := os.Stat(claude); err != nil {
		t.Errorf("transcript after failed comparison: %v", err)
	}
}

func TestVerifyRawKeepsBlankAndCarriageReturnLines(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	data := append(waitClaude(waitBase), '\n')
	data = append(data, []byte(recent(`{"type":"user","timestamp":"2026-10-25T10:00:00Z","uuid":"with-cr","message":{"role":"user","content":"hello"}}`+"\r\n"))...)
	write(t, path, data)
	l := h.loader(nil)
	if got, dup := h.fake.rebuilt(l.files[path].id); dup || got != string(data) {
		t.Fatalf("raw before verify: dup=%t, bytes %q, want %q", dup, got, data)
	}
	var out bytes.Buffer
	ok, err := (&checker{srv: h.srv, db: "tq", home: h.home, out: &out}).verify(10)
	if err != nil || !ok || !strings.Contains(out.String(), "diff=0") {
		t.Fatalf("verify: ok=%t err=%v output=%s", ok, err, out.String())
	}
}

// Against a live server: a table whose gen column a later loader adds holds the rows of before with its default; the
// passes take those that agree with raw into the generation of their file and drop the rows of a file whose lines say
// other things now, so every row left is of the generation of its file and agrees with raw.
func TestLiveWaitAdopt(t *testing.T) {
	srv, db := liveServer(t)
	h := &harness{t: t, home: t.TempDir()}
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	rollout, claude := rolloutPath(h.home), claudePath(h.home)
	changed := filepath.Join(filepath.Dir(claude), "00000000-0000-4000-8000-0000000000c2.jsonl")
	write(t, rollout, waitRollout(base))
	write(t, claude, waitClaude(base.Add(time.Minute)))
	write(t, changed, waitClaude(base.Add(2*time.Minute)))
	l := h.liveLoader(srv, db)
	id := l.files[changed].id
	all := scalar(t, srv, "SELECT count() FROM "+db+".wait_calls")
	scalar(t, srv, "ALTER TABLE "+db+".wait_calls DROP COLUMN gen SETTINGS mutations_sync = 2")
	scalar(t, srv, fmt.Sprintf("ALTER TABLE %s.wait_calls UPDATE command = 'make best' WHERE file_id = %d AND command = 'make test' SETTINGS mutations_sync = 2", db, id))
	defer func(was time.Duration) { adoptBudget = was }(adoptBudget)
	adoptBudget = time.Nanosecond // one file a pass
	l = h.liveLoader(srv, db)
	if got := scalar(t, srv, "SELECT countIf(gen = 18446744073709551615), count() FROM "+db+".wait_calls"); got != all+"\t"+all {
		t.Fatalf("rows of the default generation and all: %s, want %s of %s", got, all, all)
	}
	for left := len(l.adopt) - 1; left >= 0; left-- {
		if err := l.pass(false); err != nil {
			t.Fatal(err)
		}
		if len(l.adopt) != left {
			t.Fatalf("%d files left, want %d", len(l.adopt), left)
		}
	}
	other := scalar(t, srv, fmt.Sprintf("SELECT count() FROM %s.wait_calls WHERE (file_id, gen) NOT IN (SELECT file_id, gen FROM %s.files FINAL)", db, db))
	kept := scalar(t, srv, fmt.Sprintf("SELECT count() FROM %s.wait_calls WHERE file_id = %d", db, id))
	want := strconv.Itoa(len(readWaits(t, rollout, 100)) + len(readWaits(t, claude, 100)))
	if left := scalar(t, srv, "SELECT count() FROM "+db+".wait_calls"); other != "0" || kept != "0" || left != want {
		t.Fatalf("rows of another generation %s, of the changed file %s, all %s, want 0, 0, %s", other, kept, left, want)
	}
	verifyAll(t, srv, db, h.home)
}

// waitGenRows — the number of wait_calls rows of a file by generation.
func (f *fakeCH) waitGenRows(id uint64) map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for _, r := range f.rows["wait_calls"] {
		if r[1] == strconv.FormatUint(id, 10) {
			out[r[len(r)-1]]++
		}
	}
	return out
}

// adoptCase — four transcripts whose rows the comparison takes, as one pass sees them 60 days on: old is past retention
// then; early moves to a new generation before the first copy, late before the first delete; plain does not.
type adoptCase struct {
	old, early, late, plain string
	now                     time.Time // the clock of the comparison
}

func newAdoptCase(t *testing.T, home string) adoptCase {
	dir := filepath.Dir(claudePath(home))
	name := func(n int) string {
		return filepath.Join(dir, fmt.Sprintf("00000000-0000-4000-8000-0000000000d%d.jsonl", n))
	}
	c := adoptCase{old: name(1), early: name(2), late: name(3), plain: rolloutPath(home)}
	base := time.Now().UTC().Truncate(time.Second)
	write(t, c.old, waitClaude(base.Add(-30*24*time.Hour)))
	write(t, c.early, waitClaude(base.Add(-2*time.Hour)))
	write(t, c.late, waitClaude(base.Add(-2*time.Hour)))
	write(t, c.plain, waitRollout(base.Add(-2*time.Hour)))
	c.now = base.Add(60 * 24 * time.Hour)
	return c
}

// run compares the queued files of l in statements of one file, moving early and late to a new generation by bump;
// then the rows of each file by generation are as they should be.
func (c adoptCase) run(t *testing.T, l *loader, bump func(id uint64), rows func(id uint64) map[string]int) {
	t.Helper()
	defer func(was int) { filesBatch = was }(filesBatch)
	filesBatch = 1
	if len(l.adopt) != 4 {
		t.Fatalf("%d files queued, want 4", len(l.adopt))
	}
	l.now = func() time.Time { return c.now }
	moved := map[string]bool{}
	l.adoptHook = func(stmt string) {
		if !moved[stmt] {
			moved[stmt] = true
			bump(l.files[map[string]string{"copy": c.early, "delete": c.late}[stmt]].id)
		}
	}
	if err := l.adoptWaits(time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(l.adopt) != 0 || len(l.adopted) != 0 {
		t.Fatalf("queued %d, to delete %d", len(l.adopt), len(l.adopted))
	}
	gen := func(p string) string { return strconv.FormatUint(l.files[p].gen, 10) }
	n := func(p string) int { return len(readWaits(t, p, l.files[p].evLines)) }
	const before = "18446744073709551615"
	for _, w := range []struct {
		path string
		want map[string]int
	}{
		{c.old, map[string]int{}},                                           // past retention: nothing copied, the rows of before gone
		{c.early, map[string]int{before: n(c.early)}},                       // moved before the copy: as it was
		{c.late, map[string]int{gen(c.late): n(c.late), before: n(c.late)}}, // moved before the delete: the copy and the rows of before
		{c.plain, map[string]int{gen(c.plain): n(c.plain)}},                 // the copy only
	} {
		if got := rows(l.files[w.path].id); !maps.Equal(got, w.want) {
			t.Errorf("%s: rows by generation %v, want %v", filepath.Base(w.path), got, w.want)
		}
	}
}

// The copy and the delete hold file by file to the generation the comparison saw: a file that moves to a new one in
// between keeps what it has. The copy takes the rows within retention only, and a statement lists filesBatch files.
func TestWaitAdoptGuards(t *testing.T) {
	h := newHarness(t)
	c := newAdoptCase(t, h.home)
	h.loader(nil)
	h.fake.set(func(f *fakeCH) {
		for _, r := range f.rows["wait_calls"] {
			r[len(r)-1] = "18446744073709551615"
		}
	})
	c.run(t, h.loader(nil), h.fake.bumpGen, h.fake.waitGenRows)
	if copies, deletes := h.fake.adoptStatements(); len(copies) != 4 || len(deletes) != 4 {
		t.Errorf("%d copies and %d deletes, want 4 of each", len(copies), len(deletes))
	}
}

// TestWaitAdoptManyFiles: the first start after the update compares thousands of files; the copy and the delete list
// each of them, so they go in statements of filesBatch files that fit the server's max_query_size.
func TestWaitAdoptManyFiles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	l, _ := h.started(nil)
	n := 10 * filesBatch
	for i := range n {
		f := &file{id: 7_520_000_000_000_000 + uint64(i), kind: "claude", gen: 1_796_370_053_485_658_840 + uint64(i)}
		f.src.Path = filepath.Join(h.home, fmt.Sprintf("f%05d.jsonl", i))
		f.ack.evLines = 1000 + i
		l.adopt = append(l.adopt, f)
	}
	done := make(chan error, 1)
	go func() { done <- l.adoptWaits(0) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(60 * time.Second): // a refused statement is sent again without end
		t.Fatalf("compare %d files: no end in 60 s, a statement is refused:\n%s", n, shorten(h.log.String(), 2000))
	}
	if copies, deletes := h.fake.adoptStatements(); len(copies) != 10 || len(deletes) != 10 {
		t.Errorf("%d copies and %d deletes, want 10 of each", len(copies), len(deletes))
	}
}

// Against a live server: the guards of TestWaitAdoptGuards, and statements of one file each.
func TestLiveWaitAdoptGuards(t *testing.T) {
	srv, db := liveServer(t)
	h := &harness{t: t, home: t.TempDir()}
	c := newAdoptCase(t, h.home)
	h.liveLoader(srv, db)
	scalar(t, srv, "ALTER TABLE "+db+".wait_calls DROP COLUMN gen SETTINGS mutations_sync = 2")
	l := h.liveLoader(srv, db)
	bump := func(id uint64) {
		scalar(t, srv, fmt.Sprintf("INSERT INTO %s.files SELECT * REPLACE (gen + 1 AS gen, ver + 1 AS ver) FROM %s.files FINAL WHERE file_id = %d", db, db, id))
	}
	rows := func(id uint64) map[string]int {
		out := map[string]int{}
		for _, r := range tsvRows([]byte(scalar(t, srv, fmt.Sprintf("SELECT gen, count() FROM %s.wait_calls WHERE file_id = %d GROUP BY gen FORMAT TabSeparated", db, id)))) {
			out[r[0]], _ = strconv.Atoi(r[1])
		}
		return out
	}
	c.run(t, l, bump, rows)
	scalar(t, srv, "SYSTEM FLUSH LOGS")
	got := scalar(t, srv, fmt.Sprintf("SELECT countIf(query LIKE 'INSERT INTO %[1]s.wait_calls (%%) SELECT %% FROM %[1]s.wait_calls WHERE file_id IN (%%'), countIf(query LIKE 'DELETE FROM %[1]s.wait_calls WHERE %%') "+
		"FROM system.query_log WHERE type = 'QueryFinish' AND event_date >= yesterday() AND query LIKE '%%%[1]s.wait_calls%%'", db))
	if got != "4\t4" {
		t.Errorf("copies and deletes %s, want 4 of each", got)
	}
}
