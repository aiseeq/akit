package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcriptdb"
)

func TestFindEventsRejectsMissingCodexTailInRaw(t *testing.T) {
	one := `{"type":"session_meta","payload":{"id":"s","cwd":"/w","originator":"codex-tui"}}`
	two := `{"timestamp":"2026-10-25T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`
	three := `{"timestamp":"2026-10-25T10:00:01.001Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}`
	path := filepath.Join(t.TempDir(), "abcdef12.jsonl")
	if err := os.WriteFile(path, []byte(one+"\n"+two+"\n"+three+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, disk, err := transcript.FindEvents(path+":2", transcript.EventRoots{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "1\t%s\n2\t%s\n", transcriptdb.TSVEscape(one), transcriptdb.TSVEscape(two))
	}))
	defer srv.Close()
	client, err := newCHClient(srv.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	d := dbPath{ctx: context.Background(), c: client, e: env{home: t.TempDir()}, files: map[string]*dbFile{path: {id: 73, path: path, session: "abcdef12", kind: "codex", lines: 3, evLines: 3}}}
	ref := eventRef{id: "abcdef12", line: 2}
	groups := d.resolveRefs([]eventRef{ref})
	got, err := d.refEvents(ref, groups[ref.id])
	t.Logf("disk=%+v db=%+v err=%v", disk, got, err)
	if err == nil && len(got) != len(disk) {
		t.Fatalf("incomplete raw produced a spurious event: disk=%+v db=%+v", disk, got)
	}
}
