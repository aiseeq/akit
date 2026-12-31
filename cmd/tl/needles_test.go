package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
)

// serverFold is the case the search of the server is known to fold: ASCII and Cyrillic. Other letters are left as they
// are, though it folds many of them, so that a test does not rely on it.
func serverFold(s string) string {
	return strings.Map(func(r rune) rune {
		if r <= unicode.MaxASCII || 'Ѐ' <= r && r <= 'џ' {
			return unicode.ToLower(r)
		}
		return r
	}, s)
}

func serverFindsAny(raw string, needles []string) bool {
	raw = serverFold(raw)
	return slices.ContainsFunc(needles, func(needle string) bool { return strings.Contains(raw, serverFold(needle)) })
}

func passesSearches(raw string, searches [][]string) bool {
	return !slices.ContainsFunc(searches, func(needles []string) bool { return !serverFindsAny(raw, needles) })
}

func searchesOf(t *testing.T, pattern string) [][]string {
	t.Helper()
	re, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		t.Fatalf("%q: %v", pattern, err)
	}
	return rawSearches(re)
}

func TestRawSearches(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 3*rawMaxRunes)
	var words []string
	for i := range rawMaxNeedles + 1 {
		words = append(words, string(rune('a'+i))+"-word")
	}
	tests := []struct {
		name, pattern string
		want          [][]string
	}{
		{"punctuation stays in the text", `"name":"agent"`, [][]string{{`"name":"agent"`}}},
		{"an escaped quote is searched as written", `\\"id\\":7`, [][]string{{`\"id\":7`}}},
		{"an escaped letter is searched as written", `\\u043f\\u0430`, [][]string{{`\u043f\u0430`}}},
		{"angle brackets and an ampersand", `<a&b>`, [][]string{{`<a&b>`}}},
		{"branches make one group", `❓|"id":|<b>`, [][]string{{`❓`, `"id":`, `<b>`}}},
		{"branches inside a text", `"name":"(bar|main)"`, [][]string{{`"name":"bar"`, `"name":"main"`}}},
		{"an empty branch in the middle", `ab(cd|)ef`, [][]string{{`abef`, `abcdef`}}},
		{"an empty branch", `name|`, nil},
		{"an empty pattern", ``, nil},
		{"a branch without a text", `name|\d+`, nil},
		{"a branch with an optional text alone", `name|(id)?`, nil},
		{"the best text of a branch", `"id".*"number"|<name>\d+</b>`, [][]string{{`"number"`, `<name>`}}},
		{"a small class", `a[bc]d`, [][]string{{`abd`, `acd`}}},
		{"a class of the cases of one letter", `n[Oo]`, [][]string{{`no`}}},
		{"a large class cuts", `name[0-9]:id`, [][]string{{`name`}, {`:id`}}},
		{"a negated class cuts", `"name":"[^"]*","id"`, [][]string{{`"name":"`}, {`","id"`}}},
		{"any character cuts", `name.id`, [][]string{{`name`}, {`id`}}},
		{"an optional character", `"id": ?7`, [][]string{{`"id":7`, `"id": 7`}}},
		{"an optional end adds nothing", `name(:id)?`, [][]string{{`name`}}},
		{"an optional part without a text cuts", `name(\d+x)?:id`, [][]string{{`name`}, {`:id`}}},
		{"a star needs nothing", `(name)*`, nil},
		{"a star cuts", `ab(cd)*ef`, [][]string{{`ab`}, {`ef`}}},
		{"one letter is in every line", `a.*bc`, [][]string{{`bc`}}},
		{"a repeat joins both neighbours", `<(ab)+>`, [][]string{{`<ab`}, {`ab>`}}},
		{"a repeat of an inexact part", `(\dname)+`, [][]string{{`name`}}},
		{"a counted repeat", `<a{2,3}>`, [][]string{{`<aa>`, `<aaa>`}}},
		{"a counted repeat from zero", `<(name){0,2}>`, [][]string{{`<>`, `<name>`, `<namename>`}}},
		{"anchors and word boundaries", `^\bname\b:\Bid$`, [][]string{{`name:id`}}},
		{"an anchor alone", `^|\b$`, nil},
		{"flags inside the pattern", `(?i)NAME(?-i:ID)`, [][]string{{`nameid`}}},
		{"quoted text", `\Qa.b*\E`, [][]string{{`a.b*`}}},
		{"other letters cut a needle", `слово été`, [][]string{{`слово `}}},
		{"other letters alone", `né`, nil},
		{"a rune without case", `İ`, [][]string{{"İ"}}},
		{"broken bytes have no text", `name\x{FFFD}`, nil},
		{"a long text is cut", long, [][]string{{long[:rawMaxRunes]}}},
		{"as many needles as pay", strings.Join(words[1:], "|"), [][]string{words[1:]}},
		{"too many needles", strings.Join(words, "|"), nil},
		{"too many texts to join", `name (id|to|at|in|of):`, [][]string{{`name `}, {`id`, `to`, `at`, `in`, `of`}}},
		{"letters with rare forms stay in a needle", `task|Ответ`, [][]string{{`task`, `ответ`}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := searchesOf(t, tt.pattern)
			if !slices.EqualFunc(got, tt.want, func(a, b []string) bool {
				return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
			}) {
				t.Errorf("%s: needles %q, want %q", tt.pattern, got, tt.want)
			}
		})
	}
	for pattern, want := range map[string]string{
		`us.*id`:       "multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit0:Array(String)}) AND multiSearchAnyCaseInsensitiveUTF8(raw, {rawlit1:Array(String)}) AND match(raw, {raw:String})",
		`uſ.*id`:       "match(raw, {raw:String})", // the needle "us" would lose the very spelling asked for
		`u\x{17f}.*id`: "match(raw, {raw:String})",
	} {
		if cond, _, err := rawCondition(pattern); err != nil || cond != want {
			t.Errorf("%s: condition %s, %v, want %s", pattern, cond, err, want)
		}
	}
	if _, _, err := rawCondition(`a(`); err == nil {
		t.Error("a broken pattern gives no error")
	}
}

// patternGen makes random patterns and, for each, lines of JSON most of which hold a match.
type patternGen struct{ *rand.Rand }

var patternTexts = []string{`"type"`, `"skill":"`, `\\"`, `\\u043f`, `\\n`, `<b>`, `&`, `ok`, `Task`, `слово`, `Ответ:`, `❓`, `é`, `σ`, `ß`, `-`, `\.`, `7`, `a`, `K`, `s`, ` `}

func (g patternGen) pattern(depth int) string {
	pick := func(list ...string) string { return list[g.IntN(len(list))] }
	if depth == 0 || g.IntN(4) == 0 {
		if g.IntN(4) > 0 {
			return pick(patternTexts...)
		}
		return pick(`.`, `.*`, `\d`, `\w+`, `[^"]*`, `[ab]`, `[А-я]`, `[sk]`, `[^a-z]`, `\b`, `\B`, `^`, `$`, `\s?`, `\x{FFFD}`, `[:,]`, `(?-i:Ok)`, `\pL`)
	}
	sub := func() string { return g.pattern(depth - 1) }
	switch g.IntN(8) {
	case 0:
		return "(" + sub() + "|" + sub() + ")"
	case 1:
		return "(" + sub() + "|" + sub() + "|" + pick("", sub()) + ")"
	case 2:
		return "(" + sub() + ")" + pick("?", "*", "+", "??", "+?", "{2}", "{0,2}", "{1,}", "{1,3}")
	case 3:
		return "(?:" + sub() + ")"
	default:
		return sub() + sub()
	}
}

// sample is a text the regexp matches, anchors and boundaries aside, each rune in a random form of its case.
func (g patternGen) sample(re *syntax.Regexp) string {
	switch re.Op {
	case syntax.OpLiteral:
		var b strings.Builder
		for _, r := range re.Rune {
			for range g.IntN(4) {
				if re.Flags&syntax.FoldCase != 0 {
					r = unicode.SimpleFold(r)
				}
			}
			b.WriteRune(r)
		}
		return b.String()
	case syntax.OpCharClass:
		i := 2 * g.IntN(len(re.Rune)/2)
		return string(re.Rune[i] + rune(g.IntN(int(min(re.Rune[i+1]-re.Rune[i], 40))+1)))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return []string{"x", `"`, "ы", " "}[g.IntN(4)]
	case syntax.OpCapture:
		return g.sample(re.Sub[0])
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest:
		least, most := 0, 2
		if re.Op == syntax.OpPlus {
			least = 1
		} else if re.Op == syntax.OpQuest {
			most = 1
		}
		return g.repeat(re.Sub[0], least+g.IntN(most-least+1))
	case syntax.OpConcat:
		var b strings.Builder
		for _, sub := range re.Sub {
			b.WriteString(g.sample(sub))
		}
		return b.String()
	case syntax.OpAlternate:
		return g.sample(re.Sub[g.IntN(len(re.Sub))])
	}
	return ""
}

func (g patternGen) repeat(re *syntax.Regexp, n int) string {
	var b strings.Builder
	for range n {
		b.WriteString(g.sample(re))
	}
	return b.String()
}

// line puts the text in a JSON line in one of the ways a transcript holds it: as it is, as a string of the JSON with
// quotes, <>& and, at times, all of the rest escaped, or as fields of it.
func (g patternGen) line(text string) string {
	switch g.IntN(4) {
	case 0:
		return text
	case 1:
		quoted, err := json.Marshal(text)
		if err != nil {
			panic(err)
		}
		return `{"type":"user","text":` + string(quoted) + `}`
	case 2:
		return `{"text":` + strconv.QuoteToASCII(text) + `}`
	default:
		return `{"type":"user",` + text + `,"id":7}`
	}
}

// rawLines are lines without the runes the prefilter of --raw does not know.
func (g patternGen) rawLines(pattern string, n int) []string {
	return slices.DeleteFunc(g.lines(pattern, n), func(line string) bool { return strings.ContainsAny(line, rawOtherForms) })
}

func (g patternGen) lines(pattern string, n int) []string {
	re, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		panic(err)
	}
	re = re.Simplify()
	var lines []string
	for range n {
		lines = append(lines, g.line(g.sample(re)))
	}
	return append(lines, `{"type":"user"}`, "")
}

// TestRawSearchesLoseNothing: a line the pattern matches passes the prefilter, whatever the pattern and the line are.
func TestRawSearchesLoseNothing(t *testing.T) {
	t.Parallel()
	g := patternGen{rand.New(rand.NewPCG(1, 2))}
	matched, rejected, filtered := 0, 0, 0
	const patterns = 20000
	for range patterns {
		pattern := g.pattern(4)
		re, err := regexp.Compile("(?i)" + pattern)
		if err != nil {
			t.Fatal(err)
		}
		searches := searchesOf(t, pattern)
		if len(searches) > 0 {
			filtered++
		}
		for _, raw := range g.rawLines(pattern, 8) {
			match, passes := re.MatchString(raw), passesSearches(raw, searches)
			if match {
				matched++
			}
			if !passes {
				rejected++
			}
			if match && !passes {
				t.Fatalf("lost: pattern %q, line %q, searches %s", pattern, raw, fmt.Sprintf("%+v", searches))
			}
		}
	}
	t.Logf("%d patterns, %d with needles, %d lines matched, %d rejected", patterns, filtered, matched, rejected)
	if matched < 2*patterns || filtered < patterns/3 || rejected < patterns/2 {
		t.Errorf("the test proves little: %d patterns with needles, %d lines matched, %d rejected", filtered, matched, rejected)
	}
}

// asGrepSees is a text for a pattern: without other forms of a letter in the pattern, those of the text are letters that
// nothing matches. The Kelvin sign is k in hay.
func asGrepSees(text, pattern string) string {
	if strings.ContainsAny(pattern, rawOtherForms) {
		return text
	}
	return strings.Map(func(r rune) rune {
		if r != '\u212a' && strings.ContainsRune(rawOtherForms, r) {
			return 'ƻ'
		}
		return r
	}, text)
}

// TestGrepPrefilterLosesNothing is the same of --grep over hay, where the rare forms of a letter pass for a pattern that
// has one. A condition without match, of a pattern that is a text, holds just where the pattern matches.
func TestGrepPrefilterLosesNothing(t *testing.T) {
	t.Parallel()
	g := patternGen{rand.New(rand.NewPCG(5, 6))}
	matched, rejected, rare, exact := 0, 0, 0, 0
	const patterns = 4000
	for n := range patterns {
		pattern := g.pattern(4)
		if n%4 == 0 { // a piece of a text that the pattern matches, as it is
			text := []rune(g.lines(pattern, 1)[0])
			from := g.IntN(len(text) + 1)
			pattern = regexp.QuoteMeta(string(text[from:min(len(text), from+1+g.IntN(6))]))
		}
		re := regexp.MustCompile("(?i)" + pattern)
		cond, params, err := grepCondition(pattern, n%8 < 4)
		if err != nil {
			t.Fatal(err)
		}
		passes := serverPrefilter(t, cond, func(name string) string { return params[name] })
		for _, text := range g.lines(pattern, 8) {
			text = " " + text // of an event without who
			match, pass := re.MatchString(text), passes(lowerUTF8(text))
			if pass != match && re.MatchString(asGrepSees(text, pattern)) {
				t.Fatalf("lost: pattern %q, text %q, %s %q", pattern, text, cond, params)
			}
			if !strings.Contains(cond, "match(") {
				if exact++; pass && !match {
					t.Fatalf("added: pattern %q, text %q, %s %q", pattern, text, cond, params)
				}
			}
			if !pass {
				rejected++
			}
			if match {
				matched++
				if strings.ContainsAny(text, rawOtherForms) {
					rare++
				}
			}
		}
	}
	if matched < 2*patterns || rejected < patterns/2 || rare < patterns/10 || exact < patterns {
		t.Errorf("the test proves little: %d texts matched, %d of them with a rare form, %d rejected, %d without match", matched, rare, rejected, exact)
	}
}

// TestGrepConditionPrefersTheIndex: a condition reads hay only where the index answers nothing, and asks nothing twice.
func TestGrepConditionPrefersTheIndex(t *testing.T) {
	t.Parallel()
	const (
		has   = "hasAllTokens(hay, {hay0_%d:Array(String)})"
		match = " AND match(concat(who, ' ', text), {grep:String})"
	)
	short := func(choice int) string { return fmt.Sprintf(hayTokensSQL, fmt.Sprintf("hay0_%d", choice)) }
	alone := " OR " + fmt.Sprintf(hayShortSQL, "hay0_0") + ")"
	for pattern, want := range map[string][]string{
		`build failed`:     {"(" + has + ") AND (hay LIKE {like:String})", "bui uil ild"},
		`Err`:              {"(" + has + ")", "err"},
		`Er`:               {"(" + short(0) + ")", ""},
		` r`:               {"(" + short(0) + alone, ""},
		`r`:                {"(" + short(0) + alone, ""},
		`ſecret`:           {"(" + has + ")" + match, "ecr cre ret"},
		`\x{FFFD}`:         {match[len(" AND "):], ""}, // a rune that also stands for bytes that are none
		`İ`:                {match[len(" AND "):], ""},
		`bid`:              {"(" + has + ")", "bid"},
		`hobbi`:            {"(" + has + ")" + match, "hob bbi"}, // hay has İ as i and a mark
		`ab.*x`:            {"(" + short(0) + ")" + match, ""},
		`ab.*error`:        {"(" + has + ")" + match, "err ror"},
		`a.*b`:             {"(hay LIKE {hay0_0:String})" + match, ""},
		`error.*:`:         {"(" + has + ")" + match, "err rro ror"},
		`ab|error`:         {"(" + short(0) + " OR " + strings.Replace(has, "%d", "1", 1) + ")" + match, ""},
		`x-(ab|abc|error)`: {"(" + has + " OR " + has + ")" + match, "x-a -ab"},
		`task`:             {"(" + has + ") AND (hay LIKE {like:String})", "tas ask"},
		`Тест`:             {"(" + has + ") AND (hay LIKE {like:String})", "тес ест"},
		`Tſ`:               {"(hay LIKE {hay0_0:String})" + match, ""},
		`(Астра|вода).*(мера|цена)`:   {"(" + has + " OR " + has + ") AND (" + strings.ReplaceAll(has+" OR "+has, "hay0", "hay1") + ")" + match, "аст стр тра"},
		`paper.*tale-supper|zebra.*x`: {"(" + has + " OR " + has + ")" + match, "tal upp"}, // of two equal longest pieces the text with more trigrams
	} {
		cond, params, err := grepCondition(pattern, true)
		if err != nil {
			t.Fatal(err)
		}
		whole := want[0]
		for i := range 4 {
			whole = strings.Replace(whole, "%d", strconv.Itoa(i%2), 1)
		}
		if cond != whole {
			t.Errorf("%q: %s, want %s", pattern, cond, whole)
		}
		if few, _, _ := grepCondition(pattern, false); strings.Contains(few, "mergeTreeTextIndex") || strings.Contains(cond, "mergeTreeTextIndex") && !strings.Contains(few, "hay LIKE {hay0_") {
			t.Errorf("%q over few events: %s", pattern, few)
		}
		tokens := chArray(params["hay0_0"])
		for token := range strings.FieldsSeq(want[1]) {
			if !slices.Contains(tokens, token) {
				t.Errorf("%q: no token %q in %q", pattern, token, tokens)
			}
		}
	}
}

// TestKeepsBad: a line that is not JSON counts under --grep when it may hold a match, however it is escaped.
func TestKeepsBad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern, line string
		want          bool
	}{
		{`say "yes`, `{"text":"say \"YES`, true},
		{"say\nyes", `{"text":"say\nYes`, true},
		{`say (yes|no)`, `{"text":"say No`, true},
		{`say (yes|no)`, `{"text":"say it`, false},
		{`say (yes)?`, `{"text":"say it`, true},
		{`task`, "{\"text\":\"TA\u017fK", true},
		{`limit 50%`, `{"used":49.6`, true}, // the event has the number rounded and the word added
		{`say.*50`, `{"used":49.6`, false},
		{`.*`, `{`, true},
	} {
		f, err := newFilter(options{grep: tc.pattern})
		if err != nil {
			t.Fatal(err)
		}
		if got := f.keepsBad([]byte(tc.line)); got != tc.want {
			t.Errorf("%q over %q: %v, want %v", tc.pattern, tc.line, got, tc.want)
		}
	}
}

// TestLiveRawCondition asks the server the same: match alone and match after the prefilter answer with the same lines.
func TestLiveRawCondition(t *testing.T) {
	c := liveDB(t)
	g := patternGen{rand.New(rand.NewPCG(3, 4))}
	matched := 0
	for range 300 {
		pattern := g.pattern(4)
		cond, params, err := rawCondition(pattern)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, line := range g.rawLines(pattern, 40) {
			long := strings.Repeat("ab, ", 2000) // the server searches long and short lines in different ways
			lines = append(lines, line, long+line+long)
		}
		params["lines"] = chStrings(lines)
		rows, err := c.SelectTSV(t.Context(), chQuery{Name: "test-rawcondition", Params: params,
			SQL: "SELECT countIf(match(raw, {raw:String})), countIf(" + cond + ") FROM (SELECT arrayJoin({lines:Array(String)}) AS raw)"})
		if err != nil {
			t.Fatalf("%q: %v", pattern, err)
		}
		if rows[0][0] != rows[0][1] {
			t.Errorf("pattern %q: %s lines, %s after the prefilter %q", pattern, rows[0][0], rows[0][1], params)
		}
		n, _ := strconv.Atoi(rows[0][0])
		matched += n
	}
	if matched < 1000 {
		t.Errorf("the test proves little: %d lines matched", matched)
	}
}

// TestManyEvents: the dictionary of the index on hay is asked for a wide search alone.
func TestManyEvents(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		lines        []uint64
		since, until time.Time
		want         bool
	}{
		{[]uint64{900_000, 200_000}, now.AddDate(0, 0, -30), time.Time{}, true},
		{[]uint64{900_000, 200_000}, time.Time{}, time.Time{}, true},
		{[]uint64{900_000, 200_000}, now.AddDate(0, 0, -2), time.Time{}, false},
		{[]uint64{900_000, 200_000}, now.AddDate(0, 0, -30), now.AddDate(0, 0, -28), false},
		{[]uint64{900_000}, now.AddDate(0, 0, -30), time.Time{}, false},
		{nil, time.Time{}, time.Time{}, false},
	} {
		if got := manyEvents(options{since: tc.since, until: tc.until}, tc.lines); got != tc.want {
			t.Errorf("%v from %v to %v: %t", tc.lines, tc.since, tc.until, got)
		}
	}
}
