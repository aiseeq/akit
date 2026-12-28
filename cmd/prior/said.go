package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/question"
)

// saidSupersedeName — имя служебной строки said.tsv, которая лишь помечает прежнюю запись ошибочной (aguard said supersede).
const saidSupersedeName = "said-supersede"

// briefPlaceDepth — сколько «/» в пути папки краткий ответ печатает целиком; от более глубокого остаётся последнее имя.
const briefPlaceDepth = 3

// saidAssignment — тип записи о поручении: сделать что-то в том случае, о котором шла речь.
const saidAssignment = "promise"

// saidFields — поля строки said.tsv: time session name project scope kind words quote ref supersedes.
const saidFields = 10

// saidEntry — запись указателя сказанного: правило, решение или обещание пользователя дословно.
type saidEntry struct {
	time, name, project, scope, kind, quote, ref, supersedes string
	matched                                                  []int   // номера слов запроса из слов записи или цитаты
	weight                                                   float64 // сумма весов совпавших слов (wordCounts.weights)
	// changedBy — ref более поздней записи, которая эту отменяет или меняет (её supersedes — ref этой).
	changedBy string
}

// said — указатель сказанного (~/.claude/said.tsv, пишет наблюдатель): дословные правила, решения и обещания
// пользователя. Файл только дописывается; запись отменена, если у более поздней supersedes — её ref. Порядок —
// действующие выше отменённых, затем больший вес совпавших слов (редкое слово весит больше частого), при равенстве
// свежие сверху; на запись — время, сессия, тип, область, ссылка для tl, пометка об отмене и цитата. Испорченные
// строки — числом с первой, чтобы молчание не читалось как «не было». Поручения (kind promise) не показаны, только
// сосчитаны: они относились к своему случаю, а в выдаче читались как действующее разрешение. У записи — вопрос агента из
// журнала реплик: без него не понять, о том же ли спрашивали.
func said(w io.Writer, q query, path, repliesPath string) saidReplies {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(w, "(нет указателя)")
		return saidReplies{}
	}
	if err != nil {
		fmt.Fprintf(w, "(не прочитался: %v)\n", err)
		return saidReplies{}
	}
	found := saidHits(string(data), q)
	hits, weights := found.hits, found.weights
	if found.bad > 0 {
		fmt.Fprintf(w, "(строк не по формату: %d, первая — %d)\n", found.bad, found.firstBad)
	}
	if found.skipped > 0 {
		fmt.Fprintf(w, "(поручений прошлых случаев не показано: %d)\n", found.skipped)
	}
	if len(hits) == 0 {
		fmt.Fprintln(w, "(нет)")
		return saidReplies{assignments: found.assignments}
	}
	if rest := q.left(len(hits) - q.show.said); rest > 0 {
		fmt.Fprintf(w, "(совпадений %d, ниже %d лучших, ещё %d)\n", len(hits), q.show.said, rest)
		hits = hits[:q.show.said]
	}
	shown := saidReplies{quotes: make(map[replyAt][]string, len(hits)), assignments: found.assignments}
	phrases, err := agentPhrases(repliesPath, hits)
	if err != nil {
		fmt.Fprintf(w, "(вопросы агентов не прочитались: %v)\n", err)
	}
	for _, e := range hits {
		where := e.scope
		if e.project != "" && e.project != e.scope {
			place := e.project
			if q.show.oneLine && strings.Count(place, "/") > briefPlaceDepth { // длинный путь вытеснил бы из строки ссылку и слова
				place = "…/" + filepath.Base(place)
			}
			where += ", сказано в " + place
		}
		note := ""
		if e.changedBy != "" {
			note = " ОТМЕНЕНА или изменена записью " + e.changedBy
		}
		at, _, _ := strings.Cut(e.ref, "#") // <id>:<строка>#2 — вторая запись той же реплики; tl знает строку
		quote := q.window(strings.ReplaceAll(e.quote, "\n", " ⏎ "), weights, q.show.width)
		asked := unknownQuestion
		if at, ok := newReplyAt(e.ref, e.time); ok {
			shown.quotes[at] = append(shown.quotes[at], quote)
			if phrase, ok := phrases[at]; ok {
				asked = q.asked(phrase, weights)
			}
		}
		if q.show.oneLine {
			day, _, _ := strings.Cut(e.time, "T")
			fmt.Fprintf(w, "%s %s %s %s (tl %s)%s [%s] %s ← %s\n", day, e.name, e.kind, where, at, note, notPermission, quote, asked)
			continue
		}
		fmt.Fprintf(w, "%s %s %s %s (tl %s)%s [%s]\n  %s\n  %s\n", e.time, e.name, e.kind, where, at, note, notPermission, asked, quote)
	}
	return shown
}

// notPermission — пометка у каждой прежней реплики. Отличить ответ на вопрос от разрешения по записи нельзя («да,
// включай» бывает и тем и другим), а строку вывода читают и отдельно от заголовка раздела.
const notPermission = "о том случае, не разрешение"

// Вместо вопроса агента, когда показать его нельзя.
const (
	noQuestion      = "вопроса агента перед ответом нет"
	unknownQuestion = "вопрос агента в журнале реплик не найден"
)

// saidReplies — что раздел реплик должен знать о сказанном.
type saidReplies struct {
	quotes      map[replyAt][]string // напечатанные цитаты
	assignments map[replyAt]bool     // реплики, в которых указатель нашёл только поручения
}

// agentPhrases — строки «в ответ на» журнала реплик у этих записей; пустая — у реплики её нет. Записи, которой в журнале
// нет, нет и здесь.
func agentPhrases(path string, entries []*saidEntry) (map[replyAt]string, error) {
	source, err := openPriorSource(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat reply journal: %w", err)
	}
	if info.Size() == 0 {
		return nil, nil
	}
	journal, err := mapFile(source, info.Size())
	if err != nil {
		return nil, err
	}
	defer func() { logCacheError(syscall.Munmap(journal)) }()
	phrases := make(map[replyAt]string, len(entries))
	for _, e := range entries {
		if at, ok := newReplyAt(e.ref, e.time); ok {
			if phrase, ok := agentPhrase(journal, at); ok {
				phrases[at] = phrase
			}
		}
	}
	return phrases, nil
}

// agentPhrase — строка «в ответ на» блока журнала с этой репликой.
func agentPhrase(journal []byte, want replyAt) (string, bool) {
	head := []byte(blockStart + time.Unix(want.second, 0).UTC().Format("2006-01-02T15:04:05"))
	for from := 0; ; {
		next := bytes.Index(journal[from:], head)
		if next < 0 {
			return "", false
		}
		start := from + next
		from = start + len(head)
		if start > 0 && journal[start-1] != '\n' {
			continue
		}
		line, rest, _ := bytes.Cut(journal[start:], []byte{'\n'})
		m := replyHeader.FindSubmatch(line)
		if m == nil {
			continue
		}
		if at, ok := newReplyAt(string(m[2]), string(m[1])); !ok || at != want {
			continue
		}
		phrase, _, _ := bytes.Cut(rest, []byte{'\n'})
		if !bytes.HasPrefix(phrase, []byte(inAnswerTo)) {
			return "", true
		}
		return string(phrase), true
	}
}

// asked — на что ответил пользователь: вопросы агента, а если их во фразе нет или слово запроса стоит не в них, — сама
// фраза. phrase — строка журнала «в ответ на: …» или пусто.
func (q query) asked(phrase string, weights []float64) string {
	if phrase == "" {
		return noQuestion
	}
	if q.show.width == 0 {
		return phrase
	}
	if questions := strings.Join(question.In(strings.TrimPrefix(phrase, inAnswerTo)), " "); questions != "" &&
		(q.any.MatchString(questions) || !q.any.MatchString(phrase)) {
		phrase = inAnswerTo + questions
	}
	return q.window(phrase, weights, q.show.width)
}

// replyAt — реплика пользователя по сессии и секунде: указатель сказанного и журнал реплик пишут время в разных
// поясах и с разной точностью.
type replyAt struct {
	session string
	second  int64
}

func newReplyAt(session, stamp string) (replyAt, bool) {
	at, err := time.Parse(time.RFC3339, stamp)
	return replyAt{session: shortID(session), second: at.Unix()}, err == nil
}

// saidFound — записи указателя для запроса.
type saidFound struct {
	hits          []*saidEntry // по порядку выдачи
	weights       []float64    // веса слов запроса
	bad, firstBad int          // число испорченных строк и номер первой
	skipped       int          // совпавших поручений
	assignments   map[replyAt]bool
}

func saidHits(data string, q query) saidFound {
	found := saidFound{assignments: map[replyAt]bool{}}
	counts := q.newCounts()
	entries := 0
	changed := map[string]string{} // ref отменённой → ref отменившей
	for i, l := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
		if i == 0 && strings.HasPrefix(l, "time\t") || l == "" {
			continue
		}
		f := strings.Split(l, "\t")
		if len(f) != saidFields {
			found.bad++
			if found.firstBad == 0 {
				found.firstBad = i + 1
			}
			continue
		}
		e := &saidEntry{time: f[0], name: f[2], project: f[3], scope: f[4], kind: f[5], quote: unescape(f[7]), ref: f[8],
			supersedes: f[9]}
		if e.supersedes != "" {
			changed[e.supersedes] = e.ref
		}
		if e.name == saidSupersedeName {
			continue // служебная пометка замены: только помечает прежнюю запись, сама не находка
		}
		if e.name == "" {
			e.name = shortID(f[1])
		}
		assignment := e.kind == saidAssignment
		if at, ok := newReplyAt(e.ref, e.time); ok {
			other, seen := found.assignments[at]
			found.assignments[at] = assignment && (other || !seen)
		}
		if !assignment {
			entries++
		}
		wordsFolded, quoteFolded := foldText(f[6]), foldText(e.quote)
		for i := range q.words {
			if q.matchWordFolded(i, f[6], wordsFolded) || q.matchWordFolded(i, e.quote, quoteFolded) {
				e.matched = append(e.matched, i)
			}
		}
		switch {
		case len(e.matched) == 0:
		case assignment:
			found.skipped++
		default:
			counts.add(e.matched)
			found.hits = append(found.hits, e)
		}
	}
	found.weights = counts.weights(entries)
	for _, e := range found.hits {
		e.changedBy = changed[e.ref]
		e.weight = weigh(e.matched, found.weights)
	}
	slices.SortStableFunc(found.hits, func(a, b *saidEntry) int {
		return cmp.Or(cmp.Compare(len(a.changedBy), len(b.changedBy)), cmp.Compare(b.weight, a.weight),
			cmp.Compare(b.time, a.time))
	}) // len(changedBy): 0 у действующих, они выше
	return found
}

// unescape раскрывает \\, \t и \n цитаты; другие пары с \ остаются как есть.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case '\\':
			b.WriteByte('\\')
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		default:
			b.WriteByte(s[i])
			continue
		}
		i++
	}
	return b.String()
}

func shortID(id string) string { return id[:min(len(id), 8)] }
