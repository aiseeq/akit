package edit

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	closestWhole   = 1000000  // сходство одинаковых строк; целое, чтобы сумма не зависела от порядка строк
	closestSimilar = 750000   // с какого сходства строка файла считается изменённой строкой OLD
	closestLines   = 12       // сколько строк места показывать
	closestShort   = 3        // строка короче («}», «);») места не определяет
	closestBefore  = 40       // сколько знаков показать до расхождения в длинной строке
	closestRunes   = 300      // сколько знаков строки сравнивать
	closestPairs   = 20000    // сколько похожих строк рассматривать: в файле из повторов место не назвать
	closestWork    = 40 << 20 // предел работы на одну правку, в сравнениях знаков: отказ не должен ждать
	closestPair    = 32       // во сколько сравнений знаков обходится пара строк, у которых мало общих знаков
)

// closestPlace — строки файла на диске, где OLD разошёлся с текстом: от first до last, с единицы.
type closestPlace struct {
	name        string
	first, last int
	score       int
	gap         int // на сколько строк место длиннее или короче OLD
}

// closest дополняет отказ строками файла, похожими на OLD: без них агент тратит ещё один вызов на чтение файла.
// Пусто — похожего места нет или таких мест несколько.
func (p *Plan) closest(r *Result) string {
	for _, name := range r.Edit.Files {
		f := p.files[name]
		if old, _ := r.Edit.TextsFor(f.orig); len(f.steps) > 0 && old != "" {
			if i := strings.Index(f.orig, old); i >= 0 {
				return fmt.Sprintf("; the file has it at %s:%d, an earlier edit of this call changed that place", name, lineNumbers(f.orig, []int{i})[0])
			}
		}
	}
	old := r.Edit.Old
	if r.escaped.literal != "" {
		old = strings.NewReplacer(`\n`, "\n", `\t`, "\t").Replace(old)
	}
	want := newWanted(old)
	place, ok := closestPlace{}, false
	if len(r.Hints) > 0 { // место уже найдено без учёта пробелов, похожие строки могли бы увести от него
		place, ok = p.loosePlace(r, old, len(want.all))
	} else {
		place, ok = p.closestPlace(r, want)
	}
	if !ok {
		return ""
	}
	return place.show(diskText(p.files[place.name]), want.all)
}

// loosePlace — место, которое отказ уже назвал как совпавшее без учёта пробелов, если оно одно и есть в файле на диске,
// а не в тексте прежней правки. lines — сколько строк в old.
func (p *Plan) loosePlace(r *Result, old string, lines int) (place closestPlace, ok bool) {
	if len(r.Hints) != 1 || len(r.Hints[0].Lines) != 1 {
		return place, false
	}
	name, line := r.Hints[0].File, r.Hints[0].Lines[0]
	f := p.files[name]
	at, blank := looseLines(f.orig, old)
	first := max(line-blank, 1)
	return closestPlace{name: name, first: first, last: min(first+lines-1, len(diskText(f)))}, slices.Contains(at, line)
}

func (p *Plan) closestPlace(r *Result, want wanted) (best closestPlace, ok bool) {
	work := closestWork
	for _, name := range r.Edit.Files {
		for _, place := range want.places(diskText(p.files[name]), &work) {
			place.name = name
			switch cmp.Or(cmp.Compare(place.score, best.score), cmp.Compare(best.gap, place.gap)) {
			case 1:
				best, ok = place, true
			case 0:
				ok = false // два одинаково хороших места
			}
		}
	}
	return best, ok && work > 0
}

func diskText(f *file) []string {
	return strings.Split(strings.TrimSuffix(f.orig, "\n"), "\n")
}

// wanted — строки OLD, по которым ищется место.
type wanted struct {
	all   []string
	lines []line // те из них, что определяют место
	need  int    // сколько из lines должно найтись
}

// line — строка без отступа и лишних пробелов; at — её номер в OLD.
type line struct {
	at    int
	text  string
	runes []rune
	seen  [64]uint16 // сколько раз встретился знак, по младшим битам: оценка сходства сверху
}

func newLine(at int, text string) line {
	l := line{at: at, text: strings.Join(strings.Fields(text), " ")}
	l.runes = []rune(l.text)
	l.runes = l.runes[:min(len(l.runes), closestRunes)]
	for _, r := range l.runes {
		l.seen[r%64]++
	}
	return l
}

func newWanted(old string) wanted {
	w := wanted{all: strings.Split(strings.TrimSuffix(old, "\n"), "\n")}
	for i, s := range w.all {
		if l := newLine(i, s); len(l.runes) >= closestShort {
			w.lines = append(w.lines, l)
		}
	}
	w.need = (len(w.lines) + 1) / 2
	return w
}

// pair — строка OLD (номер в wanted.lines) и похожая на неё строка файла.
type pair struct {
	want, line, score int
}

// places — места файла, где по порядку нашлось не меньше need строк OLD.
func (w wanted) places(text []string, work *int) []closestPlace {
	pairs := w.pairs(text, work)
	if len(pairs) > closestPairs {
		*work = 0
		return nil
	}
	var out []closestPlace
	for i, start := range pairs {
		last, score, count := start, start.score, 1
		for _, next := range pairs[i+1:] {
			if *work--; *work <= 0 {
				return nil
			}
			if next.line-start.line >= 2*len(w.all) {
				break
			}
			if next.want > last.want && next.line > last.line {
				last, score, count = next, score+next.score, count+1
			}
		}
		if count < w.need {
			continue
		}
		before, after := w.lines[start.want].at, len(w.all)-1-w.lines[last.want].at
		out = append(out, closestPlace{first: max(start.line-before, 0) + 1, last: min(last.line+after, len(text)-1) + 1, score: score,
			gap: max(last.line-start.line, w.lines[last.want].at-before) - min(last.line-start.line, w.lines[last.want].at-before)})
	}
	return out
}

// pairs — похожие строки в порядке файла. Строка OLD, которая есть в файле как есть, похожих не ищет.
func (w wanted) pairs(text []string, work *int) []pair {
	exact := map[string][]int{}
	for i := range w.lines {
		exact[w.lines[i].text] = nil
	}
	lines := make([]line, len(text))
	for i, s := range text {
		lines[i] = newLine(i, s)
		if at, ok := exact[lines[i].text]; ok {
			exact[lines[i].text] = append(at, i)
		}
	}
	var out []pair
	for i := range w.lines {
		if at := exact[w.lines[i].text]; len(at) > 0 {
			for _, k := range at[:min(len(at), closestPairs+1-min(len(out), closestPairs))] {
				out = append(out, pair{want: i, line: k, score: closestWhole})
			}
			continue
		}
		for k := range lines {
			if *work <= 0 {
				return nil
			}
			if s := similarity(&w.lines[i], &lines[k], work); s >= closestSimilar {
				out = append(out, pair{want: i, line: k, score: s})
			}
		}
	}
	slices.SortFunc(out, func(a, b pair) int { return cmp.Or(a.line-b.line, a.want-b.want) })
	return out
}

// similarity — доля знаков, которые не надо менять, чтобы получить одну строку из другой, от closestWhole; 0, если она
// ниже closestSimilar или work исчерпан.
func similarity(a, b *line, work *int) int {
	*work -= closestPair
	long := max(len(a.runes), len(b.runes))
	limit := long - closestSimilar*long/closestWhole // больше замен сходство не допускает
	common := 0
	for i := range a.seen {
		common += int(min(a.seen[i], b.seen[i]))
	}
	if long == 0 || long-common > limit {
		return 0
	}
	if *work -= len(a.runes) * len(b.runes); *work <= 0 {
		return 0
	}
	row := make([]int, len(b.runes)+1)
	for j := range row {
		row[j] = j
	}
	for i, x := range a.runes {
		diagonal := row[0]
		row[0] = i + 1
		for j, y := range b.runes {
			cost := diagonal
			if x != y {
				cost++
			}
			diagonal = row[j+1]
			row[j+1] = min(cost, diagonal+1, row[j]+1)
		}
	}
	return closestWhole - row[len(b.runes)]*closestWhole/long
}

// show печатает место от первой строки, где оно отличается от OLD: одинаковое начало агенту известно.
func (c closestPlace) show(text, old []string) string {
	atEnd, breaks := c.last == len(text), false
	text = slices.Clone(text[c.first-1 : c.last])
	for i := range text {
		breaks = breaks || strings.HasSuffix(text[i], "\r")
		text[i] = strings.TrimSuffix(text[i], "\r")
	}
	apart := 0
	for apart < min(len(text), len(old))-1 && text[apart] == old[apart] {
		apart++
	}
	var b strings.Builder
	fmt.Fprintf(&b, "; closest text, %s:%d", c.name, c.first)
	if len(text) > 1 {
		fmt.Fprintf(&b, "-%d", c.first+len(text)-1)
	}
	if text[apart] == old[apart] {
		if atEnd && (len(text) < len(old) || !breaks) {
			return b.String() + ", is the same, and the file ends there"
		}
		return b.String() + ", differs in line breaks only"
	}
	if apart > 0 {
		fmt.Fprintf(&b, ", differs from line %d", c.first+apart)
	}
	b.WriteString(":")
	for i, s := range text[apart:min(len(text), apart+closestLines)] {
		from := 0
		if !utf8.ValidString(s) {
			s = strconv.Quote(s) // байты не из UTF-8 видны как \xff
		} else if i == 0 {
			from = commonRunes(s, old[apart]) - closestBefore
		}
		fmt.Fprintf(&b, "\n    %d\t%s", c.first+apart+i, cutLine(s, from))
	}
	if rest := len(text) - apart - closestLines; rest > 0 {
		fmt.Fprintf(&b, "\n    … (+%s)", plural(rest, "line"))
	}
	return b.String()
}

// cutLine оставляет от длинной строки maxQuote знаков начиная с from, а по краям — сколько знаков отрезано.
func cutLine(s string, from int) string {
	runes := []rune(s)
	from = max(min(from, len(runes)-maxQuote), 0)
	to := min(from+maxQuote, len(runes))
	cut := string(runes[from:to])
	if from > 0 {
		cut = fmt.Sprintf("(+%d) …", from) + cut
	}
	if to < len(runes) {
		cut += fmt.Sprintf("… (+%d)", len(runes)-to)
	}
	return cut
}

func commonRunes(a, b string) int {
	x, y := []rune(a), []rune(b)
	n := 0
	for n < min(len(x), len(y)) && x[n] == y[n] {
		n++
	}
	return n
}
