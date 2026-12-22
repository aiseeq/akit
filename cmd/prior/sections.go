package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/proc"
)

// Потолки раздела механизмов: строк на раздел и совпавших строк на карточку.
const (
	maxCardLines = 40
	hitsPerCard  = 3
)

// inventoryWait — страховка от зависшей сверки карточек: её бюджет (1 с) проверяется между пересборками, а не внутри.
const inventoryWait = 5 * time.Second

// card — карточка механизма и её совпадения со словами.
type card struct {
	file, title, what, status string
	named                     bool // слово совпало с именем файла карточки
	words                     int  // сколько разных слов совпало
	hits                      []cardHit
}

type cardHit struct {
	weight int // число совпавших слов, ручная часть «Важно знать» — +10
	text   string
}

func (c card) score() int {
	s := c.words*100 + min(len(c.hits), 99)
	if c.named {
		s += 1000
	}
	return s
}

func (c card) fresh() bool { return strings.Contains(c.status, "актуальна") }

// mechanisms — карточки наших инструментов. Сначала сверка со штампами источников: устаревшее пересобирается или
// помечается «УСТАРЕЛА», так что выдача не врёт о свежести. Порядок: совпало имя карточки, потом больше разных слов,
// потом больше строк. На карточку — заголовок со строкой «Что», статус, если не актуальна, и до 3 совпавших строк:
// сначала из ручной части «Важно знать», потом с большим числом разных слов.
func mechanisms(w io.Writer, q query, s paths) {
	syncCards(w, s.inventory)
	files, err := filepath.Glob(filepath.Join(s.mechanisms, "*.md"))
	if err != nil {
		slog.Debug("карточки механизмов не перечислились", "path", s.mechanisms, "error", err)
		fmt.Fprintln(w, "(нет карточек)")
		return
	}
	if len(files) == 0 {
		readMechanismCards(w, files, q)
		fmt.Fprintln(w, "(нет карточек)")
		return
	}
	cards := readMechanismCards(w, files, q)
	if len(cards) == 0 {
		fmt.Fprintln(w, "(нет)")
		return
	}
	sort.SliceStable(cards, func(i, j int) bool { return cards[i].score() > cards[j].score() })
	out := 0
	var rest []string
	for _, c := range cards {
		n := 1 + min(len(c.hits), hitsPerCard)
		if !c.fresh() {
			n++
		}
		if out+n > maxCardLines {
			rest = append(rest, c.file)
			continue
		}
		head := c.file + ":1:" + strings.TrimPrefix(c.title, "# ")
		if c.what != "" {
			head += " | " + c.what
		}
		fmt.Fprintln(w, cut(head))
		if !c.fresh() {
			fmt.Fprintln(w, cut("  "+c.status))
		}
		for _, h := range bestHits(c.hits) {
			fmt.Fprintln(w, cut(h.text))
		}
		out += n
	}
	if len(rest) > 0 {
		fmt.Fprintln(w, cut(fmt.Sprintf("(ещё %d карточек - сузьте слова: %s)", len(rest), strings.Join(rest, ", "))))
	}
}

func readMechanismCards(w io.Writer, files []string, q query) []card {
	lock, err := lockMechanismCache()
	if err != nil {
		logCacheError(err)
		return readMechanismCardsFromFiles(w, files, q)
	}
	defer func() {
		logCacheError(syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
		logCacheError(lock.Close())
	}()

	cache := loadMechanismCache()
	updated := false
	active := make(map[string]mechanismCached, len(files))
	var cards []card
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(w, "(карточка не прочиталась: %s: %v)\n", f, err)
			}
			updated = updated || len(cache.Files[f].Data) != 0
			continue
		}
		cached := cache.Files[f]
		data := cached.Data
		if !mechanismFingerprintMatches(info, cached.Fingerprint) {
			data, err = readFileRaw(f)
			updated = true
			if err == nil && info.Mode().IsRegular() {
				active[f] = mechanismCached{Fingerprint: instructionFingerprint(info), Data: bytes.Clone(data)}
			}
		} else {
			active[f] = cached
		}
		var c card
		if err == nil {
			c, err = readCardData(f, q, data)
		}
		if err != nil {
			fmt.Fprintf(w, "(%v)\n", err)
			continue
		}
		if c.words > 0 {
			cards = append(cards, c)
		}
	}
	if len(active) != len(cache.Files) {
		updated = true
	}
	cache.Files = active
	if updated {
		logCacheError(saveJSONCache(cachePath(mechanismCacheName), "mechanism cache", cache))
	}
	return cards
}

const mechanismCacheName = "mechanisms-v1.json"
const mechanismCacheVersion = 2

type mechanismCache struct {
	Version int                        `json:"version"`
	Files   map[string]mechanismCached `json:"files"`
}

type mechanismCached struct {
	Fingerprint instructionCached `json:"fingerprint"`
	Data        []byte            `json:"data"`
}

func mechanismFingerprintMatches(info os.FileInfo, cached instructionCached) bool {
	if info == nil || !info.Mode().IsRegular() {
		return false
	}
	device, inode, identityOK := fileIdentity(info)
	stat, statOK := info.Sys().(*syscall.Stat_t)
	if !identityOK || !statOK {
		return false
	}
	changeTime := stat.Ctim.Sec*1e9 + stat.Ctim.Nsec
	return cached.Size == info.Size() && cached.ModTime == info.ModTime().UnixNano() &&
		cached.ChangeTime == changeTime && cached.Device == device && cached.Inode == inode
}

func instructionFingerprint(info os.FileInfo) instructionCached {
	device, inode, _ := fileIdentity(info)
	stat, _ := info.Sys().(*syscall.Stat_t)
	changeTime := int64(0)
	if stat != nil {
		changeTime = stat.Ctim.Sec*1e9 + stat.Ctim.Nsec
	}
	return instructionCached{Size: info.Size(), ModTime: info.ModTime().UnixNano(), ChangeTime: changeTime, Device: device, Inode: inode}
}

func lockMechanismCache() (*os.File, error) {
	path := cachePath("mechanisms.lock")
	if path == "" {
		return nil, errors.New("mechanism cache path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), cacheDirMode); err != nil {
		return nil, fmt.Errorf("create mechanism cache directory: %w", err)
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open mechanism cache lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, errors.Join(fmt.Errorf("lock mechanism cache: %w", err), lock.Close())
	}
	return lock, nil
}

func loadMechanismCache() mechanismCache {
	cache := mechanismCache{Version: mechanismCacheVersion, Files: make(map[string]mechanismCached)}
	data, err := os.ReadFile(cachePath(mechanismCacheName))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logCacheError(fmt.Errorf("read mechanism cache: %w", err))
		}
		return cache
	}
	if err := json.Unmarshal(data, &cache); err != nil || cache.Version != mechanismCacheVersion || cache.Files == nil {
		logCacheError(errors.Join(fmt.Errorf("mechanism cache is invalid"), err))
		return mechanismCache{Version: mechanismCacheVersion, Files: make(map[string]mechanismCached)}
	}
	return cache
}

func readMechanismCardsFromFiles(w io.Writer, files []string, q query) []card {
	var cards []card
	for _, f := range files {
		data, err := readFileRaw(f)
		var c card
		if err == nil {
			c, err = readCardData(f, q, data)
		}
		if err != nil {
			fmt.Fprintf(w, "(%v)\n", err)
			continue
		}
		if c.words > 0 {
			cards = append(cards, c)
		}
	}
	return cards
}

// syncCards — сверка карточек программой разбора inventory; молчит, если всё свежо.
func syncCards(w io.Writer, inventory string) {
	if _, err := os.Stat(inventory); err != nil {
		fmt.Fprintf(w, "(карточки не сверены с источниками: %v)\n", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), inventoryWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, inventory, "-mechanisms", "-budget", "1s", "-q")
	if err := proc.CancelByStop(cmd, time.Second, syscall.SIGTERM); err != nil {
		fmt.Fprintf(w, "(сверка карточек не запущена: %v)\n", err)
		return
	}
	out, err := cmd.CombinedOutput()
	for l := range strings.Lines(string(out)) {
		fmt.Fprintln(w, cut(strings.TrimSuffix(l, "\n")))
	}
	if err != nil {
		fmt.Fprintf(w, "(сверка карточек упала или не уложилась в %s - статусы ниже могут отставать: %v)\n", inventoryWait, err)
	}
}

// readCardData разбирает карточку: первая строка — заголовок, «Статус:», «Что:», ручная часть после «## Важно знать».
func readCardData(path string, q query, data []byte) (card, error) {
	c := card{file: filepath.Base(path)}
	seen := make([]bool, len(q.words))
	for i := range q.words {
		if q.matchWord(i, c.file) {
			seen[i], c.named = true, true
		}
	}
	manual := 0
	for i, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		switch {
		case i == 0:
			c.title = l
			continue
		case strings.HasPrefix(l, "<!--"):
			continue
		case strings.HasPrefix(l, "Статус: "):
			c.status = l
			continue
		case l == "## Важно знать":
			manual = 10
			continue
		}
		isWhat := strings.HasPrefix(l, "Что: ")
		if isWhat {
			c.what = l
		}
		hit := 0
		folded := foldText(l)
		for j := range q.words {
			if q.matchWordFolded(j, l, folded) {
				seen[j] = true
				hit++
			}
		}
		if hit > 0 && !isWhat {
			c.hits = append(c.hits, cardHit{weight: hit + manual, text: fmt.Sprintf("%s:%d:%s", c.file, i+1, l)})
		}
	}
	for _, s := range seen {
		if s {
			c.words++
		}
	}
	return c, nil
}

// bestHits — до трёх строк с наибольшим весом, при равном — раньше в карточке.
func bestHits(hits []cardHit) []cardHit {
	best := make([]cardHit, len(hits))
	copy(best, hits)
	sort.SliceStable(best, func(i, j int) bool { return best[i].weight > best[j].weight })
	return best[:min(len(best), hitsPerCard)]
}

// maxRuns — сколько отчётов ночного разбора показывать, свежие сверху.
const maxRuns = 10

const maxRunsPerDay = 3

type runMatch struct {
	file int
	path string
	line string
	day  string
}

// runs — отчёты ночного разбора с совпадением: путь от runs и первая совпавшая строка.
func runs(w io.Writer, q query, dir string) {
	files, walkErrors := runMarkdownFiles(dir)
	for _, err := range walkErrors {
		fmt.Fprintf(w, "(%v)\n", err)
	}
	slices.SortFunc(files, func(a, b string) int { return strings.Compare(b, a) }) // newest first; paths are unique

	results := searchRunFiles(q, files, dir)
	matches := runMatches(w, dir, files, results)
	selected, shown := selectRuns(matches)
	for i, m := range matches {
		if selected[i] {
			fmt.Fprintf(w, "%s: %s\n", strings.TrimPrefix(m.path, dir+"/"), cut(m.line))
		}
	}
	if shown == 0 {
		fmt.Fprintln(w, "(нет)")
		return
	}
	if omitted := len(matches) - shown; omitted > 0 {
		fmt.Fprintf(w, "… ещё %d с совпадением, старейший: %s\n", omitted, oldestOmitted(matches, selected, dir))
	}
}

func runMatches(w io.Writer, dir string, files []string, results []runFileResult) []runMatch {
	var matches []runMatch
	prefix := dir + string(filepath.Separator)
	for i, f := range files {
		line, err := results[i].line, results[i].err
		if err != nil {
			fmt.Fprintf(w, "(%v)\n", err)
			continue
		}
		if line == "" && !results[i].deferred {
			continue
		}
		rel, ok := strings.CutPrefix(f, prefix)
		if !ok {
			rel, err = filepath.Rel(dir, f)
			if err != nil {
				fmt.Fprintf(w, "(путь отчёта не вычислился: %v)\n", err)
				continue
			}
		}
		day, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		matches = append(matches, runMatch{file: i, path: f, line: line, day: day})
	}
	return matches
}

// runMarkdownFiles lists reports without sorting every directory. The result is sorted once by runs;
// non-Markdown entries are inspected only as directory entries, never statted or opened as files.
func runMarkdownFiles(root string) ([]string, []error) {
	if files, ok, err := loadRunTree(root); err != nil {
		return nil, []error{err}
	} else if ok {
		return files, nil
	}
	files, dirs, walkErrors := scanRunTreeSnapshot(root)
	if len(walkErrors) == 0 {
		saveRunTreeSnapshot(root, files, dirs)
	}
	return files, walkErrors
}

func scanRunMarkdownFiles(root string) ([]string, []error) {
	files, _, errs := scanRunTreeSnapshot(root)
	return files, errs
}

// matchRunFiles читает отчёты параллельно, сохраняя результаты в порядке входного списка.
func matchRunFiles(q query, files []string, filter []runNeedle) []runFileResult {
	results := make([]runFileResult, len(files))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(len(files), runtime.GOMAXPROCS(0), 4) {
		workers.Go(func() {
			for i := range jobs {
				results[i].line, results[i].err = firstMatchFiltered(q, files[i], filter)
			}
		})
	}
	for i := range files {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	return results
}

type runFileResult struct {
	deferred bool // exact match whose first line has not been loaded
	line     string
	err      error
}

func selectRuns(matches []runMatch) ([]bool, int) {
	selected := make([]bool, len(matches))
	perDay := make(map[string]int)
	shown := 0
	for i, m := range matches {
		if shown == maxRuns {
			break
		}
		if perDay[m.day] < maxRunsPerDay {
			selected[i] = true
			perDay[m.day]++
			shown++
		}
	}
	for i := range matches {
		if shown == maxRuns {
			break
		}
		if !selected[i] {
			selected[i] = true
			shown++
		}
	}
	return selected, shown
}

func oldestOmitted(matches []runMatch, selected []bool, dir string) string {
	for i := len(matches) - 1; i >= 0; i-- {
		if !selected[i] {
			return strings.TrimPrefix(matches[i].path, dir+"/")
		}
	}
	return ""
}

// firstMatch — первая строка файла со словом, пусто — нет такой.
func firstMatch(q query, path string) (string, error) {
	return firstMatchFiltered(q, path, nil)
}

func firstMatchFiltered(q query, path string, filter []runNeedle) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("отчёт не прочитался: %w", err)
	}
	return firstMatchDataFiltered(q, data, filter), nil
}

func firstMatchDataFiltered(q query, data []byte, filter []runNeedle) string {
	if filter == nil {
		filter = q.runs
	}
	// Only lines the scanner cannot rule out are folded, one at a time into a reused buffer, and the scan
	// stops at the first match.
	scanner, scan := q.scannerFor(filter)
	var folded []byte
	for at := 0; at < len(data); {
		if scan {
			next, ok := scanner.nextLine(data, at)
			if !ok {
				return ""
			}
			at = next
		}
		end := bytes.IndexByte(data[at:], '\n')
		if end < 0 {
			end = len(data) - at
		}
		line := data[at : at+end]
		var match bool
		match, folded = firstMatchLineFolded(q, line, filter, folded[:0])
		if match {
			return string(line)
		}
		if at+end == len(data) {
			break
		}
		at += end + 1
	}
	return ""
}

// firstMatchLineFolded reports whether line matches q; buf is scratch space for the folded line and is returned for reuse.
func firstMatchLineFolded(q query, line []byte, filter []runNeedle, buf []byte) (bool, []byte) {
	if q.literalOnly {
		buf = appendFold(buf, line)
		for _, literal := range q.literals {
			if literal == "" || bytes.Contains(buf, []byte(literal)) {
				return true, buf
			}
		}
		return false, buf
	}
	if len(filter) > 0 && !runMayMatchASCII(line, filter) {
		return false, buf
	}
	if len(filter) > 0 {
		buf = appendFold(buf, line)
		if !runMayMatchBytes(buf, filter) {
			return false, buf
		}
	}
	return q.any.Match(line), buf
}

// maxReplies — сколько совпавших реплик показывать.
const maxReplies = 8

// replyHeader — заголовок блока журнала реплик: время UTC и сессия claude, по ним находится строка транскрипта.
var replyHeader = regexp.MustCompile(`(?m)^### (\S+Z) .* · claude ([0-9a-f]{8})[0-9a-f-]*$`)

// replyHit — блок журнала реплик с совпадением: фраза агента «в ответ на», совпавшие строки пользователя (или первая
// строка ответа, если совпала только фраза агента) и сколько разных слов темы нашлось во всём блоке.
type replyHit struct {
	head, ctx string
	lines     []string
	words     int
}

// replyBlocks — блоки журнала, где совпало хоть что-то: один блок - одно место в выводе, даже если совпали и фраза
// агента, и ответ.
func replyBlocks(data string, q query) []replyHit {
	return replyBlocksOf(data, []byte(data), q)
}

// replyBlocksOf is replyBlocks for a journal held both as text and as raw, the same bytes, so that the caller
// that already has both does not copy the journal again.
func replyBlocksOf(data string, raw []byte, q query) []replyHit {
	var hits []replyHit
	var cur replyHit
	first, matched := "", false
	seen := make([]bool, len(q.words))
	flush := func() {
		if matched {
			if len(cur.lines) == 0 && first != "" {
				cur.lines = []string{first}
			}
			hits = append(hits, cur)
		}
		cur, first, matched = replyHit{}, "", false
		clear(seen)
	}
	lines := newReplyLineFilter(q, raw)
	at := 0
	for l := range strings.Lines(data) {
		lineAt := at
		at += len(l)
		l = strings.TrimSuffix(l, "\n")
		if strings.HasPrefix(l, "### ") {
			flush()
			cur.head = l
			continue
		}
		ctx := strings.HasPrefix(l, "в ответ на: ")
		if ctx {
			cur.ctx = l
		} else if first == "" && l != "" {
			first = l
		}
		if !lines.mayMatch(lineAt) {
			continue // the line cannot pass q.runs, so matchAnyFolded would reject it
		}
		folded := foldText(l)
		if !q.matchAnyFolded(l, folded) {
			continue
		}
		matched = true
		for i := range q.words {
			if !seen[i] && q.matchWordFolded(i, l, folded) {
				seen[i] = true
				cur.words++
			}
		}
		if !ctx {
			cur.lines = append(cur.lines, l)
		}
	}
	flush()
	return hits
}

// replyLineFilter tells which journal lines may pass q.runs, by the line scanner; without a scanner every line may.
type replyLineFilter struct {
	scanner   *lineScanner
	scan      bool
	raw       []byte
	candidate int // start of the next line the scanner cannot rule out; -1: none left, -2: not searched
}

func newReplyLineFilter(q query, raw []byte) *replyLineFilter {
	scanner, scan := q.scannerFor(q.runs)
	return &replyLineFilter{scanner: scanner, scan: scan, raw: raw, candidate: -2}
}

// mayMatch reports whether the line starting at lineAt may pass q.runs. Lines are asked in increasing order.
func (f *replyLineFilter) mayMatch(lineAt int) bool {
	if !f.scan {
		return true
	}
	if f.candidate == -2 || f.candidate >= 0 && f.candidate < lineAt {
		next, ok := f.scanner.nextLine(f.raw, lineAt)
		f.candidate = next
		if !ok {
			f.candidate = -1
		}
	}
	return f.candidate == lineAt
}

func addDatabaseReplyTranscripts(hits []replyHit, transcripts map[string][]string) {
	if activePriorDB == nil {
		return
	}
	var missing []string
	seen := make(map[string]struct{})
	for _, h := range hits {
		m := replyHeader.FindStringSubmatch(h.head)
		if m == nil || len(transcripts[m[2]]) != 0 {
			continue
		}
		if _, ok := seen[m[2]]; !ok {
			seen[m[2]] = struct{}{}
			missing = append(missing, m[2])
		}
	}
	if len(missing) == 0 {
		return
	}
	paths, err := activePriorDB.replyPaths(missing)
	if err != nil {
		fmt.Fprintf(activePriorDB.stderr, "prior: database: %v; reading files instead\n", err)
		activePriorDB = nil
		return
	}
	for id, path := range paths {
		transcripts[id] = append(transcripts[id], path...)
	}
}

// replies — реплики пользователя из журнала, который дописывает программа разбора daydigest: заголовок блока, «в ответ на»
// (последняя фраза агента) и сама строка.
func replies(w io.Writer, q query, s paths) {
	if err := exec.Command(s.daydigest, "-log", s.replies).Run(); err != nil {
		fmt.Fprintf(w, "(daydigest не дописал журнал - он может отставать: %v)\n", err)
	}
	hits, full, err := indexedReplyBlocks(s.replies, q)
	if err != nil {
		fmt.Fprintf(w, "(нет журнала: %v)\n", err)
		return
	}
	if len(hits) == 0 {
		fmt.Fprintln(w, "(нет)")
		if activePriorDB != nil {
			activePriorDB.fresh() // запуск на базе: строка свежести и без находок, как у tl
		}
		return
	}
	if len(hits) > maxReplies {
		fmt.Fprintf(w, "(совпадений %d, ниже %d с наибольшим числом слов темы в блоке (вопрос агента и ответ), при равенстве - свежие: нужного нет - сузьте слова)\n", len(hits), maxReplies)
		hits = topReplies(hits)
	}
	transcripts := indexTranscripts(s.projects)
	addDatabaseReplyTranscripts(hits, transcripts)
	if activePriorDB == nil && full != nil {
		prewarmReplyTranscripts(s.replies, string(full), transcripts)
	}
	refs := make(map[string]string)
	needlesByPath := make(map[string]map[string]struct{})
	for _, h := range hits {
		m := replyHeader.FindStringSubmatch(h.head)
		if m == nil {
			continue
		}
		files := transcripts[m[2]]
		if len(files) != 1 {
			continue
		}
		_, needle, err := replyNeedle(m[1])
		if err != nil {
			logCacheError(err)
			continue
		}
		if needlesByPath[files[0]] == nil {
			needlesByPath[files[0]] = make(map[string]struct{})
		}
		needlesByPath[files[0]][needle] = struct{}{}
		refs[h.head] = needle
	}
	lineIndexes, lineErrors := replyLineIndexes(needlesByPath)
	for _, h := range hits {
		ref, err := replyRefFromLines(h.head, transcripts, refs, lineIndexes, lineErrors)
		if err != nil {
			ref = " · tl: " + err.Error()
		}
		fmt.Fprintln(w, h.head+ref)
		if h.ctx != "" {
			fmt.Fprintln(w, "  "+cut(h.ctx))
		}
		for _, l := range h.lines {
			fmt.Fprintln(w, "  "+cut(l))
		}
	}
}

// replyLineIndexes — номера строк реплик в транскриптах. По умолчанию их ищет база; чего она не нашла (строка
// ещё не загружена, транскрипта в базе нет), то и ошибку запроса - сканом файла, как без базы.
func replyLineIndexes(needlesByPath map[string]map[string]struct{}) (map[string]map[string]int, map[string]error) {
	lineIndexes := make(map[string]map[string]int, len(needlesByPath))
	lineErrors := make(map[string]error, len(needlesByPath))
	scan := needlesByPath
	if activePriorDB != nil {
		found, err := activePriorDB.timestampLines(needlesByPath)
		if err != nil {
			fmt.Fprintf(activePriorDB.stderr, "prior: database: %v; reading files instead\n", err)
			activePriorDB = nil
		} else {
			activePriorDB.fresh()
			scan = make(map[string]map[string]struct{})
			for path, needles := range needlesByPath {
				lineIndexes[path], scan[path] = splitFound(needles, found[path])
			}
		}
	}
	for path, needles := range scan {
		if len(needles) == 0 {
			continue
		}
		allLines, err := transcriptTimestampLines(path, needles)
		if err != nil {
			lineErrors[path] = err
			continue
		}
		if lineIndexes[path] == nil {
			lineIndexes[path] = make(map[string]int, len(needles))
		}
		for needle := range needles {
			lineIndexes[path][needle] = allLines[needle]
		}
	}
	return lineIndexes, lineErrors
}

// splitFound — номера строк иголок, которые нашла база, и иголки, которые остаётся искать в файле.
func splitFound(needles map[string]struct{}, found map[string]int) (map[string]int, map[string]struct{}) {
	lines := make(map[string]int, len(needles))
	missing := make(map[string]struct{})
	for needle := range needles {
		if n := found[needle]; n > 0 {
			lines[needle] = n
		} else {
			missing[needle] = struct{}{}
		}
	}
	return lines, missing
}

// topReplies — maxReplies блоков с наибольшим числом разных слов темы во фразе агента и ответе вместе, при равенстве -
// поздние; печатаются в порядке журнала. Иначе последние по времени вытесняли старый ответ, где слов темы больше;
// счёт по блоку целиком держит короткий ответ «да» на вопрос агента ровно по теме.
func topReplies(hits []replyHit) []replyHit {
	order := make([]int, len(hits))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		if hits[order[a]].words != hits[order[b]].words {
			return hits[order[a]].words > hits[order[b]].words
		}
		return order[a] > order[b]
	})
	keep := order[:maxReplies]
	sort.Ints(keep)
	top := make([]replyHit, 0, maxReplies)
	for _, i := range keep {
		top = append(top, hits[i])
	}
	return top
}

func prewarmReplyTranscripts(repliesPath, data string, transcripts transcriptIndex) {
	source, err := os.Open(repliesPath)
	if err != nil {
		logCacheError(err)
		return
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		logCacheError(err)
		return
	}
	device, inode, identityOK := fileIdentity(info)
	if !identityOK || !info.Mode().IsRegular() || int64(len(data)) != info.Size() {
		return
	}
	start, completeEnd, skip := replyPrewarmRange(repliesPath, data, source, info, device, inode)
	if skip {
		return
	}
	if !canWritePriorCache() {
		return
	}
	needlesByPath := replyTranscriptNeedles(data[start:completeEnd], transcripts)
	for path, needles := range needlesByPath {
		if _, err := transcriptTimestampLines(path, needles); err != nil {
			logCacheError(err)
		}
	}
	if endInfo, statErr := source.Stat(); statErr == nil && endInfo.Size() == int64(len(data)) &&
		endInfo.ModTime().Equal(info.ModTime()) && sameFileIdentity(endInfo, device, inode) {
		endPathInfo, pathErr := os.Stat(repliesPath)
		prefixHash, hashErr := filePrefixHash(source, completeEnd)
		if pathErr != nil || hashErr != nil || !os.SameFile(info, endPathInfo) {
			logCacheError(errors.Join(pathErr, hashErr))
			return
		}
		next := replyPrewarmCache{
			Path: repliesPath, Size: endInfo.Size(), ModTime: endInfo.ModTime().UnixNano(), Device: device, Inode: inode,
			ScannedBytes: completeEnd, PrefixHash: prefixHash,
		}
		logCacheError(saveReplyPrewarmCache(next))
	}
}

func replyPrewarmRange(path, data string, source *os.File, info os.FileInfo, device, inode uint64) (start, end int64, skip bool) {
	cache, valid, err := loadReplyPrewarmCache()
	logCacheError(err)
	identityValid := valid && replyPrewarmIdentityValid(path, source, cache, device, inode)
	if identityValid && cache.Size == info.Size() && cache.ModTime == info.ModTime().UnixNano() {
		return 0, 0, true
	}
	if identityValid && cache.Size < info.Size() && cache.ScannedBytes <= int64(len(data)) {
		start = cache.ScannedBytes
	}
	end = int64(strings.LastIndexByte(data, '\n') + 1)
	if start > end || end > int64(len(data)) {
		start, end = 0, int64(len(data))
	}
	return start, end, false
}

func replyPrewarmIdentityValid(path string, source *os.File, cache replyPrewarmCache, device, inode uint64) bool {
	if cache.Path != path || cache.Device != device || cache.Inode != inode {
		return false
	}
	prefix, err := filePrefixHash(source, cache.ScannedBytes)
	return err == nil && bytes.Equal(prefix, cache.PrefixHash)
}

// replyNeedle — время реплики из заголовка журнала, как его пишет транскрипт (UTC, миллисекунды), и поле с ним, по
// которому ищется строка транскрипта.
func replyNeedle(head string) (stamp, needle string, err error) {
	at, err := time.Parse(time.RFC3339Nano, head)
	if err != nil {
		return "", "", fmt.Errorf("время %s не разобралось: %w", head, err)
	}
	stamp = at.UTC().Format("2006-01-02T15:04:05.000Z")
	return stamp, `"timestamp":"` + stamp + `"`, nil
}

func replyTranscriptNeedles(segment string, transcripts transcriptIndex) map[string]map[string]struct{} {
	needlesByPath := make(map[string]map[string]struct{})
	for _, match := range replyHeader.FindAllStringSubmatch(segment, -1) {
		files := transcripts[match[2]]
		if len(files) != 1 {
			continue
		}
		_, needle, err := replyNeedle(match[1])
		if err != nil {
			logCacheError(err)
			continue
		}
		if needlesByPath[files[0]] == nil {
			needlesByPath[files[0]] = make(map[string]struct{})
		}
		needlesByPath[files[0]][needle] = struct{}{}
	}
	return needlesByPath
}

type transcriptIndex map[string][]string

// indexTranscripts walks project directories once per prior call. The old per-reply glob reopened every
// project directory for each of up to eight references.
func indexTranscripts(projects string) transcriptIndex {
	index := make(transcriptIndex)
	projectsDirs, err := os.ReadDir(projects)
	if err != nil { //nolint:silent-error-handling // The previous filepath.Glob returned zero matches for an unreadable root.
		return index
	}
	for _, project := range projectsDirs {
		path := filepath.Join(projects, project.Name())
		files, err := os.ReadDir(path)
		if err != nil { //nolint:silent-error-handling // filepath.Glob skipped unreadable project directories.
			continue // filepath.Glob ignored unreadable project directories too.
		}
		for _, file := range files {
			name := file.Name()
			if len(name) >= 8 && filepath.Ext(name) == ".jsonl" {
				index[name[:8]] = append(index[name[:8]], filepath.Join(path, name))
			}
		}
	}
	return index
}

func replyRefFromLines(head string, transcripts transcriptIndex, needles map[string]string, indexes map[string]map[string]int, indexErrors map[string]error) (string, error) {
	m := replyHeader.FindStringSubmatch(head)
	if m == nil {
		return "", nil
	}
	files := transcripts[m[2]]
	if len(files) != 1 {
		return "", fmt.Errorf("транскриптов сессии %s найдено %d", m[2], len(files))
	}
	stamp, _, err := replyNeedle(m[1])
	if err != nil {
		return "", err
	}
	needle, ok := needles[head]
	if !ok {
		return "", fmt.Errorf("строки с %s в транскрипте нет", stamp)
	}
	if err := indexErrors[files[0]]; err != nil {
		return "", err
	}
	if n := indexes[files[0]][needle]; n > 0 {
		return fmt.Sprintf(" · tl %s:%d", m[2], n), nil
	}
	return "", fmt.Errorf("строки с %s в транскрипте нет", strings.TrimSuffix(strings.TrimPrefix(needle, `"timestamp":"`), `"`))
}

// lineWith — номер первой строки файла (с 1), где есть needle; 0 - нет такой. Читает потоком: строки транскрипта
// бывают в мегабайты.
func lineWith(path string, needle []byte) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("транскрипт не открылся: %w", err)
	}
	defer f.Close()
	lines, err := lineWithAnyStream(f, [][]byte{needle})
	return lines[string(needle)], err
}

var transcriptScanAfterLineHook func(string, int64)

func transcriptTimestampLines(path string, needles map[string]struct{}) (map[string]int, error) {
	for range 3 {
		lines, stable, err := transcriptTimestampLinesAttempt(path, needles)
		if err != nil {
			return nil, err
		}
		if stable {
			return lines, nil
		}
	}
	return nil, fmt.Errorf("транскрипт менялся во время индексации")
}

func transcriptTimestampLinesAttempt(path string, needles map[string]struct{}) (map[string]int, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("транскрипт не открылся: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("транскрипт не открылся: %w", err)
	}
	device, inode, identityOK := fileIdentity(info)
	if !identityOK || !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("транскрипт не является обычным файлом")
	}
	cache, ok, cacheErr := loadTranscriptLines(path)
	logCacheError(cacheErr)
	cache = prepareTranscriptTimestampCache(path, f, info, device, inode, cache, ok)
	if cache.Lines == nil {
		cache.Lines = make(map[string]int)
	}
	priorScannedBytes := cache.ScannedBytes
	priorPrefixHash := append([]byte(nil), cache.PrefixHash...)
	if priorScannedBytes == 0 {
		priorPrefixHash, err = filePrefixHash(f, 0)
		if err != nil {
			return nil, false, fmt.Errorf("пустой префикс транскрипта не проверился: %w", err)
		}
	}
	partial := make(map[string]int)
	if !timestampsFound(cache.Lines, needles) && cache.ScannedBytes < info.Size() {
		partial, err = scanTranscriptTimestamps(path, f, &cache)
		if err != nil {
			return nil, false, err
		}
	}
	after, err := f.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("транскрипт после чтения не stat-нулся: %w", err)
	}
	pathInfo, pathErr := os.Stat(path)
	if pathErr != nil {
		return nil, false, fmt.Errorf("транскрипт после чтения не stat-нулся: %w", pathErr)
	}
	if !transcriptCacheReadStable(f, info, after, pathInfo, device, inode, cache.ScannedBytes, priorScannedBytes, priorPrefixHash) {
		return nil, false, nil
	}
	cache.Size, cache.ModTime = after.Size(), after.ModTime().UnixNano()
	cache.Device, cache.Inode = device, inode
	cache.PrefixHash, err = filePrefixHash(f, cache.ScannedBytes)
	if err != nil {
		return nil, false, fmt.Errorf("префикс транскрипта не проверился: %w", err)
	}
	logCacheError(saveTranscriptLines(cache))
	result := make(map[string]int, len(needles))
	for needle := range needles {
		if line := cache.Lines[needle]; line > 0 {
			result[needle] = line
		} else if line := partial[needle]; line > 0 {
			result[needle] = line
		}
	}
	return result, true, nil
}

func transcriptCacheReadStable(f *os.File, before, after, pathInfo os.FileInfo, device, inode uint64, scannedBytes, priorScannedBytes int64, priorPrefixHash []byte) bool {
	if after.Size() < scannedBytes || (after.Size() == before.Size() && !after.ModTime().Equal(before.ModTime())) ||
		!sameFileIdentity(after, device, inode) || !os.SameFile(before, pathInfo) {
		return false
	}
	hash, err := filePrefixHash(f, priorScannedBytes)
	if err != nil {
		logCacheError(err)
		return false
	}
	return bytes.Equal(hash, priorPrefixHash)
}

func prepareTranscriptTimestampCache(path string, f *os.File, info os.FileInfo, device, inode uint64, cache transcriptLinesCache, ok bool) transcriptLinesCache {
	if !ok || cache.Size > info.Size() || (cache.Size == info.Size() && cache.ModTime != info.ModTime().UnixNano()) {
		return transcriptLinesCache{Version: transcriptCacheVersion, Path: path, Lines: make(map[string]int)}
	}
	if cache.Device != device || cache.Inode != inode {
		return transcriptLinesCache{Version: transcriptCacheVersion, Path: path, Lines: make(map[string]int)}
	}
	hash, err := filePrefixHash(f, cache.ScannedBytes)
	if err != nil || !bytes.Equal(hash, cache.PrefixHash) {
		logCacheError(err)
		return transcriptLinesCache{Version: transcriptCacheVersion, Path: path, Lines: make(map[string]int)}
	}
	return cache
}

func timestampsFound(lines map[string]int, needles map[string]struct{}) bool {
	for needle := range needles {
		if lines[needle] == 0 {
			return false
		}
	}
	return true
}

func scanTranscriptTimestamps(path string, f *os.File, cache *transcriptLinesCache) (map[string]int, error) {
	if _, err := f.Seek(cache.ScannedBytes, io.SeekStart); err != nil {
		return nil, fmt.Errorf("транскрипт не позиционировался: %w", err)
	}
	r := bufio.NewReaderSize(f, 1<<20)
	prefix := []byte(`"timestamp":"`)
	var line []byte
	offset := cache.ScannedBytes
	partial := make(map[string]int)
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			offset += int64(len(chunk))
			continue
		}
		offset += int64(len(chunk))
		complete := len(chunk) > 0 && chunk[len(chunk)-1] == '\n'
		if len(line) > 0 && complete {
			cache.LineCount++
			indexTimestampLine(line, cache, prefix)
			cache.ScannedBytes = offset
			if transcriptScanAfterLineHook != nil {
				transcriptScanAfterLineHook(path, cache.ScannedBytes)
			}
			line = line[:0]
		} else if len(line) > 0 && err == io.EOF {
			incomplete := transcriptLinesCache{LineCount: cache.LineCount + 1, Lines: partial}
			indexTimestampLine(line, &incomplete, prefix)
		}
		if err == io.EOF {
			return partial, nil
		}
		if err != nil {
			return nil, fmt.Errorf("транскрипт не прочитался: %w", err)
		}
	}
}

func indexTimestampLine(line []byte, cache *transcriptLinesCache, prefix []byte) {
	for at := 0; at < len(line); {
		start := bytes.Index(line[at:], prefix)
		if start < 0 {
			return
		}
		start += at
		valueStart := start + len(prefix)
		end := bytes.IndexByte(line[valueStart:], '"')
		if end < 0 {
			at = valueStart
			continue
		}
		needle := string(line[start : valueStart+end+1])
		if _, exists := cache.Lines[needle]; !exists {
			cache.Lines[needle] = cache.LineCount
		}
		at = valueStart + end + 1
	}
}

func lineWithAnyStream(f *os.File, needles [][]byte) (map[string]int, error) {
	r := bufio.NewReaderSize(f, 1<<20)
	found := make(map[string]int, len(needles))
	var line []byte
	for n := 1; ; {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		for _, needle := range needles {
			key := string(needle)
			if found[key] == 0 && bytes.Contains(line, needle) {
				found[key] = n
			}
		}
		if err == io.EOF {
			return found, nil
		}
		if err != nil {
			return nil, fmt.Errorf("транскрипт не прочитался: %w", err)
		}
		line, n = line[:0], n+1
	}
}
