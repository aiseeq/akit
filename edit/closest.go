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
	closestSimilar = 0.75     // с какого сходства строка файла считается изменённой строкой OLD
	closestLines   = 12       // сколько строк места показывать
	closestShort   = 3        // строка короче («}», «);») места не определяет
	closestBefore  = 40       // сколько знаков показать до расхождения в длинной строке
	closestRunes   = 300      // сколько знаков строки сравнивать
	closestPairs   = 20000    // сколько похожих строк рассматривать: в файле из повторов место не назвать
	closestWork    = 30 << 20 // предел сравнений знаков на одну правку: отказ не должен ждать
)

// closestPlace — строки файла на диске, где OLD разошёлся с текстом: от first до last, с единицы.
type closestPlace struct {
	name        string
	first, last int
	score       float64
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
	place, ok := p.closestPlace(r, want)
	if !ok {
		return ""
	}
	return place.show(diskText(p.files[place.name]), want.all)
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
	all   []string // от первой непустой до последней
	lines []line   // те из них, что определяют место
	need  int      // сколько из lines должно найтись
}

// line — строка без отступа и лишних пробелов; at — её номер от первой непустой строки OLD.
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
	var w wanted
	all := strings.Split(old, "\n")
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	for len(all) > 0 && blank(all[0]) {
		all = all[1:]
	}
	for len(all) > 0 && blank(all[len(all)-1]) {
		all = all[:len(all)-1]
	}
	for i, s := range all {
		if l := newLine(i, s); len(l.runes) >= closestShort {
			w.lines = append(w.lines, l)
		}
	}
	w.all, w.need = all, (len(w.lines)+1)/2
	return w
}

// pair — строка OLD (номер в wanted.lines) и похожая на неё строка файла.
type pair struct {
	want, line int
	score      float64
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
				out = append(out, pair{want: i, line: k, score: 1})
			}
			continue
		}
		for k := range lines {
			if s := similarity(&w.lines[i], &lines[k], work); s >= closestSimilar {
				out = append(out, pair{want: i, line: k, score: s})
			}
		}
	}
	slices.SortFunc(out, func(a, b pair) int { return cmp.Or(a.line-b.line, a.want-b.want) })
	return out
}

// similarity — доля знаков, которые не надо менять, чтобы получить одну строку из другой; 0, если она ниже
// closestSimilar или work исчерпан.
func similarity(a, b *line, work *int) float64 {
	long := max(len(a.runes), len(b.runes))
	limit := long - int(closestSimilar*float64(long)) // больше замен сходство не допускает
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
	return 1 - float64(row[len(b.runes)])/float64(long)
}

// show печатает место от первой строки, где оно отличается от OLD: одинаковое начало агенту известно.
func (c closestPlace) show(text, old []string) string {
	text = slices.Clone(text[c.first-1 : min(c.last, len(text))])
	for i := range text {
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
		return b.String() + ", is the same, and the file ends there"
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
