package main

import (
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

var (
	indexCondRe  = regexp.MustCompile(`(?:(has(?:Any|All)Tokens)\((P), (\[(?:'(?:[^'\\]|\\.)*',?)*\])\)|(W) LIKE '%(\w+)%')`)
	indexGroupRe = regexp.MustCompile(`\(\d(?: (?:AND|OR) \d)*\)`)
	indexNames   = strings.NewReplacer(transcriptdb.LineWordsSQL, "W", transcriptdb.LinePiecesSQL, "P")
)

// lineWords and linePieces are the tokens the indexes have of a line.
func lineWords(raw string) []string {
	words, _ := transcriptdb.LineWords(indexFold(raw))
	return words
}

func linePieces(raw string) []string {
	var tokens []string
	raw = indexFold(raw)
	pairs, _ := transcriptdb.LinePairs(raw)
	for _, pair := range pairs {
		tokens = append(tokens, pair.Token)
	}
	for _, n := range []int{2, 3} {
		for run := range strings.FieldsFuncSeq(raw, func(r rune) bool { return r < utf8.RuneSelf }) {
			for runes := []rune(run); len(runes) >= n; runes = runes[1:] {
				tokens = append(tokens, string(runes[:n]))
			}
		}
	}
	return tokens
}

func indexFold(raw string) string { return serverFold(strings.ReplaceAll(raw, "İ", "i\u0307")) }

// passesIndex evaluates the conditions of a lineSearch on the index, as the server would for a line.
func passesIndex(sql, raw string) bool {
	bit := map[bool]string{true: "1", false: "0"}
	sql = indexCondRe.ReplaceAllStringFunc(indexNames.Replace(sql), func(cond string) string {
		m := indexCondRe.FindStringSubmatch(cond)
		if m[1] == "" {
			return bit[slices.ContainsFunc(lineWords(raw), func(word string) bool { return strings.Contains(word, m[5]) })]
		}
		tokens := linePieces(raw)
		asked := chArray(m[3])
		has := func(token string) bool { return slices.Contains(tokens, token) }
		if m[1] == "hasAnyTokens" {
			return bit[slices.ContainsFunc(asked, has)]
		}
		return bit[!slices.ContainsFunc(asked, func(token string) bool { return !has(token) })]
	})
	sql = indexGroupRe.ReplaceAllStringFunc(sql, func(group string) string {
		return bit[slices.ContainsFunc(strings.Split(strings.Trim(group, "()"), " OR "), func(text string) bool { return !strings.Contains(text, "0") })]
	})
	return !slices.Contains(strings.Split(sql, " AND "), "0")
}

// lineTokens answers findTokens: the tokens of all lines that hold each part, or only their number when it is large.
func (s *fakeCH) lineTokens(q url.Values, row func(...any)) {
	var fields []any
	for _, part := range chArray(q.Get("param_found")) {
		var list []string
		for _, f := range s.files {
			for _, raw := range f.raw {
				for _, token := range linePieces(raw) {
					if strings.Contains(token, part) && !slices.Contains(list, token) {
						list = append(list, token)
					}
				}
			}
		}
		if len(list) > lineMaxFound {
			fields = append(fields, lineMaxFound+1, "")
			continue
		}
		fields = append(fields, len(list), chStrings(list))
	}
	row(fields...)
}

// eventLines answers readEventLines: the lines that have events.
func (s *fakeCH) eventLines(q url.Values, sql string, row func(...any)) {
	sql, found := strings.CutPrefix(sql, "SELECT file_id, groupUniqArray(line) FROM event_lines WHERE file_id IN {files:Array(UInt64)} AND ")
	if !found {
		s.t.Errorf("event-lines query: %s", sql)
	}
	text := strings.ToLower(tsvUnescape(q.Get("param_text")))
	ids := chArray(q.Get("param_files"))
	for _, f := range s.files {
		if !slices.Contains(ids, strconv.FormatUint(f.id, 10)) {
			continue
		}
		var lines []string
		for _, e := range f.events {
			line := strconv.Itoa(e.ev.Line)
			raw := f.raw[e.ev.Line-1]
			if slices.Contains(lines, line) || e.ev.Line > fakeLineLimit(q, f, "file_lines") || !passesIndex(sql, raw) ||
				strings.Contains(sql, "positionCaseInsensitiveUTF8(raw, ") && !strings.Contains(strings.ToLower(raw), text) ||
				strings.Contains(sql, "match(raw, ") && !s.rawMatch(q, f, e.ev.Line) {
				continue
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			row(f.id, "["+strings.Join(lines, ",")+"]")
		}
	}
}

// A search answers the same from event_lines and, before the loader has filled it, from raw.
func TestEventLinesAnswerAsRaw(t *testing.T) {
	t.Parallel()
	e, paths := rawHiddenCorpus(t)
	for _, pattern := range []string{"model", `"model":"`, `"type":"user"`, `"type": ?"user"`, "visible.*model", "nowhere-at-all", "x", ".", "user|assistant", "МОДЕЛЬ|model",
		"(?-i)model", "(?-i)MODEL", "(?-i:MODEL)", "(?-i)MOD(?i)el", "[m]odel", "(?-i)[M]ODEL"} {
		var want string
		for _, state := range []string{"unlined", "without pieces", "with pieces"} {
			unlined := state == "unlined"
			ch := newFakeCH(t, paths, map[string]int{})
			ch.unlined, ch.pieces = unlined, state == "with pieces"
			e.serve(t, ch)
			code, out, errOut := runTL(t, e, "--all", "--since", "30d", "--raw", pattern, "--max", "0")
			got := strconv.Itoa(code) + "\n" + out + "\n" + errOut
			asked := "event-lines"
			if unlined {
				want, asked = got, "raw-lines"
			}
			if got != want {
				t.Errorf("%s: from event_lines %s\n%s\nfrom raw\n%s", pattern, state, got, want)
			}
			if !slices.Contains(ch.requests(), asked) || slices.Contains(ch.requests(), "raw-lines") != unlined {
				t.Errorf("%s: queries %v, want %s", pattern, ch.requests(), asked)
			}
		}
	}
}

// listed are the lines of the events in an answer.
func listed(out string) []string {
	var lines []string
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, "==") && !strings.HasPrefix(line, "tl: ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// --raw --max N asks the server for the last N events and those of the same time, and counts the rest.
func TestRawListsLast(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	var rows []string
	for i := range 12 { // three events at each time
		rows = append(rows, workRecord(t, "user", e.now.Add(time.Duration(i/3-10)*time.Minute), "same word "+strconv.Itoa(i), "human"))
	}
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000961", rows...)
	ch := newFakeCH(t, []string{path}, map[string]int{})
	e.serve(t, ch)
	search := func(limit int) (string, []string) {
		t.Helper()
		code, out, errOut := runTL(t, e, "--all", "--since", "1d", "--raw", "same", "--max", strconv.Itoa(limit))
		if code != 0 {
			t.Fatalf("--max %d: code %d, %s", limit, code, errOut)
		}
		return out, listed(out)
	}
	_, all := search(0)
	if len(all) != 12 {
		t.Fatalf("%d events, want 12: %q", len(all), all)
	}
	for _, limit := range []int{1, 3, 4, 11, 12, 13} {
		out, got := search(limit)
		n := min(limit, len(all))
		if want := all[len(all)-n:]; !slices.Equal(got, want) {
			t.Errorf("--max %d:\n%q\nwant\n%q", limit, got, want)
		}
		if note := strconv.Itoa(12-n) + " earlier not shown"; strings.Contains(out, note) != (n < 12) || strings.Contains(out, "not shown") != (n < 12) {
			t.Errorf("--max %d: want the note %q: %s", limit, note, out)
		}
	}
	code, out, errOut := runTL(t, e, "--raw", "same", "--json", "--max", "1", "6a7b8c9d-0000-4000-8000-000000000961:1,12")
	if want := rows[0] + "\n" + rows[11] + "\n"; code != 0 || out != want {
		t.Errorf("lines 1 and 12 as JSON: code %d, %s\n%s\nwant\n%s", code, errOut, out, want)
	}
	for i, sql := range ch.eventSQL[:7] {
		if got := strings.Contains(sql, " ORDER BY ts DESC LIMIT {last:UInt32} WITH TIES "); got != (i > 0) { // the first is --max 0
			t.Errorf("event query %d asks for the last events: %t: %s", i, got, sql)
		}
	}
}

// A common word of a long window: the listing is full of the last days, and what is older is not read, only named.
func TestCommonWordReadsTheLastDays(t *testing.T) {
	found, many := commonFound, manyLines
	t.Cleanup(func() { commonFound, manyLines = found, many })
	manyLines = 1
	e := fakeHome(t)
	var rows []string
	for i := range 10 { // four a month ago, six yesterday
		at := e.now.Add(-24*time.Hour + time.Duration(i)*time.Minute)
		if i < 4 {
			at = at.AddDate(0, 0, -30)
		}
		rows = append(rows, workRecord(t, "user", at, "same word "+strconv.Itoa(i), "human"))
	}
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000962", rows...)
	e.serve(t, newFakeCH(t, []string{path}, map[string]int{}))
	before := " and those before " + e.now.Add(-recentWindow).Local().Format("02.01 15:04") + ", not counted"
	for _, tc := range []struct {
		name          string
		common, limit int
		args          []string
		note          string
	}{
		{"common", 5, 3, []string{"--since", "40d"}, "; 3 earlier not shown" + before},
		{"not common", 11, 3, []string{"--since", "40d"}, "; 7 earlier not shown ("},
		{"the listing takes older ones", 5, 8, []string{"--since", "40d"}, "; 2 earlier not shown ("},
		{"a short window", 5, 3, []string{"--since", "7d"}, "; 3 earlier not shown ("},
		{"as many as the listing takes", 5, 6, []string{"--since", "40d"}, "; 0 earlier not shown" + before},
		{"until before the last ones", 1, 1, []string{"--since", "60d", "--until", "30d"}, "; 3 earlier not shown and those before "},
		{"the window by default", 5, 3, nil, "; 7 earlier not shown ("},
		{"not common, a regular expression", 11, 3, []string{"--since", "40d", "sam."}, "; 3 earlier not shown" + before},
		{"a regular expression, older ones", 11, 8, []string{"--since", "40d", "sam."}, "; 2 earlier not shown ("},
	} {
		commonFound = tc.common
		pattern := "same"
		if n := len(tc.args); n%2 == 1 { // the pattern comes last, after the pairs
			pattern, tc.args = tc.args[n-1], tc.args[:n-1]
		}
		for _, form := range []string{"--raw", "--grep"} {
			args := append([]string{"--all", form, pattern}, tc.args...)
			_, whole, _ := runTL(t, e, append(slices.Clone(args), "--max", "0")...)
			code, out, errOut := runTL(t, e, append(slices.Clone(args), "--max", strconv.Itoa(tc.limit))...)
			all := listed(whole)
			if code != 0 || len(all) < tc.limit || !slices.Equal(listed(out), all[len(all)-tc.limit:]) || !strings.Contains(out, tc.note) {
				t.Errorf("%s, %s: code %d, %s\n%s\nwant the last %d and %q of\n%s", tc.name, form, code, errOut, out, tc.limit, tc.note, whole)
			}
		}
	}
}

// --json prints no summary, so what it left out is told beside it.
func TestJSONTellsWhatItLeftOut(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	var rows []string
	for i := range 5 {
		rows = append(rows, workRecord(t, "user", e.now.Add(-time.Hour+time.Duration(i)*time.Minute), "same "+strconv.Itoa(i), "human"))
	}
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000964", rows...)
	e.serve(t, newFakeCH(t, []string{path}, map[string]int{}))
	for limit, want := range map[string]string{"2": "tl: 3 earlier not shown (--since, --grep or --max 0)\n", "5": ""} {
		for _, form := range []string{"--raw", "--grep"} {
			code, out, errOut := runTL(t, e, "--all", form, "same", "--json", "--max", limit)
			if code != 0 || strings.Count(out, "\n") != int(limit[0]-'0') || strings.Contains(errOut, "not shown") != (want != "") || !strings.Contains(errOut, want) {
				t.Errorf("%s --max %s: code %d, want %q: %q\n%s", form, limit, code, want, errOut, out)
			}
		}
	}
}

// The count of the lines in hidden roles is of the days that were read, and says so.
func TestCommonWordHiddenRoles(t *testing.T) {
	found, many := commonFound, manyLines
	t.Cleanup(func() { commonFound, manyLines = found, many })
	commonFound, manyLines = 3, 1
	e := fakeHome(t)
	var rows []string
	for i := range 6 {
		at := e.now.Add(-time.Hour + time.Duration(i)*time.Minute)
		if i < 2 {
			at = at.AddDate(0, 0, -30)
		}
		rows = append(rows, workRecord(t, "user", at, "same "+strconv.Itoa(i), "human"),
			`{"type":"assistant","timestamp":"`+at.Format(time.RFC3339Nano)+`","message":{"role":"assistant","model":"model-one","content":[{"type":"thinking","thinking":"same thought"}]}}`)
	}
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000963", rows...)
	e.serve(t, newFakeCH(t, []string{path}, map[string]int{}))
	for since, want := range map[string]string{
		"40d": "4 line(s) since " + e.now.Add(-recentWindow).Local().Format("02.01 15:04") + " matched --raw only in hidden roles (think)",
		"7d":  "4 line(s) matched --raw only in hidden roles (think)",
	} {
		for _, form := range [][]string{nil, {"--json"}} {
			code, out, errOut := runTL(t, e, append([]string{"--all", "--raw", "same", "--since", since, "--max", "2"}, form...)...)
			if code != 0 || !strings.Contains(out+errOut, want) {
				t.Errorf("--since %s %v: code %d, want %q: %s\n%s", since, form, code, want, out, errOut)
			}
		}
	}
}

func TestInEventLines(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	for _, test := range []struct {
		name         string
		elFrom       int
		since, first time.Time
		want         bool
	}{
		{"filled", 0, days(75), days(200), true},
		{"not filled", 1, days(1), days(1), false},
		{"window past the retention", 0, days(100), days(200), false},
		{"no window, a young transcript", 0, time.Time{}, days(30), true},
		{"no window, an old transcript", 0, time.Time{}, days(100), false},
		{"no window, no time of the transcript", 0, time.Time{}, time.Time{}, false},
	} {
		d := &dbPath{opts: options{since: test.since}, e: env{now: now}}
		if got := d.inEventLines(&dbFile{elFrom: test.elFrom, first: test.first}); got != test.want {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}

// answered gives a search the tokens of the lines, as the dictionary would.
func answered(t *testing.T, pattern string, pieces bool, lines ...string) *lineSearch {
	t.Helper()
	s, err := newLineSearch(pattern, pieces)
	if err != nil {
		t.Fatalf("%q: %v", pattern, err)
	}
	parts, _ := s.asks()
	for _, part := range parts {
		var list []string
		for _, raw := range lines {
			for _, token := range linePieces(raw) {
				if strings.Contains(token, part) {
					list = append(list, token)
				}
			}
		}
		s.found[part] = foundTokens{count: len(list), list: chStrings(list)}
	}
	return s
}

func TestLineSearch(t *testing.T) {
	t.Parallel()
	const match, text, needles = " AND " + rawMatchSQL, "positionCaseInsensitiveUTF8(raw, {text:String}) > 0", "multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit0:Array(String)})"
	line := "Модель удалили в git, не вижу 42"
	for _, test := range []struct {
		pattern, want string // W and P stand for the texts of the indexes
	}{
		{`"name":"Agent"`, "(W LIKE '%SnameSQSagentS%')"},
		{"kill-guard", "(W LIKE '%killHguard%')"},
		{"Не", "(hasAllTokens(P, ['не']))"},
		{"раб", "(hasAllTokens(P, ['раб']))"},
		{"Модел", "(hasAllTokens(P, ['мод','оде','дел']))" + match},
		{"удал.*модел", "(hasAllTokens(P, ['уда','дал'])) AND (hasAllTokens(P, ['мод','оде','дел']))" + match},
		{`"name":"Bash".*python`, "(W LIKE '%SnameSQSbashS%') AND (W LIKE '%python%')" + match},
		{"/usr", "(W LIKE '%usr%')" + match},
		{"agent|удал", "(W LIKE '%agent%' OR hasAllTokens(P, ['уда','дал']))" + match},
		{"git push", "(hasAllTokens(P, ['it pu']))" + match}, // of the word git a line may have less
		{"is it", "(hasAllTokens(P, ['is it']))"},
		{"git push --force", "(hasAllTokens(P, ['it pu','sh HH']))" + match},
		{"git push|удал", "(hasAllTokens(P, ['it pu']) OR hasAllTokens(P, ['уда','дал']))" + match},
		{"git push|x", rawMatchSQL},
		{"в git", "(hasAnyTokens(P, ['в gi']))" + match},
		{"не в", "(hasAnyTokens(P, ['не ви']))"},
		{"на в", "(0)"},
		{"в git удалили", "(hasAllTokens(P, ['it уд','уда','дал','али','лил','или']))" + match},
		{"вижу 42", "(hasAllTokens(P, ['жу 00','виж','ижу']))" + match},
		{"git    push", "(W LIKE '%push%' AND W LIKE '%git%')" + match}, // too far from each other
		{"неограниченные", "(hasAllTokens(P, ['нео','еог','огр','гра','ран','ани','нич','иче']))" + match},
		{"the_a    six    longest    words    are    not    all    asked", "(W LIKE '%longest%' AND W LIKE '%asked%' AND W LIKE '%theUa%' AND W LIKE '%words%')" + match},
		{"(?-i)model", "(W LIKE '%model%')" + match},
		{"(?-i:MODEL)", "(W LIKE '%model%')" + match},
		{"(?-i)раб", "(hasAllTokens(P, ['раб']))" + match},
		{"(?-i)git push", "(hasAllTokens(P, ['it pu']))" + match},
		{"wifi", "(W LIKE '%wifi%')" + match}, // WİFİ has wi and U+0307
		{"^model", "(W LIKE '%model%')" + match},
		{"straße", "(W LIKE '%stra%')" + match},
		{"İstanbul", "(W LIKE '%stanbul%')" + match},
		{"ſtra", rawMatchSQL}, // a letter of another case only (?i) knows
		{"x", rawMatchSQL},
		{"go", text},
		{"id", needles + match}, // İD
		{".", rawMatchSQL},
	} {
		if got := indexNames.Replace(strings.Join(answered(t, test.pattern, true, line).conds(), " AND ")); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.pattern, got, test.want)
		}
	}
	for pattern, want := range map[string]string{ // before the index of pieces is built
		"git push":      "(W LIKE '%push%' AND W LIKE '%git%')" + match,
		"не":            text,
		"удал.*модел":   "multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit0:Array(String)}) AND multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit1:Array(String)})" + match,
		"model.*модел":  "(W LIKE '%model%')" + match,
		"tl маскировка": text,
	} {
		if got := indexNames.Replace(strings.Join(answered(t, pattern, false).conds(), " AND ")); got != want {
			t.Errorf("%s, no index of pieces:\n got %s\nwant %s", pattern, got, want)
		}
	}
}

// A window of a few days asks no dictionary of words; what the index of pieces has is asked still.
func TestLineSearchWithoutWords(t *testing.T) {
	t.Parallel()
	for pattern, want := range map[string]string{
		"test":       "positionCaseInsensitiveUTF8(raw, {text:String}) > 0",
		"push.*pull": "multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit0:Array(String)}) AND multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit1:Array(String)}) AND " + rawMatchSQL,
	} {
		s := answered(t, pattern, true)
		s.withoutWords()
		if got := strings.Join(s.conds(), " AND "); got != want {
			t.Errorf("%s: got %s, want %s", pattern, got, want)
		}
	}
	s := answered(t, "push.*модел", true)
	s.withoutWords()
	if got := strings.Join(s.conds(), " AND "); !strings.HasPrefix(got, "(hasAllTokens(") || strings.Contains(got, " LIKE ") {
		t.Errorf("push.*модел: got %s, want the pieces alone", got)
	}
}

// A part of too many tokens is not asked of the index.
func TestLineSearchTooMany(t *testing.T) {
	t.Parallel()
	for pattern, want := range map[string]string{
		"не в":            "positionCaseInsensitiveUTF8(raw, {text:String}) > 0",
		"не в.*git":       "(W LIKE '%git%') AND " + rawMatchSQL,
		"(не в|git).*git": "(W LIKE '%git%') AND " + rawMatchSQL,
	} {
		s := answered(t, pattern, true)
		s.found["не в"] = foundTokens{count: lineMaxFound + 1}
		if got := indexNames.Replace(strings.Join(s.conds(), " AND ")); got != want {
			t.Errorf("%s: got %s, want %s", pattern, got, want)
		}
	}
}

// What the pattern matches passes the conditions of the index, and where match is not asked nothing else does.
func TestLineSearchAgreesWithMatch(t *testing.T) {
	t.Parallel()
	rnd := rand.New(rand.NewPCG(1, 2))
	parts := []string{`"`, `":`, `:`, `-`, `_`, `.`, ` `, `/`, `\`, `\"`, `{`, `,`, "a", "S", "sq", "H", "agent", "Модел", "Ь", "—", "é", "É", "7", "D", "name", "е", "i", "İ", "\u0307"}
	text := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(parts[rnd.IntN(len(parts))])
		}
		return b.String()
	}
	matched, exact := 0, 0
	for range 30000 {
		raw := text(1 + rnd.IntN(14))
		literal := text(1 + rnd.IntN(3))
		if rnd.IntN(2) == 0 { // a piece of the line, or almost nothing matches
			r := []rune(raw)
			from := rnd.IntN(len(r))
			literal = string(r[from : from+1+rnd.IntN(min(len(r)-from, 9))])
		}
		pattern := regexp.QuoteMeta(literal)
		switch rnd.IntN(6) {
		case 0:
			pattern += "|" + regexp.QuoteMeta(text(2))
		case 1:
			pattern += ".*" + regexp.QuoteMeta(text(1))
		case 2:
			pattern = "(?-i)" + pattern
		}
		s := answered(t, pattern, rnd.IntN(4) > 0, raw)
		conds := s.conds()
		passes := passesIndex(strings.Join(conds, " AND "), raw)
		matches := regexp.MustCompile("(?i)" + pattern).MatchString(raw)
		asked := !s.exact
		if matches && !passes {
			t.Fatalf("%q matches %q, and the index has no such line: %q", pattern, raw, conds)
		}
		if !asked && passes != matches {
			t.Fatalf("%q does not match %q, and the index has it: %q", pattern, raw, conds)
		}
		if matches {
			matched++
		}
		if !asked && matches {
			exact++
		}
	}
	if matched < 5000 || exact < 500 {
		t.Errorf("%d matches, %d told by the index alone: the test looks at too little", matched, exact)
	}
}

func TestPartsOf(t *testing.T) {
	t.Parallel()
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, test := range []struct{ since, until, want string }{
		{"2026-11-23T00:00:00Z", "", " AND part_name >= '20261123'"},                                                // a Monday
		{"2026-11-29T23:59:59Z", "2026-11-29T23:59:59Z", " AND part_name >= '20261123' AND part_name < '20261130'"}, // its Sunday
		{"2026-11-30T01:00:00+03:00", "2026-12-07T00:00:00Z", " AND part_name >= '20261123' AND part_name < '20261214'"},
	} {
		var until time.Time
		if test.until != "" {
			until = at(test.until)
		}
		if got := partsOf(at(test.since), until); got != test.want {
			t.Errorf("%s..%s: %q, want %q", test.since, test.until, got, test.want)
		}
	}
}
