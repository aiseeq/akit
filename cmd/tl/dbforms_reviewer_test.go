package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

func TestReviewerDBForms(t *testing.T) {
	t.Run("sidechain", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000301.jsonl")
		writeWorkFile(t, path, []string{
			`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"content":[{"type":"text","text":"Main question?"}]}}`,
			`{"type":"assistant","isSidechain":true,"timestamp":"2026-10-25T10:01:00Z","message":{"content":[{"type":"text","text":"Side question?"}]}}`,
			`{"type":"user","isSidechain":true,"timestamp":"2026-10-25T10:02:00Z","message":{"content":"side answer"}}`,
		})
		ch := newFakeCH(t, []string{path}, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		checkDBOutput(t, e, 0, "Main question?", "Side question?", filepath.Base(path)[:8], "--open-questions")
	})
	t.Run("raw-corrupt", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000303.jsonl")
		writeWorkFile(t, path, []string{`{"type":"assistant","timestamp":"2026-10-25T10:01:00Z","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Raw question?"}]}}]}}`})
		ch := newFakeCH(t, []string{path}, nil)
		ch.files[0].raw[0] = "broken json"
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		dbCode, dbOut, dbErr := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		if dbCode != exitUsage || dbOut != "" || !strings.Contains(dbErr, "database:") {
			t.Fatalf("broken raw: exit=%d stdout=%q stderr=%q", dbCode, dbOut, dbErr)
		}
	})
	t.Run("raw-request-failure-refused", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000309.jsonl")
		writeWorkFile(t, path, []string{`{"type":"assistant","timestamp":"2026-10-25T10:01:00Z","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Raw query failure?"}]}}]}}`})
		ch := newFakeCH(t, []string{path}, nil)
		ch.fail = map[string]bool{"open-questions-raw": true}
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		dc, dout, de := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		if dc != exitUsage || dout != "" || !strings.Contains(de, "database:") {
			t.Fatalf("query failure: exit=%d stdout=%q stderr=%q", dc, dout, de)
		}
	})
	t.Run("raw-row-missing-refused", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000311.jsonl")
		writeWorkFile(t, path, []string{`{"type":"assistant","timestamp":"2026-10-25T10:01:00Z","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Missing raw row?"}]}}]}}`})
		ch := newFakeCH(t, []string{path}, nil)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("log_comment") == "tl:open-questions-raw" {
				return
			}
			ch.ServeHTTP(w, r)
		}))
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		dc, dout, de := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		if dc != exitUsage || dout != "" || !strings.Contains(de, "database:") {
			t.Fatalf("query failure: exit=%d stdout=%q stderr=%q", dc, dout, de)
		}
	})
	t.Run("second-worktime-request-failure-refused", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000310.jsonl")
		writeWorkFile(t, path, []string{workRecord(t, "user", e.now.Add(-time.Hour), "SECONDQUERY", ""), workRecord(t, "agent", e.now.Add(-time.Minute), "finished", "")})
		ch := newFakeCH(t, []string{path}, nil)
		var mu sync.Mutex
		count := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("log_comment") == "tl:worktime" {
				mu.Lock()
				count++
				n := count
				mu.Unlock()
				if n == 2 {
					http.Error(w, "synthetic second query failure", http.StatusInternalServerError)
					return
				}
			}
			ch.ServeHTTP(w, r)
		}))
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		dc, dout, de := runTL(t, e, "--all", "--worktime", "--grep", "SECONDQUERY")
		if dc != exitUsage || dout != "" || !strings.Contains(de, "database:") {
			t.Fatalf("query failure: exit=%d stdout=%q stderr=%q", dc, dout, de)
		}
	})
	t.Run("image-real-storage", func(t *testing.T) {
		fileEvent := transcript.Event{Role: transcript.Agent, Text: "Ship this?\n", Images: 1}
		stored := fileEvent.Shown()
		dbEvent, err := openQuestionEvent([]string{"1", "1", "1", "agent", "", stored, "1"}, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		fileQuestions, _ := questionTexts(fileEvent)
		dbQuestions, _ := questionTexts(dbEvent)
		if !slices.Equal(fileQuestions, dbQuestions) {
			t.Fatalf("files=%q database=%q stored=%q", fileQuestions, dbQuestions, stored)
		}
	})

	t.Run("json-escaped-key", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000304.jsonl")
		writeWorkFile(t, path, []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"content":"\u0046OO"}}`, `{"type":"assistant","timestamp":"2026-10-25T10:01:00Z","message":{"content":[{"type":"text","text":"done"}]}}`})
		ch := newFakeCH(t, []string{path}, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		_, dbOut, dbErr := runTL(t, e, "--all", "--worktime", "--grep", "FOO")
		if !strings.Contains(dbOut, "total\t15m") {
			t.Fatalf("escaped key: stdout=%q stderr=%q", dbOut, dbErr)
		}
	})

	t.Run("until-first-non-event", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000305.jsonl")
		writeWorkFile(t, path, []string{`{"type":"queue-operation","timestamp":"2026-10-25T10:00:00Z"}`, `{"type":"user","timestamp":"2026-10-25T11:00:00Z","message":{"content":"WINDOWKEY"}}`})
		ch := newFakeCH(t, []string{path}, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		checkDBOutput(t, e, 1, "no activity", "", "--all", "--worktime", "--grep", "WINDOWKEY", "--since", "2026-10-25T09:00:00Z", "--until", "2026-10-25T10:30:00Z")
	})

	t.Run("parent-outside-since", func(t *testing.T) {
		e := fakeHome(t)
		parent := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000307.jsonl")
		child := filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
		start := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
		writeWorkFile(t, parent, []string{workRecord(t, "user", start, "PARENTKEY", ""), workRecord(t, "agent", start.Add(20*time.Minute), "active", "")})
		writeWorkFile(t, child, []string{workRecord(t, "user", start.Add(20*time.Minute), "PARENTKEY", ""), workRecord(t, "agent", start.Add(time.Hour), "child done", "")})
		if err := os.Chtimes(parent, start.Add(20*time.Minute), start.Add(20*time.Minute)); err != nil {
			t.Fatal(err)
		}
		ch := newFakeCH(t, []string{parent, child}, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		checkDBOutput(t, e, 1, "no activity", "", "--all", "--worktime", "--grep", "PARENTKEY", "--since", "2026-10-25T10:30:00Z")
	})

	t.Run("dirty-parent-uses-file-snapshot", func(t *testing.T) {
		e := fakeHome(t)
		parent := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000312.jsonl")
		child := filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
		start := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
		writeWorkFile(t, parent, []string{workRecord(t, "user", start, "PARENTKEY", ""), workRecord(t, "agent", start.Add(20*time.Minute), "parent active", "")})
		writeWorkFile(t, child, []string{workRecord(t, "user", start.Add(20*time.Minute), "PARENTKEY", ""), workRecord(t, "agent", start.Add(time.Hour), "child done", "")})
		if err := os.Chtimes(parent, start.Add(20*time.Minute), start.Add(20*time.Minute)); err != nil {
			t.Fatal(err)
		}
		ch := newFakeCH(t, []string{parent, child}, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		args := []string{"--all", "--worktime", "--grep", "PARENTKEY", "--since", "2026-10-25T10:30:00Z"}
		_, want, _ := runTL(t, e, args...)

		// The parent is fetched separately from files FINAL because its mtime is before --since.
		// Its newer dirty event must not extend worktime beyond the selected files snapshot.
		parentFile := ch.files[0]
		parentFile.dirty, parentFile.ingested, parentFile.size = 1, 123, 0
		parentFile.lines, parentFile.evLines = 2, 2
		parentFile.raw = append(parentFile.raw, workRecord(t, "agent", start.Add(75*time.Minute), "DIRTY_PARENT_SENTINEL", ""))
		parentFile.events = append(parentFile.events, chEvent{ev: transcript.Event{Line: 3, Time: start.Add(75 * time.Minute), Role: transcript.Agent, Text: "DIRTY_PARENT_SENTINEL"}, seq: 1})
		var stderr string
		_, got, stderr := runTL(t, e, args...)
		if got != want {
			t.Fatalf("worktime included parent event beyond its loaded snapshot: got=%q want=%q", got, want)
		}
		if strings.Count(stderr, "догружается, учтено строк") != 1 || !strings.Contains(stderr, "учтено строк 2") {
			t.Fatalf("separately loaded dirty parent warning: %q", stderr)
		}
	})

	t.Run("chunk-boundaries", func(t *testing.T) {
		e := fakeHome(t)
		dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
		var paths []string
		start := e.now.Add(-time.Hour)
		for i := range 17 {
			path := filepath.Join(dir, fmt.Sprintf("90000000-0000-4000-8000-%012d.jsonl", i+400))
			writeWorkFile(t, path, []string{workRecord(t, "user", start.Add(time.Minute), "active", ""), workRecord(t, "agent", start, "active", "")})
			paths = append(paths, path)
		}
		ch := newFakeCH(t, paths, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		c, err := newCHClientFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		d := &dbPath{c: c, ctx: context.Background(), filesByID: make(map[uint64]*dbFile)}
		ids := make([]uint64, 0, len(paths))
		byID := map[uint64]source{}
		for _, f := range ch.files {
			ids = append(ids, f.id)
			byID[f.id] = source{Path: f.path}
			d.filesByID[f.id] = &dbFile{id: f.id, path: f.path, lines: f.lines, evLines: f.evLines}
		}
		got, err := d.worktimeRows(ids, byID, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(paths) {
			t.Fatalf("got %d paths, want %d", len(got), len(paths))
		}
		for _, p := range paths {
			if len(got[p]) != 2 || !got[p][0].Equal(start) || !got[p][1].Equal(start.Add(time.Minute)) {
				t.Errorf("%s: got %v", p, got[p])
			}
		}
	})

	t.Run("real-epoch", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000308.jsonl")
		writeWorkFile(t, path, []string{workRecord(t, "user", time.Unix(0, 0), "EPOCHKEY", "")})
		ch := newFakeCH(t, []string{path}, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		_, dbOut, dbErr := runTL(t, e, "--all", "--worktime", "--grep", "EPOCHKEY")
		if !strings.Contains(dbOut, "no sessions with matching key") {
			t.Fatalf("epoch: stdout=%q stderr=%q", dbOut, dbErr)
		}
		got := map[string][]time.Time{}
		err := appendWorktimeRow(got, map[uint64]source{1: {Path: path}}, []string{"1", "0"})
		if err != nil || len(got) != 0 {
			t.Fatalf("DB's zero timestamp should be dropped: %v %v", got, err)
		}
	})

	t.Run("unicode-fold", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000302.jsonl")
		start := e.now.Add(-time.Hour)
		writeWorkFile(t, path, []string{workRecord(t, "user", start, "taſk", ""), workRecord(t, "agent", start.Add(time.Minute), "done", "")})
		ch := newFakeCH(t, []string{path}, nil)
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		dbCode, dbOut, dbErr := runTL(t, e, "--all", "--worktime", "--grep", "task")
		if dbCode != 0 || !strings.Contains(dbOut, "total\t15m") {
			t.Fatalf("Unicode fold: exit=%d stdout=%q stderr=%q", dbCode, dbOut, dbErr)
		}
	})
}
