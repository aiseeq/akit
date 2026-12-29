package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// priorFakeFile is a transcript as the loader put it in the tables: its raw lines, its events with their lines,
// and ev_lines, the lines whose events the files table confirms.
type priorFakeFile struct {
	id      string
	path    string
	raw     []string
	events  []transcript.Event
	evLines int
}

// priorFakeCH answers the two queries of priorDB the way ClickHouse would over the tables of the transcripts:
// the statements are the ones it knows (reply_events with or without the condition of confirmed lines), their
// parameters it evaluates in Go. Any other statement gets an error, which prior takes for a failed database and
// reads the files instead.
type priorFakeCH struct {
	t       *testing.T
	files   []*priorFakeFile
	queries []string
	ids     []string
}

const priorReplyEventsSQL = "SELECT toString(f.file_id), f.path, toString(toUnixTimestamp64Milli(e.ts)), toString(min(e.line)) " +
	"FROM events AS e INNER JOIN (SELECT file_id, path, ev_lines FROM files FINAL WHERE path IN {paths:Array(String)}) AS f USING (file_id) " +
	"WHERE e.file_id IN (SELECT file_id FROM files FINAL WHERE path IN {paths:Array(String)}) " +
	"AND e.ts IN {stamps:Array(DateTime64(3, 'UTC'))} AND e.line <= f.ev_lines GROUP BY f.file_id, f.path, e.ts FORMAT TabSeparated"

// newPriorFakeCH loads paths; unconfirmed[path] lines at the end of a file have their events and raw rows in
// the tables, but ev_lines does not count them yet.
func newPriorFakeCH(t *testing.T, paths []string, unconfirmed map[string]int) *priorFakeCH {
	t.Helper()
	s := &priorFakeCH{t: t}
	for i, path := range paths {
		f := &priorFakeFile{id: strconv.Itoa((i + 1) << 20), path: path}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f.raw = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if _, err := transcript.Read(path, nil, func(ev transcript.Event) { f.events = append(f.events, ev) }); err != nil {
			t.Fatal(err)
		}
		f.evLines = len(f.raw) - unconfirmed[path]
		s.files = append(s.files, f)
	}
	return s
}

func (s *priorFakeCH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.queries = append(s.queries, q.Get("log_comment"))
	if q.Get("log_comment") == "prior:reply_paths" {
		s.ids = append(s.ids, q.Get("param_ids"))
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || q.Get("readonly") != "1" {
		s.t.Errorf("not a read-only POST: %s %v", r.Method, q)
	}
	var answer bytes.Buffer
	ok := false
	switch q.Get("log_comment") {
	case "prior:reply_paths":
		ok = s.replyPaths(q, string(body), &answer)
	case "prior:reply_events":
		ok = s.replyEvents(q, string(body), &answer)
	case "prior:reply_lines":
		ok = s.replyLines(q, string(body), &answer)
	}
	if !ok {
		http.Error(w, "synthetic: unknown statement", http.StatusBadRequest)
		return
	}
	if r.Header.Get("Accept-Encoding") == "gzip" {
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		_, _ = compressed.Write(answer.Bytes())
		_ = compressed.Close()
	} else {
		_, _ = w.Write(answer.Bytes())
	}
}

func (s *priorFakeCH) replyPaths(q map[string][]string, sql string, answer io.Writer) bool {
	if sql != "SELECT session, path FROM files FINAL WHERE kind = 'claude' AND session IN {ids:Array(String)} FORMAT TabSeparated" {
		return false
	}
	ids := strings.Trim(first(q, "param_ids"), "[]")
	wanted := make(map[string]struct{})
	for id := range strings.SplitSeq(ids, ",") {
		wanted[strings.Trim(id, "'")] = struct{}{}
	}
	for _, f := range s.files {
		name := strings.TrimSuffix(filepath.Base(f.path), ".jsonl")
		if len(name) >= 8 {
			if _, ok := wanted[name[:8]]; ok {
				_, _ = fmt.Fprintf(answer, "%s\t%s\n", name[:8], transcriptdb.TSVEscape(f.path))
			}
		}
	}
	return true
}

// replyEvents is reply_events: for each asked transcript and time, the first line of its confirmed events with
// that time. The rows come in no order of the files.
func (s *priorFakeCH) replyEvents(q map[string][]string, sql string, answer io.Writer) bool {
	confirmed := " AND e.line <= f.ev_lines"
	switch sql {
	case priorReplyEventsSQL:
	case strings.Replace(priorReplyEventsSQL, confirmed, "", 1):
		confirmed = ""
	default:
		return false
	}
	paths, stamps := first(q, "param_paths"), first(q, "param_stamps")
	var rows []string
	for _, f := range s.files {
		if !strings.Contains(paths, transcriptdb.Quote(f.path)) {
			continue
		}
		firstLine := map[int64]int{}
		var order []int64
		for _, ev := range f.events {
			if confirmed != "" && ev.Line > f.evLines || !strings.Contains(stamps, transcriptdb.Quote(transcriptdb.Time(ev.Time))) {
				continue
			}
			at := ev.Time.UnixMilli()
			if n, seen := firstLine[at]; !seen {
				order = append(order, at)
				firstLine[at] = ev.Line
			} else if ev.Line < n {
				firstLine[at] = ev.Line
			}
		}
		for _, at := range order {
			rows = append(rows, fmt.Sprintf("%s\t%s\t%d\t%d\n", f.id, transcriptdb.TSVEscape(f.path), at, firstLine[at]))
		}
	}
	slices.Reverse(rows)
	_, _ = io.WriteString(answer, strings.Join(rows, ""))
	return true
}

var (
	priorWindowRe = regexp.MustCompile(`\(file_id = \{f(\d+):UInt64\} AND line BETWEEN \{a(\d+):UInt32\} AND \{b(\d+):UInt32\}\)`)
	priorNeedleRe = regexp.MustCompile(`toString\(minIf\(line, position\(raw, \{n(\d+):String\}\) > 0\)\)`)
)

// replyLines is reply_lines: over the raw rows of the windows that hold any of the needles, per file the first
// line of each needle, 0 for one it does not hold.
func (s *priorFakeCH) replyLines(q map[string][]string, sql string, answer io.Writer) bool {
	windows := priorWindowRe.FindAllStringSubmatch(sql, -1)
	selects := priorNeedleRe.FindAllStringSubmatch(sql, -1)
	var conds, cols, needles []string
	for i, m := range windows {
		if m[1] != strconv.Itoa(i) || m[2] != m[1] || m[3] != m[1] {
			return false
		}
		conds = append(conds, m[0])
	}
	for i, m := range selects {
		if m[1] != strconv.Itoa(i) {
			return false
		}
		cols = append(cols, m[0])
		needles = append(needles, transcriptdb.TSVUnescape(first(q, "param_n"+m[1])))
	}
	want := "SELECT toString(file_id), " + strings.Join(cols, ", ") + " FROM raw WHERE (" + strings.Join(conds, " OR ") + ") AND multiSearchAny(raw, " +
		transcriptdb.Strings(needles) + ") GROUP BY file_id FORMAT TabSeparated"
	if len(windows) == 0 || len(selects) == 0 || sql != want {
		return false
	}
	for _, f := range s.files {
		lines := make([]int, len(needles))
		held := false
		for n, raw := range f.raw {
			line := n + 1
			inWindow := false
			for i := range windows {
				a, _ := strconv.Atoi(first(q, fmt.Sprintf("param_a%d", i)))
				b, _ := strconv.Atoi(first(q, fmt.Sprintf("param_b%d", i)))
				inWindow = inWindow || first(q, fmt.Sprintf("param_f%d", i)) == f.id && a <= line && line <= b
			}
			if !inWindow || !slices.ContainsFunc(needles, func(n string) bool { return strings.Contains(raw, n) }) {
				continue
			}
			held = true
			for i, needle := range needles {
				if lines[i] == 0 && strings.Contains(raw, needle) {
					lines[i] = line
				}
			}
		}
		if held {
			cells := []string{f.id}
			for _, n := range lines {
				cells = append(cells, strconv.Itoa(n))
			}
			_, _ = fmt.Fprintln(answer, strings.Join(cells, "\t"))
		}
	}
	return true
}

func first(q map[string][]string, name string) string {
	if v := q[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

const (
	caseA = "a1a1a1a1-0000-4000-8000-000000000001"
	caseB = "b2b2b2b2-0000-4000-8000-000000000002"
	caseC = "c3c3c3c3-0000-4000-8000-000000000003"
	caseD = "d4d4d4d4-0000-4000-8000-000000000004"
)

func priorUser(at, text string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":%q}}`, at, text)
}

func priorAgent(at, text string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, at, text)
}

// priorCaseHome is a reply journal of ten replies over four transcripts, each reply in a place the database
// answers differently from a plain lookup of its event: a line without an event with the same time before it
// (A), two events of one time (A), an event of the same time in a transcript without that reply (B), the time
// both at the bottom of the window before its event and further up (C), a reply in lines not yet confirmed
// (D). C and D are the transcripts the files must still be read for.
func priorCaseHome(t *testing.T) (home string, paths []string, unconfirmed map[string]int) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(home, ".claude/projects/-p")
	path := func(id string) string { return filepath.Join(dir, id+".jsonl") }
	lines := func(rows ...string) string { return strings.Join(rows, "\n") + "\n" }
	write(t, path(caseA), lines(
		`{"type":"user","timestamp":"2026-10-05T08:00:00.100Z"}`,
		priorUser("2026-10-05T08:00:00.100Z", "простое решение вместо костыля"),
		priorAgent("2026-10-05T08:00:05.000Z", "сделаю"),
		priorUser("2026-10-05T08:01:00.000Z", "минимальная правка данных, а не механизм"),
		priorUser("2026-10-05T08:02:00.000Z", "решение принято"),
		priorUser("2026-10-05T08:02:00.000Z", "второе событие того же времени"),
		priorUser("2026-10-05T08:03:00.000Z", "механизм вместо правки данных"),
	))
	write(t, path(caseB), lines(
		priorUser("2026-10-05T08:00:00.100Z", "чужая строка того же времени"),
		priorUser("2026-10-06T09:00:00.000Z", "решение без костыля"),
		priorUser("2026-10-06T09:10:00.000Z", "данные и правка: решение"),
	))
	long := make([]string, 300)
	for i := range long {
		long[i] = `{"type":"user","timestamp":"2026-10-01T00:00:00.000Z"}`
	}
	long[4] = priorUser("2026-10-07T07:00:00.000Z", "короткое решение")
	long[9] = `{"type":"user","timestamp":"2026-10-07T08:00:00.000Z"}`
	// line 44: the bottom of the window of 256 lines before the event at line 300
	long[43] = `{"type":"file-history-snapshot","timestamp":"2026-10-07T08:00:00.000Z"}`
	long[299] = priorUser("2026-10-07T08:00:00.000Z", "решение в длинном транскрипте")
	write(t, path(caseC), lines(long...))
	write(t, path(caseD), lines(
		priorUser("2026-10-08T10:00:00.000Z", "решение в загруженной части"),
		priorAgent("2026-10-08T10:00:01.000Z", "принято"),
		priorUser("2026-10-08T10:00:02.000Z", "решение в хвосте"),
	))
	var journal strings.Builder
	for _, r := range []struct{ at, local, session, ctx, text string }{
		{"2026-10-05T08:00:00.1Z", "05.10 10:00", caseA, "как сделать проще?", "простое решение вместо костыля"},
		{"2026-10-05T08:01:00Z", "05.10 10:01", caseA, "", "минимальная правка данных, а не механизм"},
		{"2026-10-05T08:02:00Z", "05.10 10:02", caseA, "", "решение принято"},
		{"2026-10-05T08:03:00Z", "05.10 10:03", caseA, "что выбрать?", "механизм вместо правки данных"},
		{"2026-10-06T09:00:00Z", "06.10 11:00", caseB, "", "решение без костыля"},
		{"2026-10-06T09:10:00Z", "06.10 11:10", caseB, "", "данные и правка: решение"},
		{"2026-10-07T07:00:00Z", "07.10 09:00", caseC, "", "короткое решение"},
		{"2026-10-07T08:00:00Z", "07.10 10:00", caseC, "", "решение в длинном транскрипте"},
		{"2026-10-08T10:00:00Z", "08.10 12:00", caseD, "", "решение в загруженной части"},
		{"2026-10-08T10:00:02Z", "08.10 12:00", caseD, "", "решение в хвосте"},
	} {
		fmt.Fprintf(&journal, "### %s (%s CEST) · ~/x · claude %s\n", r.at, r.local, r.session)
		if r.ctx != "" {
			fmt.Fprintf(&journal, "в ответ на: %s\n", r.ctx)
		}
		fmt.Fprintf(&journal, "  %s\n", r.text)
	}
	write(t, filepath.Join(home, ".claude/user-replies.md"), journal.String())
	return home, []string{path(caseA), path(caseB), path(caseC), path(caseD)}, map[string]int{path(caseD): 1}
}

// priorCaseQueries are searches of three to six words, each with replies the database answers: more hits than
// are shown, a few, some with the transcripts left to the files, only transcripts the database answers whole.
var priorCaseQueries = [][]string{
	{"простое", "решение", "костыль", "минимальная", "правка", "данных"},
	{"механизм", "правка", "данных"},
	{"длинном", "транскрипте", "принято"},
	{"загруженной", "части", "принято"},
	{"хвосте", "сделать", "проще"},
	{"короткое", "без", "костыля"},
	{"принято", "без", "костыля"},
}

// Prior on the database prints what it prints on the files, for every query: the lines of the replies the
// database finds are the lines the files have, and the files are read only for the transcripts the database
// leaves to them.
func TestPriorDatabasePrintsAsFiles(t *testing.T) {
	home, paths, unconfirmed := priorCaseHome(t)
	ch := newPriorFakeCH(t, paths, unconfirmed)
	server := httptest.NewServer(ch)
	defer server.Close()
	var mu sync.Mutex
	var scanned []string
	transcriptScanAfterLineHook = func(path string, _ int64) {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(scanned, path) {
			scanned = append(scanned, path)
		}
	}
	defer func() { transcriptScanAfterLineHook = nil }()
	defer func() { activePriorDB = nil }()
	var printed []string
	for _, words := range priorCaseQueries {
		activePriorDB = nil
		want := runPrior(t, home, words...)
		printed = append(printed, replyLines(want)...)
		if !strings.Contains(want, " · tl a1a1a1a1:") && !strings.Contains(want, " · tl b2b2b2b2:") {
			t.Errorf("%q: no reply the database answers in\n%s", words, want)
		}
		var stderr bytes.Buffer
		activePriorDB = &priorDB{client: dbClient(t, server.URL), state: transcriptdb.State{DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}}, stderr: &stderr}
		mu.Lock()
		scanned = nil
		mu.Unlock()
		got := runPrior(t, home, words...)
		if got != want {
			t.Errorf("%q: database\n%s\nfiles\n%s", words, got, want)
		}
		if strings.Contains(stderr.String(), "instead") || activePriorDB == nil {
			t.Errorf("%q: the database path fell back: %s", words, stderr.String())
		}
		// the files are read for the time further up than the window and for the unconfirmed tail, and only for them
		var read []string
		for ref, path := range map[string]string{"c3c3c3c3:10": paths[2], "d4d4d4d4:3": paths[3]} {
			if strings.Contains(want, " · tl "+ref+" · ") {
				read = append(read, path)
			}
		}
		mu.Lock()
		slices.Sort(read)
		slices.Sort(scanned)
		if !slices.Equal(scanned, read) {
			t.Errorf("%q: read with the database %q, want %q", words, scanned, read)
		}
		mu.Unlock()
	}
	// the files find the reply before its event, the first of two events, the time further up than the window and
	// the unconfirmed tail
	for _, ref := range []string{"a1a1a1a1:1", "a1a1a1a1:5", "b2b2b2b2:2", "c3c3c3c3:5", "c3c3c3c3:10", "d4d4d4d4:1", "d4d4d4d4:3"} {
		if !slices.ContainsFunc(printed, func(l string) bool { return strings.Contains(l, " · tl "+ref+" · ") }) {
			t.Errorf("no reply at %s in\n%s", ref, strings.Join(printed, "\n"))
		}
	}
}
