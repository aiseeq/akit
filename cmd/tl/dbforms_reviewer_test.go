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

	"github.com/aiseeq/akit/transcript"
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
		probeCompare(t, e, "sidechain", filepath.Base(path)[:8], "--open-questions")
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
		e.backend = backendFiles
		fileCode, fileOut, _ := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		e.backend = backendDB
		dbCode, dbOut, dbErr := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		if dbCode != fileCode || dbOut != fileOut || !strings.Contains(dbErr, "reading files instead") || strings.Contains(dbErr, "данные актуальны") {
			t.Fatalf("broken raw did not fully fall back: files=(%d,%q), db=(%d,%q,%q)", fileCode, fileOut, dbCode, dbOut, dbErr)
		}
	})
	t.Run("raw-request-failure-falls-back", func(t *testing.T) {
		e := fakeHome(t)
		path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000309.jsonl")
		writeWorkFile(t, path, []string{`{"type":"assistant","timestamp":"2026-10-25T10:01:00Z","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Raw query failure?"}]}}]}}`})
		ch := newFakeCH(t, []string{path}, nil)
		ch.fail = map[string]bool{"open-questions-raw": true}
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
		e.backend = backendFiles
		fc, fo, _ := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		e.backend = backendDB
		dc, dout, de := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		if dc != fc || dout != fo || !strings.Contains(de, "reading files instead") {
			t.Fatalf("files=%d %q db=%d %q stderr=%q", fc, fo, dc, dout, de)
		}
	})
	t.Run("raw-row-missing-falls-back", func(t *testing.T) {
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
		e.backend = backendFiles
		fc, fo, _ := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		e.backend = backendDB
		dc, dout, de := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
		if dc != fc || dout != fo || !strings.Contains(de, "reading files instead") {
			t.Fatalf("files=%d %q db=%d %q stderr=%q", fc, fo, dc, dout, de)
		}
	})
	t.Run("second-worktime-request-failure-falls-back", func(t *testing.T) {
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
		e.backend = backendFiles
		fc, fo, _ := runTL(t, e, "--all", "--worktime", "--grep", "SECONDQUERY")
		e.backend = backendDB
		dc, dout, de := runTL(t, e, "--all", "--worktime", "--grep", "SECONDQUERY")
		if dc != fc || dout != fo || !strings.Contains(de, "reading files instead") {
			t.Fatalf("files=%d %q db=%d %q stderr=%q queries=%d", fc, fo, dc, dout, de, count)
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
		e.backend = backendFiles
		_, filesOut, _ := runTL(t, e, "--all", "--worktime", "--grep", "FOO")
		e.backend = backendDB
		_, dbOut, dbErr := runTL(t, e, "--all", "--worktime", "--grep", "FOO")
		if filesOut != dbOut || strings.Contains(dbErr, "reading files instead") {
			t.Fatalf("escaped JSON key should survive the file prefilter: files=%q db=%q stderr=%q", filesOut, dbOut, dbErr)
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
		probeCompare(t, e, "until first timestamp", "--all", "--worktime", "--grep", "WINDOWKEY", "--since", "2026-10-25T09:00:00Z", "--until", "2026-10-25T10:30:00Z")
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
		probeCompare(t, e, "parent before since", "--all", "--worktime", "--grep", "PARENTKEY", "--since", "2026-10-25T10:30:00Z")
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
		e.backend = backendDBOnly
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
		d := &dbPath{c: c, ctx: context.Background()}
		ids := make([]uint64, 0, len(paths))
		byID := map[uint64]source{}
		for _, f := range ch.files {
			ids = append(ids, f.id)
			byID[f.id] = source{Path: f.path}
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
		e.backend = backendFiles
		_, filesOut, _ := runTL(t, e, "--all", "--worktime", "--grep", "EPOCHKEY")
		e.backend = backendDB
		_, dbOut, dbErr := runTL(t, e, "--all", "--worktime", "--grep", "EPOCHKEY")
		if !strings.Contains(filesOut, "no activity in the selected time window") || !strings.Contains(dbOut, "no sessions with matching key") || filesOut == dbOut || strings.Contains(dbErr, "reading files instead") {
			t.Fatalf("intentional real epoch difference: files=%q db=%q stderr=%q", filesOut, dbOut, dbErr)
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
		e.backend = backendFiles
		fileCode, fileOut, _ := runTL(t, e, "--all", "--worktime", "--grep", "task")
		e.backend = backendDB
		dbCode, dbOut, dbErr := runTL(t, e, "--all", "--worktime", "--grep", "task")
		if fileCode != dbCode || fileOut != dbOut || fileOut == "tl: no sessions with matching key\n" || strings.Contains(dbErr, "reading files instead") {
			t.Fatalf("Unicode fold lost a key: files=(%d,%q), db=(%d,%q,%q)", fileCode, fileOut, dbCode, dbOut, dbErr)
		}
	})
}
