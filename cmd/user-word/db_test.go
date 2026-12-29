package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

// healthyLoader — state.json свежего загрузчика для home.
func healthyLoader(t *testing.T, home string, heartbeat time.Time) {
	t.Helper()
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	stateDir := filepath.Join(stateHome, "akit", "tlfeed")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(transcriptdb.State{Heartbeat: heartbeat.Format(time.RFC3339Nano), DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeDB — фейк сервера: answer по телу запроса возвращает строки TabSeparated.
func fakeDB(t *testing.T, answer func(sql string, params map[string]string) string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("readonly") != "1" {
			t.Error("query not readonly")
		}
		if c := r.URL.Query().Get("log_comment"); !strings.HasPrefix(c, "user-word:") {
			t.Errorf("log_comment %q does not name user-word", c)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		params := map[string]string{"log_comment": r.URL.Query().Get("log_comment")}
		for name, values := range r.URL.Query() {
			if after, ok := strings.CutPrefix(name, "param_"); ok {
				params[after] = values[0]
			}
		}
		_, _ = fmt.Fprint(w, answer(string(body), params))
	}))
	t.Cleanup(server.Close)
	t.Setenv("TL_CLICKHOUSE_URL", server.URL)
	t.Setenv("TL_BACKEND", "db")
}

// storedFiles — ответ на запрос строк files: транскрипты загружены целиком, как лежат на диске.
func storedFiles(t *testing.T, sql string, params map[string]string, files map[string]uint64) (string, bool) {
	t.Helper()
	if sql != fakeFilesSQL+"kind = 'claude'"+fakeFilesEnd && sql != fakeFilesSQL+"path IN {paths:Array(String)}"+fakeFilesEnd {
		return "", false
	}
	var b strings.Builder
	for path, id := range files {
		st, err := os.Stat(path)
		if err != nil {
			t.Error(err)
			return "", true
		}
		if only := params["paths"]; only == "" || strings.Contains(only, path) {
			_ = json.NewEncoder(&b).Encode(transcriptdb.File{ID: id, Path: path, Kind: "claude", Size: uint64(st.Size()), Ingested: uint64(st.Size()), Lines: 9, EvLines: 9})
		}
	}
	return b.String(), true
}

func TestUserWordDatabaseLinesAndSearch(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	session := writeTranscript(t, e.home, "-home-x-proj", "e5e5f6f6-0000", human("2026-10-05T08:07:09Z", "on disk"))
	gone := filepath.Join(filepath.Dir(session), "gone.jsonl")
	other := writeTranscript(t, e.home, "-home-x-other", "e7e7f8f8-0000", human("2026-10-05T08:07:09Z", "on disk"))
	healthyLoader(t, e.home, time.Now())
	fakeDB(t, func(sql string, params map[string]string) string {
		if answer, ok := storedFiles(t, sql, params, map[string]uint64{session: 3, other: 5}); ok {
			return answer
		}
		switch {
		case strings.HasPrefix(sql, "SELECT toString(events.file_id), toString(events.line)"):
			if params["path"] != session {
				return ""
			}
			return "3\t7\t1791187629440\tuser\talpha decision\t0\t0\n3\t8\t1791187689440\tagent\tcontext response\t0\t0\n"
		case strings.HasPrefix(sql, "SELECT files.path, toString(events.file_id), toString(events.line)"):
			if params["terms"] != "['lpha']" {
				t.Errorf("terms %q", params["terms"])
			}
			// Файла нет на диске, суб-агент, сессия не из папки проектов и не из проекта --project - не находки, как
			// у transcripts.
			return gone + "\t1\t5\t1791187629440\tuser\talpha decision\t0\n" +
				filepath.Join(filepath.Dir(session), "e5e5f6f6-0000", "subagents", "agent-1.jsonl") + "\t2\t6\t1791187629440\tuser\talpha decision\t0\n" +
				"/elsewhere/x.jsonl\t4\t6\t1791187629440\tuser\talpha decision\t0\n" +
				other + "\t5\t2\t1791187629440\tuser\talpha decision other\t0\n" +
				session + "\t3\t7\t1791187629440\tuser\talpha decision\t0\n"
		}
		t.Errorf("unexpected query %s", sql)
		return ""
	})
	var stderr bytes.Buffer
	initWordDB(e, &stderr)
	lines, err := readLines(session, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || !lines[0].user || lines[0].no != 7 || lines[0].text != "alpha decision" || lines[1].text != "context response" {
		t.Fatalf("database lines: %#v", lines)
	}
	hits, _, err := dbFindHits(options{frag: "alpha", project: "/home/x/proj"}, e)
	if err != nil || len(hits) != 1 || hits[0].no != 7 || hits[0].path != session {
		t.Fatalf("database --search hits: %#v, %v", hits, err)
	}
	if hits, _, err := dbFindHits(options{frag: "alpha"}, e); err != nil || len(hits) != 2 || hits[0].path != other {
		t.Fatalf("database --search hits without --project: %#v, %v", hits, err)
	}
	if strings.Count(stderr.String(), "данные актуальны на") != 1 {
		t.Fatalf("freshness line: %q", stderr.String())
	}
	// Транскрипта нет в базе - он читается из файла, остальные - из базы.
	if _, err := readLines(filepath.Join(e.home, "missing.jsonl"), nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file: %v", err)
	}
	if activeWordDB == nil || strings.Contains(stderr.String(), "reading files instead") {
		t.Fatalf("the run left the database for a transcript it does not hold: %q", stderr.String())
	}
}

// --brief через базу: с диска читается только транскрипт, который назвала база (во втором та же реплика, и через
// файлы слово неоднозначно), а заметка о дне без реплики берёт наличие записей из базы.
func TestUserWordBriefReadsOnlyNamedTranscripts(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	named := writeTranscript(t, e.home, "-home-x-proj", "a1a1b2b2-0000",
		agent("2026-10-31T09:58:00Z", "Что с кэшем?"),
		human("2026-10-31T09:59:00Z", "оставь кэш сборки"))
	second := writeTranscript(t, e.home, "-home-x-proj", "c3c3d4d4-0000",
		human("2026-10-31T10:30:00Z", "оставь кэш сборки"))
	b := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»).\nПрочее (пользователь 30.10: «чего не было»).\n")
	t.Setenv("TL_BACKEND", "files")
	_, files, _ := runUW(t, e, "--brief", b, "--until", "2026-10-31 12:00")
	if !strings.Contains(files, "ambiguous: 2 lines") || !strings.Contains(files, "no transcript records on marker day") {
		t.Fatalf("files output:\n%s", files)
	}
	info, err := os.Stat(named)
	if err != nil {
		t.Fatal(err)
	}
	healthyLoader(t, e.home, time.Now())
	fakeDB(t, func(sql string, params map[string]string) string {
		if answer, ok := storedFiles(t, sql, params, map[string]uint64{named: 3, second: 4}); ok {
			return answer
		}
		switch {
		case strings.HasPrefix(sql, "SELECT DISTINCT files.path"):
			if params["s1"] != "2026-10-31 00:00:00.000" || !strings.Contains(params["t1"], "'ставь'") {
				t.Errorf("candidate params %v", params)
			}
			return named + "\n/elsewhere/not-a-session.jsonl\n"
		case strings.Contains(sql, "files.path IN {paths:Array(String)}"):
			return named + "\t3\t2\t1793440740000\tuser\tоставь кэш сборки\t0\t0\t2\t" + strconv.FormatInt(info.Size(), 10) + "\t" + strconv.FormatInt(info.Size(), 10) + "\t2\n"
		case strings.Contains(sql, " FROM raw "):
			return "3\t2\t" + human("2026-10-31T09:59:00Z", "оставь кэш сборки") + "\n"
		case strings.Contains(sql, "countIf"):
			return "1\t1\n"
		}
		t.Errorf("unexpected query %s", sql)
		return ""
	})
	code, out, errOut := runUW(t, e, "--brief", b, "--until", "2026-10-31 12:00")
	if code != exitNone || strings.Contains(out, "ambiguous:") || !strings.Contains(out, "оставь кэш сборки") ||
		!strings.Contains(out, "no matching user line on marker day") {
		t.Fatalf("database output (code %d):\n%s", code, out)
	}
	if !strings.Contains(errOut, "данные актуальны на") || strings.Contains(errOut, "reading files instead") {
		t.Fatalf("stderr %q", errOut)
	}
}

func TestUserWordStaleLoaderReadsFiles(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	healthyLoader(t, e.home, time.Now().Add(-time.Hour))
	t.Setenv("TL_BACKEND", "db")
	var stderr bytes.Buffer
	initWordDB(e, &stderr)
	if activeWordDB != nil || !strings.Contains(stderr.String(), "reading files instead") {
		t.Fatalf("stale state fallback: active=%v stderr=%q", activeWordDB, stderr.String())
	}
	t.Setenv("TL_BACKEND", "DB")
	stderr.Reset()
	initWordDB(e, &stderr)
	if activeWordDB != nil || stderr.String() != "user-word: TL_BACKEND=\"DB\" is not files or db; reading files\n" {
		t.Fatalf("unknown backend: active=%v stderr=%q", activeWordDB, stderr.String())
	}
}

func TestUserWordDatabaseServerFailureFallsBackToFiles(t *testing.T) {
	e := testEnv(t)
	path := writeTranscript(t, e.home, "-home-x-synthetic", "fallback", human("2026-10-05T08:07:09Z", "fallback phrase"))
	healthyLoader(t, e.home, time.Now())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	t.Setenv("TL_CLICKHOUSE_URL", server.URL)
	t.Setenv("TL_BACKEND", "db")
	opts, err := parseArgs([]string{path, "fallback phrase"})
	if err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if code := run(opts, e, &out, &stderr); code != 0 || !strings.Contains(out.String(), "fallback phrase") || !strings.Contains(stderr.String(), "reading files instead") ||
		strings.Contains(stderr.String(), "данные актуальны") {
		t.Fatalf("fallback=(%d,%q,%q)", code, out.String(), stderr.String())
	}
}

// Записи дня пометки в транскрипте, который прочитан с диска, считаются, даже если база их не насчитала: заметка
// «нет записей в день пометки» не появляется у дня, где прочитанный транскрипт их видел.
func TestUserWordBriefScannedDaysCountAsRecords(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	named := writeTranscript(t, e.home, "-home-x-proj", "a1a1b2b2-0000",
		agent("2026-10-30T09:00:00Z", "Начинаю."),
		agent("2026-10-31T09:58:00Z", "Что с кэшем?"),
		human("2026-10-31T09:59:00Z", "оставь кэш сборки"))
	b := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»).\nПрочее (пользователь 30.10: «чего не было»).\n")
	healthyLoader(t, e.home, time.Now())
	fakeDB(t, func(sql string, params map[string]string) string {
		if answer, ok := storedFiles(t, sql, params, map[string]uint64{}); ok {
			return answer
		}
		switch {
		case strings.HasPrefix(sql, "SELECT DISTINCT files.path"):
			return named + "\n"
		case strings.Contains(sql, "files.path IN {paths:Array(String)}"):
			return ""
		case strings.Contains(sql, "countIf"):
			return "0\t0\n"
		}
		t.Errorf("unexpected query %s", sql)
		return ""
	})
	_, out, _ := runUW(t, e, "--brief", b, "--until", "2026-10-31 12:00")
	if !strings.Contains(out, "no matching user line on marker day") || strings.Contains(out, "no transcript records on marker day") {
		t.Fatalf("database output:\n%s", out)
	}
}

// A removed transcript is not a brief candidate, while record days still come from events.
func TestUserWordBriefSkipsRemovedTranscriptAndKeepsRecordDay(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "db-only",
		human("2026-10-31T09:59:00Z", "оставь кэш сборки"))
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	healthyLoader(t, e.home, time.Now())
	fakeDB(t, func(sql string, params map[string]string) string {
		if answer, ok := storedFiles(t, sql, params, map[string]uint64{}); ok {
			return answer
		}
		switch {
		case strings.HasPrefix(sql, "SELECT DISTINCT files.path"):
			return p + "\n"
		case strings.Contains(sql, "SELECT files.path, toString(events.file_id)"):
			if params["paths"] == "" || params["roles"] == "" || params["from"] == "" || params["until"] == "" {
				t.Errorf("missing brief line query params: %v", params)
			}
			return p + "\t3\t7\t1793440740000\tuser\tоставь кэш сборки\t0\t0\t7\t123\t123\t7\n"
		case strings.Contains(sql, " FROM raw "):
			return "3\t7\t" + human("2026-10-31T09:59:00Z", "оставь кэш сборки") + "\n"
		case strings.Contains(sql, "countIf("):
			return "1\n"
		}
		t.Errorf("unexpected query %s", sql)
		return ""
	})
	var stderr bytes.Buffer
	initWordDB(e, &stderr)
	day, _ := time.ParseInLocation(time.DateOnly, "2026-10-31", e.loc)
	hits, days, _, err := dbBriefQuotes(map[string][]string{"2026-10-31": {"оставь кэш сборки"}},
		map[string]markerRecordInterval{markerRecordDayKey(day): {start: day, end: day.AddDate(0, 0, 1)}}, e, time.Date(2026, 10, 31, 12, 0, 0, 0, e.loc))
	if err != nil || len(hits["2026-10-31"]) != 0 || !days[markerRecordDayKey(day)] {
		t.Fatalf("database quote/record day: hits=%#v days=%v err=%v", hits, days, err)
	}
}

func TestUserWordBriefBadCandidateReadsFile(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "bad-brief",
		human("2026-10-31T09:59:00Z", "оставь кэш сборки"), `{"type":"user","timestamp":`)
	b := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»).\n")
	fakeCorpusDB(t, e)
	code, out, stderr := runUW(t, e, "--brief", b, "--until", "2026-10-31 12:00")
	combined := out + stderr
	if code != 0 || !strings.Contains(combined, "оставь кэш сборки") || !strings.Contains(combined, "malformed") ||
		strings.Contains(combined, "reading files instead") {
		t.Fatalf("bad transcript fallback (%d):\n%s\n%s", code, out, stderr)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}

// Транскрипт с битой строкой читается из raw (предупреждение о ней - с ошибкой разбора), остальное - из events.
func TestUserWordDatabaseBadLinesReadFromRaw(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "bad-line",
		human("2026-10-24T09:00:00.000Z", "собери релиз"),
		`{"type":"user","timest`,
		human("2026-10-24T09:01:00.000Z", "и проверь"))
	t.Setenv("TL_BACKEND", "files")
	_, want, _ := runUW(t, e, p, "собери релиз")
	fakeCorpusDB(t, e)
	_, got, gotErr := runUW(t, e, p, "собери релиз")
	if got != want || !strings.Contains(want, "malformed") ||
		strings.Contains(gotErr, "reading files instead") || !strings.Contains(gotErr, "данные актуальны на") {
		t.Fatalf("files:\n%s\ndatabase:\n%s%s", want, got, gotErr)
	}
}

// Сырой строки ответа окна вопроса в базе нет - ответ из базы не повторить: этот транскрипт читается из файла, запуск остаётся на базе.
func TestUserWordDatabaseMissingRawReadsFile(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "missing-raw",
		ask("2026-10-24T09:00:00.000Z", "q1"),
		answer("2026-10-24T09:01:00.000Z", "q1", "Что с веткой?", "Убрать"))
	healthyLoader(t, e.home, time.Now())
	fakeDB(t, func(sql string, params map[string]string) string {
		if answer, ok := storedFiles(t, sql, params, map[string]uint64{p: 3}); ok {
			return answer
		}
		if strings.HasPrefix(sql, fakeCountSQL) {
			return "0\n"
		}
		if strings.Contains(sql, "raw WHERE ") {
			return ""
		}
		return "3\t2\t1792832460000\task\tУбрать ← Что с веткой?\t0\t0\n"
	})
	var stderr bytes.Buffer
	initWordDB(e, &stderr)
	lines, err := readLines(p, nil)
	if err != nil || len(lines) != 1 || lines[0].match != "Убрать" || activeWordDB == nil || strings.Contains(stderr.String(), "reading files instead") {
		t.Fatalf("lines %#v, %v, stderr %q", lines, err, stderr.String())
	}
}

// behindProxy hands a request to the server TL_CLICKHOUSE_URL names now. The request body is read whole first: the front
// server closes it with the first bytes of the answer, and a transport still reading it then drops the connection, so
// a long answer comes back cut.
func behindProxy(t *testing.T) http.Handler {
	t.Helper()
	behind, err := url.Parse(os.Getenv("TL_CLICKHOUSE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(behind)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("request body: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		proxy.ServeHTTP(w, r)
	})
}

// failingRaw — сервер перед прежним фейком: на чтение строк raw отвечает ошибкой.
func failingRaw(t *testing.T) *httptest.Server {
	t.Helper()
	proxy := behindProxy(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Query().Get("log_comment"), "user-word:raw") {
			http.Error(w, "Code: 241. Memory limit exceeded", http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Setenv("TL_CLICKHOUSE_URL", server.URL)
	return server
}

func TestBriefDatabaseFailureAfterHitAndRemovedTranscript(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "brief-gone-after-hit", human("2026-10-31T10:00:00Z", "needle phrase"))
	brief := writeBrief(t, t.TempDir(), "Ссылка `user-word "+p+" 'needle'`.\n")
	corpus := loadFakeCorpus(t, e.home)
	healthyLoader(t, e.home, time.Now())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		sql := string(body)
		params := map[string]string{"log_comment": r.URL.Query().Get("log_comment")}
		for name, values := range r.URL.Query() {
			if after, ok := strings.CutPrefix(name, "param_"); ok {
				params[after] = values[0]
			}
		}
		if strings.HasPrefix(sql, "SELECT toString(events.file_id)") {
			if err := os.Remove(p); err != nil {
				t.Error(err)
			}
			http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
			return
		}
		if answer, ok := corpus.stream(sql, params); ok {
			_, _ = fmt.Fprint(w, answer)
			return
		}
		rows, err := corpus.answer(strings.TrimSuffix(sql, " FORMAT TabSeparated"), params)
		if err != nil {
			t.Errorf("fake database: %v in %s", err, sql)
			return
		}
		for _, row := range rows {
			for i, field := range row {
				if i > 0 {
					_, _ = fmt.Fprint(w, "\t")
				}
				_, _ = fmt.Fprint(w, transcriptdb.TSVEscape(field))
			}
			_, _ = fmt.Fprint(w, "\n")
		}
	}))
	defer server.Close()
	t.Setenv("TL_CLICKHOUSE_URL", server.URL)
	t.Setenv("TL_BACKEND", "db")
	code, _, stderr := runUW(t, e, "--brief", brief, "--until", "2026-10-31 11:00")
	if code == 0 || !strings.Contains(stderr, "database did not answer") || !strings.Contains(stderr, p) {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
}
