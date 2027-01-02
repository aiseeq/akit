package main

import (
	"bufio"
	"fmt"
	"io"
	"iter"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/internal/needles"
	"github.com/aiseeq/akit/v2/transcript"
)

// hit — событие с его файлом.
type hit struct {
	src source
	ev  transcript.Event
	// cut, when set, is the text of the listing line already cut to its width: the database path gets only the
	// start of a long text.
	cut *string
}

type result struct {
	hits        []hit
	list        *storedList     // the events in place of hits, for a listing without a limit
	unlisted    int             // matched events before hits that the query left out
	countedFrom time.Time       // unlisted has none before it; zero: it has them all
	raw         rawSummary      // --raw: what matched beyond the listed events
	waits       []time.Duration // --wait: ожидания вывода команд
	waitRows    []waitSample
	names       map[string]string // path → имя сессии
	linkIDs     map[string]string // path → id of its links, for the transcripts the answer names (linkedSources)
	liveErr     error             // registry records not read: links may coincide with their names
	files       int
	unloaded    []string // ids of the transcripts left out: the database has no line of them yet
	bad         int      // строк, которые не разобрать, по всем файлам
	// firstBad — первая из них с id файла, чтобы было куда смотреть.
	firstBad error
}

// filter — отбор событий одного файла: роль, время, поиск и окрестность найденного.
type filter struct {
	opts  options
	rawRE *regexp.Regexp
	texts [][]string // --grep: what every match has (needles.Required)
}

func newFilter(opts options) (*filter, error) {
	f := &filter{opts: opts}
	if opts.raw != "" {
		re, err := regexp.Compile("(?i)" + opts.raw)
		if err != nil {
			return nil, fmt.Errorf("--raw: %w", err)
		}
		f.rawRE = re
	}
	if opts.grep == "" {
		return f, nil
	}
	parsed, err := syntax.Parse("(?i)"+opts.grep, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("--grep: %w", err)
	}
	if opts.context == 0 {
		f.texts = needles.Required(parsed, utf8.RuneCountInString)
	}
	return f, nil
}

// keepsBad tells whether a line that is not JSON may hold what --grep and --raw look for. It has no event to match
// --grep with, so the words of the texts of a match are searched in it one by one: the punctuation between them may be
// escaped there or come from the event.
func (f *filter) keepsBad(raw []byte) bool {
	if f.rawRE != nil && !f.rawRE.Match(raw) {
		return false
	}
	line, synthetic := strings.Map(needles.Fold, string(raw)), strings.Map(needles.Fold, transcript.SyntheticText())
	holds := func(text string) bool {
		for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
			// a number may be rounded in the event, and the words of an event itself are not in the line
			if !strings.Contains(line, word) && !strings.Contains(synthetic, word) && strings.IndexFunc(word, unicode.IsNumber) < 0 {
				return false
			}
		}
		return true
	}
	return !slices.ContainsFunc(f.texts, func(group []string) bool { return !slices.ContainsFunc(group, holds) })
}

func (f *filter) inWindow(ev transcript.Event) bool {
	return f.inTimeWindow(ev) && f.opts.roles[ev.Role]
}

func (f *filter) inTimeWindow(ev transcript.Event) bool {
	if !f.opts.since.IsZero() && ev.Time.Before(f.opts.since) {
		return false
	}
	return f.opts.until.IsZero() || !ev.Time.After(f.opts.until)
}

// rawSummary is what --raw matched beyond the listed events: the lines whose events in the window and --grep are
// all of roles --role hides (hidden, of the roles); err is why the database could not count it.
type rawSummary struct {
	hidden int
	roles  []transcript.Role
	since  time.Time // from when it is counted when not from the start of the window
	err    error
}

// notes is the part of the summary line about it.
func (s rawSummary) notes(now time.Time) string {
	if s.hidden == 0 {
		return ""
	}
	roles := make([]string, len(s.roles))
	for i, role := range s.roles {
		roles[i] = string(role)
	}
	since := ""
	if !s.since.IsZero() {
		since = " since " + windowTime(s.since.Local(), now)
	}
	return fmt.Sprintf("; %d line(s)%s matched --raw only in hidden roles (%s): --role all", s.hidden, since, strings.Join(roles, ", "))
}

// problem is the part of the summary line about a count that failed.
func (s rawSummary) problem() string {
	if s.err == nil {
		return ""
	}
	problem := s.err.Error()
	if len(problem) > 120 {
		problem = problem[:117] + "..."
	}
	return "; raw summary unavailable: " + problem
}

// trackWaits is what the tracker finds in the wait events of one file.
func (f *filter) trackWaits(events []cachedWaitEvent, wt *waitTracker) ([]time.Duration, []waitSample) {
	for i := range events {
		if !f.opts.waitAll && !f.cachedWaitEventInWindow(&events[i]) {
			continue
		}
		wt.cachedEvent(events[i])
	}
	return wt.waits, f.waitRowsInWindow(wt.waitRows)
}

func (f *filter) cachedWaitEventInWindow(event *cachedWaitEvent) bool {
	text := ""
	if event.Role == transcript.Cmd {
		text = event.Command
	}
	return f.inWindow(transcript.Event{
		Role: event.Role, Text: text, Time: event.Time, CallID: event.CallID, Line: event.Line,
		MessageID: event.MessageID, Who: event.Who, Sidechain: event.Sidechain,
	})
}

func (f *filter) waitRowsInWindow(rows []waitSample) []waitSample {
	if !f.opts.waitAll {
		return rows
	}
	selected := make([]waitSample, 0, len(rows))
	for _, row := range rows {
		if f.inWindow(transcript.Event{Role: transcript.Cmd, Time: row.At}) {
			selected = append(selected, row)
		}
	}
	return selected
}

// problems — что не прочиталось, для итоговой строки: события оттуда в ответ не вошли.
func (res result) problems() string {
	s := res.raw.problem()
	if res.bad > 0 {
		s += fmt.Sprintf("; %d unparsable line(s) skipped, first: %v", res.bad, res.firstBad)
	}
	if len(res.unloaded) > 0 {
		s += fmt.Sprintf("; %d transcript(s) without lines in the database yet left out: %s", len(res.unloaded), strings.Join(res.unloaded, " "))
	}
	if res.liveErr != nil {
		s += fmt.Sprintf("; live session names partly read: %v", res.liveErr)
	}
	return s
}

// listedHits are the events the answer shows: the last --max of them; --usage counts them all.
func listedHits(hits []hit, opts options) []hit {
	if opts.usage || opts.max <= 0 || len(hits) <= opts.max {
		return hits
	}
	return hits[len(hits)-opts.max:]
}

// found is the number of the events the answer has, shown or not.
func (r result) found() int {
	if r.list != nil {
		return r.list.total
	}
	return len(r.hits)
}

// shown is the number of the events the answer shows, the last of those found.
func (r result) shown(opts options) int {
	if r.list == nil {
		return len(listedHits(r.hits, opts))
	}
	if opts.max == 0 {
		return r.list.total
	}
	return min(opts.max, r.list.total)
}

// shownHits are the events the answer shows, without the texts when they are not in memory.
func (r result) shownHits(opts options) iter.Seq[*hit] {
	if r.list == nil {
		return eachHit(listedHits(r.hits, opts))
	}
	return func(yield func(*hit) bool) {
		for _, i := range r.list.order[r.list.total-r.shown(opts):] {
			h := r.list.hit(r.list.row(int(i)))
			if !yield(&h) {
				return
			}
		}
	}
}

func eachHit(hits []hit) iter.Seq[*hit] {
	return func(yield func(*hit) bool) {
		for i := range hits {
			if !yield(&hits[i]) {
				return
			}
		}
	}
}

// listedParentPath is the transcript the header of a subagent names as its parent.
func listedParentPath(src source) string {
	return strings.TrimSuffix(filepath.Dir(src.Path), string(filepath.Separator)+"subagents") + ".jsonl"
}

// linkedSources are the transcripts the answer names by a link id: those of the shown events, the parents of the
// subagents among them and firstBad, the path of the first unparsable line, empty when there is none. --json names none.
func linkedSources(shown iter.Seq[*hit], firstBad string, opts options) []source {
	if opts.json {
		return nil
	}
	var linked []source
	seen := map[string]bool{}
	add := func(src source) {
		if !seen[src.Path] {
			seen[src.Path] = true
			linked = append(linked, src)
		}
	}
	for h := range shown {
		src := h.src
		add(src)
		if src.ParentID != "" && !opts.usage {
			parent := listedParentPath(src)
			add(source{Path: parent, ID: parent})
		}
	}
	if firstBad != "" {
		add(source{Path: firstBad, ID: firstBad})
	}
	return linked
}

// earlier is the part of the summary line about the events before the shown ones.
func (r result) earlier(shown int, now time.Time) string {
	skipped := r.unlisted + r.found() - shown
	if skipped == 0 && r.countedFrom.IsZero() {
		return ""
	}
	before := ""
	if !r.countedFrom.IsZero() {
		before = " and those before " + windowTime(r.countedFrom.Local(), now) + ", not counted"
	}
	return fmt.Sprintf("; %d earlier not shown%s (--since, --grep or --max 0)", skipped, before)
}

// report prints the events, one line each; the id of a session or subagent stands before its first event, so that the
// first lines of the output hold events and not a list of ids. The path of a transcript is printed for the sessions
// that were named; a search over all of them leaves it out: tl ID prints it.
func report(res result, opts options, e env, w io.Writer) (int, error) {
	if held, ok := w.(*heldOutput); ok && res.list != nil {
		held.whole = true // nothing of the answer is asked of the database any more
	}
	buffered := bufio.NewWriterSize(w, 64<<10)
	defer buffered.Flush()
	w = buffered
	total := res.shown(opts)
	if total == 0 {
		fmt.Fprintf(w, "tl: no events in %d transcript(s)%s%s%s\n", res.files, windowNote(opts, e), res.raw.notes(e.now), res.problems())
		return exitNone, nil
	}
	seen := map[string]bool{}
	header := func(h *hit) {
		if seen[h.src.Path] {
			return
		}
		seen[h.src.Path] = true
		id := res.linkIDs[h.src.Path]
		path := " " + tilde(h.src.Path, e.home)
		if opts.all {
			path = ""
		}
		if h.src.ParentID != "" {
			parentPath := listedParentPath(h.src)
			parentName := res.names[parentPath]
			if parentName != "" {
				parentName = " " + parentName
			}
			description := ""
			if h.src.Description != "" {
				description = fmt.Sprintf(" %q", h.src.Description)
			}
			fmt.Fprintf(w, "== %s sub of %s%s%s%s\n", id, res.linkIDs[parentPath], parentName, description, path)
			return
		}
		name := res.names[h.src.Path]
		if name != "" {
			name = " " + name
		}
		if h.src.ID != h.src.Path {
			fmt.Fprintf(w, "== %s%s%s\n", id, name, path)
		}
	}
	hits := listedHits(res.hits, opts)
	cuts := maskedShorts(hits, opts.width)
	for i := range total {
		var h hit
		if res.list != nil {
			var err error
			if h, err = res.list.printed(res.list.total - total + i); err != nil {
				return 0, err
			}
		} else if h = hits[i]; h.cut == nil && cuts != nil {
			h.cut = &cuts[i]
		}
		header(&h)
		h.src.ID = res.linkIDs[h.src.Path]
		writeHitLine(w, &h, opts.width)
	}
	zone, _ := e.now.Zone()
	summary := fmt.Sprintf("tl: %d event(s), times %s", total, zone)
	fmt.Fprintln(w, summary+res.earlier(total, e.now)+res.raw.notes(e.now)+res.problems()+"; full event: tl <id:line>")
	return 0, nil
}

func writeHitLine(w io.Writer, h *hit, width int) {
	who := ""
	if h.ev.Who != "" {
		who = strings.TrimSpace(h.ev.Who+" "+h.ev.Subtype) + ": "
	}
	text := ""
	if h.cut != nil {
		text = *h.cut
	} else {
		text = maskedShort(h.ev.Shown(), width)
	}
	fmt.Fprintf(w, "%s %s:%d %s %s%s\n",
		h.ev.Time.Local().Format("02.01 15:04:05"), h.src.ID, h.ev.Line, h.ev.Role, who, text)
}

// parallelHits is the shortest listing whose texts are masked and cut on all processors: masking is most of the
// time of a long listing, and the texts do not depend on each other.
const parallelHits = 256

// maskedShorts are maskedShort of the texts of hits without a cut, in their order, worked out on all processors;
// nil for a short listing, which writeHitLine cuts itself.
func maskedShorts(hits []hit, width int) []string {
	if len(hits) < parallelHits {
		return nil
	}
	cuts := make([]string, len(hits))
	eachParallel(len(hits), func(i int) {
		if hits[i].cut == nil {
			cuts[i] = maskedShort(hits[i].ev.Shown(), width)
		}
	})
	return cuts
}

// eachParallel calls do for 0..n-1 on all processors, in batches; it returns once every call is over.
func eachParallel(n int, do func(i int)) {
	const batch = 64
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), n/batch+1) {
		wg.Go(func() {
			for {
				from := int(next.Add(batch)) - batch
				if from >= n {
					return
				}
				for i := from; i < min(from+batch, n); i++ {
					do(i)
				}
			}
		})
	}
	wg.Wait()
}

// maskWindow is how far past the cut the text is masked first: a secret that
// starts before the cut keeps its prefix and context in the masked part.
const maskWindow = 512

// maskedShort cuts text to width like transcript.Short after masking it, so a
// cut inside a secret does not leave a piece the mask no longer recognizes.
// Only the start of a long text is masked: the rest is not shown. Masking shrinks
// secrets to short labels, so the window grows until its masked form still runs
// maskWindow past the cut; a key cut by the window's end then stays out of sight.
// The hidden count is of the masked text: of the whole text once it is all masked.
func maskedShort(text string, width int) string {
	if width <= 0 {
		flat, _ := flatten(text, -1)
		return flat
	}
	// a listing shows the start of a long text: its first widening is flattened, the rest only counted
	start, total := flatten(text, textCut(width))
	if total <= width {
		return start
	}
	if cut, ok := maskedCut(start, total, width); ok {
		return cut
	}
	flat, _ := flatten(text, -1)
	cut, _ := maskedCut(flat, total, width)
	return cut
}

// flatten is transcript.Short(text, 0) in one pass: its first limit characters (all of it when limit < 0) and the
// count of all of them. Spaces are unicode.IsSpace, trimmed at both ends; a run of them between two words is one
// space, with " ⏎" before it for each line break in the run.
func flatten(text string, limit int) (string, int) {
	var b strings.Builder
	if limit < 0 {
		b.Grow(len(text))
	} else {
		b.Grow(min(len(text), 4*limit))
	}
	total, breaks, gap := 0, 0, false
	put := func(s string, n int) {
		if limit < 0 || total+n <= limit {
			b.WriteString(s)
		} else if total < limit {
			b.WriteString(string([]rune(s)[:limit-total]))
		}
		total += n
	}
	putGap := func() {
		put(" ", 1)
		for range breaks {
			put("⏎ ", 2)
		}
		gap, breaks = false, 0
	}
	word, words := 0, 0 // the start of the current word and its characters so far
	for i := 0; i < len(text); {
		r, size := rune(text[i]), 1
		if r >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(text[i:])
		}
		if !unicode.IsSpace(r) {
			if words == 0 && gap {
				putGap()
			}
			if words == 0 {
				word = i
			}
			words++
			i += size
			continue
		}
		if words > 0 {
			put(text[word:i], words)
			words = 0
		}
		if total > 0 {
			gap = true
			if r == '\n' {
				breaks++
			}
		}
		i += size
	}
	if words > 0 {
		put(text[word:], words)
	}
	return b.String(), total
}

// maskedCut is the cut of maskedShort for a flattened text of total runes known by its start; false — the start is
// too short for the cut, the whole text is needed. It counts runes in place: a byte that is not UTF-8 is a rune
// and is cut as U+FFFD, as a conversion to []rune and back has it; masking a valid text leaves it valid.
func maskedCut(start string, total, width int) (string, bool) {
	if !utf8.ValidString(start) {
		start = string([]rune(start))
	}
	n := min(total, width+maskWindow)
	for {
		end, ok := runeEnd(start, n)
		if !ok {
			return "", false
		}
		masked, _ := hide(start[:end])
		m := utf8.RuneCountInString(masked)
		if n == total && m <= width {
			return masked, true
		}
		if n == total || m >= width+maskWindow {
			cut, _ := runeEnd(masked, width)
			return masked[:cut] + fmt.Sprintf("…(+%d)", m-width+total-n), true
		}
		n = min(total, 2*n)
	}
}

// runeEnd is the byte offset in s after its first n runes; false — s has fewer.
func runeEnd(s string, n int) (int, bool) {
	i := 0
	for range n {
		if i >= len(s) {
			return 0, false
		}
		if s[i] < utf8.RuneSelf {
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return i, true
}

// windowTime is a bound of the window as the answer names it: with the year when it is not the current one.
func windowTime(t, now time.Time) string {
	if t.Year() != now.In(t.Location()).Year() {
		return t.Format("02.01.2006 15:04")
	}
	return t.Format("02.01 15:04")
}

func windowNote(opts options, e env) string {
	var parts []string
	if !opts.since.IsZero() {
		parts = append(parts, "since "+windowTime(opts.since.Local(), e.now))
	} else if opts.all {
		parts = append(parts, "since "+windowTime(e.now.Add(-sinceDefault), e.now)+" (default)")
	}
	if !opts.until.IsZero() {
		parts = append(parts, "until "+windowTime(opts.until.Local(), e.now))
	}
	if opts.grep != "" {
		parts = append(parts, fmt.Sprintf("grep %q", opts.grep))
	}
	if opts.raw != "" {
		parts = append(parts, fmt.Sprintf("raw %q", opts.raw))
	}
	roles := make([]string, 0, len(opts.roles))
	for _, r := range transcript.Roles {
		if opts.roles[r] {
			roles = append(roles, string(r))
		}
	}
	parts = append(parts, "roles "+strings.Join(roles, ","))
	return " (" + strings.Join(parts, ", ") + ")"
}

func tilde(path, home string) string {
	if rest, ok := strings.CutPrefix(path, home+"/"); ok {
		return "~/" + rest
	}
	return path
}

// maskEventText sees the complete event, including any embedded line breaks.
func maskEventText(text string) string {
	masked, _ := hide(text)
	return masked
}
