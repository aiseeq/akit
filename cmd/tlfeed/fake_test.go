package main

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCH answers the statements the loader sends, as ClickHouse would for these tables: inserts are kept by table,
// a repeated insert_deduplication_token is dropped, DELETE removes the rows of a file. It records every insert.
type fakeCH struct {
	poisoned      []int  // files of every insert refused for poison
	poison        string // a path whose insert into blobs is always refused
	silent        string // a path whose insert into blobs gets no answer
	badLine       string // a text of a line that no portion of event_lines gets past
	blobInserts   []int  // body bytes of every insert into blobs
	mu            sync.Mutex
	rows          map[string][][]string // table → rows as inserted
	tokens        map[string]map[string]bool
	inserts       []sent
	deletes       []string
	overdueDelete string // the last delete of findFill
	// fail: the next inserts into these tables are refused before they are applied (the server is down);
	// lose: the next inserts are applied but the answer is an error (the answer was lost)
	fail, lose map[string]int
	refuse     map[string]int // as fail, and the answer is that the insert itself is wrong
	// pass: inserts into these tables let through before fail applies; tried: inserts refused by fail
	pass, tried    map[string]int
	down           bool
	failAfterFiles bool
	crashAfter     int // after this many successful requests, refuse the next one
	requests       int
	failNext       bool
	failedNext     chan struct{}
	refuseRaw      bool     // selects of raw lines fail
	exceptionRaw   bool     // raw SELECT ends with an in-band ClickHouse exception
	kills          int      // KILL QUERY statements
	killed         []string // of one query each
	cancelled      int      // inserts that a kill found waiting
	logSeq         uint64   // what SELECT max(seq) FROM usage_log answers
	maxURI         int      // a request URI longer than this is refused as the server does (http_max_uri_size); 0 — no limit
	unindexed      int      // parts of files without the index of versions
	maxQuery       int      // a query longer than this is refused as the server does (max_query_size)
	// unknown closes at the first statement the fake does not know: the test fails then, and harness.started stops its
	// loader, which would send it again and again
	unknown      chan struct{}
	unknownOnce  sync.Once
	pieces       fakePieces
	allowUnknown bool              // a statement it does not know is only refused
	statements   []string          // every statement as it came
	onQuery      func(string) bool // called with every query; not any more after it gave true
	t            testing.TB
	// hold: inserts into these tables are kept unapplied and refused, to be sent again later (late)
	hold map[string]int
	late []*http.Request
	// pause: the next insert into the table waits until released
	pause map[string]*heldInsert
}

type heldInsert struct {
	arrived, release chan struct{}
	early            bool // the condition of the insert is read when it comes, its rows are written when released
}

// pauseNext makes the next insert into table wait; arrived closes when it comes, release lets it go on.
func (f *fakeCH) pauseNext(table string) *heldInsert {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := &heldInsert{arrived: make(chan struct{}), release: make(chan struct{})}
	if f.pause == nil {
		f.pause = map[string]*heldInsert{}
	}
	f.pause[table] = p
	return p
}

// sent — one insert as the server got it.
type sent struct {
	table, token string
	query        string
	rows         [][]string
	settings     map[string]string
}

func newFake(t *testing.T) (*fakeCH, *server) {
	f := &fakeCH{rows: map[string][][]string{}, tokens: map[string]map[string]bool{}, fail: map[string]int{}, lose: map[string]int{}, refuse: map[string]int{},
		pass: map[string]int{}, tried: map[string]int{}, hold: map[string]int{}, maxQuery: 262144, unknown: make(chan struct{}), failedNext: make(chan struct{}), t: t}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	srv, err := newServer(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	return f, srv
}

var (
	insertRe      = regexp.MustCompile(`^INSERT INTO \w+\.(\w+) \(`)
	inputRe       = regexp.MustCompile(`^INSERT INTO \w+\.\w+ \(([^)]*)\) SELECT \* FROM input\(\)`)
	deleteRe      = regexp.MustCompile(`^DELETE FROM \w+\.(\w+) WHERE file_id = (\d+)(?: AND line > (\d+))?(?: AND .*)?$`)
	fenceRe       = regexp.MustCompile(`\(file_id, gen\) IN \(((?:\(\d+,\d+\),?)+)\)`)
	pairRe        = regexp.MustCompile(`\((\d+),(\d+)\)`)
	filesSelRe    = regexp.MustCompile(`^SELECT file_id, path, .* FROM \w+\.files FINAL`)
	coverageSelRe = regexp.MustCompile(`^SELECT file_id, gen, lines, parser_ver FROM \w+\.wait_complete_files FINAL`)
	blobsSelRe    = regexp.MustCompile(`^SELECT path, argMax\(size, ver\), argMax\(toUnixTimestamp64Milli\(mtime\), ver\), max\(ver\) FROM \w+\.blobs GROUP BY path`)
	killOneRe     = regexp.MustCompile(`^KILL QUERY WHERE query_id = '([^']+)' SYNC$`)
	logSeqRe      = regexp.MustCompile(`^SELECT max\(seq\) FROM \w+\.usage_log(?: FORMAT TabSeparated)?$`)
)

func (f *fakeCH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	limit, maxQuery := f.maxURI, f.maxQuery
	f.mu.Unlock()
	if limit > 0 && len(r.URL.RequestURI()) > limit {
		http.Error(w, "Code: 1000. HTTP request URI invalid or too long", http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(r.Body)
	q := r.URL.Query().Get("query")
	if q == "" {
		q = string(body)
		body = nil
	}
	// the client of transcriptdb asks so: it knows an error inside a begun answer
	if strings.HasPrefix(q, "SELECT") && r.URL.Query().Get("readonly") != "1" {
		f.t.Errorf("a SELECT past the reader: %s", q)
	}
	f.mu.Lock()
	f.statements = append(f.statements, q)
	onQuery := f.onQuery
	f.mu.Unlock()
	if onQuery != nil && onQuery(q) {
		f.mu.Lock()
		f.onQuery = nil
		f.mu.Unlock()
	}
	q = strings.TrimSuffix(q, " FORMAT TabSeparated")
	if len(q) > maxQuery {
		http.Error(w, fmt.Sprintf("Code: 62. Syntax error: Max query size exceeded (%d bytes)", len(q)), http.StatusBadRequest)
		return
	}
	var pre [][]string // rows a paused insert let through when it came, the condition already read
	early := false
	if m := insertRe.FindStringSubmatch(q); m != nil {
		f.mu.Lock()
		p := f.pause[m[1]]
		delete(f.pause, m[1])
		if p != nil && p.early {
			pre, early = f.fenced(q, m[1], tsvRows(body)), true
		}
		f.mu.Unlock()
		if p != nil { // the request waits, the client alive, until the test lets it go on
			close(p.arrived)
			<-p.release
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.Contains(f.killed, r.URL.Query().Get("query_id")) {
		f.cancelled++
		http.Error(w, "Code: 394. query was cancelled", http.StatusInternalServerError)
		return
	}
	if f.down {
		http.Error(w, "Code: 210. connection refused", http.StatusServiceUnavailable)
		return
	}
	if f.failNext {
		f.failNext = false
		if f.failedNext != nil {
			close(f.failedNext)
		}
		http.Error(w, "Code: 999. refused next request", http.StatusServiceUnavailable)
		return
	}
	f.requests++
	switch {
	case insertRe.MatchString(q):
		table := insertRe.FindStringSubmatch(q)[1]
		if f.hold[table] > 0 {
			f.hold[table]--
			f.tried[table]++
			late := r.Clone(r.Context())
			late.Body = io.NopCloser(bytes.NewReader(body))
			f.late = append(f.late, late)
			http.Error(w, "Code: 999. held", http.StatusInternalServerError)
			return
		}
		if f.pass[table] > 0 {
			f.pass[table]--
		} else if f.refuse[table] > 0 {
			f.refuse[table]--
			f.tried[table]++
			http.Error(w, "Code: 27. Cannot parse input", http.StatusBadRequest)
			return
		} else if f.fail[table] > 0 {
			f.fail[table]--
			f.tried[table]++
			http.Error(w, "Code: 999. refused", http.StatusInternalServerError)
			return
		}
		tok := r.URL.Query().Get("insert_deduplication_token")
		settings := map[string]string{}
		for k := range r.URL.Query() {
			settings[k] = r.URL.Query().Get(k)
		}
		rows := tsvRows(body)
		if table == "blobs" {
			var err error
			if rows, err = blobRowsOf(body); err != nil {
				http.Error(w, "fake: "+err.Error(), http.StatusBadRequest)
				return
			}
			f.blobInserts = append(f.blobInserts, len(body))
			if f.silent != "" && slices.ContainsFunc(rows, func(row []string) bool { return row[0] == f.silent }) {
				panic(http.ErrAbortHandler)
			}
			if f.poison != "" && slices.ContainsFunc(rows, func(row []string) bool { return row[0] == f.poison }) {
				f.poisoned = append(f.poisoned, len(rows))
				http.Error(w, "Code: 999. poison", http.StatusInternalServerError)
				return
			}
		}
		if m := inputRe.FindStringSubmatch(q); m != nil {
			columns := strings.Count(m[1], ",") + 1
			for i, row := range rows {
				if len(row) != columns {
					http.Error(w, fmt.Sprintf("Code: 27. Cannot parse input: row %d of %s has %d fields, the insert names %d columns", i+1, table, len(row), columns), http.StatusBadRequest)
					return
				}
			}
		}
		if table == "wait_calls" && adoptCopyRe.MatchString(q) {
			var err error
			if rows, err = f.adoptRows(q); err != nil {
				http.Error(w, "fake: "+err.Error(), http.StatusBadRequest)
				return
			}
		}
		if m := fillRe.FindStringSubmatch(q); m != nil {
			if take := inRanges(q); f.badLine != "" && slices.ContainsFunc(f.rows["raw"], func(row []string) bool {
				return take(row[0], row[1]) && strings.Contains(row[3], f.badLine)
			}) {
				f.tried["event_lines"]++
				http.Error(w, "Code: 241. memory limit exceeded", http.StatusInternalServerError)
				return
			}
			rows = f.fillRows(q, m[1])
		}
		if table == "usage" && strings.Contains(q, "SELECT ") {
			var err error
			rows, err = f.usageFromEvents(q)
			if err != nil {
				http.Error(w, "fake: "+err.Error(), http.StatusBadRequest)
				return
			}
		}
		rows = f.fenced(q, table, rows)
		if early {
			rows = pre
		}
		w.Header().Set("X-ClickHouse-Summary", fmt.Sprintf(`{"read_rows":"0","written_rows":"%d"}`, len(rows)))
		f.inserts = append(f.inserts, sent{table: table, token: tok, query: q, rows: rows, settings: settings})
		if f.tokens[table] == nil {
			f.tokens[table] = map[string]bool{}
		}
		if tok == "" || !f.tokens[table][tok] {
			f.tokens[table][tok] = true
			f.rows[table] = append(f.rows[table], rows...)
		}
		if table == "files" && f.failAfterFiles {
			f.failAfterFiles = false
			f.failNext = true
		}
		if f.lose[table] > 0 {
			f.lose[table]--
			http.Error(w, "Code: 999. answer lost", http.StatusInternalServerError)
		}
	case f.pieces.answer(w, q):
	case q == "ALTER TABLE tq.files MATERIALIZE INDEX ver_mm":
		f.unindexed = 0
	case strings.HasPrefix(q, "CREATE "), strings.HasPrefix(q, "ALTER TABLE "), strings.HasPrefix(q, "DROP TABLE "):
	case strings.HasPrefix(q, "KILL QUERY "):
		f.kills++
		if m := killOneRe.FindStringSubmatch(q); m != nil {
			f.killed = append(f.killed, m[1])
		}
	case logSeqRe.MatchString(q):
		fmt.Fprintln(w, f.logSeq)
	case q == "SELECT serverUUID()":
		fmt.Fprintln(w, "00000000-0000-4000-8000-0000000000fa")
	case waitSelRe.MatchString(q):
		rows, err := f.selectWaits(q)
		if err != nil {
			http.Error(w, "fake: "+err.Error(), http.StatusBadRequest)
			return
		}
		for _, row := range rows {
			fmt.Fprintln(w, escapeRow(row))
		}
	case rawSelRe.MatchString(q):
		if f.exceptionRaw {
			writeException(w)
			return
		}
		if f.refuseRaw {
			http.Error(w, "Code: 999. refused", http.StatusInternalServerError)
			return
		}
		m := rawSelRe.FindStringSubmatch(q)
		last, _ := strconv.Atoi(m[2])
		for _, row := range f.fileRaw(m[1]) {
			if n, _ := strconv.Atoi(row[1]); n <= last {
				fmt.Fprintln(w, escapeRow([]string{row[1], row[3]}))
			}
		}
	case strings.HasPrefix(q, "SELECT file_id, path, ingested, kind, ev_lines, gen FROM "):
		for _, row := range f.latestFiles() {
			var got []string
			for _, name := range []string{"file_id", "path", "ingested", "kind", "ev_lines", "gen"} {
				got = append(got, row[fileCol[name]])
			}
			fmt.Fprintln(w, escapeRow(got))
		}
	case rawHeadRe.MatchString(q):
		m := rawHeadRe.FindStringSubmatch(q)
		last, _ := strconv.Atoi(m[2])
		for id := range strings.SplitSeq(m[1], ",") {
			for _, row := range f.fileRaw(id) {
				if n, _ := strconv.Atoi(row[1]); n <= last {
					fmt.Fprintln(w, escapeRow([]string{row[0], row[1], row[3]}))
				}
			}
		}
	case rawAllRe.MatchString(q):
		var rows []string
		for _, row := range f.fileRaw(rawAllRe.FindStringSubmatch(q)[1]) {
			rows = append(rows, escapeRow([]string{row[1], row[3]}))
		}
		if f.exceptionRaw {
			writeException(w, rows[:len(rows)-1]...) // whole rows before the error, one is missing
			return
		}
		for _, row := range rows {
			fmt.Fprintln(w, row)
		}
	case genSelRe.MatchString(q):
		m := genSelRe.FindStringSubmatch(q)
		n := 0
		for _, row := range f.latestFiles() {
			if row[fileCol["file_id"]] == m[1] && row[fileCol["gen"]] == m[2] {
				n++
			}
		}
		fmt.Fprintln(w, n)
	case waitGensRe.MatchString(q):
		n := map[[2]string]int{}
		var keys [][2]string
		for _, row := range f.rows["wait_calls"] {
			k := [2]string{row[1], row[len(row)-1]}
			if n[k] == 0 {
				keys = append(keys, k)
			}
			n[k]++
		}
		for _, k := range keys {
			fmt.Fprintf(w, "%s\t%s\t%d\n", k[0], k[1], n[k])
		}
	case strings.HasPrefix(q, "SELECT path, file_id, ingested, lines, dirty, ev_lines, kind FROM "):
		for _, row := range f.latestFiles() {
			if _, in, ok := strings.Cut(q, " WHERE path IN ("); ok && !strings.Contains(in, "'"+row[fileCol["path"]]+"'") {
				continue
			}
			fmt.Fprintln(w, escapeRow([]string{row[fileCol["path"]], row[fileCol["file_id"]], row[fileCol["ingested"]],
				row[fileCol["lines"]], row[fileCol["dirty"]], row[fileCol["ev_lines"]], row[fileCol["kind"]]}))
		}
	case strings.HasPrefix(q, "SELECT file_id, count(), max(line), uniqExact(line) FROM "):
		type rawCount struct{ n, max, unique int }
		counts := map[string]*rawCount{}
		for _, row := range f.rows["raw"] {
			c := counts[row[0]]
			if c == nil {
				c = &rawCount{}
				counts[row[0]] = c
			}
			line, _ := strconv.Atoi(row[1])
			c.n++
			c.max = max(c.max, line)
			c.unique++
		}
		for id, c := range counts {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\n", id, c.n, c.max, c.unique)
		}
	case linedRe.MatchString(q):
		for _, row := range f.latestFiles() {
			got, want := f.lined(row)
			if want == nil || slices.Equal(got, want) {
				continue
			}
			fmt.Fprintf(w, "%s\t%d\t%d\n", row[fileCol["file_id"]], len(got), len(want))
		}
	case strings.HasPrefix(q, "SELECT file_id, count() FROM ") && strings.Contains(q, ".events WHERE "):
		counts := map[string]int{}
		for _, row := range f.rows["events"] {
			counts[row[1]]++
		}
		for id, n := range counts {
			fmt.Fprintf(w, "%s\t%d\n", id, n)
		}
	case leastLineRe.MatchString(q):
		least := map[string]int{}
		for _, row := range f.rows["event_lines"] {
			if n, ok := least[row[1]]; !ok || atoi(row[2]) < n {
				least[row[1]] = atoi(row[2])
			}
		}
		for id, n := range least {
			fmt.Fprintf(w, "%s\t%d\n", id, n)
		}
	case staleLinesRe.MatchString(q):
		m := staleLinesRe.FindStringSubmatch(q)
		stale, held := inRanges(m[1]), map[string]bool{}
		for _, row := range f.latestFiles() {
			held[row[0]] = row[fileCol["ver"]] == m[2]
		}
		f.overdueDelete = q
		f.rows["event_lines"] = slices.DeleteFunc(f.rows["event_lines"], func(row []string) bool { return stale(row[1], row[2]) && held[row[1]] })
	case adoptDeleteRe.MatchString(q):
		// the guard holds file by file, as file_id IN (SELECT ...) does on the server; without it every file goes
		allowed, other := map[string]bool{}, f.otherGen(q)
		if m := fenceRe.FindStringSubmatch(q); m != nil {
			allowed = f.allowed(m[1])
		}
		guarded := fenceRe.MatchString(q)
		var kept [][]string
		for _, row := range f.rows["wait_calls"] {
			if !other(row) || guarded && !allowed[row[1]] {
				kept = append(kept, row)
			}
		}
		f.deletes = append(f.deletes, "wait_calls:other")
		f.rows["wait_calls"] = kept
	case deleteRe.MatchString(q):
		m := deleteRe.FindStringSubmatch(q)
		if !f.genHolds(q) {
			return
		}
		f.deletes = append(f.deletes, m[1]+":"+m[2])
		from, _ := strconv.Atoi(m[3]) // no line condition: from 0, all rows
		idCol, lineCol := 0, 1        // raw
		if m[1] == "events" {
			idCol, lineCol = 1, 5
		} else if m[1] == "wait_calls" || m[1] == "event_lines" {
			idCol, lineCol = 1, 2
		}
		var kept [][]string
		for _, row := range f.rows[m[1]] {
			if m[1] == "usage" {
				if row[0] != m[2] {
					kept = append(kept, row)
				} else if strings.Contains(q, "toDateTime(ts) + INTERVAL") {
					at, err := time.Parse("2006-01-02 15:04:05.000", row[1])
					if err != nil {
						http.Error(w, "fake: "+err.Error(), http.StatusBadRequest)
						return
					}
					within, err := retainedByRetentionSQL(q, at, "", "")
					if err != nil {
						http.Error(w, "fake: "+err.Error(), http.StatusBadRequest)
						return
					}
					if !within {
						kept = append(kept, row)
					}
				}
				continue
			}
			if n, _ := strconv.Atoi(row[lineCol]); row[idCol] != m[2] || n <= from {
				kept = append(kept, row)
			}
		}
		f.rows[m[1]] = kept
	case strings.HasPrefix(q, "SELECT count() FROM system.parts WHERE database = 'tq' AND table = 'files' "):
		fmt.Fprintln(w, f.unindexed)
	case q == "OPTIMIZE TABLE tq.files FINAL": // the versions stay: a reader takes the newest
	case filesSelRe.MatchString(q):
		rows := f.latestFiles()
		if strings.Contains(q, " ORDER BY ver ") {
			slices.SortStableFunc(rows, func(a, b []string) int { return cmp.Compare(ver(a), ver(b)) })
		}
		for _, row := range rows {
			fmt.Fprintln(w, escapeRow(row))
		}
	case blobsSelRe.MatchString(q):
		for path, row := range f.latestBlobs() {
			fmt.Fprintln(w, escapeRow([]string{path, row[2], row[3], row[5]}))
		}
	case coverageSelRe.MatchString(q):
		best := map[string][]string{}
		for _, row := range f.rows["wait_complete_files"] {
			if old, ok := best[row[0]]; !ok || atouint(row[4]) >= atouint(old[4]) {
				best[row[0]] = row
			}
		}
		for _, row := range best {
			fmt.Fprintln(w, escapeRow(row[:4]))
		}
	default:
		if f.allowUnknown {
			http.Error(w, "fake: unknown statement "+q, http.StatusBadRequest)
			return
		}
		f.unknownOnce.Do(func() {
			f.t.Errorf("fake: unknown statement %s", shorten(q, 2000))
			close(f.unknown)
		})
		http.Error(w, "fake: unknown statement "+q, http.StatusBadRequest)
	}
	if f.crashAfter > 0 && f.requests == f.crashAfter {
		f.failNext = true
	}
}

// writeException answers as the server does when a query fails after its first rows: the status is 200 already, the
// error comes in a block with the tag of the header.
func writeException(w http.ResponseWriter, rows ...string) {
	w.Header().Set("X-ClickHouse-Exception-Tag", "TEST")
	w.WriteHeader(http.StatusOK)
	for _, row := range rows {
		_, _ = io.WriteString(w, row+"\n")
	}
	_, _ = io.WriteString(w, "__exception__\r\nTEST\r\nCode: 241. injected\n20 TEST\r\n__exception__\r\n")
}

var heldRe = regexp.MustCompile(`file_id NOT IN \(SELECT file_id FROM \w+\.files FINAL WHERE file_id IN \([\d,]+\) AND \(file_id, gen\) NOT IN \(((?:\(\d+,\d+\),?)+)\)\)`)

// held — the files of rows (files rows) that have no row yet or whose latest row has a gen of pairs.
func (f *fakeCH) held(rows [][]string, pairs string) map[string]bool {
	gen := map[string]string{}
	for _, row := range f.latestFiles() {
		gen[row[fileCol["file_id"]]] = row[fileCol["gen"]]
	}
	want := map[[2]string]bool{}
	for _, p := range pairRe.FindAllStringSubmatch(pairs, -1) {
		want[[2]string{p[1], p[2]}] = true
	}
	out := map[string]bool{}
	for _, r := range rows {
		id := r[fileCol["file_id"]]
		if g, ok := gen[id]; !ok || want[[2]string{id, g}] {
			out[id] = true
		}
	}
	return out
}

var (
	waitGensRe    = regexp.MustCompile(`^SELECT file_id, gen, count\(\) FROM \w+\.wait_calls GROUP BY file_id, gen$`)
	adoptOtherRe  = regexp.MustCompile(`file_id IN \(([\d,]+)\) AND gen != transform\(file_id, \[[\d,]+\], \[([\d,]+)\], toUInt64\(0\)\)`)
	adoptGenRe    = regexp.MustCompile(`, transform\(file_id, \[([\d,]+)\], \[([\d,]+)\], toUInt64\(0\)\) FROM \w+\.wait_calls WHERE`)
	adoptDeleteRe = regexp.MustCompile(`^DELETE FROM \w+\.wait_calls WHERE ` + adoptOtherRe.String())
	adoptCopyRe   = regexp.MustCompile(`^INSERT INTO \w+\.wait_calls \(.*\) SELECT .* FROM \w+\.wait_calls WHERE ` + adoptOtherRe.String() +
		` AND ver = (\d+) AND line <= transform\(file_id, \[[\d,]+\], \[([\d,]+)\], toUInt64\(0\)\) AND `)
)

// otherGen — whether a wait_calls row is of a file of the condition of adoptOther and of another generation than its.
func (f *fakeCH) otherGen(q string) func(row []string) bool {
	m := adoptOtherRe.FindStringSubmatch(q)
	ids, gens := strings.Split(m[1], ","), strings.Split(m[2], ",")
	return func(row []string) bool {
		i := slices.Index(ids, row[1])
		return i >= 0 && row[len(row)-1] != gens[i]
	}
}

// adoptRows — the rows the copy of adoptCopy inserts: those of other generations of the files whose generation holds, of
// the version, up to their lines and within retention, with the generation of their file.
func (f *fakeCH) adoptRows(q string) ([][]string, error) {
	m := adoptCopyRe.FindStringSubmatch(q)
	ids, lines := strings.Split(m[1], ","), strings.Split(m[4], ",")
	// a condition the copy does not have does not hold back, as on the server
	allowed, other := map[string]bool{}, f.otherGen(q)
	if fence := fenceRe.FindStringSubmatch(q); fence != nil {
		allowed = f.allowed(fence[1])
	} else {
		for _, id := range ids {
			allowed[id] = true
		}
	}
	// the last column selected: the generation of the row, or one by file id
	gen := func(row []string) string { return row[len(row)-1] }
	if g := adoptGenRe.FindStringSubmatch(q); g != nil {
		to := map[string]string{}
		for i, id := range strings.Split(g[1], ",") {
			to[id] = strings.Split(g[2], ",")[i]
		}
		gen = func(row []string) string { return to[row[1]] }
	} else if !strings.Contains(q, ", gen FROM ") {
		return nil, fmt.Errorf("no generation selected")
	}
	var out [][]string
	for _, row := range f.rows["wait_calls"] {
		i := slices.Index(ids, row[1])
		if i < 0 || !other(row) || !allowed[row[1]] || row[0] != m[3] {
			continue
		}
		if n, _ := strconv.Atoi(row[2]); strconv.Itoa(n) != row[2] || n > atoi(lines[i]) {
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05.000", row[5])
		if err != nil {
			return nil, fmt.Errorf("wait_calls time: %w", err)
		}
		within := !retentionComparisonRE.MatchString(q)
		if !within {
			if within, err = retainedByRetentionSQL(q, at, "", ""); err != nil {
				return nil, err
			}
		}
		if within {
			out = append(out, append(slices.Clone(row[:len(row)-1]), gen(row)))
		}
	}
	return out, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

var genSelRe = regexp.MustCompile(`^SELECT count\(\) FROM \w+\.files FINAL WHERE file_id = (\d+) AND gen = (\d+)$`)

func escapeRow(row []string) string {
	var b bytes.Buffer
	for i, s := range row {
		if i > 0 {
			b.WriteByte('\t')
		}
		escapeString(&b, s)
	}
	return b.String()
}

var (
	waitSelRe = regexp.MustCompile(`^SELECT ver, line, seq, rec, .* FROM \w+\.wait_calls WHERE file_id = (\d+) AND line <= (\d+) AND `)
	rawAllRe  = regexp.MustCompile(`^SELECT line, raw FROM \w+\.raw WHERE file_id = (\d+) ORDER BY line$`)
	rawSelRe  = regexp.MustCompile(`^SELECT line, raw FROM \w+\.raw WHERE file_id = (\d+) AND line <= (\d+) ORDER BY line$`)
	rawHeadRe = regexp.MustCompile(`^SELECT file_id, line, raw FROM \w+\.raw WHERE file_id IN \(([\d,]+)\) AND line <= (\d+) ORDER BY file_id, line$`)
)

// selectWaits — the wait_calls rows a select of verifyWaits asks for, the times in milliseconds.
func (f *fakeCH) selectWaits(q string) ([][]string, error) {
	m := waitSelRe.FindStringSubmatch(q)
	last, _ := strconv.Atoi(m[2])
	var out [][]string
	for _, row := range f.rows["wait_calls"] {
		if n, _ := strconv.Atoi(row[2]); row[1] != m[1] || n > last {
			continue
		}
		got := append([]string{row[0]}, row[2:]...)
		for _, i := range []int{4, 5} {
			at, err := time.Parse("2006-01-02 15:04:05.000", got[i])
			if err != nil {
				return nil, fmt.Errorf("wait_calls time: %w", err)
			}
			if i == 4 {
				within, err := retainedByRetentionSQL(q, at, "", "")
				if err != nil {
					return nil, err
				}
				if !within {
					got = nil
					break
				}
			}
			got[i] = strconv.FormatInt(at.UnixMilli(), 10)
		}
		if got != nil {
			out = append(out, got)
		}
	}
	return out, nil
}

// latestFiles — the files rows FINAL would give: the largest ver per file.
func (f *fakeCH) latestFiles() [][]string {
	best := map[string][]string{}
	for _, row := range f.rows["files"] {
		if old, ok := best[row[0]]; !ok || ver(row) >= ver(old) {
			best[row[0]] = row
		}
	}
	var out [][]string
	for _, row := range best {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// bumpGen moves a file to the next generation, as a later run that loads it again does.
func (f *fakeCH) bumpGen(id uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.latestFiles() {
		if row[fileCol["file_id"]] == strconv.FormatUint(id, 10) {
			row = slices.Clone(row)
			row[fileCol["gen"]] = strconv.FormatUint(atouint(row[fileCol["gen"]])+1, 10)
			row[fileCol["ver"]] = strconv.FormatUint(ver(row)+1, 10)
			f.rows["files"] = append(f.rows["files"], row)
			return
		}
	}
	panic(fmt.Sprintf("bumpGen: no file %d", id))
}

// adoptStatements — the statements of adopt.go that came: copies and deletes.
func (f *fakeCH) adoptStatements() (copies, deletes []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, q := range f.statements {
		switch {
		case adoptCopyRe.MatchString(q):
			copies = append(copies, q)
		case adoptDeleteRe.MatchString(q):
			deletes = append(deletes, q)
		}
	}
	return copies, deletes
}

func atouint(s string) uint64 {
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

func ver(row []string) uint64 {
	n, _ := strconv.ParseUint(row[fileCol["ver"]], 10, 64)
	return n
}

// fileRaw — raw rows of a file by line.
func (f *fakeCH) fileRaw(id string) [][]string {
	var out [][]string
	for _, row := range f.rows["raw"] {
		if row[0] == id {
			out = append(out, row)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := strconv.Atoi(out[i][1])
		b, _ := strconv.Atoi(out[j][1])
		return a < b
	})
	return out
}

// rebuilt — the file as raw rebuilds it, and whether a line is there twice.
func (f *fakeCH) rebuilt(id uint64) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	seen := map[string]bool{}
	dup := false
	for _, row := range f.fileRaw(strconv.FormatUint(id, 10)) {
		dup = dup || seen[row[1]]
		seen[row[1]] = true
		b.WriteString(row[3] + "\n")
	}
	return b.String(), dup
}

// events — events rows of a file as "line seq role who: text", in line order.
func (f *fakeCH) events(id uint64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, row := range f.rows["events"] {
		if row[1] == strconv.FormatUint(id, 10) {
			out = append(out, row[5]+" "+row[6]+" "+row[7]+" "+row[8]+": "+row[9])
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := strconv.Atoi(strings.Fields(out[i])[0])
		b, _ := strconv.Atoi(strings.Fields(out[j])[0])
		return a < b
	})
	return out
}

func (f *fakeCH) sentTo(table string) []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, s := range f.inserts {
		if table == "" || s.table == table {
			out = append(out, s)
		}
	}
	return out
}

// genHolds — the generation condition of a statement holds: every file it names has that gen in its latest row.
func (f *fakeCH) genHolds(q string) bool {
	m := fenceRe.FindStringSubmatch(q)
	if m == nil {
		return true
	}
	allowed := f.allowed(m[1])
	for _, p := range pairRe.FindAllStringSubmatch(m[1], -1) {
		if !allowed[p[1]] {
			return false
		}
	}
	return true
}

// allowed — the files of pairs (id,gen) whose latest row has that gen.
func (f *fakeCH) allowed(pairs string) map[string]bool {
	gen := map[string]string{}
	for _, row := range f.latestFiles() {
		gen[row[fileCol["file_id"]]] = row[fileCol["gen"]]
	}
	ok := map[string]bool{}
	for _, p := range pairRe.FindAllStringSubmatch(pairs, -1) {
		if gen[p[1]] == p[2] {
			ok[p[1]] = true
		}
	}
	return ok
}

// fenced keeps the rows of an INSERT ... SELECT FROM input() WHERE <generation condition> that pass it.
func (f *fakeCH) fenced(q, table string, rows [][]string) [][]string {
	if !strings.Contains(q, "FROM input()") {
		return rows
	}
	var allowed map[string]bool
	if m := heldRe.FindStringSubmatch(q); m != nil {
		allowed = f.held(rows, m[1])
	} else if m := fenceRe.FindStringSubmatch(q); m != nil {
		allowed = f.allowed(m[1])
	} else {
		return rows
	}
	idCol := 0
	if table == "events" || table == "wait_calls" || table == "event_lines" {
		idCol = 1
	}
	var out [][]string
	for _, r := range rows {
		if allowed[r[idCol]] {
			out = append(out, r)
		}
	}
	return out
}

// sendLate applies the held inserts now, as a server that runs the request of a stopped client late.
func (f *fakeCH) sendLate() {
	f.mu.Lock()
	late := f.late
	f.late = nil
	f.mu.Unlock()
	for _, r := range late {
		f.ServeHTTP(httptest.NewRecorder(), r)
	}
}

func (f *fakeCH) triedFailing(table string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tried[table]
}

func (f *fakeCH) set(fn func(*fakeCH)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}
