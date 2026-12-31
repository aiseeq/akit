package main

import (
	"math"
	"sync/atomic"
	"unicode/utf8"
)

// limits — сколько показывать: ширина строки в знаках (0 — строка целиком) и потолки разделов.
type limits struct {
	width                int
	said                 int // записей указателя
	instructionLines     int
	removed              int
	cards, detailedCards int // карточек с заголовком и сколько из них первых — с совпавшими строками
	cardHits             int // совпавших строк на такую карточку
	artifacts, memories  int
	stateLines           int
	replies, replyLines  int // реплик и строк ответа у каждой
	// oneLine — краткий ответ: запись сказанного и реплика — по одной строке, реплики вторым разделом и без уже
	// показанных в сказанном. Обрезка по числу строк теряет меньше записей, а ссылка до текста переживает и cut.
	oneLine bool
}

// bashReply — сколько байт вывода команды Bash видит агент: вместо более длинного он получает начало и путь к файлу.
const bashReply = 15000

// briefHints — о скольких длинных фразах сказать по одной: дальше подсказки вытеснили бы сам ответ.
const briefHints = 5

// hintWidth — сколько знаков фразы хватает, чтобы узнать её в подсказке.
const hintWidth = 60

// briefLimits подобраны так, что ответ на обычный запрос короче bashReply с запасом на вывод соседних команд; знак
// кириллицы занимает два байта. О механизме надо узнать, что он есть и что делает, поэтому
// карточек с заголовком и строкой «Что» больше, чем карточек с совпавшими строками.
var briefLimits = limits{width: 140, said: 8, instructionLines: 10, removed: 3, cards: 8, detailedCards: 3, cardHits: 2,
	artifacts: 3, memories: 2, stateLines: 2, replies: 3, replyLines: 2, oneLine: true}

// fullLimits — вывод с --full: для программ и для остатка, который назвал краткий ответ.
var fullLimits = limits{said: 40, instructionLines: 40, removed: 10, cards: 40, detailedCards: 40, cardHits: 3,
	artifacts: 10, memories: 8, stateLines: math.MaxInt, replies: 8, replyLines: math.MaxInt}

// cut — строка до width знаков; width 0 — целиком.
func cut(s string, width int) string {
	if width == 0 || utf8.RuneCountInString(s) <= width {
		return s
	}
	return string([]rune(s)[:width-1]) + "…"
}

// window — текст совпадения до width знаков: начало, если самое редкое из найденных в нём слов там видно, иначе первые
// слова строки и отрезок вокруг этого слова. Одно начало длинной строки часто не показывало, почему она нашлась, а один
// отрезок — о чём она.
func (q query) window(text string, weights []float64, width int) string {
	if width == 0 || utf8.RuneCountInString(text) <= width {
		return text
	}
	const gap = " … "
	lead := width / 4
	room := width - lead - utf8.RuneCountInString(gap)
	start, end := q.rarest(text, weights)
	from, to := utf8.RuneCountInString(text[:start]), utf8.RuneCountInString(text[:end])
	at := min(max(from-room/3, to-(room-1)), from) // треть отрезка — на слова перед найденным
	if to < width || at <= lead {
		return cut(text, width)
	}
	r := []rune(text)
	if len(r)-at <= room {
		return string(r[:lead]) + gap + string(r[len(r)-room:])
	}
	return string(r[:lead]) + gap + string(r[at:at+room-1]) + "…"
}

// rarest — место в тексте первого вхождения слова с наибольшим весом; нет ни одного слова — начало текста.
func (q query) rarest(text string, weights []float64) (start, end int) {
	best := -1.0
	for i, word := range q.words {
		if weights[i] <= best {
			continue
		}
		if at := word.FindStringIndex(text); at != nil {
			best, start, end = weights[i], at[0], at[1]
		}
	}
	return start, end
}

// matchedWords — номера слов запроса, которые нашлись в текстах.
func matchedWords(q query, texts ...string) []int {
	seen := make([]bool, len(q.words))
	n := 0
	for _, text := range texts {
		if n == len(q.words) {
			break
		}
		folded := foldText(text)
		for i := range q.words {
			if !seen[i] && q.matchWordFolded(i, text, folded) {
				seen[i] = true
				n++
			}
		}
	}
	return seenWords(seen)
}

// seenWords — номера отмеченных слов.
func seenWords(seen []bool) []int {
	var words []int
	for i, ok := range seen {
		if ok {
			words = append(words, i)
		}
	}
	return words
}

// wordCounts — в скольких записях раздела нашлось каждое слово запроса.
type wordCounts struct {
	records []int
	found   []atomic.Bool // общее для всех разделов: query.found
}

func (q query) newCounts() wordCounts {
	return wordCounts{records: make([]int, len(q.words)), found: q.found}
}

func (c wordCounts) add(matched []int) {
	for _, i := range matched {
		c.records[i]++
		c.found[i].Store(true)
	}
}

// weights — вес каждого слова по его редкости среди entries записей. Слово из половины записей мало говорит о теме, а
// слово из трёх почти называет её: по числу слов запись с двумя частыми стояла бы выше записи с одним редким.
func (c wordCounts) weights(entries int) []float64 {
	weights := make([]float64, len(c.records))
	for i, n := range c.records {
		if n > 0 {
			weights[i] = math.Log(float64(entries+1) / float64(n))
		}
	}
	return weights
}

// weigh — сумма весов совпавших слов.
func weigh(matched []int, weights []float64) float64 {
	sum := 0.0
	for _, i := range matched {
		sum += weights[i]
	}
	return sum
}

// left отмечает, что раздел показал не всё, и возвращает остаток: где его взять, ответ говорит один раз, в конце.
func (q query) left(n int) int {
	if n > 0 {
		q.cropped.Store(true)
	}
	return n
}

// windows — «название | текст» одной строкой в ширину вывода: у каждой части видно найденное в ней слово, а названию —
// не больше половины ширины.
func (q query) windows(title, text string, weights []float64) string {
	if text == "" {
		return q.window(title, weights, q.show.width)
	}
	if q.show.width == 0 {
		return title + " | " + text
	}
	const separator = " | "
	room := q.show.width - len(separator)
	title = q.window(title, weights, max(room/2, room-utf8.RuneCountInString(text)))
	return title + separator + q.window(text, weights, room-utf8.RuneCountInString(title))
}
