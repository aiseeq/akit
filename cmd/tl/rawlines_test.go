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
	wordLikeRe  = regexp.MustCompile(regexp.QuoteMeta(transcriptdb.LineWordsSQL) + ` LIKE \{(word\d+):String\}`)
	wordTokenRe = regexp.MustCompile(`hasAnyTokens\(` + regexp.QuoteMeta(transcriptdb.LineWordsSQL) + `, words\.(\d+)\)`)
	wordGroupRe = regexp.MustCompile(`\(\d(?: (?:AND|OR) \d)*\)`)
)

// passesWords evaluates the conditions of a lineSearch on the words of the index, as the server would for a line.
func passesWords(sql string, param func(string) string, raw string) bool {
	words, _ := transcriptdb.LineWords(serverFold(strings.ReplaceAll(raw, "İ", "i\u0307")))
	has := func(part string) string {
		if slices.ContainsFunc(words, func(word string) bool { return strings.Contains(word, part) }) {
			return "1"
		}
		return "0"
	}
	sql = wordLikeRe.ReplaceAllStringFunc(sql, func(cond string) string {
		return has(strings.Trim(param(wordLikeRe.FindStringSubmatch(cond)[1]), "%"))
	})
	sql = wordTokenRe.ReplaceAllStringFunc(sql, func(cond string) string {
		n, _ := strconv.Atoi(wordTokenRe.FindStringSubmatch(cond)[1])
		return has(chArray(param("found"))[n-1])
	})
	sql = wordGroupRe.ReplaceAllStringFunc(sql, func(group string) string {
		for text := range strings.SplitSeq(strings.Trim(group, "()"), " OR ") {
			if !strings.Contains(text, "0") {
				return "1"
			}
		}
		return "0"
	})
	return !slices.Contains(strings.Split(sql, " AND "), "0")
}

// eventLines answers readEventLines: the lines that have events.
func (s *fakeCH) eventLines(q url.Values, sql string, row func(...any)) {
	with, sql, found := strings.Cut(sql, "SELECT file_id, groupUniqArray(line) FROM event_lines WHERE file_id IN {files:Array(UInt64)} AND ")
	if !found || strings.Contains(sql, "words.") != strings.Contains(with, "position(token, {found:Array(String)}[1]) > 0") {
		s.t.Errorf("event-lines query: %s%s", with, sql)
	}
	param := func(name string) string {
		if name == "found" {
			return q.Get("param_" + name)
		}
		return tsvUnescape(q.Get("param_" + name))
	}
	ids := chArray(q.Get("param_files"))
	for _, f := range s.files {
		if !slices.Contains(ids, strconv.FormatUint(f.id, 10)) {
			continue
		}
		var lines []string
		for _, e := range f.events {
			line := strconv.Itoa(e.ev.Line)
			raw := f.raw[e.ev.Line-1]
			if slices.Contains(lines, line) || e.ev.Line > fakeLineLimit(q, f, "file_lines") || !passesWords(sql, param, raw) ||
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
		for _, unlined := range []bool{true, false} {
			ch := newFakeCH(t, paths, map[string]int{})
			ch.unlined = unlined
			e.serve(t, ch)
			code, out, errOut := runTL(t, e, "--all", "--since", "30d", "--raw", pattern, "--max", "0")
			got := strconv.Itoa(code) + "\n" + out + "\n" + errOut
			asked := "event-lines"
			if unlined {
				want, asked = got, "raw-lines"
			}
			if got != want {
				t.Errorf("%s: from event_lines\n%s\nfrom raw\n%s", pattern, got, want)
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

func TestLineSearch(t *testing.T) {
	const words = "W" // stands for LineWordsSQL
	for _, test := range []struct {
		pattern string
		conds   []string // of the index
		params  []string
		found   []string
		exact   bool // the index tells the lines, match is not asked
	}{
		{`"name":"Agent"`, []string{"(W LIKE {word0:String})"}, []string{"%SnameSQSagentS%"}, nil, true},
		{"kill-guard", []string{"(W LIKE {word0:String})"}, []string{"%killHguard%"}, nil, true},
		{"Модел", []string{"(hasAnyTokens(W, words.1))"}, nil, []string{"модел"}, true},
		{"удал.*модел", []string{"(hasAnyTokens(W, words.1))", "(hasAnyTokens(W, words.2))"}, nil, []string{"удал", "модел"}, false},
		{`"name":"Bash".*python`, []string{"(W LIKE {word0:String})", "(W LIKE {word1:String})"}, []string{"%SnameSQSbashS%", "%python%"}, nil, false},
		{"/usr", []string{"(W LIKE {word0:String})"}, []string{"%usr%"}, nil, false},
		{"agent|удали", []string{"(W LIKE {word0:String} OR hasAnyTokens(W, words.1))"}, []string{"%agent%"}, []string{"удали"}, false},
		{"git push|удали", []string{"(W LIKE {word0:String} AND W LIKE {word1:String} OR hasAnyTokens(W, words.1))"}, []string{"%push%", "%git%"}, []string{"удали"}, false},
		{"git push|x", nil, nil, nil, false},
		{"the six longest words are not all asked", []string{"(W LIKE {word0:String} AND W LIKE {word1:String} AND W LIKE {word2:String} AND W LIKE {word3:String})"},
			[]string{"%longest%", "%asked%", "%words%", "%all%"}, nil, false},
		{"(?-i)model", []string{"(W LIKE {word0:String})"}, []string{"%model%"}, nil, false},
		{"(?-i:MODEL)", []string{"(W LIKE {word0:String})"}, []string{"%model%"}, nil, false},
		{"(?-i)модел", []string{"(hasAnyTokens(W, words.1))"}, nil, []string{"модел"}, false},
		{"wifi", []string{"(W LIKE {word0:String})"}, []string{"%wifi%"}, nil, false}, // WİFİ has wi and U+0307
		{"^model", []string{"(W LIKE {word0:String})"}, []string{"%model%"}, nil, false},
		{"straße", []string{"(W LIKE {word0:String})"}, []string{"%stra%"}, nil, false},
		{"İstanbul", []string{"(W LIKE {word0:String})"}, []string{"%stanbul%"}, nil, false},
		{"ſtra", nil, nil, nil, false}, // a letter of another case only (?i) knows
		{"x", nil, nil, nil, false},
		{".", nil, nil, nil, false},
	} {
		s, err := newLineSearch(test.pattern)
		if err != nil {
			t.Fatal(err)
		}
		conds := slices.Clone(s.conds)
		if !test.exact {
			last := conds[len(conds)-1]
			if conds = conds[:len(conds)-1]; !strings.HasSuffix(last, "match(raw, {raw:String})") {
				t.Errorf("%s: no match among the conditions: %q", test.pattern, s.conds)
			}
		}
		for i := range conds {
			conds[i] = strings.ReplaceAll(conds[i], transcriptdb.LineWordsSQL, words)
		}
		var params []string
		for i := range test.params {
			params = append(params, tsvUnescape(s.params["word"+strconv.Itoa(i)]))
		}
		if !slices.Equal(conds, test.conds) || !slices.Equal(params, test.params) || !slices.Equal(s.found, test.found) {
			t.Errorf("%s:\n got %q %q %q\nwant %q %q %q", test.pattern, conds, params, s.found, test.conds, test.params, test.found)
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
		s, err := newLineSearch(pattern)
		if err != nil {
			t.Fatalf("%q: %v", pattern, err)
		}
		passes := passesWords(strings.Join(s.conds, " AND "), func(name string) string {
			if name == "found" {
				return chStrings(s.found)
			}
			return tsvUnescape(s.params[name])
		}, raw)
		matches := regexp.MustCompile("(?i)" + pattern).MatchString(raw)
		_, asked := s.params["raw"]
		if matches && !passes {
			t.Fatalf("%q matches %q, and the index has no such line: %q %v", pattern, raw, s.conds, s.params)
		}
		if !asked && passes != matches {
			t.Fatalf("%q does not match %q, and the index has it: %q %v", pattern, raw, s.conds, s.params)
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
