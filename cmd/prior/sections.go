package main

import (
	"bufio"
	"bytes"
	"cmp"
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
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// inventoryWait — страховка от зависшей сверки карточек: её бюджет (1 с) проверяется между пересборками, а не внутри.
const inventoryWait = 5 * time.Second

// cardSyncEvery — не чаще этого карточки сверяются с источниками: сверка обходит источники всех карточек и стоит дороже
// самого поиска. Карточка может отстать от источника на это время.
const cardSyncEvery = 10 * time.Minute

const cardSyncStamp = "mechanisms-synced"

// card — карточка механизма и её совпадения со словами.
type card struct {
	file, title, what, status string
	matched                   []int // номера совпавших слов
	named                     []int // из них — совпавшие с именем файла карточки
	exact                     bool  // слово и есть имя механизма, без вида карточки: tl — tool-tl.md
	hits                      []cardHit
	weight                    float64 // сумма весов совпавших слов, совпавшие с именем — дважды
}

type cardHit struct {
	weight int // число совпавших слов, ручная часть «Важно знать» — +10
	queryLine
}

// compareCards — порядок карточек: больший вес, потом точное имя, потом больше совпавших строк.
func compareCards(a, b *card) int {
	if a.weight == b.weight && a.exact != b.exact {
		if a.exact {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(b.weight, a.weight), cmp.Compare(len(b.hits), len(a.hits)))
}

func (c *card) fresh() bool { return strings.Contains(c.status, "актуальна") }

// mechanisms — карточки наших инструментов. Сначала сверка со штампами источников: устаревшее пересобирается или
// помечается «УСТАРЕЛА». После чистой сверки статус может отставать от источника до cardSyncEvery. Порядок — compareCards;
// слово в имени карточки весит вдвое. На карточку — заголовок со строкой «Что» и статус, если не актуальна; у первых
// detailedCards — ещё совпавшие строки: сначала из ручной части «Важно знать», потом с большим числом разных слов.
// Сколько строк не показано, говорит заголовок.
func mechanisms(w io.Writer, q query, s paths) {
	fmt.Fprint(w, s.syncCards())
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
	counts := q.newCounts()
	for _, c := range cards {
		counts.add(c.matched)
	}
	weights := counts.weights(len(files))
	for _, c := range cards {
		c.weight = weigh(c.matched, weights) + weigh(c.named, weights)
	}
	slices.SortStableFunc(cards, compareCards)
	for i, c := range cards[:min(len(cards), q.show.cards)] {
		var hits []cardHit
		if i < q.show.detailedCards {
			hits = bestHits(c.hits, q.show.cardHits)
		}
		head := c.file + ":1:" + q.windows(strings.TrimPrefix(c.title, "# "), c.what, weights)
		if rest := q.left(len(c.hits) - len(hits)); rest > 0 {
			head += fmt.Sprintf(" (ещё совпавших строк: %d)", rest)
		}
		fmt.Fprintln(w, head)
		if !c.fresh() {
			fmt.Fprintln(w, "  "+cut(c.status, q.show.width))
		}
		for _, h := range hits {
			fmt.Fprintf(w, "%s:%d:%s\n", c.file, h.number, q.window(h.text, weights, q.show.width))
		}
	}
	if rest := q.left(len(cards) - q.show.cards); rest > 0 {
		fmt.Fprintf(w, "(ещё %d карточек)\n", rest)
	}
}

func readMechanismCards(w io.Writer, files []string, q query) []*card {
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
	var cards []*card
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
		var c *card
		if err == nil {
			c, err = readCardData(f, q, data)
		}
		if err != nil {
			fmt.Fprintf(w, "(%v)\n", err)
			continue
		}
		if len(c.matched) > 0 {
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

func readMechanismCardsFromFiles(w io.Writer, files []string, q query) []*card {
	var cards []*card
	for _, f := range files {
		data, err := readFileRaw(f)
		var c *card
		if err == nil {
			c, err = readCardData(f, q, data)
		}
		if err != nil {
			fmt.Fprintf(w, "(%v)\n", err)
			continue
		}
		if len(c.matched) > 0 {
			cards = append(cards, c)
		}
	}
	return cards
}

// syncCards — сверка карточек программой разбора inventory; пусто, если всё свежо.
func syncCards(inventory string) string {
	info, err := os.Stat(inventory)
	if err != nil {
		return fmt.Sprintf("(карточки не сверены с источниками: %v)\n", err)
	}
	stamp, started := cachePath(cardSyncStamp), time.Now()
	synced, err := cardsSynced(stamp, info, started)
	logCacheError(err)
	if synced {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), inventoryWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, inventory, "-mechanisms", "-budget", "1s", "-q")
	if err := proc.CancelByStop(cmd, time.Second, syscall.SIGTERM); err != nil {
		return fmt.Sprintf("(сверка карточек не запущена: %v)\n", err)
	}
	var notes strings.Builder
	out, err := cmd.CombinedOutput()
	for l := range strings.Lines(string(out)) {
		fmt.Fprintln(&notes, cut(strings.TrimSuffix(l, "\n"), briefLimits.width))
	}
	if err != nil {
		fmt.Fprintf(&notes, "(сверка карточек упала или не уложилась в %s - статусы ниже могут отставать: %v)\n", inventoryWait, err)
	}
	if err == nil && len(out) == 0 {
		logCacheError(stampCardSync(stamp, started))
	}
	return notes.String()
}

// cardsSynced — прошлая сверка прошла без замечаний меньше cardSyncEvery назад и сделана этой же программой.
func cardsSynced(stamp string, inventory os.FileInfo, now time.Time) (bool, error) {
	last, err := os.Stat(stamp)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the stamp of the card sync: %w", err)
	}
	age := now.Sub(last.ModTime())
	return age >= 0 && age < cardSyncEvery && inventory.ModTime().Before(last.ModTime()), nil
}

// stampCardSync ставит метку временем начала сверки: правка источника во время неё могла в сверку не попасть.
func stampCardSync(stamp string, started time.Time) error {
	if err := os.MkdirAll(filepath.Dir(stamp), cacheDirMode); err != nil {
		return fmt.Errorf("create the cache folder: %w", err)
	}
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		return fmt.Errorf("stamp the card sync: %w", err)
	}
	if err := os.Chtimes(stamp, started, started); err != nil {
		return fmt.Errorf("stamp the card sync: %w", err)
	}
	return nil
}

// readCardData разбирает карточку: первая строка — заголовок, «Статус:», «Что:», ручная часть после «## Важно знать».
func readCardData(path string, q query, data []byte) (*card, error) {
	c := &card{file: filepath.Base(path)}
	seen := make([]bool, len(q.words))
	_, name, _ := strings.Cut(strings.TrimSuffix(c.file, ".md"), "-")
	for i, word := range q.words {
		if q.matchWord(i, c.file) {
			seen[i] = true
			c.named = append(c.named, i)
			c.exact = c.exact || name != "" && word.FindString(name) == name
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
			c.hits = append(c.hits, cardHit{weight: hit + manual, queryLine: queryLine{number: i + 1, text: l}})
		}
	}
	c.matched = seenWords(seen)
	return c, nil
}

// bestHits — до limit строк с наибольшим весом, при равном — раньше в карточке.
func bestHits(hits []cardHit, limit int) []cardHit {
	best := make([]cardHit, len(hits))
	copy(best, hits)
	sort.SliceStable(best, func(i, j int) bool { return best[i].weight > best[j].weight })
	return best[:min(len(best), limit)]
}

// replyHeader — заголовок блока журнала реплик: время UTC и сессия claude, по ним находится строка транскрипта.
var replyHeader = regexp.MustCompile(`(?m)^### (\S+Z) .* · claude ([0-9a-f]{8})[0-9a-f-]*$`)

// replyHit — блок журнала реплик с совпадением: фраза агента «в ответ на», совпавшие строки пользователя (или первая
// строка ответа, если совпала только фраза агента) и номера слов темы, которые нашлись во всём блоке.
type replyHit struct {
	head, ctx string
	lines     []string
	matched   []int
	// contextOnly — в словах пользователя ни одного слова запроса, совпала только фраза агента.
	contextOnly bool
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
			if cur.contextOnly = len(cur.lines) == 0; cur.contextOnly && first != "" {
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
			continue // the line cannot pass q.required, so matchAnyFolded would reject it
		}
		folded := foldText(l)
		if !q.matchAnyFolded(l, folded) {
			continue
		}
		matched = true
		for i := range q.words {
			if !seen[i] && q.matchWordFolded(i, l, folded) {
				seen[i] = true
				cur.matched = append(cur.matched, i)
			}
		}
		if !ctx {
			cur.lines = append(cur.lines, l)
		}
	}
	flush()
	return hits
}

// replyLineFilter tells which journal lines may pass the shared query filter; without a scanner every line may.
type replyLineFilter struct {
	scanner   *lineScanner
	scan      bool
	raw       []byte
	candidate int // start of the next line the scanner cannot rule out; -1: none left, -2: not searched
}

func newReplyLineFilter(q query, raw []byte) *replyLineFilter {
	scanner, scan := q.scanner()
	return &replyLineFilter{scanner: scanner, scan: scan, raw: raw, candidate: -2}
}

// mayMatch reports whether the line starting at lineAt may pass the query filter. Lines are asked in increasing order.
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
		fmt.Fprintf(activePriorDB.stderr, "prior: database: %v; %s\n", err, transcriptdb.FilesInstead)
		activePriorDB = nil
		return
	}
	for id, path := range paths {
		transcripts[id] = append(transcripts[id], path...)
	}
}

// appendReplies — дописать журнал реплик программой разбора daydigest; пусто, если удалось.
func appendReplies(daydigest, journal string) string {
	if err := exec.Command(daydigest, "-log", journal).Run(); err != nil {
		return fmt.Sprintf("(daydigest не дописал журнал - он может отставать: %v)\n", err)
	}
	return ""
}

// replies — реплики пользователя из журнала: заголовок блока, «в ответ на» (последняя фраза агента) и сама строка; в
// кратком ответе — одной строкой (oneLine). Реплику, которая уже показана в сказанном, краткий ответ не повторяет, если
// в ней самой есть слово запроса: найденную только по фразе агента без этой фразы не понять, а сказанное её не печатает.
func replies(w io.Writer, q query, s paths, inSaid <-chan map[replyAt][]string) {
	fmt.Fprint(w, s.appendReplies())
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
	counts := q.newCounts()
	for _, h := range hits {
		counts.add(h.matched)
	}
	weights := counts.weights(len(hits))
	hits = shownReplies(w, q, hits, inSaid)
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
		if q.show.oneLine {
			fmt.Fprintln(w, q.replyLine(h, ref, weights))
			continue
		}
		fmt.Fprintln(w, h.head+ref)
		if h.ctx != "" {
			fmt.Fprintln(w, "  "+q.window(h.ctx, weights, q.show.width))
		}
		for _, l := range h.lines[:min(len(h.lines), q.show.replyLines)] {
			fmt.Fprintln(w, "  "+q.window(l, weights, q.show.width))
		}
		if rest := q.left(len(h.lines) - q.show.replyLines); rest > 0 {
			fmt.Fprintf(w, "  (ещё совпавших строк: %d)\n", rest)
		}
	}
}

// shownReplies — реплики, которые покажет раздел; сколько осталось и сколько уже показано в сказанном, пишет пометкой.
func shownReplies(w io.Writer, q query, hits []replyHit, inSaid <-chan map[replyAt][]string) []replyHit {
	var notes []string
	repeats := 0
	if q.show.oneLine {
		all := len(hits)
		hits = q.withoutRepeats(hits, <-inSaid)
		repeats = all - len(hits)
	}
	if rest := q.left(len(hits) - q.show.replies); rest > 0 {
		notes = append(notes, fmt.Sprintf("совпадений %d, ниже %d с наибольшим числом слов темы в блоке (вопрос агента и ответ), при равенстве - свежие; ещё %d",
			len(hits), q.show.replies, rest))
		hits = topReplies(hits, q.show.replies)
	}
	if repeats > 0 {
		notes = append(notes, fmt.Sprintf("уже показаны в сказанном: %d", repeats))
	}
	if len(notes) > 0 {
		fmt.Fprintf(w, "(%s)\n", strings.Join(notes, "; "))
	}
	return hits
}

// withoutRepeats — реплики без показанных в сказанном. Показана та, у которой каждое её слово запроса есть в
// напечатанной цитате той же секунды: цитатой бывает кусок реплики, а в одну секунду попадают и две разные.
func (q query) withoutRepeats(hits []replyHit, inSaid map[replyAt][]string) []replyHit {
	return slices.DeleteFunc(hits, func(h replyHit) bool {
		m := replyHeader.FindStringSubmatch(h.head)
		if m == nil || h.contextOnly {
			return false
		}
		at, ok := newReplyAt(m[2], m[1])
		quoted := strings.Join(inSaid[at], "\n")
		if !ok || quoted == "" {
			return false
		}
		text := strings.Join(h.lines, "\n")
		for i := range q.words {
			if q.matchWord(i, text) && !q.matchWord(i, quoted) {
				return false
			}
		}
		return true
	})
}

// replyHead — заголовок блока журнала по частям: время, место и сессия claude.
var replyHead = regexp.MustCompile(`^### (\S+)(?: \([^)]*\))?(?: ·)? (.*?)(?:( · claude [0-9a-f]{8})[0-9a-f-]*)?$`)

// replyLine — реплика одной строкой: время UTC до минуты, место, ссылка tl, слова пользователя и фраза агента, на которую он
// ответил. Нет строки транскрипта — видна сессия: по ней реплику можно найти.
func (q query) replyLine(h replyHit, ref string, weights []float64) string {
	head := strings.TrimPrefix(h.head, "### ")
	if m := replyHead.FindStringSubmatch(h.head); m != nil {
		stamp := m[1]
		if at, err := time.Parse(time.RFC3339, stamp); err == nil {
			stamp = at.UTC().Format("2006-01-02T15:04Z")
		}
		head = stamp + " " + m[2]
		if id := strings.TrimPrefix(m[3], " · claude "); !strings.Contains(ref, id) {
			head += m[3]
		}
	}
	lines := make([]string, min(len(h.lines), q.show.replyLines))
	for i := range lines {
		lines[i] = q.window(strings.TrimSpace(h.lines[i]), weights, q.show.width)
	}
	line := head + ref + " · " + strings.Join(lines, " ⏎ ")
	if h.ctx != "" {
		line += " ← " + q.window(h.ctx, weights, q.show.width)
	}
	if rest := q.left(len(h.lines) - q.show.replyLines); rest > 0 {
		line += fmt.Sprintf(" (ещё совпавших строк: %d)", rest)
	}
	return line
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
			fmt.Fprintf(activePriorDB.stderr, "prior: database: %v; %s\n", err, transcriptdb.FilesInstead)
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

// topReplies — limit блоков с наибольшим числом разных слов темы во фразе агента и ответе вместе, при равенстве -
// поздние; печатаются в порядке журнала. Иначе последние по времени вытесняли старый ответ, где слов темы больше;
// счёт по блоку целиком держит короткий ответ «да» на вопрос агента ровно по теме.
func topReplies(hits []replyHit, limit int) []replyHit {
	order := make([]int, len(hits))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		if len(hits[order[a]].matched) != len(hits[order[b]].matched) {
			return len(hits[order[a]].matched) > len(hits[order[b]].matched)
		}
		return order[a] > order[b]
	})
	keep := order[:limit]
	sort.Ints(keep)
	top := make([]replyHit, 0, limit)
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
