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

	"github.com/aiseeq/akit/v2/transcriptdb"
)

var (
	indexCondRe  = regexp.MustCompile(`(?:(has(?:Any|All)Tokens)\(([WP]), (\[(?:'(?:[^'\\]|\\.)*',?)*\])\)|(W) LIKE '%(\w+)%'|(W) LIKE '%([^%']+)%')`)
	indexGroupRe = regexp.MustCompile(`\(\d(?: (?:AND|OR) \d)*\)`)
	indexNames   = strings.NewReplacer(transcriptdb.LineWordsSQL, "W", transcriptdb.LinePairsSQL, "P")
)

// indexTokens are the tokens the index has of a line.
func indexTokens(index lineIndex, raw string) []string {
	raw = serverFold(strings.ReplaceAll(raw, "İ", "i\u0307"))
	if index == wordIndex {
		words, _ := transcriptdb.LineWords(raw)
		return words
	}
	var tokens []string
	pairs, _ := transcriptdb.LinePairs(raw)
	for _, pair := range pairs {
		tokens = append(tokens, pair.Token)
	}
	return tokens
}

// passesIndex evaluates the conditions of a lineSearch on the index, as the server would for a line.
func passesIndex(sql, raw string) bool {
	bit := map[bool]string{true: "1", false: "0"}
	sql = indexCondRe.ReplaceAllStringFunc(indexNames.Replace(sql), func(cond string) string {
		m := indexCondRe.FindStringSubmatch(cond)
		if m[1] == "" {
			return bit[slices.ContainsFunc(indexTokens(wordIndex, raw), func(word string) bool { return strings.Contains(word, m[5]+m[7]) })]
		}
		tokens := indexTokens(map[string]lineIndex{"W": wordIndex, "P": pairIndex}[m[2]], raw)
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
func (s *fakeCH) lineTokens(q url.Values, index lineIndex, row func(...any)) {
	var fields []any
	for _, part := range chArray(q.Get("param_found")) {
		var list []string
		for _, f := range s.files {
			for _, raw := range f.raw {
				for _, token := range indexTokens(index, raw) {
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
		for _, state := range []string{"unlined", "without pairs", "with pairs"} {
			unlined := state == "unlined"
			ch := newFakeCH(t, paths, map[string]int{})
			ch.unlined, ch.paired = unlined, state == "with pairs"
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
	if !slices.Contains(ch.requests(), "events-count") {
		t.Errorf("no count of the events left out: %v", ch.requests())
	}
}

func TestInEventLines(t *testing.T) {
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

// answered gives a search the tokens of the lines, as the dictionaries would.
func answered(t *testing.T, pattern string, pairs bool, lines ...string) *lineSearch {
	t.Helper()
	s, err := newLineSearch(pattern, pairs)
	if err != nil {
		t.Fatalf("%q: %v", pattern, err)
	}
	for index, parts := range s.asked {
		s.found[index] = map[string]foundTokens{}
		for _, part := range parts {
			var list []string
			for _, raw := range lines {
				for _, token := range indexTokens(index, raw) {
					if strings.Contains(token, part) {
						list = append(list, token)
					}
				}
			}
			s.found[index][part] = foundTokens{count: len(list), list: chStrings(list)}
		}
	}
	return s
}

func TestLineSearch(t *testing.T) {
	const match, text = rawMatchSQL, "positionCaseInsensitiveUTF8(raw, {text:String}) > 0"
	line := "Модель удалили в git, не вижу 42"
	for _, test := range []struct {
		pattern string
		pairs   bool
		want    string // W and P stand for the texts of the indexes
	}{
		{`"name":"Agent"`, true, "(W LIKE '%SnameSQSagentS%')"},
		{"kill-guard", true, "(W LIKE '%killHguard%')"},
		{"Модел", true, "(hasAnyTokens(W, ['модель']))"},
		{"удал.*модел", true, "(hasAnyTokens(W, ['удалили'])) AND (hasAnyTokens(W, ['модель'])) AND " + match},
		{"нет такого", false, "(0) AND " + match},
		{"нетакого", true, "(0)"},
		{`"name":"Bash".*python`, true, "(W LIKE '%SnameSQSbashS%') AND (W LIKE '%python%') AND " + match},
		{"/usr", true, "(W LIKE '%usr%') AND " + match},
		{"agent|удали", true, "(W LIKE '%agent%' OR hasAnyTokens(W, ['удалили'])) AND " + match},
		{"git push", true, "(hasAllTokens(P, ['it pu'])) AND " + match},
		{"git push", false, "(W LIKE '%push%' AND W LIKE '%git%') AND " + match},
		{"git push --force", true, "(hasAllTokens(P, ['it pu','sh HH'])) AND " + match},
		{"git push|удали", true, "(hasAllTokens(P, ['it pu']) OR hasAnyTokens(W, ['удалили'])) AND " + match},
		{"git push|x", true, match},
		{"в git", true, "(hasAnyTokens(P, ['в gi'])) AND " + match}, // of the word of one letter a line may have more,
		{"не в", true, "(hasAnyTokens(P, ['не ви']))"},
		{"на в", true, "(0)"},
		{"вижу 42", true, "(hasAllTokens(P, ['жу 00'])) AND " + match},
		{"в git удалили", true, "(hasAllTokens(P, ['it уд'])) AND " + match},
		{"git    push", true, "(W LIKE '%push%' AND W LIKE '%git%') AND " + match}, // too far from each other
		{"the six longest words are not all asked", false, "(W LIKE '%longest%' AND W LIKE '%asked%' AND W LIKE '%words%' AND W LIKE '%all%') AND " + match},
		{"(?-i)model", true, "(W LIKE '%model%') AND " + match},
		{"(?-i:MODEL)", true, "(W LIKE '%model%') AND " + match},
		{"(?-i)модел", true, "(hasAnyTokens(W, ['модель'])) AND " + match},
		{"(?-i)git push", true, "(hasAllTokens(P, ['it pu'])) AND " + match},
		{"wifi", true, "(W LIKE '%wifi%') AND " + match}, // WİFİ has wi and U+0307
		{"^model", true, "(W LIKE '%model%') AND " + match},
		{"straße", true, "(W LIKE '%stra%') AND " + match},
		{"İstanbul", true, "(W LIKE '%stanbul%') AND " + match},
		{"ſtra", true, match}, // a letter of another case only (?i) knows
		{"x", true, match},
		{"go", true, text},
		{"id", true, "multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit0:Array(String)}) AND " + match}, // İD
		{".", true, match},
	} {
		s := answered(t, test.pattern, test.pairs, line)
		if got := indexNames.Replace(strings.Join(s.conds(), " AND ")); got != test.want {
			t.Errorf("%s, pairs %t:\n got %s\nwant %s", test.pattern, test.pairs, got, test.want)
		}
	}
}

// A part of too many words is not asked of the index; one of a text whose other parts are is left out.
func TestLineSearchTooMany(t *testing.T) {
	for pattern, want := range map[string]string{
		"не":           "positionCaseInsensitiveUTF8(raw, {text:String}) > 0",
		"не.*git":      "(W LIKE '%git%') AND " + rawMatchSQL,
		"не    модель": "(hasAnyTokens(W, ['модель'])) AND " + rawMatchSQL,
		"не|git":       rawMatchSQL,
	} {
		s := answered(t, pattern, true, "модель")
		s.found[wordIndex]["не"] = foundTokens{count: lineMaxFound + 1}
		got := indexNames.Replace(strings.Join(s.conds(), " AND "))
		if _, rest, all := strings.Cut(got, "multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit0:Array(String)}) AND "); all {
			got = rest
		}
		if got != want {
			t.Errorf("%s: got %s, want %s", pattern, got, want)
		}
	}
}

// What the pattern matches passes the conditions of the index, and where match is not asked nothing else does.
func TestLineSearchAgreesWithMatch(t *testing.T) {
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
	if matched < 5000 || exact < 1000 {
		t.Errorf("%d matches, %d told by the index alone: the test looks at too little", matched, exact)
	}
}

func TestPartsOf(t *testing.T) {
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
