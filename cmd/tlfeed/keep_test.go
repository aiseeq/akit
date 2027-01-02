package main

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/aiseeq/akit/v2/transcript"
)

// The answer of the server is tens of megabytes; a field kept as a part of it would hold all of it.
func TestOwnTexts(t *testing.T) {
	t.Parallel()
	var body bytes.Buffer
	for _, path := range []string{"/home/u/.claude/projects/-work-repo/one.jsonl", "/home/u/.claude/projects/-work-repo/two.jsonl"} {
		fileRow(&body, &file{id: 1, name: "a name", cwd: "/work/repo", account: "acc", src: transcript.Source{Path: path, ID: "id-" + path, ParentID: "parent",
			Description: "a task", Agent: transcript.AgentMeta{Type: "general", ParentAgent: "above", ToolUseID: "call"}}}, 1, false)
	}
	rows := tsvRows(body.Bytes())
	was := [][]string{slices.Clone(rows[0]), slices.Clone(rows[1])}
	seen := map[string]string{}
	for i, r := range rows {
		ownTexts(r, seen)
		if !slices.Equal(r, was[i]) {
			t.Fatalf("row %d changed: %q, was %q", i, r, was[i])
		}
	}
	f, _, _, err := parseFileRow("/home/u", rows[0])
	if err != nil {
		t.Fatal(err)
	}
	// the row is one piece of the answer, from its first field to its last
	at := func(s string) uintptr { return uintptr(unsafe.Pointer(unsafe.StringData(s))) }
	from, to := at(was[0][0]), at(was[0][len(was[0])-1])
	for name, text := range map[string]string{"path": f.src.Path, "session": f.src.ID, "parent": f.src.ParentID, "name": f.name, "description": f.src.Description,
		"cwd": f.cwd, "account": f.account, "project": f.project, "agent type": f.src.Agent.Type, "parent agent": f.src.Agent.ParentAgent, "call": f.src.Agent.ToolUseID} {
		if text == "" {
			t.Fatalf("the row has no %s to test", name)
		}
		if p := at(text); p >= from && p <= to {
			t.Errorf("%s is still a part of the answer", name)
		}
	}
	for _, name := range textColumns {
		c := fileCol[name]
		if rows[0][c] == rows[1][c] && unsafe.StringData(rows[0][c]) != unsafe.StringData(rows[1][c]) {
			t.Errorf("%s: equal texts are kept twice", name)
		}
	}
	short := []string{"1", "/path"}
	ownTexts(short, seen)
	if _, _, _, err := parseFileRow("/home/u", short); err == nil {
		t.Error("a short row is taken")
	}
}

// The buffer of the reads is as large as the largest piece read, and does not outlive the pass.
func TestReadBufferEndsWithPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
	l.buf = make([]byte, 1<<20)
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	if l.buf != nil {
		t.Errorf("%d bytes of the buffer kept after the pass", cap(l.buf))
	}
}

// After a start the known files keep their own texts, equal ones once.
func TestKnownFilesOwnTexts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	one := rolloutPath(h.home)
	two := strings.Replace(one, ".jsonl", "2.jsonl", 1)
	for _, p := range []string{one, two} {
		write(t, p, extRollout("/work/akit"))
	}
	h.loader(nil)
	l, _ := h.started(nil)
	a, b := l.files[one], l.files[two]
	if a == nil || b == nil || a.cwd == "" || a.cwd != b.cwd {
		t.Fatalf("known files: %+v, %+v", a, b)
	}
	if unsafe.StringData(a.cwd) != unsafe.StringData(b.cwd) {
		t.Error("the folder of two files is kept twice: the texts are parts of the answer")
	}
}

// The rows do not depend on how much of a file is read at once: a line longer than a piece, a broken line, a rollout
// whose message events begin past the first piece (its events are made again), a file that grows.
func TestReadPieceKeepsRows(t *testing.T) {
	keep := readPiece
	defer func() { readPiece = keep }()
	long := said("2026-11-20T10:00:00Z", "one") + said("2026-11-20T10:00:01Z", strings.Repeat("long ", 3000)) + said("2026-11-20T10:00:02Z", "three")
	bad := said("2026-11-20T10:00:00Z", "one") + "{not json\n" + said("2026-11-20T10:00:01Z", "two") + "\n{again\n" + said("2026-11-20T09:00:00Z", "earlier")
	user := recent(`{"timestamp":"2026-10-25T10:51:00.000Z"`) + `,"type":"event_msg","payload":{"type":"user_message","message":"second question","images":[]}}` + "\n"
	for name, c := range map[string]struct {
		path func(string) string
		data []byte
	}{
		"claude":         {claudePath, sample(t, "claude.jsonl")},
		"long line":      {claudePath, []byte(long)},
		"broken lines":   {claudePath, []byte(bad)},
		"rollout":        {rolloutPath, sample(t, "codex.jsonl")},
		"message events": {rolloutPath, append(waitRollout(waitBase), user...)},
	} {
		for _, mode := range []string{"whole", "grown", "restart"} {
			load := func(piece int) map[string]string {
				readPiece = piece
				h := newHarness(t)
				p := c.path(h.home)
				first := len(c.data)
				if mode != "whole" {
					first = len(c.data) / 3
				}
				write(t, p, c.data[:first])
				l := h.loader(nil)
				if name == "claude" && piece == 150 && cap(l.buf) >= first {
					t.Errorf("%s: %d bytes read at once, a piece is %d", mode, cap(l.buf), piece)
				}
				if mode != "whole" {
					appendTo(t, p, c.data[first:])
					if mode == "restart" {
						l = h.loader(nil)
					}
					h.pass(l)
				}
				return h.fileRows(h.same(l, p))
			}
			want := load(32 << 20)
			if want["raw"] == "" || want["events"] == "" {
				t.Fatalf("%s: no rows", name)
			}
			for _, piece := range []int{150, 5000} {
				for table, rows := range load(piece) {
					if rows != want[table] {
						t.Errorf("%s, %s, by %d bytes: %s\n%s\nwant\n%s", name, mode, piece, table, rows, want[table])
					}
				}
			}
		}
	}
}

// fileRows is every row of the only file of the harness by table, without what each load makes anew: the id, the
// generation, the version and the times of the load.
func (h *harness) fileRows(f *file) map[string]string {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	anew := strings.NewReplacer(strconv.FormatUint(f.id, 10), "ID", strconv.FormatUint(f.gen, 10), "GEN")
	if f.gen == 0 {
		anew = strings.NewReplacer(strconv.FormatUint(f.id, 10), "ID")
	}
	out := map[string]string{}
	for _, table := range []string{"raw", "events", "event_lines", "wait_calls", "usage"} {
		var rows []string
		for _, r := range h.fake.rows[table] {
			rows = append(rows, anew.Replace(strings.Join(r, "|")))
		}
		slices.Sort(rows)
		out[table] = strings.Join(rows, "\n")
	}
	for _, r := range h.fake.latestFiles() {
		for _, name := range []string{"name", "size", "ingested", "lines", "ev_lines", "first_ts", "last_ts", "bad", "tail", "ul_lines", "start_ts", "start_lines", "account", "el_from"} {
			out["files"] += name + "=" + r[fileCol[name]] + " "
		}
	}
	return out
}
