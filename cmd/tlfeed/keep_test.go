package main

import (
	"bytes"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/aiseeq/akit/v2/transcript"
)

// The answer of the server is tens of megabytes; a field kept as a part of it would hold all of it.
func TestOwnTexts(t *testing.T) {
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
