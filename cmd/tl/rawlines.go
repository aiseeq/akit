package main

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"regexp/syntax"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/internal/needles"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// event_lines holds the lines of raw that have events, with an index of their words (transcriptdb.LineWordsSQL). The
// dictionary of the index tells the words that hold a part of the pattern and so the lines match has to look at; of a
// pattern that is one word itself, in any case, it tells the very lines.

// lineSettings let the server look for a part of a word in the whole dictionary, however short the part and many the
// words it finds. A thread takes the marks of the lines found in small tasks: with those of 240 MiB a query over months
// holds 800 MiB, not 300.
var lineSettings = func() url.Values {
	s := maps.Clone(rawSettings)
	s.Set("text_index_like_min_pattern_length", "1")
	s.Set("text_index_like_max_postings_to_read", "100000000")
	s.Set("merge_tree_min_bytes_for_concurrent_read", "1")
	return s
}()

const (
	lineMinRunes = 2 // a shorter part of a word is in most words: the server would read the index and then the lines
	lineMaxParts = 4 // parts of words asked of the index: each reads the dictionary, and more reject few lines
)

// inEventLines tells whether event_lines has every line of the file that may have an event of the window: the loader
// has filled it, and none of those events is older than the rows are kept.
func (d *dbPath) inEventLines(f *dbFile) bool {
	kept := transcript.EventRetentionBoundary(d.e.now)
	return f.elFrom == 0 && (!d.opts.since.Before(kept) || !f.first.Before(kept))
}

// lineSearch is --raw over event_lines: conds hold for just the lines the pattern matches.
type lineSearch struct {
	conds  []string
	params map[string]string
	found  []string // parts of words that the dictionary is asked for by a query of its own
}

func newLineSearch(pattern string) (lineSearch, error) {
	cond, params, err := rawCondition(pattern)
	if err != nil {
		return lineSearch{}, err
	}
	s := lineSearch{params: map[string]string{}}
	parsed, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		return lineSearch{}, fmt.Errorf("--raw: %w", err)
	}
	exact := false
	if _, known := params["rawlit0"]; known { // else it has forms of letters the index does not fold, or no needle
		texts := needles.Required(parsed, utf8.RuneCountInString)
		exact = isWord(parsed, texts)
		for _, texts := range partGroups(texts) {
			either := make([]string, len(texts))
			for i, parts := range texts {
				all := make([]string, len(parts))
				for j, part := range parts {
					all[j] = s.hasPart(part)
				}
				either[i] = strings.Join(all, " AND ")
			}
			s.conds = append(s.conds, "("+strings.Join(either, " OR ")+")")
		}
	}
	switch {
	case exact:
	case len(s.conds) > 0: // the lines have the needles: a search of them before match costs more than match
		s.conds = append(s.conds, rawMatchSQL)
		s.params["raw"] = params["raw"]
	default:
		s.conds = append(s.conds, cond)
		maps.Copy(s.params, params)
	}
	return s, nil
}

// with is the WITH clause of the words that hold the parts in found, read in one pass over the dictionaries of the
// parts of the table that hold picks.
func (s *lineSearch) with(hold string) string {
	if len(s.found) == 0 {
		return ""
	}
	lists := make([]string, len(s.found))
	for i := range s.found {
		lists[i] = fmt.Sprintf("groupUniqArrayIf(token, position(token, {found:Array(String)}[%d]) > 0)", i+1)
	}
	s.params["found"] = chStrings(s.found)
	return "WITH (SELECT tuple(" + strings.Join(lists, ", ") + ") FROM mergeTreeTextIndex(currentDatabase(), event_lines, tok) " +
		"WHERE multiSearchAny(token, {found:Array(String)})" + hold + ") AS words "
}

// isWord tells a pattern that is a text in any case and nothing else, of one word: a line has it when a word of the
// line has. The words are in lower case, so of a (?-i) text they tell too many lines. So they do of a text that part of
// İ may be: it is i and U+0307 there, and no i to match.
func isWord(re *syntax.Regexp, texts [][]string) bool {
	if re.Op != syntax.OpLiteral || re.Flags&syntax.FoldCase == 0 || len(texts) != 1 || len(texts[0]) != 1 {
		return false
	}
	text := texts[0][0]
	if strings.HasSuffix(text, "i") || strings.ContainsRune(text, 0x307) {
		return false
	}
	_, whole := transcriptdb.LineWords(text)
	return whole && utf8.RuneCountInString(text) >= lineMinRunes && !strings.ContainsFunc(text, notIndexed)
}

// notIndexed reports a rune of a text in lower case that the index may have in another form.
func notIndexed(r rune) bool { return !knownCase(r) || unicode.ToLower(r) != r }

// partGroups are the groups of texts, one text of each of which every match has, as the parts of words to ask the index
// for, the longest of each text. A text without such a part makes its group useless.
func partGroups(texts [][]string) [][][]string {
	left := lineMaxParts
	var groups [][][]string
	for _, group := range texts {
		var parts [][]string
		asked := 0
		for _, text := range group {
			words := searchedWords(text)
			words = words[:min(len(words), max(1, left/len(group)))]
			if len(words) == 0 {
				break
			}
			parts = append(parts, words)
			asked += len(words)
		}
		if len(parts) == len(group) && (asked <= left || len(groups) == 0) {
			groups = append(groups, parts)
			left -= asked
		}
	}
	return groups
}

// searchedWords are the parts of words of a text that the index can be asked for, each once, the longest first.
func searchedWords(text string) []string {
	var words []string
	for _, run := range strings.FieldsFunc(text, notIndexed) {
		found, _ := transcriptdb.LineWords(run)
		words = append(words, found...)
	}
	words = slices.DeleteFunc(words, func(word string) bool { return utf8.RuneCountInString(word) < lineMinRunes })
	slices.SortFunc(words, func(a, b string) int {
		return cmp.Or(utf8.RuneCountInString(b)-utf8.RuneCountInString(a), strings.Compare(a, b))
	})
	return slices.Compact(words)
}

// hasPart is the condition that a word of the line has the part. The server looks for one of ASCII in the dictionary by
// itself; for others it is told the words.
func (s *lineSearch) hasPart(part string) string {
	if strings.IndexFunc(part, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
		name := fmt.Sprintf("word%d", len(s.params))
		s.params[name] = chString("%" + part + "%") // a word has no signs, so none of LIKE
		return fmt.Sprintf("%s LIKE {%s:String}", transcriptdb.LineWordsSQL, name)
	}
	if !slices.Contains(s.found, part) {
		s.found = append(s.found, part)
	}
	return fmt.Sprintf("hasAnyTokens(%s, words.%d)", transcriptdb.LineWordsSQL, slices.Index(s.found, part)+1)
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
	search, err := newLineSearch(d.opts.raw)
	if err != nil {
		return nil, err
	}
	with := search.with(hold)
	maps.Copy(params, search.params)
	ids := make([]uint64, len(files))
	for i, f := range files {
		ids[i] = f.id
	}
	params["files"], params["file_lines"] = chUints(ids), chUints(d.snapshotLineParams(ids, true))
	ctx := d.ctx
	if long {
		ctx = withLongRead(ctx)
	}
	// a line may be there twice
	return d.queryIn(ctx, chQuery{Name: "event-lines", Params: params, Settings: lineSettings,
		SQL: with + "SELECT file_id, groupUniqArray(line) FROM event_lines WHERE file_id IN {files:Array(UInt64)} AND " +
			strings.Join(slices.Concat(window, search.conds), " AND ") +
			" AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0)) GROUP BY file_id"})
}
