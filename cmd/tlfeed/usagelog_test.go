package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var logSeqSelRe = regexp.MustCompile(`SELECT (\d+) AS seq, 'usage' AS kind`)

// logInserts — the reconciles of usage_log the fake got, in order.
func (f *fakeCH) logInserts() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, s := range f.inserts {
		if s.table == "usage_log" {
			out = append(out, s)
		}
	}
	return out
}

// seqOf — the seq of a reconcile; its token names the same one.
func seqOf(t *testing.T, s sent) uint64 {
	t.Helper()
	m := logSeqSelRe.FindStringSubmatch(s.query)
	if m == nil {
		t.Fatalf("reconcile without a seq: %s", shorten(s.query, 300))
	}
	if s.token != "ulog:v"+m[1] || s.settings["max_insert_threads"] != "1" {
		t.Fatalf("reconcile of seq %s: token %q, settings %v", m[1], s.token, s.settings)
	}
	seq, _ := strconv.ParseUint(m[1], 10, 64)
	return seq
}

// fileRow — the latest files row of a file in the fake.
func (h *harness) fileRow(id uint64) []string {
	h.t.Helper()
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	for _, row := range h.fake.latestFiles() {
		if row[fileCol["file_id"]] == strconv.FormatUint(id, 10) {
			return row
		}
	}
	h.t.Fatalf("no files row of %d", id)
	return nil
}

func lineRange(f *file, from, to int) string {
	return fmt.Sprintf("(file_id = %d AND line > %d AND line <= %d)", f.id, from, to)
}

func TestFileKeysLineCondition(t *testing.T) {
	t.Parallel()
	fs := func(ranges ...[3]int) []*file {
		out := make([]*file, 0, len(ranges))
		for _, r := range ranges {
			out = append(out, &file{id: uint64(r[0]), ulLines: r[1], evLines: r[2]})
		}
		return out
	}
	tests := []struct {
		name string
		fs   []*file
		want string
	}{
		{name: "empty", want: "0"},
		{name: "one", fs: fs([3]int{7, 2, 5}), want: "(file_id = 7 AND line > 2 AND line <= 5)"},
		{name: "two same file", fs: fs([3]int{7, 2, 5}, [3]int{7, 8, 11}),
			want: "file_id IN (7) AND arrayExists(x -> file_id = x.1 AND line > x.2 AND line <= x.3, [(7, 2, 5), (7, 8, 11)])"},
		{name: "many", fs: fs([3]int{7, 2, 5}, [3]int{8, 0, 4}, [3]int{7, 9, 12}),
			want: "file_id IN (7, 8) AND arrayExists(x -> file_id = x.1 AND line > x.2 AND line <= x.3, [(7, 2, 5), (8, 0, 4), (7, 9, 12)])"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys, limits := fileKeys("db", tt.fs)
			if limits != tt.want || !strings.Contains(keys, "AND ("+tt.want+") AND ts > since") {
				t.Fatalf("limits condition %q, keys %q; want %q", limits, keys, tt.want)
			}
		})
	}

	many := make([]*file, 500)
	for i := range many {
		many[i] = &file{id: uint64(i%3 + 1), ulLines: i * 2, evLines: i*2 + 1}
	}
	_, got := fileKeys("db", many)
	if !strings.HasPrefix(got, "file_id IN (1, 2, 3) AND arrayExists(") || strings.Count(got, "(") < 501 {
		t.Fatalf("500 range condition has wrong form or lost ranges: %q", shorten(got, 300))
	}
}

// The lines of a file go to usage_log once: a reconcile looks up the keys of the lines past ul_lines, its files row
// records them, a pass with nothing new writes nothing, and the next lines go under a larger seq.
func TestLogTakesNewLinesOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	data := sample(t, "claude.jsonl")
	path := claudePath(h.home)
	half := cutAtLine(data, 5)
	write(t, path, data[:half])
	l := h.loader(nil)
	f := l.files[path]
	log := h.fake.logInserts()
	if len(log) != 1 || !strings.Contains(log[0].query, lineRange(f, 0, 5)) || strings.Contains(log[0].query, "file_id IN (") {
		t.Fatalf("first reconciles %d: %v", len(log), log)
	}
	first := seqOf(t, log[0])
	if row := h.fileRow(f.id); row[fileCol["ul_lines"]] != "5" || row[fileCol["ul_sweep"]] != "0" {
		t.Fatalf("files row ul_lines %s ul_sweep %s", row[fileCol["ul_lines"]], row[fileCol["ul_sweep"]])
	}
	h.pass(l)
	if n := len(h.fake.logInserts()); n != 1 {
		t.Fatalf("%d reconciles after a pass with nothing new", n)
	}
	appendTo(t, path, data[half:])
	h.pass(l)
	log = h.fake.logInserts()
	if len(log) != 2 || !strings.Contains(log[1].query, lineRange(f, 5, f.evLines)) || seqOf(t, log[1]) <= first {
		t.Fatalf("reconciles %d, second %s", len(log), shorten(log[len(log)-1].query, 400))
	}
	if row := h.fileRow(f.id); row[fileCol["ul_lines"]] != strconv.Itoa(f.evLines) {
		t.Fatalf("files row ul_lines %s, ev_lines %d", row[fileCol["ul_lines"]], f.evLines)
	}
}

// cutAtLine — the length of the first n lines of data.
func cutAtLine(data []byte, n int) int {
	at := 0
	for range n {
		at += strings.IndexByte(string(data[at:]), '\n') + 1
	}
	return at
}

// A file loaded anew: the dirty files row of its new generation already drops ul_lines and asks for the sweep; the
// next reconcile takes every key the log has for the file together with the lines loaded again, after their events,
// in one insert; then the row records the sweep done.
func TestLogRewindSweeps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	data := sample(t, "claude.jsonl")
	path := claudePath(h.home)
	write(t, path, data)
	l := h.loader(nil)
	f := l.files[path]
	lines := f.evLines
	changed := slices.Clone(data)
	at := len(data) - 20
	changed[at] = ' ' // a loaded byte of its tail changes: the file is loaded again from its first line
	if changed[at] == data[at] {
		t.Fatal("the byte did not change")
	}
	write(t, path, changed)
	later := time.Now().Add(5 * time.Second) // same size: the time tells the pass to look
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	h.fake.mu.Lock()
	var swept bool
	for _, row := range h.fake.rows["files"] {
		if row[fileCol["dirty"]] == "1" && row[fileCol["gen"]] == strconv.FormatUint(f.gen, 10) {
			swept = row[fileCol["ul_lines"]] == "0" && row[fileCol["ul_sweep"]] == "1"
		}
	}
	inserts := slices.Clone(h.fake.inserts)
	h.fake.mu.Unlock()
	if !swept {
		t.Fatalf("the dirty row of the new generation keeps ul_lines or has no sweep; log %s", h.log.String())
	}
	log := h.fake.logInserts()
	last := log[len(log)-1]
	if len(log) != 2 || !strings.Contains(last.query, fmt.Sprintf("file_id IN (%d)", f.id)) || !strings.Contains(last.query, lineRange(f, 0, lines)) {
		t.Fatalf("reconciles %d, last %s", len(log), shorten(last.query, 600))
	}
	events := slices.IndexFunc(inserts, func(s sent) bool { return s.table == "events" && strings.Contains(s.token, ":g") })
	reconcile := slices.IndexFunc(inserts, func(s sent) bool { return s.token == last.token })
	if events < 0 || reconcile < events {
		t.Fatalf("the reconcile (insert %d) before the events loaded again (insert %d)", reconcile, events)
	}
	if row := h.fileRow(f.id); row[fileCol["ul_lines"]] != strconv.Itoa(lines) || row[fileCol["ul_sweep"]] != "0" {
		t.Fatalf("files row ul_lines %s ul_sweep %s", row[fileCol["ul_lines"]], row[fileCol["ul_sweep"]])
	}
}

// A start always stops the writes of a stopped loader, dirty files or not, before it reads the last seq; its seqs are
// above that one even when the clock is behind it.
func TestLogStartKillsThenRaisesSeq(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, sample(t, "claude.jsonl"))
	h.fake.logSeq = 1 << 62 // a seq ahead of the clock
	h.loader(nil)
	appendTo(t, path, []byte(recent(`{"type":"assistant","requestId":"r9","timestamp":"2026-10-25T11:00:00Z"`)+`,"message":{"id":"m9","model":"claude-test-opus","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":1,"output_tokens":1}}}`+"\n"))
	h.loader(nil)
	if h.fake.kills != 2 {
		t.Fatalf("%d KILL QUERY in two clean starts, want 2", h.fake.kills)
	}
	h.fake.mu.Lock()
	stmts := slices.Clone(h.fake.statements)
	h.fake.mu.Unlock()
	kill := slices.IndexFunc(stmts, func(q string) bool { return strings.HasPrefix(q, "KILL QUERY ") })
	read := slices.IndexFunc(stmts, logSeqRe.MatchString)
	insert := slices.IndexFunc(stmts, func(q string) bool { return strings.HasPrefix(q, "INSERT INTO tq.usage_log ") })
	if kill < 0 || read < kill || insert < read {
		t.Fatalf("kill at %d, read of seq at %d, first reconcile at %d", kill, read, insert)
	}
	log := h.fake.logInserts()
	if len(log) != 2 {
		t.Fatalf("%d reconciles", len(log))
	}
	if a, b := seqOf(t, log[0]), seqOf(t, log[1]); a <= 1<<62 || b <= a {
		t.Fatalf("seqs %d, %d after %d", a, b, uint64(1<<62))
	}
}

// At most one reconcile per logEvery; a loader with nothing new still makes the one that is due.
func TestLogEvery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	data := sample(t, "claude.jsonl")
	path := claudePath(h.home)
	half := cutAtLine(data, 5)
	write(t, path, data[:half])
	l, paths := h.started(nil)
	clock := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return clock }
	l.cfg.logEvery = 15 * time.Second
	if err := l.visitAll(paths); err != nil {
		t.Fatal(err)
	}
	f := l.files[path]
	appendTo(t, path, data[half:])
	clock = clock.Add(5 * time.Second)
	h.pass(l)
	if n := len(h.fake.logInserts()); n != 1 || f.ulLines != 5 || f.evLines <= 5 {
		t.Fatalf("%d reconciles in 5s, ul_lines %d ev_lines %d", n, f.ulLines, f.evLines)
	}
	clock = clock.Add(10 * time.Second)
	h.pass(l)
	if n := len(h.fake.logInserts()); n != 2 || f.ulLines != f.evLines {
		t.Fatalf("%d reconciles in 15s, ul_lines %d ev_lines %d", n, f.ulLines, f.evLines)
	}
	if row := h.fileRow(f.id); row[fileCol["ul_lines"]] != strconv.Itoa(f.evLines) {
		t.Fatalf("files row ul_lines %s", row[fileCol["ul_lines"]])
	}
}

// A reconcile takes at most logFiles files and logLines lines, a larger file alone; every file goes in some portion.
func TestLogPortion(t *testing.T) {
	t.Parallel()
	var fs []*file
	for i := range 1203 {
		fs = append(fs, &file{id: uint64(i + 1), evLines: 10, ulLines: 4})
	}
	fs[600].evLines, fs[600].ulLines = logLines+7, 0
	fs[601].ulSweep, fs[601].ulLines = true, 10
	var sizes []int
	for rest := fs; len(rest) > 0; {
		part := logPortion(rest)
		lines := 0
		for _, f := range part {
			lines += f.evLines - f.ulLines
		}
		if len(part) > logFiles || len(part) > 1 && lines > logLines {
			t.Fatalf("portion of %d files, %d lines", len(part), lines)
		}
		sizes = append(sizes, len(part))
		rest = rest[len(part):]
	}
	if fmt.Sprint(sizes) != "[500 100 1 500 102]" {
		t.Fatalf("portions %v", sizes)
	}
}

// More files due than one reconcile takes: each portion has its own seq, and every file's row records its lines.
func TestLogPortionsOfManyFiles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	line := `{"type":"assistant","requestId":"r1","timestamp":"2026-10-25T10:00:01Z","message":{"id":"m1","model":"claude-test-opus","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n"
	n := logFiles + 3
	for i := range n {
		write(t, filepath.Join(h.home, ".claude", "projects", testProject, fmt.Sprintf("11111111-2222-4333-8444-%012d.jsonl", i)), []byte(line))
	}
	l := h.loader(nil)
	log := h.fake.logInserts()
	if len(log) != 2 || seqOf(t, log[1]) <= seqOf(t, log[0]) {
		t.Fatalf("%d reconciles for %d files", len(log), n)
	}
	for _, f := range l.all {
		if row := h.fileRow(f.id); row[fileCol["ul_lines"]] != "1" || f.ack.ulLines != 1 {
			t.Fatalf("%s: files row ul_lines %s", f.src.Path, row[fileCol["ul_lines"]])
		}
	}
}

// The rate limits of a Codex token count go to events as one field, a window that is not there with empty fields.
func TestLimitsField(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := filepath.Join(h.home, ".local", "state", "worker", "job1", "codex", "sessions", "2026", "10", "25",
		"rollout-2026-10-25T10-47-55-01a172ac-0000-7000-8000-000000000001.jsonl")
	write(t, path, []byte(strings.Join([]string{
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"01a172ac-0000-7000-8000-000000000001","cwd":"/w","creator_account_id":"acc-1"}}`,
		`{"timestamp":"2026-10-25T10:00:06Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":7,"total_tokens":107},"last_token_usage":{"input_tokens":50,"output_tokens":2,"total_tokens":52}},"rate_limits":{"primary":{"used_percent":31.5,"window_minutes":300,"resets_at":1793082766},"secondary":null,"plan_type":"pro|x"}}}`,
	}, "\n")+"\n"))
	l := h.loader(nil)
	f := l.files[path]
	h.fake.mu.Lock()
	var limits, account []string
	for _, row := range h.fake.rows["events"] {
		if row[evCol(t, "reply_id")] != "" {
			limits, account = append(limits, row[evCol(t, "limits")]), append(account, row[evCol(t, "account")])
		}
	}
	h.fake.mu.Unlock()
	if fmt.Sprint(limits) != "[31.5|300|1793082766||||pro|x]" || fmt.Sprint(account) != "[acc-1]" {
		t.Fatalf("limits %q account %q", limits, account)
	}
	if row := h.fileRow(f.id); row[fileCol["account"]] != "acc-1" {
		t.Fatalf("files row account %q", row[fileCol["account"]])
	}
}

// A subagent row gets its agent from the file name and its metadata file; a row loaded before the agent columns gets
// them at the next start, though it has its description.
func TestSubAgentColumns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	main := claudePath(h.home)
	write(t, main, sample(t, "claude.jsonl"))
	sub := filepath.Join(strings.TrimSuffix(main, ".jsonl"), "subagents", "agent-a1b2c3d4e5f60718.jsonl")
	write(t, sub, sample(t, "claude.jsonl"))
	meta := strings.TrimSuffix(sub, ".jsonl") + ".meta.json"
	write(t, meta, []byte(`{"description":"d"}`))
	l := h.loader(nil)
	id := l.files[sub].id
	if row := h.fileRow(id); row[fileCol["agent_id"]] != "a1b2c3d4e5f60718" || row[fileCol["agent_type"]] != "" {
		t.Fatalf("agent_id %q agent_type %q", row[fileCol["agent_id"]], row[fileCol["agent_type"]])
	}
	if err := os.WriteFile(meta, []byte(`{"description":"d","agentType":"general-purpose","toolUseId":"toolu_1","parentAgentId":"aff","isFork":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.loader(nil)
	row := h.fileRow(id)
	got := []string{row[fileCol["agent_type"]], row[fileCol["tool_use_id"]], row[fileCol["parent_agent_id"]], row[fileCol["is_fork"]], row[fileCol["description"]]}
	if fmt.Sprint(got) != "[general-purpose toolu_1 aff true d]" {
		t.Fatalf("agent columns %q", got)
	}
}

// Every reply of a Claude file carries the turn it answers in events, and so in usage.
func TestEventsCarryTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(strings.Join([]string{
		`{"promptId":"p1","type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"сделай X"}}`,
		`{"type":"assistant","requestId":"r1","timestamp":"2026-10-25T10:00:01Z","message":{"id":"m1","model":"claude-test-opus","content":[{"type":"text","text":"ок"}],"usage":{"input_tokens":5,"output_tokens":9}}}`,
	}, "\n")+"\n"))
	h.loader(nil)
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	var turns []string
	for _, row := range h.fake.rows["events"] {
		turns = append(turns, row[evCol(t, "prompt_id")])
	}
	if fmt.Sprint(turns) != "[p1 p1]" {
		t.Fatalf("turns %q", turns)
	}
}
