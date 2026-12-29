package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

const dbSession = "1234abcd-0000-0000-0000-000000000001"

// dbHome — журнал из трёх реплик одной сессии и её транскрипт: время каждой реплики в своей строке файла.
func dbHome(t *testing.T) (home, transcript string) {
	t.Helper()
	home = t.TempDir()
	transcript = filepath.Join(home, ".claude/projects/-p", dbSession+".jsonl")
	write(t, transcript,
		`{"type":"user","timestamp":"2026-10-05T08:07:09.400Z"}`+"\n"+
			`{"type":"user","timestamp":"2026-10-05T08:07:09.440Z","message":{"role":"user","content":"первый ключслово"}}`+"\n"+
			`{"type":"user","timestamp":"2026-10-06T08:00:00.000Z","message":{"role":"user","content":"второй ключслово"}}`+"\n"+
			`{"type":"user","timestamp":"2026-10-07T08:00:00.000Z","message":{"role":"user","content":"третий ключслово"}}`+"\n")
	write(t, filepath.Join(home, ".claude/user-replies.md"),
		"### 2026-10-05T08:07:09.44Z (05.10 10:07 CEST) · ~/x · claude "+dbSession+"\n  первый ключслово\n"+
			"### 2026-10-06T08:00:00Z (06.10 10:00 CEST) · ~/x · claude "+dbSession+"\n  второй ключслово\n"+
			"### 2026-10-07T08:00:00Z (07.10 10:00 CEST) · ~/x · claude "+dbSession+"\n  третий ключслово\n")
	return home, transcript
}

func dbClient(t *testing.T, url string) *transcriptdb.Client {
	t.Helper()
	c, err := transcriptdb.New(url, "tr")
	if err != nil {
		t.Fatal(err)
	}
	return c.WithTool("prior")
}

var replyLineRe = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\dZ `)

// unopenedRe — сессия реплики, чей транскрипт не открылся: ссылки tl нет, есть путь.
var unopenedRe = regexp.MustCompile(` · tl: .*/([0-9a-f]{8})-0000-`)

// replyLines — реплики краткого ответа, каждая одной строкой.
func replyLines(out string) []string {
	var lines []string
	for _, l := range sectionOf(out, "реплики") {
		if replyLineRe.MatchString(l) {
			lines = append(lines, l)
		}
	}
	return lines
}

// База отвечает номером строки первой реплики (не тем, что в файле: видно, что ответ взят из базы); вторую она
// находит только на нижней границе окна - ряд мог начаться раньше, третьей в базе нет: обе ищутся в файле. Строка
// сервера о транскрипте, о котором не спрашивали, окна не даёт; прогрева строк журнала по файлам при базе нет.
func TestPriorReplyLinesFromDatabase(t *testing.T) {
	home, transcript := dbHome(t)
	first := time.Date(2026, 10, 5, 8, 7, 9, 440_000_000, time.UTC).UnixMilli()
	second := time.Date(2026, 10, 6, 8, 0, 0, 0, time.UTC).UnixMilli()
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("readonly") != "1" {
			t.Error("query not readonly")
		}
		body, _ := io.ReadAll(r.Body)
		name := r.URL.Query().Get("log_comment")
		queries = append(queries, name)
		switch name {
		case "prior:reply_events":
			if r.Header.Get("Accept-Encoding") != "gzip" {
				t.Errorf("Accept-Encoding = %q", r.Header.Get("Accept-Encoding"))
			}
			w.Header().Set("Content-Encoding", "gzip")
			if got := r.URL.Query().Get("param_paths"); got != transcriptdb.Strings([]string{transcript}) {
				t.Errorf("paths %s", got)
			}
			compressed := gzip.NewWriter(w)
			_, _ = fmt.Fprintf(compressed, "88\t/elsewhere/%s.jsonl\t%d\t3\n77\t%s\t%d\t9\n77\t%s\t%d\t300\n", dbSession, first, transcript, first, transcript, second)
			_ = compressed.Close()
		case "prior:reply_lines":
			w.Header().Set("Content-Encoding", "gzip")
			if !strings.Contains(string(body), "file_id = {f0:UInt64}") || r.URL.Query().Get("param_f0") != "77" || r.URL.Query().Get("param_b1") != "300" ||
				r.URL.Query().Get("param_a1") != "44" || r.URL.Query().Has("param_f2") ||
				!strings.Contains(string(body), "GROUP BY file_id") || !strings.Contains(string(body), "minIf(line, position(raw, {n0:String}) > 0)") {
				t.Errorf("windows: %s %v", body, r.URL.Query())
			}
			compressed := gzip.NewWriter(w)
			_, _ = fmt.Fprint(compressed, "77\t5\t44\n")
			_ = compressed.Close()
		default:
			t.Errorf("unexpected query %s", name)
		}
	}))
	defer server.Close()
	var stderr bytes.Buffer
	activePriorDB = &priorDB{client: dbClient(t, server.URL), state: transcriptdb.State{DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}}, stderr: &stderr}
	defer func() { activePriorDB = nil }()
	got := unmarked(replyLines(runPrior(t, home, "ключслово")))
	if _, err := os.Stat(cachePath("reply-prewarm.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reply lines prewarmed from the files with the database: %v", err)
	}
	want := []string{
		"2026-10-05T08:07Z ~/x · tl 1234abcd:5 · первый ключслово",
		"2026-10-06T08:00Z ~/x · tl 1234abcd:3 · второй ключслово",
		"2026-10-07T08:00Z ~/x · tl 1234abcd:4 · третий ключслово",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("реплики:\n%s", strings.Join(got, "\n"))
	}
	if strings.Join(queries, ",") != "prior:reply_events,prior:reply_lines" {
		t.Errorf("queries %v", queries)
	}
	if !strings.Contains(stderr.String(), "prior: данные актуальны на") {
		t.Errorf("freshness line missing: %q", stderr.String())
	}
}

func TestPriorReplyLinesFromDatabaseWithoutTranscriptFile(t *testing.T) {
	home, path := dbHome(t)
	ch := newPriorFakeCH(t, []string{path}, nil)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(ch)
	defer server.Close()
	var stderr bytes.Buffer
	activePriorDB = &priorDB{client: dbClient(t, server.URL), state: transcriptdb.State{DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}}, stderr: &stderr}
	defer func() { activePriorDB = nil }()
	out := runPrior(t, home, "ключслово")
	lines := unmarked(replyLines(out))
	want := []string{
		"2026-10-05T08:07Z ~/x · tl 1234abcd:2 · первый ключслово", "2026-10-06T08:00Z ~/x · tl 1234abcd:3 · второй ключслово",
		"2026-10-07T08:00Z ~/x · tl 1234abcd:4 · третий ключслово",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("replies = %q, want %q\n%s", lines, want, out)
	}
	if strings.Contains(out, "транскриптов сессии") || strings.Contains(stderr.String(), "reading files instead") {
		t.Fatalf("removed transcript did not resolve cleanly: stdout=%s stderr=%s", out, stderr.String())
	}
	if strings.Count(strings.Join(ch.queries, ","), "prior:reply_paths") != 1 || len(ch.ids) != 1 || ch.ids[0] != "['1234abcd']" {
		t.Fatalf("reply path lookup = queries %v ids %v", ch.queries, ch.ids)
	}
}

func TestPriorReplyPathsReturnsEveryDatabasePath(t *testing.T) {
	home, path := dbHome(t)
	second := filepath.Join(home, ".claude/projects/-other", "1234abcd-ffff-ffff-ffff-ffffffffffff.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, second, string(data))
	ch := newPriorFakeCH(t, []string{path, second}, nil)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(ch)
	defer server.Close()
	var stderr bytes.Buffer
	activePriorDB = &priorDB{client: dbClient(t, server.URL), state: transcriptdb.State{DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}}, stderr: &stderr}
	defer func() { activePriorDB = nil }()
	out := runPrior(t, home, "ключслово")
	if !strings.Contains(out, "транскриптов сессии 1234abcd найдено 2") {
		t.Fatalf("multiple database paths were not retained: %s", out)
	}
	if len(ch.ids) != 1 || ch.ids[0] != "['1234abcd']" {
		t.Fatalf("reply path lookup ids = %v", ch.ids)
	}
}

func TestPriorLooksUpOnlyPrintedReplyIDsInOneQuery(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, ".claude/projects")
	var journal strings.Builder
	var ids []string
	for i := range briefLimits.replies + 2 {
		id := fmt.Sprintf("%08x-0000-0000-0000-%012x", i+1, i+1)
		ids = append(ids, id[:8])
		path := filepath.Join(projects, fmt.Sprintf("-p%d", i), id+".jsonl")
		stamp := time.Date(2026, 10, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339Nano)
		write(t, path, fmt.Sprintf("{\"type\":\"user\",\"timestamp\":%q,\"message\":{\"role\":\"user\",\"content\":\"ключслово\"}}\n", stamp))
		journal.WriteString(fmt.Sprintf("### %s (01.10 03:00 CEST) · ~/x · claude %s\n  ключслово\n", stamp, id))
	}
	write(t, filepath.Join(home, ".claude/user-replies.md"), journal.String())
	var paths []string
	for i := range ids {
		paths = append(paths, filepath.Join(projects, fmt.Sprintf("-p%d", i), fmt.Sprintf("%s-0000-0000-0000-%012x.jsonl", ids[i], i+1)))
	}
	ch := newPriorFakeCH(t, paths, nil)
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(ch)
	defer server.Close()
	var stderr bytes.Buffer
	activePriorDB = &priorDB{client: dbClient(t, server.URL), state: transcriptdb.State{DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}}, stderr: &stderr}
	defer func() { activePriorDB = nil }()
	out := runPrior(t, home, "ключслово")
	var printed []string
	for _, line := range replyLines(out) {
		if m := unopenedRe.FindStringSubmatch(line); m != nil {
			printed = append(printed, m[1])
		}
	}
	if len(printed) != briefLimits.replies {
		t.Fatalf("printed replies = %d, want %d; queries=%v\n%s", len(printed), briefLimits.replies, ch.queries, out)
	}
	if len(ch.ids) != 1 || ch.ids[0] != transcriptdb.Strings(printed) {
		t.Fatalf("lookup requests ids=%v, printed ids=%v; queries=%v", ch.ids, printed, ch.queries)
	}
}

func TestPriorReplyPathsFailureFallsBackToFiles(t *testing.T) {
	home, path := dbHome(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "synthetic failure", http.StatusInternalServerError)
	}))
	defer server.Close()
	var stderr bytes.Buffer
	activePriorDB = &priorDB{client: dbClient(t, server.URL), state: transcriptdb.State{DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}}, stderr: &stderr}
	defer func() { activePriorDB = nil }()
	out := runPrior(t, home, "ключслово")
	if len(replyLines(out)) != 3 || !strings.Contains(stderr.String(), transcriptdb.FilesInstead) || activePriorDB != nil {
		t.Fatalf("stdout %s\nstderr %q", out, stderr.String())
	}
}

// Сервер отвечает ошибкой - предупреждение в stderr и строки из файлов: выдача та же, что без базы.
func TestPriorDatabaseServerFailureFallsBackToFiles(t *testing.T) {
	home, _ := dbHome(t)
	want := runPrior(t, home, "ключслово")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	var stderr bytes.Buffer
	activePriorDB = &priorDB{client: dbClient(t, server.URL), stderr: &stderr}
	defer func() { activePriorDB = nil }()
	got := runPrior(t, home, "ключслово")
	if got != want {
		t.Errorf("fallback output differs:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(stderr.String(), "reading files instead") || strings.Contains(stderr.String(), "данные актуальны") {
		t.Errorf("stderr %q", stderr.String())
	}
	if got := strings.Count(stderr.String(), "reading files instead"); got != 1 {
		t.Errorf("fallback warnings = %d, stderr %q", got, stderr.String())
	}
	if activePriorDB != nil {
		t.Error("backend kept after a failed query")
	}
}

// Запуск на базе без находок в разделе реплик: запросов к базе нет, а строка свежести есть, как у tl.
func TestPriorDatabaseNoRepliesPrintsFreshness(t *testing.T) {
	home, _ := dbHome(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the database is asked without reply hits")
		http.Error(w, "synthetic", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	var stderr bytes.Buffer
	activePriorDB = &priorDB{client: dbClient(t, server.URL), state: transcriptdb.State{DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}}, stderr: &stderr}
	defer func() { activePriorDB = nil }()
	if got := sectionOf(runPrior(t, home, "несуществующееслово"), "реплики"); len(got) == 0 || got[len(got)-1] != "(нет)" {
		t.Errorf("replies section %q", got)
	}
	if strings.Count(stderr.String(), "prior: данные актуальны на") != 1 {
		t.Errorf("freshness line: %q", stderr.String())
	}
}

func TestPriorBackendHealth(t *testing.T) {
	home, stateHome := t.TempDir(), t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("TL_BACKEND", "db")
	t.Setenv("TL_CLICKHOUSE_URL", "http://127.0.0.1:9")
	stateDir := filepath.Join(stateHome, "akit", "tlfeed")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeState := func(heartbeat time.Time) {
		state, err := json.Marshal(transcriptdb.State{Heartbeat: heartbeat.Format(time.RFC3339Nano), DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}, Home: home})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, "state.json"), state, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	writeState(time.Now())
	if priorBackend(home, &stderr) == nil {
		t.Fatalf("healthy state not accepted: %s", stderr.String())
	}
	writeState(time.Now().Add(-time.Hour))
	if got := priorBackend(home, &stderr); got != nil {
		t.Fatal("stale loader state accepted")
	}
	if !strings.Contains(stderr.String(), "reading files instead") {
		t.Fatalf("fallback warning missing: %s", stderr.String())
	}
	t.Setenv("TL_BACKEND", "files")
	stderr.Reset()
	if priorBackend(home, &stderr) != nil || stderr.Len() > 0 {
		t.Fatalf("files backend opened the database: %q", stderr.String())
	}
	t.Setenv("TL_BACKEND", "dbx")
	if priorBackend(home, &stderr) != nil || !strings.Contains(stderr.String(), `prior: TL_BACKEND="dbx" is not files or db; reading files`) {
		t.Fatalf("unknown backend: %q", stderr.String())
	}
}
