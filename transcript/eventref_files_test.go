package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestFindEventsInFiles(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, ".claude", "projects", "project")
	current := filepath.Join(project, "abcdef12-0000-0000-0000-000000000001.jsonl")
	rotated := filepath.Join(project, "abcdef13-0000-0000-0000-000000000002.jsonl")
	ext := filepath.Join(home, ".codex", "sessions", "rollout-12345678-0000-0000-0000-000000000003.jsonl")
	writeEventRefFixture(t, current, `{"type":"assistant","timestamp":"2026-01-05T10:00:00Z","message":{"content":[{"type":"text","text":"current"}]}}`)
	writeEventRefFixture(t, ext, `{"type":"assistant","timestamp":"2026-01-05T10:00:00Z","message":{"content":[{"type":"text","text":"ext"}]}}`)
	files := []transcriptdb.File{
		{Path: current, Session: "abcdef12"},
		{Path: rotated, Session: "abcdef13"},
		{Path: ext, Session: "12345678", Kind: transcriptdb.KindCodexExt},
	}
	roots := EventRootsForHome(home)
	roots.CompactAmbiguous = true
	roots.DatabaseSemantics = true
	roots.RequireLiveCandidate = true
	tests := []struct {
		ref, want string
		line      int
	}{
		{"abcdef12", current, 0}, {"id:abcdef:1", current, 1}, {"abcdef:1", current, 1}, {"abcdef13", rotated, 0}, {current, current, 0}, {"123456:1", ext, 1}, {"123456", "", 0}, {ext, ext, 0},
	}
	for _, tt := range tests {
		t.Run(tt.ref, func(t *testing.T) {
			source, line, events, err := FindEventsInFiles(context.Background(), tt.ref, roots, files, nil, EventLookupOptions{})
			if tt.want == "" {
				if err == nil {
					t.Fatal("FindEventsInFiles returned nil error for codex-ext ID")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if source.Path != tt.want || line != tt.line || line > 0 && len(events) != 1 {
				t.Fatalf("FindEventsInFiles = (%+v, %d, %d events)", source, line, len(events))
			}
		})
	}
}

func TestFindEventsInFilesReadsRotatedEventsFromDatabase(t *testing.T) {
	const assistantRaw = `{"type":"assistant","timestamp":"2026-11-02T17:39:47Z","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"A ← B?"},{"question":"Which option has several parts?"}]}}]}}`
	const userRaw = `{"type":"user","timestamp":"2026-11-02T17:39:48Z","message":{"content":[{"type":"tool_result","tool_use_id":"ask-1","content":"yes ← maybe\nsecond answer"}]},"toolUseResult":{"answers":{"A ← B?":"yes ← maybe","Which option has several parts?":"second answer"}}}`
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Query().Get("readonly") != "1" {
			t.Errorf("request method/read-only = %s/%q", r.Method, r.URL.Query().Get("readonly"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		query = string(body)
		if !strings.Contains(query, "FROM raw") || r.URL.Query().Get("param_file") != "73" || r.URL.Query().Get("param_lines") != "[278]" {
			t.Errorf("raw query/params = %q, %v", query, r.URL.Query())
		}
		for line := 278; line <= 278; line++ {
			raw := `{"type":"progress"}`
			if line == 276 {
				raw = assistantRaw
			}
			if line == 278 {
				raw = userRaw
			}
			_, _ = fmt.Fprintf(w, "%d\t%s\n", line, transcriptdb.TSVEscape(raw))
		}
	}))
	defer server.Close()
	client, err := transcriptdb.New(server.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	rotated := filepath.Join(home, "gone", "e7192203.jsonl")
	roots := EventRootsForHome(home)
	roots.DatabaseSemantics = true
	files := []transcriptdb.File{{ID: 73, Path: rotated, Session: "e7192203", Description: "stored description", EvLines: 278}}
	source, line, events, err := FindEventsInFiles(context.Background(), "e7192203:278", roots, files, client, EventLookupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if source.Path != rotated || source.Description != "stored description" || line != 278 || len(events) != 1 {
		t.Fatalf("result = (%+v, %d, %+v)", source, line, events)
	}
	event := events[0]
	if event.Role != Ask || event.Text != "yes ← maybe ← A ← B?\nsecond answer ← Which option has several parts?" || event.Answer != "yes ← maybe\nsecond answer" {
		t.Fatalf("event = %+v", event)
	}
	if !strings.Contains(query, "line IN {lines:Array(UInt32)}") {
		t.Fatalf("raw query should be restricted to requested line: %q", query)
	}
}

func TestFindEventsInFilesDoesNotReadBeyondEvLines(t *testing.T) {
	queried := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		queried = true
		_, _ = fmt.Fprintln(w, "279\t{}")
	}))
	defer server.Close()
	client, err := transcriptdb.New(server.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rotated.jsonl")
	files := []transcriptdb.File{{ID: 73, Path: path, Session: "e7192203", EvLines: 278}}
	roots := EventRootsForHome(t.TempDir())
	roots.DatabaseSemantics = true
	if _, _, _, err := FindEventsInFiles(context.Background(), "e7192203:279", roots, files, client, EventLookupOptions{}); err == nil {
		t.Fatal("reference beyond EvLines unexpectedly resolved")
	}
	if queried {
		t.Fatal("queried raw row beyond EvLines")
	}
}

func TestFindEventsInFilesRawReaderMatchesFileReader(t *testing.T) {
	malformed := `{"type":"user","timestamp":}`
	cases := []struct {
		name     string
		lines    []string
		line     int
		wantRole Role
		wantText string
	}{
		{"codex state across rows", []string{
			`{"type":"session_meta","payload":{"id":"s","cwd":"/w","originator":"codex-tui"}}`,
			`{"timestamp":"2026-10-25T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
			`{"timestamp":"2026-10-25T10:00:01.001Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}`,
		}, 2, User, ""},
		{"malformed preceding row", []string{malformed, `{"type":"user","timestamp":"2026-10-25T10:00:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"hello"}}`}, 2, User, "hello"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rotated.jsonl")
			writeEventRefFixture(t, path, strings.Join(tc.lines, "\n"))
			fromFile, _, want, err := FindEvents(path+":"+strconv.Itoa(tc.line), EventRoots{})
			if err != nil || fromFile.Path != path {
				t.Fatalf("file read = %+v, %v, %v", fromFile, err, want)
			}
			got := findEventsInRawRows(t, path, tc.lines, tc.line, uint32(len(tc.lines)))
			if len(got) != len(want) || len(got) > 0 && (got[0].Role != want[0].Role || got[0].Text != want[0].Text || got[0].Answer != want[0].Answer) {
				t.Fatalf("raw event = %+v, file event = %+v", got, want)
			}
			if len(got) > 0 && (got[0].Role != tc.wantRole || got[0].Text != tc.wantText) {
				t.Fatalf("event = %+v", got[0])
			}
		})
	}
}

func TestRawEventsFromDBRejectsTruncatedCodexTail(t *testing.T) {
	rows := []string{
		`{"type":"session_meta","payload":{"id":"s","cwd":"/w","originator":"codex-tui"}}`,
		`{"timestamp":"2026-10-25T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
	}
	client := eventDBStreamFunc(func(_ context.Context, _ transcriptdb.Query, fn func([]string) error) error {
		for i, raw := range rows {
			if err := fn([]string{strconv.Itoa(i + 1), raw}); err != nil {
				return err
			}
		}
		return nil
	})
	events, err := rawEventsFromDB(context.Background(), client, 73, 2, 3)
	if err == nil || len(events) != 0 || !strings.Contains(err.Error(), "missing line 3") {
		t.Fatalf("events=%+v, err=%v; want missing-tail error", events, err)
	}
}

func TestFindEventsInFilesCodexRawHonorsSnapshotLines(t *testing.T) {
	const id = "01a254b4-6b50-78e0-b8df-dd0a88d852a5"
	rows := []string{
		`{"type":"session_meta","payload":{"id":"s","cwd":"/w","originator":"codex-tui"}}`,
		`{"timestamp":"2026-10-25T10:00:01.000Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}`,
		`{"timestamp":"2026-10-25T10:00:01.001Z","type":"event_msg","payload":{"type":"agent_message","message":"DIRTY_AFTER_BOUNDARY_SENTINEL"}}`,
	}
	var query transcriptdb.Query
	client := eventDBStreamFunc(func(_ context.Context, q transcriptdb.Query, fn func([]string) error) error {
		query = q
		for i, raw := range rows {
			if q.Params["max_line"] == "2" && i+1 > 2 {
				continue
			}
			if err := fn([]string{strconv.Itoa(i + 1), raw}); err != nil {
				return err
			}
		}
		return nil
	})
	path := filepath.Join(t.TempDir(), id+".jsonl") // absent: use the rotated-file database path
	files := []transcriptdb.File{{ID: 73, Path: path, Session: id, Kind: "codex", Lines: 2, EvLines: 2}}
	roots := EventRootsForHome(t.TempDir())
	roots.DatabaseSemantics, roots.RequireLiveCandidate = true, true
	events, _, got, err := FindEventsInFiles(context.Background(), id+":2", roots, files, client, EventLookupOptions{DatabaseOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if events.Path != path || len(got) != 1 || got[0].Role != User || got[0].Text != "hello" {
		t.Fatalf("snapshot Codex event = (%+v, %+v), want line 2 parsed without line 3", events, got)
	}
	if !strings.Contains(query.SQL, "line <= {max_line:UInt32}") || query.Params["max_line"] != "2" {
		t.Fatalf("Codex raw query did not carry the snapshot boundary: %+v", query)
	}
}

func TestFindEventsInFilesRawMissingRowsAreErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rows    []string
		evLines uint32
		line    int
	}{
		{"empty", nil, 2, 2},
		{"requested row absent", []string{"1\t{\"type\":\"user\"}"}, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rotated.jsonl")
			files := []transcriptdb.File{{ID: 73, Path: path, Session: "rotated", EvLines: tc.evLines}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, row := range tc.rows {
					if line := strings.SplitN(row, "\t", 2)[0]; line != strconv.Itoa(tc.line) {
						continue
					}
					_, _ = fmt.Fprintln(w, row)
				}
			}))
			defer server.Close()
			client, err := transcriptdb.New(server.URL, "tr")
			if err != nil {
				t.Fatal(err)
			}
			_, _, events, err := FindEventsInFiles(context.Background(), "rotated:"+strconv.Itoa(tc.line), EventRoots{DatabaseSemantics: true}, files, client, EventLookupOptions{})
			if err == nil || len(events) != 0 {
				t.Fatalf("events=%v, err=%v; want clear raw error", events, err)
			}
		})
	}
}

func TestRawEventsFromDBStopsAfterRequestedEvent(t *testing.T) {
	target := `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"target"},"padding":"` + strings.Repeat("t", 1<<10) + `"}`
	padding := strings.Repeat("x", 4<<20)
	processed := 0
	client := eventDBStreamFunc(func(_ context.Context, _ transcriptdb.Query, fn func([]string) error) error {
		for line := 1; line <= 1000; line++ {
			raw := `{"type":"progress","padding":"` + padding + `"}`
			if line == 1 {
				raw = target
			}
			processed++
			if err := fn([]string{strconv.Itoa(line), raw}); err != nil {
				return err
			}
		}
		return nil
	})
	type result struct {
		events []Event
		err    error
	}
	done := make(chan result, 1)
	go func() {
		events, err := rawEventsFromDB(context.Background(), client, 73, 1, 1000)
		done <- result{events, err}
	}()
	var got result
	select {
	case got = <-done:
	case <-time.After(time.Second):
		t.Fatal("raw stream did not stop within one second")
	}
	if got.err != nil || len(got.events) != 1 || got.events[0].Text != "target" {
		t.Fatalf("events = %+v, err = %v", got.events, got.err)
	}
	if processed > 3 {
		t.Fatalf("stream processed %d rows, want at most the requested row, following row, and pipe-write race", processed)
	}
}

func TestEventsAtLinesFromDBQueriesOnlyRequestedLines(t *testing.T) {
	var gotQuery transcriptdb.Query
	client := eventDBStreamFunc(func(_ context.Context, q transcriptdb.Query, fn func([]string) error) error {
		gotQuery = q
		return fn([]string{"17", `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"content":"requested"}}`})
	})
	events, err := EventsAtLinesFromDB(context.Background(), client, 73, []int{17, 17})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery.SQL, "AND line IN {lines:Array(UInt32)}") || gotQuery.Params["lines"] != "[17]" {
		t.Fatalf("raw query = %q params %v; want requested lines only", gotQuery.SQL, gotQuery.Params)
	}
	if len(events[17]) != 1 || events[17][0].Line != 17 {
		t.Fatalf("events = %+v; want requested line 17", events)
	}
}

func TestRawEventsFromDBCancelReturnsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	client := eventDBStreamFunc(func(ctx context.Context, _ transcriptdb.Query, _ func([]string) error) error {
		<-ctx.Done()
		return ctx.Err()
	})
	done := make(chan error, 1)
	go func() {
		_, err := rawEventsFromDB(ctx, client, 73, 1, 10)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled raw stream did not return within one second")
	}
}

func TestRawEventsFromDBCancelDuringLargeRow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	written := make(chan struct{})
	large := `{"type":"progress","padding":"` + strings.Repeat("x", 8<<20) + `"}`
	client := eventDBStreamFunc(func(_ context.Context, _ transcriptdb.Query, fn func([]string) error) error {
		if err := fn([]string{"1", `{"type":"progress"}`}); err != nil {
			return err
		}
		defer close(written)
		return fn([]string{"2", large})
	})
	done := make(chan error, 1)
	go func() {
		_, err := rawEventsFromDBWithReadHook(ctx, client, 73, 10, 2, func() {
			close(started)
			// The cancellation must stop the write of the row while nobody reads it.
			select {
			case <-written:
			case <-time.After(time.Second):
				t.Error("cancellation did not stop the write of the large row")
			}
		})
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled large raw row did not return")
	}
}

func TestRawEventsFromDBIgnoresGapAfterFoundEvent(t *testing.T) {
	target := `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"target"},"padding":"` + strings.Repeat("x", 1024) + `"}`
	client := eventDBStreamFunc(func(_ context.Context, _ transcriptdb.Query, fn func([]string) error) error {
		if err := fn([]string{"1", target}); err != nil {
			return err
		}
		if err := fn([]string{"2", `{"type":"progress"}`}); err != nil {
			return err
		}
		return fn([]string{"4", `{"type":"progress"}`})
	})
	events, err := rawEventsFromDB(context.Background(), client, 73, 1, 4)
	if err != nil || len(events) != 1 || events[0].Text != "target" {
		t.Fatalf("events=%+v, err=%v; want event with irrelevant trailing gap", events, err)
	}
}

func TestRawEventsFromDBReportsGapAfterEmptyRequestedLine(t *testing.T) {
	client := eventDBStreamFunc(func(_ context.Context, _ transcriptdb.Query, fn func([]string) error) error {
		if err := fn([]string{"1", `{"type":"progress"}`}); err != nil {
			return err
		}
		if err := fn([]string{"2", `{"type":"progress"}`}); err != nil {
			return err
		}
		return fn([]string{"4", `{"type":"progress"}`})
	})
	if events, err := rawEventsFromDB(context.Background(), client, 73, 1, 3); err == nil || len(events) != 0 || !strings.Contains(err.Error(), "missing line 3") {
		t.Fatalf("events=%+v, err=%v; want missing-line error", events, err)
	}
}

func TestRawEventsFromDBReportsTrailingGapAfterEmptyRequestedLine(t *testing.T) {
	client := eventDBStreamFunc(func(_ context.Context, _ transcriptdb.Query, fn func([]string) error) error {
		return fn([]string{"1", `{"type":"progress"}`})
	})
	if events, err := rawEventsFromDB(context.Background(), client, 73, 1, 2); err == nil || len(events) != 0 || !strings.Contains(err.Error(), "missing line 2") {
		t.Fatalf("events=%+v, err=%v; want missing trailing line error", events, err)
	}
}

func TestRawEventsFromDBAcceptsCompleteFileWithoutEventOnRequestedLine(t *testing.T) {
	client := eventDBStreamFunc(func(_ context.Context, _ transcriptdb.Query, fn func([]string) error) error {
		if err := fn([]string{"1", `{"type":"progress"}`}); err != nil {
			return err
		}
		return fn([]string{"2", `{"type":"progress"}`})
	})
	events, err := rawEventsFromDB(context.Background(), client, 73, 1, 2)
	if err != nil || len(events) != 0 {
		t.Fatalf("events=%+v, err=%v; want an empty result for a complete file", events, err)
	}
}

type eventDBStreamFunc func(context.Context, transcriptdb.Query, func([]string) error) error

func (f eventDBStreamFunc) EachTSV(ctx context.Context, q transcriptdb.Query, fn func([]string) error) error {
	return f(ctx, q, fn)
}

func findEventsInRawRows(t *testing.T, path string, lines []string, target int, evLines uint32) []Event {
	t.Helper()
	kind := ""
	if len(lines) > 0 && strings.Contains(lines[0], `"session_meta"`) {
		kind = "codex"
	}
	rows := make([]string, len(lines))
	for i, raw := range lines {
		rows[i] = strconv.Itoa(i+1) + "\t" + transcriptdb.TSVEscape(raw)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for _, row := range rows {
			if kind == "" && strings.SplitN(row, "\t", 2)[0] != strconv.Itoa(target) {
				continue
			}
			_, _ = fmt.Fprintln(w, row)
		}
	}))
	defer server.Close()
	client, err := transcriptdb.New(server.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	files := []transcriptdb.File{{ID: 73, Path: path, Session: "rotated", Kind: kind, EvLines: evLines}}
	_, _, events, err := FindEventsInFiles(context.Background(), "rotated:"+strconv.Itoa(target), EventRoots{DatabaseSemantics: true}, files, client, EventLookupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestFindEventsInFilesRequirePathOnDiskWithLine(t *testing.T) {
	path := "review-missing.jsonl"
	queried := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		queried = true
		_, _ = fmt.Fprintln(w, "1\t{\"type\":\"user\"}")
	}))
	defer server.Close()
	client, err := transcriptdb.New(server.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	files := []transcriptdb.File{{ID: 73, Path: path, Session: "review", Kind: transcriptdb.KindCodexExt, EvLines: 1}}
	roots := EventRoots{DatabaseSemantics: true}
	_, _, _, err = FindEventsInFiles(context.Background(), path+":1", roots, files, client, EventLookupOptions{RequirePathOnDisk: true})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing explicit path error = %v, want os.ErrNotExist", err)
	}
	if queried {
		t.Fatal("queried database for an explicit path that is missing on disk")
	}
}

func TestFindEventsInFilesRequirePathOnDiskExpandsHome(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "transcript.jsonl")
	writeEventRefFixture(t, path, `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"hello"}}`)
	roots := EventRoots{Home: home, DatabaseSemantics: true}
	files := []transcriptdb.File{{Path: path, Session: "transcript"}}
	source, line, events, err := FindEventsInFiles(context.Background(), "~/transcript.jsonl:1", roots, files, nil, EventLookupOptions{RequirePathOnDisk: true})
	if err != nil || source.Path != path || line != 1 || len(events) != 1 {
		t.Fatalf("home-relative path = (%+v, %d, %+v), %v", source, line, events, err)
	}
}

func TestFindEventsInFilesEmptyDatabaseCandidateSetDoesNotSearchDisk(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "projects", "project", "abcdef12.jsonl")
	writeEventRefFixture(t, path, `{"type":"assistant","timestamp":"2026-01-05T10:00:00Z","message":{"content":[{"type":"text","text":"must not be found"}]}}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer server.Close()
	client, err := transcriptdb.New(server.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	roots := EventRootsForHome(home)
	roots.DatabaseSemantics = true
	_, _, _, err = FindEventsInFiles(context.Background(), "abcdef12:1", roots, nil, client, EventLookupOptions{})
	if !errors.Is(err, ErrTranscriptIDNotInDatabase) {
		t.Fatalf("empty database candidate error = %v, want ErrTranscriptIDNotInDatabase", err)
	}
	_, _, _, err = FindEventsInFiles(context.Background(), "abcdef12:1", roots, []transcriptdb.File{}, nil, EventLookupOptions{})
	if !errors.Is(err, ErrTranscriptIDNotInDatabase) {
		t.Fatalf("explicit empty list without a client: got %v, want ErrTranscriptIDNotInDatabase", err)
	}
	_, _, events, err := FindEventsInFiles(context.Background(), "abcdef12:1", roots, nil, nil, EventLookupOptions{})
	if err != nil || len(events) != 1 {
		t.Fatalf("no list or client: got %d events, %v", len(events), err)
	}
}

func TestFindEventsInFilesLiveSessionMustBeCandidate(t *testing.T) {
	home := t.TempDir()
	id := "live-session-id"
	path := filepath.Join(home, ".claude", "projects", "project", id+".jsonl")
	writeEventRefFixture(t, path, `{"type":"assistant","timestamp":"2026-01-05T10:00:00Z","message":{"content":[{"type":"text","text":"live"}]}}`)
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o755); err != nil {
		t.Fatal(err)
	}
	entry, err := json.Marshal(map[string]any{"pid": os.Getpid(), "procStart": stat.Start, "name": "live", "sessionId": id, "cwd": home})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, strconv.Itoa(os.Getpid())+".json"), entry, 0o600); err != nil {
		t.Fatal(err)
	}
	roots := EventRootsForHome(home)
	roots.DatabaseSemantics = true
	roots.RequireLiveCandidate = true
	source, _, _, err := FindEventsInFiles(context.Background(), "live", roots, []transcriptdb.File{{Path: path, Session: id}}, nil, EventLookupOptions{})
	if err != nil || source.Path != path {
		t.Fatalf("live session = %+v, %v", source, err)
	}
	_, _, _, err = FindEventsInFiles(context.Background(), "live:1", roots, nil, nil, EventLookupOptions{})
	if !errors.Is(err, ErrLiveSessionNotInCandidates) {
		t.Fatalf("error = %v, want ErrLiveSessionNotInCandidates", err)
	}
}

func TestIndexedLivePath(t *testing.T) {
	projects := t.TempDir()
	id := "active-id"
	path := func(project string) string { return filepath.Join(projects, project, id+".jsonl") }
	a, b, other := path("a"), path("b"), path("newer-unindexed")
	then := time.Unix(12345, 0)
	for i, name := range []string{a, b, other} {
		writeEventRefFixture(t, name, "{}")
		mtime := then.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(name, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		got, err := indexedLivePath(projects, id, [][]Source{{{Path: b}, {Path: a}, {Path: path("gone")}}})
		if err != nil || got != want {
			t.Errorf("live copy = %q, %v, want %q", got, err, want)
		}
	}
	check(b)
	if err := os.Chtimes(b, then, then); err != nil {
		t.Fatal(err)
	}
	check(a)
	for _, group := range [][]Source{nil, {{Path: path("gone")}}} {
		if _, err := indexedLivePath(projects, id, [][]Source{group}); !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrLiveSessionNotInCandidates) {
			t.Errorf("missing live path with candidates %v: %v", group, err)
		}
	}
}
