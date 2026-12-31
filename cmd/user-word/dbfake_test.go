package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// fakeEvent and fakeFile are the rows the loader would write for a synthetic transcript: text as Shown(), the
// number of images, every line as is in raw.
type fakeEvent struct {
	fileID uint64
	path   string
	line   int
	ts     time.Time
	role   string
	who    string
	text   string
	images int
}

type fakeCorpus struct {
	events   []fakeEvent
	raw      map[[2]uint64]string
	ids      map[string]uint64
	bad      map[string]int
	sizes    map[string]int64
	ingested map[string]int64
	tails    map[string]uint64
	lines    map[string]int
	evLines  map[string]int
	codex    map[string]bool
	earlier  map[string]int // the files row is as of its first lines: the loader moved on before the next query
	torn     bool           // the raw lines were replaced after their offsets were read
}

// parsedKey tells all that the events of a transcript depend on: its place under the home folder and its bytes.
type parsedKey struct {
	rel string
	len int
	sum uint64
}

type parsedValue struct {
	events []fakeEvent // without fileID and path
	bad    int
}

// parsedLarge keeps the events of the transcripts of several MiB, which many cases load with the same bytes:
// parsing one costs more than the case itself. The tests of the package do not run in parallel.
var (
	parsedLarge = map[parsedKey]parsedValue{}
	parsedSeed  = maphash.MakeSeed()
)

// parsedTranscript returns the events of the transcript; the caller copies them and does not change the slice.
func parsedTranscript(t *testing.T, rel, data string) ([]fakeEvent, int) {
	t.Helper()
	key := parsedKey{rel, len(data), maphash.String(parsedSeed, data)}
	if v, ok := parsedLarge[key]; ok {
		return v.events, v.bad
	}
	var v parsedValue
	meta, err := transcript.ReadReader(rel, strings.NewReader(data), nil, func(ev transcript.Event) {
		v.events = append(v.events, fakeEvent{line: ev.Line, ts: ev.Time, role: string(ev.Role), who: ev.Who, text: ev.Shown(), images: ev.Images})
	})
	if err != nil {
		t.Fatal(err)
	}
	v.bad = meta.Bad
	if len(data) > 1<<20 {
		parsedLarge[key] = v
	}
	return v.events, v.bad
}

// loadFakeCorpus reads every session transcript under home as the loader does.
func loadFakeCorpus(t *testing.T, home string) fakeCorpus {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(session.ProjectsDir(home), "*", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(paths)
	c := fakeCorpus{raw: map[[2]uint64]string{}, ids: map[string]uint64{}, bad: map[string]int{}, sizes: map[string]int64{},
		ingested: map[string]int64{}, tails: map[string]uint64{}, lines: map[string]int{}, evLines: map[string]int{},
		codex: map[string]bool{}, earlier: map[string]int{}}
	for i, path := range paths {
		id := uint64(100 + i)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		c.ids[path], c.sizes[path] = id, int64(len(data))
		data = data[:bytes.LastIndexByte(data, '\n')+1] // a line without its end is loaded later
		c.ingested[path] = int64(len(data))
		c.tails[path] = transcriptdb.TailSum(data[max(0, len(data)-transcriptdb.TailBytes):])
		for raw := range strings.Lines(string(data)) {
			c.lines[path]++
			c.raw[[2]uint64{id, uint64(c.lines[path])}] = strings.TrimSuffix(raw, "\n")
		}
		c.evLines[path] = c.lines[path]
		rel, err := filepath.Rel(home, path)
		if err != nil {
			t.Fatal(err)
		}
		events, bad := parsedTranscript(t, rel, string(data))
		for _, ev := range events {
			ev.fileID, ev.path = id, path
			c.events = append(c.events, ev)
		}
		c.bad[path] = bad
	}
	return c
}

// fakeCorpusDB serves the queries of user-word from the synthetic transcripts under e.home, so the same command
// can run through the files and through the database and its stdout be compared.
func fakeCorpusDB(t *testing.T, e env) {
	fakeCorpusDBAdjust(t, e, nil)
}

// fakeCorpusDBAdjust — fakeCorpusDB over the corpus changed by adjust; the counts of queries by name.
func fakeCorpusDBAdjust(t *testing.T, e env, adjust func(*fakeCorpus)) map[string]int {
	t.Helper()
	c := loadFakeCorpus(t, e.home)
	if adjust != nil {
		adjust(&c)
	}
	healthyLoader(t, e.home, time.Now())
	queries := map[string]int{}
	var mu sync.Mutex
	fakeDB(t, func(sql string, params map[string]string) string {
		mu.Lock()
		queries[params["log_comment"]]++
		mu.Unlock()
		if answer, ok := c.stream(sql, params); ok {
			return answer
		}
		rows, err := c.answer(strings.TrimSuffix(sql, " FORMAT TabSeparated"), params)
		if err != nil {
			t.Errorf("fake database: %v in %s", err, sql)
			return ""
		}
		var b strings.Builder
		for _, r := range rows {
			for i, field := range r {
				if i > 0 {
					b.WriteByte('\t')
				}
				b.WriteString(transcriptdb.TSVEscape(field))
			}
			b.WriteByte('\n')
		}
		return b.String()
	})
	return queries
}

const (
	fakeFilesSQL = "SELECT file_id, path, kind, project, session, parent, description, toInt64(toUnixTimestamp(mtime)) AS mtime_s, " +
		"toInt64(toUnixTimestamp64Milli(toDateTime64(mtime, 3))) AS mtime_ms, size, ingested, lines, dirty, ev_lines, bad, tail, toInt64(intDiv(ver, 1000000)) AS loaded_ms FROM tr.files FINAL WHERE "
	fakeFilesEnd = " SETTINGS output_format_json_quote_64bit_integers = 0 FORMAT JSONEachRow"
	fakeLinesSQL = "SELECT toString(events.file_id), toString(events.line), toString(toUnixTimestamp64Milli(events.ts)), events.role, events.text, " +
		"toString(events.images), toString(f.bad) FROM events " +
		"INNER JOIN (SELECT file_id, ev_lines, bad FROM files FINAL WHERE path = {path:String}) AS f USING (file_id) " +
		"WHERE events.file_id IN (SELECT file_id FROM files FINAL WHERE path = {path:String}) AND events.line <= f.ev_lines " +
		"AND events.role IN ('user','ask','agent') ORDER BY events.line"
	fakeSearchSQL = "SELECT files.path, toString(events.file_id), toString(events.line), toString(toUnixTimestamp64Milli(events.ts)), " +
		"events.role, events.text, toString(events.images) FROM events INNER JOIN files FINAL USING (file_id) " +
		"WHERE events.line <= files.ev_lines AND events.kind = 'claude' AND events.role IN {roles:Array(String)}"
	fakeBriefSQL = "SELECT files.path, toString(events.file_id), toString(events.line), " +
		"toString(toUnixTimestamp64Milli(events.ts)), events.role, events.text, toString(events.images), toString(files.bad), " +
		"toString(files.ev_lines), toString(files.ingested), toString(files.size), toString(files.lines) " +
		"FROM events INNER JOIN files FINAL USING (file_id) WHERE files.path IN {paths:Array(String)} " +
		"AND ((events.role IN {roles:Array(String)} AND events.ts >= {from:DateTime64(3, 'UTC')}) OR " +
		"(events.role = 'agent' AND events.ts >= {agent_from:DateTime64(3, 'UTC')})) " +
		"AND events.ts <= {until:DateTime64(3, 'UTC')} AND events.line <= files.ev_lines ORDER BY files.path, events.line"
	// the transcripts of one tl reference and its raw line
	fakeRefSQL     = fakeFilesSQL + "(kind != 'codex-ext' AND (startsWith(session, {find_id_0:String}) OR position(path, {find_id_0:String}) > 0))" + fakeFilesEnd
	fakeRefLineSQL = "SELECT line, raw FROM raw WHERE file_id = {file:UInt64} AND line IN {lines:Array(UInt32)} ORDER BY line"
	fakeCountSQL   = "SELECT toString(count()) FROM tr.raw WHERE file_id = {file_id:UInt64} AND line BETWEEN {first:UInt32} AND {end:UInt32}"
	fakeRawSQL     = "SELECT toString(file_id), toString(line), raw FROM raw WHERE (file_id, line) IN {keys:Array(Tuple(UInt64, UInt32))}"
	// the conditions of a day in the candidates query and of a window in the record days query
	fakeDaySQL    = "events.ts >= {s%d:DateTime64(3, 'UTC')} AND events.ts < {e%d:DateTime64(3, 'UTC')}"
	fakeWindowSQL = "toString(countIf(ts >= {s%d:DateTime64(3, 'UTC')} AND ts < {e%d:DateTime64(3, 'UTC')}))"
)

var fakeStreamSQL = regexp.MustCompile(`^SELECT line, (raw|off) FROM tr\.raw WHERE file_id = \{file_id:UInt64\} AND line BETWEEN (\d+) AND \{lines:UInt32\} ORDER BY line FORMAT RowBinary$`)

// stream — the answers that are not TabSeparated: the files rows and the raw streams.
func (c fakeCorpus) stream(sql string, params map[string]string) (string, bool) {
	var b bytes.Buffer
	switch sql {
	case fakeFilesSQL + "kind = 'claude'" + fakeFilesEnd, fakeFilesSQL + "path IN {paths:Array(String)}" + fakeFilesEnd, fakeRefSQL:
		paths, err := arrayParam(params["paths"])
		for path, id := range c.ids {
			if c.codex[path] && params["paths"] == "" {
				continue
			}
			if ref := params["find_id_0"]; ref != "" && !strings.Contains(path, transcriptdb.TSVUnescape(ref)) {
				continue
			}
			if err == nil && (params["paths"] == "" || slices.Contains(paths, path)) {
				f := transcriptdb.File{ID: id, Path: path, Kind: "claude", Session: strings.TrimSuffix(filepath.Base(path), ".jsonl"), Size: uint64(c.sizes[path]), Ingested: uint64(c.ingested[path]),
					Lines: uint32(c.lines[path]), EvLines: uint32(c.evLines[path]), Bad: uint32(c.bad[path]), Tail: c.tails[path]}
				if c.codex[path] {
					f.Kind = "codex"
				}
				if n := c.earlier[path]; n > 0 {
					var loaded strings.Builder
					for i := range n {
						loaded.WriteString(c.raw[[2]uint64{id, uint64(i + 1)}] + "\n")
					}
					f.Lines, f.EvLines, f.Ingested = uint32(n), uint32(n), uint64(loaded.Len())
					f.Tail = transcriptdb.TailSum([]byte(loaded.String()[max(0, loaded.Len()-transcriptdb.TailBytes):]))
				}
				_ = json.NewEncoder(&b).Encode(f)
			}
		}
		return b.String(), true
	}
	m := fakeStreamSQL.FindStringSubmatch(sql)
	if m == nil {
		return "", false
	}
	id, err1 := strconv.ParseUint(params["file_id"], 10, 64)
	first, err2 := strconv.ParseUint(m[2], 10, 32)
	last, err3 := strconv.ParseUint(params["lines"], 10, 32)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", false
	}
	off := uint64(0)
	for n := uint64(1); n <= last; n++ {
		raw, ok := c.raw[[2]uint64{id, n}]
		if ok && n >= first {
			_ = binary.Write(&b, binary.LittleEndian, uint32(n))
			if m[1] == "off" {
				_ = binary.Write(&b, binary.LittleEndian, off)
			} else {
				if c.torn {
					raw = "{}"
				}
				b.Write(binary.AppendUvarint(nil, uint64(len(raw))))
				b.WriteString(raw)
			}
		}
		off += uint64(len(raw)) + 1
	}
	return b.String(), true
}

func (c fakeCorpus) refLine(params map[string]string) ([][]string, error) {
	id, err := strconv.ParseUint(params["file"], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("file: %w", err)
	}
	n, err := strconv.ParseUint(strings.Trim(params["lines"], "[]"), 10, 32)
	if err != nil {
		return nil, fmt.Errorf("lines: %w", err)
	}
	raw, ok := c.raw[[2]uint64{id, n}]
	if !ok {
		return nil, nil
	}
	return [][]string{{strconv.FormatUint(n, 10), raw}}, nil
}

func (c fakeCorpus) rawCount(params map[string]string) ([][]string, error) {
	id, err1 := strconv.ParseUint(params["file_id"], 10, 64)
	first, err2 := strconv.ParseUint(params["first"], 10, 32)
	end, err3 := strconv.ParseUint(params["end"], 10, 32)
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	n := 0
	for line := first; line <= end; line++ {
		if _, ok := c.raw[[2]uint64{id, line}]; ok {
			n++
		}
	}
	return [][]string{{strconv.Itoa(n)}}, nil
}

func (c fakeCorpus) answer(sql string, params map[string]string) ([][]string, error) {
	var search strings.Builder
	search.WriteString(fakeSearchSQL)
	for _, f := range [][2]string{{"terms", " AND multiSearchAny(events.hay, {terms:Array(String)})"}, {"since", " AND events.ts >= {since:DateTime64(3, 'UTC')}"}} {
		if params[f[0]] != "" {
			search.WriteString(f[1])
		}
	}
	switch {
	case sql == fakeRawSQL:
		return c.rawRows(params)
	case sql == fakeRefLineSQL:
		return c.refLine(params)
	case sql == fakeCountSQL:
		return c.rawCount(params)
	case strings.HasPrefix(sql, "SELECT DISTINCT files.path"):
		return c.candidates(sql, params)
	case strings.Contains(sql, "countIf("):
		return c.counts(sql, params)
	case strings.Contains(sql, "FROM events INNER JOIN files FINAL USING (file_id) WHERE files.path IN {paths:Array(String)}"):
		if !strings.Contains(sql, "events.ts >= {from:DateTime64(3, 'UTC')}") ||
			!strings.Contains(sql, "events.ts <= {until:DateTime64(3, 'UTC')}") {
			return nil, fmt.Errorf("brief query is missing its time bounds")
		}
		return c.briefRows(params)
	case sql == search.String()+" ORDER BY events.ts, files.path, events.line", sql == fakeLinesSQL:
		return c.eventRows(sql, params)
	}
	return nil, fmt.Errorf("unknown query")
}

func TestFakeBriefQueryRequiresBothTimeBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{name: "from", sql: strings.Replace(fakeBriefSQL, "events.ts >= {from:DateTime64(3, 'UTC')}", "events.ts >= {until:DateTime64(3, 'UTC')}", 1)},
		{name: "until", sql: strings.Replace(fakeBriefSQL, " AND events.ts <= {until:DateTime64(3, 'UTC')}", "", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := (fakeCorpus{}).answer(tc.sql, map[string]string{}); err == nil {
				t.Fatal("fake accepted brief query without the expected time bound")
			}
		})
	}
}

func (c fakeCorpus) briefRows(params map[string]string) ([][]string, error) {
	paths, err := arrayParam(params["paths"])
	if err != nil {
		return nil, err
	}
	from, err1 := timeParam(params["from"])
	until, err2 := timeParam(params["until"])
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("brief line times %v", params)
	}
	var selected []fakeEvent
	agentFrom, agentErr := timeParam(params["agent_from"])
	if agentErr != nil {
		return nil, fmt.Errorf("brief agent time %v", params)
	}
	for _, ev := range c.events {
		inWindow := slices.Contains([]string{"user", "ask"}, ev.role) && !ev.ts.Before(from) || ev.role == "agent" && !ev.ts.Before(agentFrom)
		if slices.Contains(paths, ev.path) && inWindow && !ev.ts.After(until) && ev.line <= c.evLines[ev.path] {
			selected = append(selected, ev)
		}
	}
	slices.SortStableFunc(selected, func(a, b fakeEvent) int {
		if d := strings.Compare(a.path, b.path); d != 0 {
			return d
		}
		return a.line - b.line
	})
	var rows [][]string
	for _, ev := range selected {
		rows = append(rows, []string{ev.path, strconv.FormatUint(ev.fileID, 10), strconv.Itoa(ev.line), strconv.FormatInt(ev.ts.UnixMilli(), 10), ev.role, ev.text, strconv.Itoa(ev.images), strconv.Itoa(c.bad[ev.path]), strconv.Itoa(c.evLines[ev.path]), strconv.FormatInt(c.ingested[ev.path], 10), strconv.FormatInt(c.sizes[ev.path], 10), strconv.Itoa(c.lines[ev.path])})
	}
	return rows, nil
}

// eventRows — the rows of the lines and search queries.
func (c fakeCorpus) eventRows(sql string, params map[string]string) ([][]string, error) {
	var keep []fakeEvent
	roles := []string{"user", "ask"}
	if strings.Contains(sql, "'agent'") {
		roles = append(roles, "agent")
	}
	path, byPath := params["path"]
	terms, err := arrayParam(params["terms"])
	if err != nil {
		return nil, err
	}
	since, err := timeParam(params["since"])
	if err != nil {
		return nil, err
	}
	for _, ev := range c.events {
		if !slices.Contains(roles, ev.role) || ev.line > c.evLines[ev.path] || byPath && ev.path != transcriptdb.TSVUnescape(path) ||
			!since.IsZero() && ev.ts.Before(since) || len(terms) > 0 && !ev.hayHasAny(terms) {
			continue
		}
		keep = append(keep, ev)
	}
	if !byPath {
		slices.SortStableFunc(keep, func(a, b fakeEvent) int {
			if d := a.ts.Compare(b.ts); d != 0 {
				return d
			}
			if d := strings.Compare(a.path, b.path); d != 0 {
				return d
			}
			return a.line - b.line
		})
	}
	columns, err := selectColumns(sql)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for _, ev := range keep {
		r := make([]string, len(columns))
		for i, col := range columns {
			if r[i], err = c.value(ev, col); err != nil {
				return nil, err
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}

func (ev fakeEvent) hayHasAny(terms []string) bool {
	hay := strings.ToLower(ev.who + " " + ev.text)
	for _, term := range terms {
		if strings.Contains(hay, term) {
			return true
		}
	}
	return false
}

func (c fakeCorpus) value(ev fakeEvent, column string) (string, error) {
	for _, prefix := range []string{"events.", "files.", "f."} {
		column = strings.ReplaceAll(column, prefix, "")
	}
	switch column {
	case "path":
		return ev.path, nil
	case "toString(file_id)":
		return strconv.FormatUint(ev.fileID, 10), nil
	case "toString(line)":
		return strconv.Itoa(ev.line), nil
	case "toString(toUnixTimestamp64Milli(ts))":
		return strconv.FormatInt(ev.ts.UnixMilli(), 10), nil
	case "role":
		return ev.role, nil
	case "text":
		return ev.text, nil
	case "toString(images)":
		return strconv.Itoa(ev.images), nil
	case "toString(bad)":
		return strconv.Itoa(c.bad[ev.path]), nil
	case "toString(ev_lines)":
		return strconv.Itoa(c.evLines[ev.path]), nil
	case "toString(size)":
		return strconv.FormatInt(c.sizes[ev.path], 10), nil
	}
	return "", fmt.Errorf("column %q", column)
}

func (c fakeCorpus) rawRows(params map[string]string) ([][]string, error) {
	var rows [][]string
	for item := range strings.SplitSeq(strings.Trim(params["keys"], "[]"), "),(") {
		id, line, ok := strings.Cut(strings.Trim(item, "()"), ",")
		file, err1 := strconv.ParseUint(id, 10, 64)
		n, err2 := strconv.ParseUint(line, 10, 32)
		if !ok || err1 != nil || err2 != nil {
			return nil, fmt.Errorf("raw key %q", item)
		}
		if raw, ok := c.raw[[2]uint64{file, n}]; ok {
			rows = append(rows, []string{id, line, raw})
		}
	}
	return rows, nil
}

// candidates — the paths with a user or ask line in a marker day that has one of the day's terms.
func (c fakeCorpus) candidates(sql string, params map[string]string) ([][]string, error) {
	paths := map[string]bool{}
	var conds []string
	for i := 0; params[fmt.Sprintf("s%d", i)] != ""; i++ {
		start, err1 := timeParam(params[fmt.Sprintf("s%d", i)])
		end, err2 := timeParam(params[fmt.Sprintf("e%d", i)])
		terms, err3 := arrayParam(params[fmt.Sprintf("t%d", i)])
		if err1 != nil || err2 != nil || err3 != nil {
			return nil, fmt.Errorf("candidate params %v", params)
		}
		cond := fmt.Sprintf(fakeDaySQL, i, i)
		if len(terms) > 0 {
			cond += fmt.Sprintf(" AND multiSearchAny(events.hay, {t%d:Array(String)})", i)
		}
		conds = append(conds, "("+cond+")")
		for _, ev := range c.events {
			if (ev.role == "user" || ev.role == "ask") && !ev.ts.Before(start) && ev.ts.Before(end) &&
				ev.line <= c.evLines[ev.path] && (len(terms) == 0 || ev.hayHasAny(terms)) {
				paths[ev.path] = true
			}
		}
	}
	if want := "SELECT DISTINCT files.path FROM events INNER JOIN files FINAL USING (file_id) WHERE events.role IN {roles:Array(String)} " +
		"AND events.kind = 'claude' AND events.line <= files.ev_lines AND (" + strings.Join(conds, " OR ") + ") ORDER BY files.path"; sql != want {
		return nil, fmt.Errorf("want %s", want)
	}
	var rows [][]string
	for _, p := range slices.Sorted(func(yield func(string) bool) {
		for p := range paths {
			if !yield(p) {
				return
			}
		}
	}) {
		rows = append(rows, []string{p})
	}
	return rows, nil
}

// counts — the events in each record window.
func (c fakeCorpus) counts(sql string, params map[string]string) ([][]string, error) {
	n := strings.Count(sql, "countIf(")
	row, columns := make([]string, n), make([]string, n)
	for i := range n {
		start, err1 := timeParam(params[fmt.Sprintf("s%d", i)])
		end, err2 := timeParam(params[fmt.Sprintf("e%d", i)])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("count params %v", params)
		}
		count := 0
		for _, ev := range c.events {
			if !ev.ts.Before(start) && ev.ts.Before(end) {
				count++
			}
		}
		row[i], columns[i] = strconv.Itoa(count), fmt.Sprintf(fakeWindowSQL, i, i)
	}
	if want := "SELECT " + strings.Join(columns, ", ") + " FROM events WHERE kind = 'claude' " +
		"AND ts >= {lo:DateTime64(3, 'UTC')} AND ts < {hi:DateTime64(3, 'UTC')}"; sql != want {
		return nil, fmt.Errorf("want %s", want)
	}
	return [][]string{row}, nil
}

// selectColumns — the expressions between SELECT and FROM, split at the commas outside parentheses.
func selectColumns(sql string) ([]string, error) {
	list, _, ok := strings.Cut(strings.TrimPrefix(sql, "SELECT "), " FROM ")
	if !ok {
		return nil, fmt.Errorf("no FROM")
	}
	var out []string
	depth, start := 0, 0
	for i, r := range list {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(list[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(list[start:])), nil
}

func arrayParam(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}
	var out []string
	var cur strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; {
		case in && ch == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case ch == '\'':
			if in {
				out = append(out, cur.String())
				cur.Reset()
			}
			in = !in
		case in:
			cur.WriteByte(ch)
		}
	}
	return out, nil
}

func timeParam(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse("2006-01-02 15:04:05.000", s)
}
