package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/internal/needles"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// event_lines holds the lines of raw that have events, with an index of their words (transcriptdb.LineWordsSQL) and one
// of the places where two words meet (transcriptdb.LinePairsSQL). A pattern of several words is looked up in the second
// as it is. For a part of a word the dictionary of the first tells the words that hold it. So match looks at few lines,
// and at none when the pattern is a text that the index tells whole.

// lineSettings let the server look for a part of a word in the whole dictionary, however short the part and many the
// words it finds. A thread takes the marks of the lines found in small tasks: with those of 240 MiB a query over months
// holds 800 MiB, not 300. The words of a dictionary that the query lists make it long.
var lineSettings = func() url.Values {
	s := maps.Clone(rawSettings)
	s.Set("text_index_like_min_pattern_length", "1")
	s.Set("text_index_like_max_postings_to_read", "100000000")
	s.Set("merge_tree_min_bytes_for_concurrent_read", "1")
	s.Set("max_query_size", "16777216")
	return s
}()

const (
	lineMinRunes = 3     // of a part of a word the server looks for by itself: a shorter one is in millions of words
	lineMinFound = 2     // of a part the dictionary is asked for: the answer tells when there are too many words
	lineMaxParts = 4     // parts of words asked of the index: each reads the dictionary, and more reject few lines
	lineMaxPairs = 8     // tokens of the index of pairs asked for one text
	lineMaxFound = 10000 // words the index is asked for by name: more take longer than reading the lines
)

// inEventLines tells whether event_lines has every line of the file that may have an event of the window: the loader
// has filled it, and none of those events is older than the rows are kept.
func (d *dbPath) inEventLines(f *dbFile) bool {
	kept := transcript.EventRetentionBoundary(d.e.now)
	return f.elFrom == 0 && (!d.opts.since.Before(kept) || !f.first.Before(kept))
}

// lineSearch is --raw over event_lines: the lines the pattern matches have one text of every group, and match, unless
// the index tells the very lines.
type lineSearch struct {
	groups [][]lineText
	exact  bool   // of one group of one text: the lines with it are those the pattern matches
	all    string // the condition for when the index is of no use
	params map[string]string
	// parts of words and of pairs that the dictionaries are asked for by a query of its own
	asked map[lineIndex][]string
	found map[lineIndex]map[string]foundTokens // the answers
}

// foundTokens are the tokens that hold a part, as an array of SQL; list is empty when there are more than lineMaxFound.
type foundTokens struct {
	count int
	list  string
}

type lineIndex string

const (
	wordIndex lineIndex = "tok"
	pairIndex lineIndex = "pair"
)

func (x lineIndex) sql() string {
	if x == pairIndex {
		return transcriptdb.LinePairsSQL
	}
	return transcriptdb.LineWordsSQL
}

// lineText is what the index is asked of one text: all of it holds for a line that has the text.
type lineText struct {
	pairs []string // tokens of the index of pairs
	parts []linePart
}

type linePart struct {
	index lineIndex
	text  string
	like  bool // the server looks through the dictionary by itself; else the query lists the tokens
}

// newLineSearch reads the pattern; pairs says that the table has the index of pairs.
func newLineSearch(pattern string, pairs bool) (*lineSearch, error) {
	cond, params, err := rawCondition(pattern)
	if err != nil {
		return nil, err
	}
	parsed, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("--raw: %w", err)
	}
	s := &lineSearch{all: cond, params: params, asked: map[lineIndex][]string{}, found: map[lineIndex]map[string]foundTokens{}}
	if _, known := params["rawlit0"]; !known { // it has forms of letters the index does not fold, or no needle
		return s, nil
	}
	texts := needles.Required(parsed, utf8.RuneCountInString)
	literal := isLiteral(parsed, texts)
	if literal && !strings.Contains(texts[0][0], "i") { // İ is an i to a search in any case, not to match
		s.all = "positionCaseInsensitiveUTF8(raw, {text:String}) > 0"
		s.params["text"] = chString(texts[0][0])
	}
	s.groups = lineGroups(texts, pairs)
	s.exact = literal && len(s.groups) == 1 && indexTellsWhole(texts[0][0], s.groups[0][0])
	for _, group := range s.groups {
		for _, text := range group {
			for _, part := range text.parts {
				if !part.like && !slices.Contains(s.asked[part.index], part.text) {
					s.asked[part.index] = append(s.asked[part.index], part.text)
				}
			}
		}
	}
	return s, nil
}

// isLiteral tells a pattern that is one text in any case and nothing else, with no letter the index may have in another
// form. A text that part of İ may be is no such one: it is i and U+0307 in the index, and no i to match.
func isLiteral(re *syntax.Regexp, texts [][]string) bool {
	if re.Op != syntax.OpLiteral || re.Flags&syntax.FoldCase == 0 || len(texts) != 1 || len(texts[0]) != 1 {
		return false
	}
	text := texts[0][0]
	return !strings.HasSuffix(text, "i") && !strings.ContainsRune(text, 0x307) && !strings.ContainsFunc(text, notIndexed)
}

// indexTellsWhole says that a line has the text when the index has what it is asked for.
func indexTellsWhole(text string, asked lineText) bool {
	if len(asked.pairs)+len(asked.parts) != 1 {
		return false
	}
	if len(asked.pairs) == 1 || asked.parts[0].index == pairIndex {
		_, whole := transcriptdb.LinePairs(text)
		return whole
	}
	_, whole := transcriptdb.LineWords(text)
	return whole
}

func (s *lineSearch) usesPairs() bool {
	return slices.ContainsFunc(s.groups, func(group []lineText) bool {
		return slices.ContainsFunc(group, func(text lineText) bool {
			return len(text.pairs) > 0 || slices.ContainsFunc(text.parts, func(part linePart) bool { return part.index == pairIndex })
		})
	})
}

// notIndexed reports a rune of a text in lower case that the index may have in another form.
func notIndexed(r rune) bool { return !knownCase(r) || unicode.ToLower(r) != r }

// lineGroups are the groups of texts, one text of each of which every match has, as what the index is asked for. A text
// the index cannot be asked for makes its group useless.
func lineGroups(texts [][]string, pairs bool) [][]lineText {
	left := lineMaxParts
	var groups [][]lineText
	for _, group := range texts {
		var asked []lineText
		parts := 0
		for _, text := range group {
			one := askedOf(text, pairs, max(1, left/len(group)))
			if len(one.pairs)+len(one.parts) == 0 {
				break
			}
			asked = append(asked, one)
			parts += len(one.parts)
		}
		if len(asked) == len(group) && (parts <= left || len(groups) == 0) {
			groups = append(groups, asked)
			left -= parts
		}
	}
	return groups
}

// askedOf chooses what to ask of a text: the tokens of its pairs, which cost no look through a dictionary; else a part
// of one, when a word at its end is a single character; else at most limit parts of its words, the longest.
func askedOf(text string, pairs bool, limit int) lineText {
	var asked lineText
	var words []string
	for _, run := range strings.FieldsFunc(text, notIndexed) {
		found, _ := transcriptdb.LineWords(run)
		words = append(words, found...)
		if !pairs {
			continue
		}
		tokens, _ := transcriptdb.LinePairs(run)
		for _, pair := range tokens {
			if !pair.Part {
				asked.pairs = append(asked.pairs, pair.Token)
			} else {
				asked.parts = append(asked.parts, linePart{index: pairIndex, text: pair.Token})
			}
		}
	}
	slices.Sort(asked.pairs)
	if asked.pairs = slices.Compact(asked.pairs); len(asked.pairs) > 0 {
		return lineText{pairs: asked.pairs[:min(len(asked.pairs), lineMaxPairs)]}
	}
	if len(asked.parts) > 0 {
		return lineText{parts: asked.parts[:1]}
	}
	byLength := func(a, b string) int {
		return cmp.Or(utf8.RuneCountInString(b)-utf8.RuneCountInString(a), strings.Compare(a, b))
	}
	slices.SortFunc(words, byLength)
	for _, word := range slices.Compact(words) {
		// the server looks only for ASCII in the dictionary by itself; of others it is told the words
		ascii := strings.IndexFunc(word, func(r rune) bool { return r >= utf8.RuneSelf }) < 0
		if n := utf8.RuneCountInString(word); len(asked.parts) < limit && (n >= lineMinRunes || !ascii && n >= lineMinFound) {
			asked.parts = append(asked.parts, linePart{index: wordIndex, text: word, like: ascii})
		}
	}
	return asked
}

// conds are the conditions for the lines of the pattern, after the answers of the dictionaries.
func (s *lineSearch) conds() []string {
	var conds []string
	for _, group := range s.groups {
		either := make([]string, 0, len(group))
		for _, text := range group {
			if cond := s.textCond(text); cond != "" {
				either = append(either, cond)
			}
		}
		if len(either) == len(group) {
			conds = append(conds, "("+strings.Join(either, " OR ")+")")
		}
	}
	switch {
	case len(conds) == 0:
		return []string{s.all}
	case s.exact:
		return conds
	}
	return append(conds, rawMatchSQL) // the lines have the needles: a search of them before match costs more than match
}

// textCond is the condition that the index has what is asked of a text; empty when too many tokens hold every part.
func (s *lineSearch) textCond(text lineText) string {
	var all []string
	if len(text.pairs) > 0 {
		all = append(all, fmt.Sprintf("hasAllTokens(%s, %s)", pairIndex.sql(), chStrings(text.pairs)))
	}
	for _, part := range text.parts {
		if part.like {
			all = append(all, fmt.Sprintf("%s LIKE %s", part.index.sql(), transcriptdb.Quote("%"+part.text+"%"))) // a word has no signs, so none of LIKE
			continue
		}
		switch tokens := s.found[part.index][part.text]; {
		case tokens.count == 0:
			return "0"
		case tokens.count <= lineMaxFound:
			all = append(all, fmt.Sprintf("hasAnyTokens(%s, %s)", part.index.sql(), tokens.list))
		}
	}
	return strings.Join(all, " AND ")
}

// partsOf is the condition on part_name of the parts with lines of the window: the name begins with the Monday of the
// week of the lines.
func partsOf(since, until time.Time) string {
	monday := func(t time.Time) string {
		t = t.UTC()
		return t.AddDate(0, 0, -(int(t.Weekday())+6)%7).Format("20060102")
	}
	cond := " AND part_name >= '" + monday(since) + "'"
	if !until.IsZero() {
		cond += " AND part_name < '" + monday(until.AddDate(0, 0, 7)) + "'"
	}
	return cond
}

// hasLinePairs tells whether every row of event_lines is in the index of pairs: a loader builds it for a table that was
// there before for hours, and tells when it is done. A part of the table without it is absent from the dictionary.
func (d *dbPath) hasLinePairs(ctx context.Context) (bool, error) {
	rows, err := d.queryIn(ctx, chQuery{Name: "event-lines-index", Params: map[string]string{"built": chString(transcriptdb.LinePairsBuilt)},
		SQL: "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'event_lines' AND comment = {built:String}"})
	if err != nil {
		return false, err
	}
	return len(rows) == 1 && len(rows[0]) == 1 && rows[0][0] == "1", nil
}

// findTokens asks the dictionary of the index, that of the parts of the table that hold picks, for the tokens that
// hold what the search needs of it.
func (d *dbPath) findTokens(ctx context.Context, s *lineSearch, index lineIndex, hold string) error {
	asked := s.asked[index]
	if len(asked) == 0 {
		return nil
	}
	lists, counts := make([]string, len(asked)), make([]string, len(asked))
	for i := range asked {
		lists[i] = fmt.Sprintf("groupUniqArrayIf(%d)(token, position(token, {found:Array(String)}[%d]) > 0) AS list%d", lineMaxFound+1, i+1, i)
		counts[i] = fmt.Sprintf("length(list%[1]d), if(length(list%[1]d) > %[2]d, '', toString(list%[1]d))", i, lineMaxFound)
	}
	rows, err := d.queryIn(ctx, chQuery{Name: "event-lines-" + string(index), Params: map[string]string{"found": chStrings(asked)}, Settings: lineSettings,
		SQL: "SELECT " + strings.Join(counts, ", ") + " FROM (SELECT " + strings.Join(lists, ", ") +
			" FROM mergeTreeTextIndex(currentDatabase(), event_lines, " + string(index) + ") WHERE multiSearchAny(token, {found:Array(String)})" + hold + ")"})
	if err != nil {
		return err
	}
	if len(rows) != 1 || len(rows[0]) != 2*len(asked) {
		return fmt.Errorf("event-lines-%s: %d rows, want one of %d fields", index, len(rows), 2*len(asked))
	}
	s.found[index] = map[string]foundTokens{}
	for i, part := range asked {
		count, err := strconv.Atoi(rows[0][2*i])
		if err != nil {
			return fmt.Errorf("event-lines-%s: %w", index, err)
		}
		s.found[index][part] = foundTokens{count: count, list: rows[0][2*i+1]}
	}
	return nil
}

// readEventLines gives the lines of the files --raw matched, as rows of raw_lines.
func (d *dbPath) readEventLines(files []*dbFile, long bool) ([][]string, error) {
	hold := ""
	var window []string
	params := map[string]string{}
	if !d.opts.since.IsZero() { // the conditions of eventFilter
		var err error
		opts := d.opts
		opts.grep = ""
		if window, err = eventFilter(opts, params); err != nil {
			return nil, err
		}
		hold = partsOf(d.opts.since, d.opts.until)
	}
	ctx := d.ctx
	if long {
		ctx = withLongRead(ctx)
	}
	search, err := newLineSearch(d.opts.raw, true)
	if err != nil {
		return nil, err
	}
	if search.usesPairs() {
		built, err := d.hasLinePairs(ctx)
		if err != nil {
			return nil, err
		}
		if !built {
			if search, err = newLineSearch(d.opts.raw, false); err != nil {
				return nil, err
			}
		}
	}
	for _, index := range []lineIndex{pairIndex, wordIndex} {
		if err := d.findTokens(ctx, search, index, hold); err != nil {
			return nil, err
		}
	}
	maps.Copy(params, search.params)
	ids := make([]uint64, len(files))
	for i, f := range files {
		ids[i] = f.id
	}
	params["files"], params["file_lines"] = chUints(ids), chUints(d.snapshotLineParams(ids, true))
	// a line may be there twice
	return d.queryIn(ctx, chQuery{Name: "event-lines", Params: params, Settings: lineSettings,
		SQL: "SELECT file_id, groupUniqArray(line) FROM event_lines WHERE file_id IN {files:Array(UInt64)} AND " +
			strings.Join(slices.Concat(window, search.conds()), " AND ") +
			" AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0)) GROUP BY file_id"})
}
