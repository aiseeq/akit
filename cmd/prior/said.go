package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// saidSupersedeName — имя служебной строки said.tsv, которая лишь помечает прежнюю запись ошибочной (aguard said supersede).
const saidSupersedeName = "said-supersede"

// briefPlaceDepth — сколько «/» в пути папки краткий ответ печатает целиком; от более глубокого остаётся последнее имя.
const briefPlaceDepth = 3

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
// строки — числом с первой, чтобы молчание не читалось как «не было». Возвращает реплики, из которых взяты показанные
// записи.
func said(w io.Writer, q query, path string) map[replyAt][]string {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(w, "(нет указателя)")
		return nil
	}
	if err != nil {
		fmt.Fprintf(w, "(не прочитался: %v)\n", err)
		return nil
	}
	hits, weights, bad, firstBad := saidHits(string(data), q)
	if bad > 0 {
		fmt.Fprintf(w, "(строк не по формату: %d, первая — %d)\n", bad, firstBad)
	}
	if len(hits) == 0 {
		fmt.Fprintln(w, "(нет)")
		return nil
	}
	if rest := q.left(len(hits) - q.show.said); rest > 0 {
		fmt.Fprintf(w, "(совпадений %d, ниже %d лучших, ещё %d)\n", len(hits), q.show.said, rest)
		hits = hits[:q.show.said]
	}
	shown := make(map[replyAt][]string, len(hits))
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
		if at, ok := newReplyAt(e.ref, e.time); ok {
			shown[at] = append(shown[at], quote)
		}
		if q.show.oneLine {
			day, _, _ := strings.Cut(e.time, "T")
			if note != "" {
				note += ":"
			}
			fmt.Fprintf(w, "%s %s %s %s (tl %s)%s %s\n", day, e.name, e.kind, where, at, note, quote)
			continue
		}
		fmt.Fprintf(w, "%s %s %s %s (tl %s)%s\n  %s\n", e.time, e.name, e.kind, where, at, note, quote)
	}
	return shown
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

// saidHits — совпавшие записи по порядку выдачи, веса слов запроса, число испорченных строк и номер первой.
func saidHits(data string, q query) (hits []*saidEntry, weights []float64, bad, firstBad int) {
	counts := q.newCounts()
	entries := 0
	changed := map[string]string{} // ref отменённой → ref отменившей
	for i, l := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
		if i == 0 && strings.HasPrefix(l, "time\t") || l == "" {
			continue
		}
		f := strings.Split(l, "\t")
		if len(f) != saidFields {
			bad++
			if firstBad == 0 {
				firstBad = i + 1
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
		entries++
		wordsFolded, quoteFolded := foldText(f[6]), foldText(e.quote)
		for i := range q.words {
			if q.matchWordFolded(i, f[6], wordsFolded) || q.matchWordFolded(i, e.quote, quoteFolded) {
				e.matched = append(e.matched, i)
			}
		}
		if len(e.matched) > 0 {
			counts.add(e.matched)
			hits = append(hits, e)
		}
	}
	weights = counts.weights(entries)
	for _, e := range hits {
		e.changedBy = changed[e.ref]
		e.weight = weigh(e.matched, weights)
	}
	slices.SortStableFunc(hits, func(a, b *saidEntry) int {
		return cmp.Or(cmp.Compare(len(a.changedBy), len(b.changedBy)), cmp.Compare(b.weight, a.weight),
			cmp.Compare(b.time, a.time))
	}) // len(changedBy): 0 у действующих, они выше
	return hits, weights, bad, firstBad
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
