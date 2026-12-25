package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// Цитаты брифа со ссылкой tl на строку транскрипта: «слова» (tl сессия:строка). Их находит withBriefRefs там, где
// разбор по дате (extractBriefQuotes) цитаты не узнал, а сверяет checkBriefRefs — с самой строкой, без поиска по дням.

// briefRefMark — ссылка в тексте и, если есть, её другие строки: «tl s:10-12», «tl s:10..12»,
// «tl s:10,14», «tl s:10, 14», «tl s:10 и :14». За числом после запятой с пробелом ссылка кончается (briefRefStop):
// «tl s:10, 4 раза» — одна строка.
// briefRefNext — следующая ссылка без «tl», как в заголовке ответа: «tl s:10, s:12»; сессия — та же или названа по id.
var (
	briefRefMark = regexp.MustCompile("\\btl\\s+`?((?:id:)?[^\\s`«»()\\[\\],;]+):([1-9][0-9]{0,8})")
	briefRefMore = regexp.MustCompile("^(?:([-–]|\\.\\.)([1-9][0-9]{0,8})|,([1-9][0-9]{0,8})|`?(?:,|;|\\s+и)\\s*`?:([1-9][0-9]{0,8})|(?:,|\\s+и)\\s+([1-9][0-9]{0,8}))")
	briefRefStop = regexp.MustCompile("^(?:(?:[-–]|\\.\\.)[0-9]+)?`?\\s*(?:[),;\\]»]|$|и\\s|\\.(?:\\s|$)|[—–]\\s)")
	briefRefNext = regexp.MustCompile("^`?(?:,|;|\\s+и)\\s*`?((?:id:)?[^\\s`«»()\\[\\],;]+):([1-9][0-9]{0,8})")
	// briefRefClock — за числом дата или время: в «tl s:10,17.12» нет строки 17.
	briefRefClock = regexp.MustCompile(`^[.:][0-9]`)
	briefRefID    = regexp.MustCompile(`^(?:id:)?[0-9a-f]{8}(?:-[0-9a-f-]+)?$`)
	// aboutQuote — цитата названа темой, а не словами: «спрашивал о «странице»».
	aboutQuote = regexp.MustCompile(`(?i)(?:^|\s)(?:о|об|про)\s+$`)
	// nameQuote — цитата — имя места, а не слова: «(тикет, «Основание», tl s:10)».
	nameQuote = regexp.MustCompile(`(?i)(?:^|[^а-яё])(?:тикет|раздел|пункт|глав|карточк|страниц)[а-яё]*,?\s+$`)
	// briefRefOther — ссылка на другое место: «… (раньше — tl s:10)».
	briefRefOther = regexp.MustCompile(`(?i)(?:раньше|ранее|позже|также|ср\.)[\s—–:,-]*$`)
)

// briefRefLines — сколько строк берётся из одной ссылки с диапазоном.
const briefRefLines = 20

// Место ссылки у цитаты: слева от ссылки — в скобках сразу за цитатой или за ней через дату, время и знаки; справа —
// сразу, после двоеточия или после пояснения с двоеточием.
var (
	refAfterInParens = regexp.MustCompile("^[*_\"”`)\\]]*\\.?\\s*(?:\\([^()«»]*\\)\\s*)*\\([^()«»]*$")
	refAfterReply    = regexp.MustCompile("^[ \\t]+(?:на\\s+[^.;:«»()]{1,60}|[0-9][0-9.: \\t]*)\\([^()«»;]*$")
	refAfterDash     = regexp.MustCompile("^[*_\"”`)\\]]*\\s*[—–-]\\s*$")
	refAfterPlain    = regexp.MustCompile("^(?:[\\s),—–*_`\":0-9~≈\\]-]|\\.[0-9]|(?i:cet|cest|utc|gmt|мск))*$")
	refBeforeColon   = regexp.MustCompile("^`?\\s*(?:\\([0-9:.\\s]*\\)\\s*)?:[\\s*_\"`>]*$")
	refBeforeOpen    = regexp.MustCompile("^`?\\s*\\(\\s*$")
	refBeforeDash    = regexp.MustCompile("^`?\\s*[—–]\\s*[*_\"`]*$")
	refBeforeProse   = regexp.MustCompile("^[^;]{0,150}:\\s*(?:[>*-]\\s*)?[*_\"`]*$")
	refBeforeWord    = regexp.MustCompile("^`?(?:,?\\s*[а-яё]*|,\\s[^.;:()«»]{0,80}):\\s*(?:[>*-]\\s*)?[*_\"`]*$")
	refBeforeClause  = regexp.MustCompile("^\\s*:\\s+[^.;:«»()—]{1,60}[\\s*_\"`]$")
	// notClause — слова перед цитатой говорят, что это не речь, а место, тема или то, на что отвечали.
	notClause = regexp.MustCompile(`(?i)(?:^|[^а-яё])(?:(?:на|о|об|про|по|см|в|из|без|к)|(?:ответ|вопрос|карточк|раздел|пункт|вариант|строк|файл|тикет)[а-яё]*)(?:[^а-яё]|$)`)
	// refBeforeAsked и askedThen — «(tl s:10), на строку «Q»: «A»»: ссылка — на ответ «A».
	refBeforeAsked   = regexp.MustCompile("(?i)^`?[\\s,:—–-]*(?:(?:в\\s+)?ответ\\s+)?на\\s+(?:[а-яё]+\\s+){0,3}$")
	askedThen        = regexp.MustCompile("^`?\\s*[:—–]\\s*[*_`]*$")
	refBeforePlain   = regexp.MustCompile("^[ \\t*_`]*$")
	newListItem      = regexp.MustCompile(`\n\s*(?:[-*•|]|[0-9]+[.)])\s`)
	quoteListBack    = regexp.MustCompile(`^[ \t]*(?:,|;|/|,?\s*и)[ \t]*$`)
	quoteListForward = regexp.MustCompile(`^[\s,;.]*(?:и\s+)?$`)
)

// Вопрос агента рядом с ответом пользователя: «на вопрос «Q» ответил «A»», «вопрос лида: «Q»; пользователь: «A»»,
// «ответил «A» на вопрос «Q»».
var (
	questionBefore  = regexp.MustCompile(`(?i)(?:^|[^а-яё])(?:(на\s+(?:[а-яё]+\s+)?)(?:вопросы?|вариант|предложение)|вопросы?)((?:\s+[^\s:;,.]+){0,6})\s*(:?)[\s*_"` + "`" + `]*$`)
	questionAsked   = regexp.MustCompile(`(?i)зада[а-яё]+\s+(?:[а-яё]+\s+)?$`)
	onQuestion      = regexp.MustCompile(`(?i)(?:^|[^а-яё])на\s+(?:[а-яё]+\s+)?(?:вопросы?|вариант|предложение)(?:[^а-яё]|$)`)
	answerAfter     = regexp.MustCompile("(?i)^[)\\]`\\s,;.—–-]*(?:[^.;]|\\.[0-9])*(?:ответ|сказал|написал|пользователь)(?:[^.;]|\\.[0-9])*$")
	userAnswerAfter = regexp.MustCompile("(?i)^[)\\]`\\s,;—–-]*(?:[аи]\\s+)?пользователь\\s(?:[^.;]|\\.[0-9])*ответ(?:[^.;]|\\.[0-9])*$")
)

// Кто говорит: последний названный перед цитатой. В родительном падеже — только при слове о речи («слова пользователя»,
// но не «спросил пользователя»), в прочих косвенных это адресат.
var (
	briefSpeakerWord = regexp.MustCompile(`(?i)(?:^|[^а-яё])((?:пользовател|автор|лид|агент|мастер|бойц|боец|проверяющ)[а-яё]*)`)
	speechOf         = regexp.MustCompile(`(?i)(?:(?:слов|реплик|ответ|решени|цитат|просьб|поручени|задани|сообщени|указани|замечани|требовани|вопрос|фраз|` +
		`правк|пожелани|предложени|вариант|комментари|уточнени|отзыв|постановк|разрешени|согласи|письм|мнени|претензи|жалоб|формулировк|мысл|иде[яиюей]|правил|желани|намерени|критери|приказ|команд)[а-яё]*|(?:^|[^а-яё])цел(?:ь|и|ью|ей|ям|ями|ях)|(?:^|[^а-яё])от)\s+(?:самого\s+)?$`)
	speechAnswered = regexp.MustCompile(`(?i)(?:на\s+вопрос[а-яё]*|ответ[а-яё]*\s+на\s+[а-яё]+)\s+$`)
	speechDenied   = regexp.MustCompile(`(?i)(?:^|[^а-яё])не\s+(?:слов[а-яё]*\s+)?$`)
	// speechReplied — «на вопрос лида» перед «ответил»: названный спрашивал, а говорит тот, кто назван раньше.
	speechReplied = regexp.MustCompile(`(?i)(?:^|[^а-яё])на\s+(?:[а-яё]+\s+)?(?:вопрос|предложени|вариант|замечани|письм|сообщени)[а-яё]*\s+$`)
	replyFollows  = regexp.MustCompile(`(?i)^\s*(?:\([^()]*\)\s*)?(?:` + replyVerb + `)`)
	// authorOf — автор не проекта, а чужой вещи: «слова автора письма».
	authorOf      = regexp.MustCompile(`(?i)^\s+(?:письм|сообщени|коммит|правк|тикет|бриф|статьи|док|задани|отчёт|ревью|разбор|библиотек|пакет|скилл|код|скрипт)`)
	briefHeader   = regexp.MustCompile(`^\s*(?:#|\*\*.*\*\*\s*$)|:[\s*_]*$`)
	briefListItem = regexp.MustCompile(`^\s*(?:[-*•|>«]|[0-9]+[.)]\s)`)
)

// replyVerb — слово о том, что сказал отвечающий.
const replyVerb = `ответил|сказал|написал|согласил|разрешил|решил|выбрал|велел|подтвердил|уточнил|возразил`

type speaker int

const (
	nobody speaker = iota
	theUser
	another
)

var speakerNames = map[string]struct {
	who speaker
	of  bool // родительный падеж
}{
	"пользователь": {theUser, false}, "пользователя": {theUser, true},
	"автор": {theUser, false}, "автора": {theUser, true},
	"лид": {another, false}, "лида": {another, true},
	"агент": {another, false}, "агента": {another, true},
	"мастер": {another, false}, "мастера": {another, true},
	"боец": {another, false}, "бойца": {another, true},
	"проверяющий": {another, false}, "проверяющего": {another, true},
}

func lastSpeaker(text string) speaker {
	who := nobody
	for _, m := range briefSpeakerWord.FindAllStringSubmatchIndex(text, -1) {
		name, known := speakerNames[strings.ToLower(text[m[2]:m[3]])]
		before := lastWords(text[:m[2]])
		switch {
		case !known || name.of && !speechOf.MatchString(before):
		case name.who == another && name.of && speechReplied.MatchString(before) && replyFollows.MatchString(text[m[3]:]):
		case strings.HasPrefix(text[m[2]:], "автор") && authorOf.MatchString(text[m[3]:]):
			who = another
		case name.who == theUser && (speechDenied.MatchString(before) || name.of && speechAnswered.MatchString(before)):
			who = another
		default:
			who = name.who
		}
	}
	return who
}

// refQuote — цитата абзаца и её ссылки.
type refQuote struct {
	open, end int
	mark      int // длина открывающей кавычки
	close     int // и закрывающей
	refs      []string
	cited     int  // конец последней ссылки за цитатой; 0 — ссылка перед ней
	direct    bool // ссылка у самой цитаты, а не у соседней по списку
	soft      bool // ссылка стоит у вопроса: ответ может быть не в этой строке
	question  bool
	ahead     bool // ссылка стоит перед цитатой
}

// briefRefQuotes — цитаты абзаца, к которым относится ссылка tl.
type briefRefQuotes struct {
	text   string // абзац
	blank  string // он же без слов цитат и без ссылок, места те же
	quotes []refQuote
	loose  []int // начала цитат, рядом с которыми стоит ссылка, а к чему она относится, не понять
}

// withBriefRefs добавляет к словам абзаца text[from:to], узнанным по дате, цитаты со ссылкой tl, по порядку в тексте.
// Пометка с датой, у которой разбор по дате цитаты не нашёл, уступает место своей цитате со ссылкой. skipped — места
// в абзаце цитат со ссылкой, которых среди слов нет.
func withBriefRefs(text string, from, to int, dated []briefWord) (words []briefWord, skipped []int) {
	paragraph := text[from:to]
	if !briefRefMark.MatchString(paragraph) {
		return dated, nil
	}
	p := parseRefQuotes(paragraph)
	words = slices.Clone(dated)
	added := false
	for i := range p.quotes {
		q := &p.quotes[i]
		if q.datedIn(dated, paragraph) {
			continue
		}
		if len(q.refs) == 0 || q.question {
			if len(q.refs) > 0 || slices.Contains(p.loose, q.open) {
				skipped = append(skipped, q.open)
			}
			continue
		}
		before := p.blank[:q.open]
		if i > 0 {
			before = p.blank[p.quotes[i-1].end:q.open]
		}
		before = lastWords(before)
		if nameQuote.MatchString(before) {
			skipped = append(skipped, q.open)
			continue
		}
		askedAfter := i > 0 && questionQuoted.MatchString(before) && lastSpeaker(before) != theUser // «A» — ответ на вопрос: «Q»
		named := !q.soft && !askedAfter && !aboutQuote.MatchString(before) && briefSpeakerOf(text, from, p.blank[:q.open]) == theUser ||
			q.cited > 0 && lastSpeaker(p.blank[q.end:q.cited]) == theUser
		word := briefWord{raw: paragraph[q.open:q.end] + " (tl " + strings.Join(q.refs, ", ") + ")", fragment: q.words(paragraph), isQuote: true,
			refs: q.refs, named: named, at: q.open, end: q.end}
		word.fragment = quotedDots.ReplaceAllString(word.fragment, "…")
		if emptyQuote(word.fragment) {
			word.badCause = "empty quote"
		}
		if named {
			words = p.withoutExplained(q, words)
		}
		words = append(words, word)
		added = true
	}
	if added {
		sort.SliceStable(words, func(i, j int) bool { return words[i].at < words[j].at })
	}
	return words, skipped
}

// questionQuoted — за цитатой ответа названо, на что он дан.
var questionQuoted = regexp.MustCompile(`(?i)(?:^|[^а-яё])ответ\s+на\s+(?:[а-яё]+\s+)?(?:вопрос|предложени|вариант|замечани|письм|сообщени)`)

// quotedDots — пропуск, набранный точками.
var quotedDots = regexp.MustCompile(`\.{3,}`)

// lastWords — конец текста: образцам с «$» хватает его, а поиск по всему абзацу до каждой цитаты стоил бы квадрат длины.
func lastWords(text string) string {
	const tail = 200
	if len(text) <= tail {
		return text
	}
	from := len(text) - tail
	for !utf8.RuneStart(text[from]) {
		from++
	}
	return text[from:]
}

func (q *refQuote) words(paragraph string) string {
	return paragraph[q.open+q.mark : q.end-q.close]
}

// datedIn — цитату уже узнал разбор по дате: как слова пользователя или как вопрос, на который они отвечают.
func (q *refQuote) datedIn(dated []briefWord, paragraph string) bool {
	for i := range dated {
		w := &dated[i]
		if !w.unquoted && (q.open < w.end && w.at < q.end || w.question != "" && w.question == q.words(paragraph)) {
			return true
		}
	}
	return false
}

// withoutExplained — words без пометок, цитата которых — q.
func (p *briefRefQuotes) withoutExplained(q *refQuote, words []briefWord) []briefWord {
	kept := words[:0]
	for i := range words {
		if !words[i].unquoted || !p.explains(q, &words[i]) {
			kept = append(kept, words[i])
		}
	}
	return kept
}

// explains — пометка w без цитаты говорит о цитате q: стоит в её скобках со ссылкой или перед ней в том же предложении.
func (p *briefRefQuotes) explains(q *refQuote, w *briefWord) bool {
	if w.at >= q.end {
		return w.at < q.cited
	}
	if w.end > q.open {
		return false
	}
	between := p.blank[w.end:q.open]
	return !strings.Contains(between, ";") && !sentenceEnd.MatchString(between) && !newListItem.MatchString(between)
}

func parseRefQuotes(paragraph string) *briefRefQuotes {
	p := &briefRefQuotes{text: paragraph}
	blank := []byte(paragraph)
	clear := func(from, to int) {
		for i := from; i < to; i++ {
			blank[i] = ' '
		}
	}
	for at := 0; ; {
		rel := strings.Index(paragraph[at:], "«")
		if rel < 0 {
			break
		}
		open := at + rel
		end := quoteEnd(paragraph, open)
		if end < 0 {
			at = open + len("«")
			continue
		}
		p.quotes = append(p.quotes, refQuote{open: open, end: end, mark: len("«"), close: len("»")})
		clear(open, end)
		at = end
	}
	var marks []refMark
	for _, m := range briefRefMark.FindAllStringSubmatchIndex(paragraph, -1) {
		if blank[m[0]] == ' ' { // внутри цитаты
			continue
		}
		refs, end := briefRefsAt(paragraph, m)
		marks = append(marks, refMark{start: m[0], end: end, refs: refs, other: briefRefOther.MatchString(lastWords(paragraph[:m[0]]))})
		clear(m[0], end)
	}
	p.blank = string(blank)
	for _, m := range marks {
		at, before := -1, false
		if !m.other {
			if at, before = p.quoteOf(m.start, m.end); at < 0 {
				at, before = p.plainQuote(m.start, m.end)
			}
		}
		if at < 0 {
			if at = p.beside(m.start, m.end); at >= 0 {
				p.loose = append(p.loose, p.quotes[at].open)
			}
			continue
		}
		q := &p.quotes[at]
		q.refs, q.direct = append(q.refs, m.refs...), true
		if before {
			q.ahead = true
		} else {
			q.cited = m.end
		}
	}
	p.moveQuestions()
	p.shareRefs()
	return p
}

// refMark — ссылка на месте start-end; other — на другое место, а не на строку цитаты.
type refMark struct {
	start, end int
	refs       []string
	other      bool
}

// around — номера цитат слева и справа от места start-end, -1 — нет, и текст между ними и этим местом.
func (p *briefRefQuotes) around(start, end int) (left, right int, gap, after string) {
	right = slices.IndexFunc(p.quotes, func(q refQuote) bool { return q.open >= end })
	left = len(p.quotes) - 1
	if right >= 0 {
		left = right - 1
	}
	gap, after = p.blank[:start], p.blank[end:]
	if left >= 0 {
		gap = p.blank[p.quotes[left].end:start]
	}
	if right >= 0 {
		after = p.blank[end:p.quotes[right].open]
	}
	return left, right, gap, after
}

// beside — цитата в одном предложении со ссылкой на месте start-end: слева, а если там нет — справа; -1 — нет.
func (p *briefRefQuotes) beside(start, end int) int {
	left, right, gap, after := p.around(start, end)
	same := func(at int, between string) bool {
		return at >= 0 && !strings.Contains(between, ";") && !newListItem.MatchString(between) && !sentenceEnd.MatchString(between)
	}
	switch {
	case same(left, gap):
		return left
	case same(right, after):
		return right
	}
	return -1
}

// plainQuote — цитата в кавычках „…“, “…” или "…" вплотную к ссылке на месте start-end; она встаёт в p.quotes.
// Вдали от ссылки такие кавычки цитатой не считаются: ими пишут и код, и названия.
func (p *briefRefQuotes) plainQuote(start, end int) (at int, before bool) {
	left, right, gap, after := p.around(start, end)
	inParens := strings.LastIndex(gap, "(") > strings.LastIndex(gap, ")")
	insert := func(at, open, mark, closing int) {
		_, size := utf8.DecodeRuneInString(p.blank[closing:])
		q := refQuote{open: open, end: closing + size, mark: mark, close: size}
		p.quotes = slices.Insert(p.quotes, at, q)
		p.blank = p.blank[:q.open] + strings.Repeat(" ", q.end-q.open) + p.blank[q.end:]
	}
	if open := strings.IndexAny(after, "\"„“"); open >= 0 && (refBeforeColon.MatchString(after[:open]) || introducesQuote(after[:open], inParens)) {
		first, size := utf8.DecodeRuneInString(after[open:])
		if closing := strings.IndexAny(after[open+size:], closingOf[first]); closing > 0 && plainWords.MatchString(after[open+size:][:closing]) {
			if right < 0 {
				right = len(p.quotes)
			}
			insert(right, end+open, size, end+open+size+closing)
			return right, true
		}
	}
	closing := strings.LastIndexAny(gap, "\"“”")
	if closing < 0 {
		return -1, false
	}
	last, size := utf8.DecodeRuneInString(gap[closing:])
	tail := gap[closing+size:]
	open := strings.LastIndexAny(gap[:closing], openingOf[last])
	if open < 0 || newListItem.MatchString(gap[open:]) || !refAfterInParens.MatchString(tail) && !refAfterPlain.MatchString(tail) {
		return -1, false
	}
	_, mark := utf8.DecodeRuneInString(gap[open:])
	if !plainWords.MatchString(gap[open+mark : closing]) {
		return -1, false
	}
	insert(left+1, start-len(gap)+open, mark, start-len(gap)+closing)
	return left + 1, false
}

// plainWords — в кавычках слова, а не кусок JSON между двумя строками.
var plainWords = regexp.MustCompile("^[\\[(*_`>]*[\\pL\\pN…][^{}]*\\S$|^[\\pL\\pN]$|^\\.{3}")

// closingOf и openingOf — пары кавычек, кроме «».
var (
	closingOf = map[rune]string{'"': "\"", '„': "“”", '“': "”"}
	openingOf = map[rune]string{'"': "\"", '“': "„", '”': "„“"}
)

// briefRefsAt — строки ссылки m и ссылок за ней без «tl», каждая отдельной ссылкой, и конец их текста.
func briefRefsAt(text string, m []int) ([]string, int) {
	refs, end := briefRefLinesAt(text, m)
	for {
		next := briefRefNext.FindStringSubmatchIndex(text[end:])
		if next == nil {
			return refs, end
		}
		for i := range next {
			next[i] += end
		}
		if id := text[next[2]:next[3]]; id != text[m[2]:m[3]] && !briefRefID.MatchString(id) {
			return refs, end
		}
		var more []string
		more, end = briefRefLinesAt(text, next)
		refs = append(refs, more...)
	}
}

// briefRefLinesAt — строки одной ссылки m, каждая отдельной ссылкой, и конец её текста.
func briefRefLinesAt(text string, m []int) ([]string, int) {
	id, end := text[m[2]:m[3]], m[1]
	last := decimal(text[m[4]:m[5]])
	lines := []int{last}
	for {
		more := briefRefMore.FindStringSubmatchIndex(text[end:])
		if more == nil {
			break
		}
		stop := end + more[1]
		if more[6] >= 0 && briefRefClock.MatchString(text[stop:]) || more[10] >= 0 && !briefRefStop.MatchString(text[stop:]) {
			break
		}
		for _, at := range []int{4, 6, 8, 10} {
			if more[at] < 0 {
				continue
			}
			n := decimal(text[end+more[at] : end+more[at+1]])
			if at == 4 {
				for last++; last < n && len(lines) < briefRefLines; last++ {
					lines = append(lines, last)
				}
			}
			lines, last = append(lines, n), n
		}
		end = stop
	}
	refs := make([]string, 0, min(len(lines), briefRefLines))
	for _, n := range lines[:min(len(lines), briefRefLines)] {
		refs = append(refs, id+":"+strconv.Itoa(n))
	}
	return refs, end
}

// decimal — число из цифр: образцы ссылки берут их не больше девяти, и ошибки здесь быть не может.
func decimal(digits string) int {
	n, err := strconv.Atoi(digits)
	if err != nil {
		panic(fmt.Sprintf("line number of a reference: %v", err))
	}
	return n
}

// quoteOf — номер цитаты, к которой относится ссылка на месте start-end, и стоит ли ссылка перед ней; -1 — ни к одной.
func (p *briefRefQuotes) quoteOf(start, end int) (at int, before bool) {
	left, right, gap, after := p.around(start, end)
	inParens := strings.LastIndex(gap, "(") > strings.LastIndex(gap, ")")
	sameItem := left >= 0 && !newListItem.MatchString(gap)
	switch {
	case right >= 0 && (refBeforeColon.MatchString(after) || !inParens && refBeforeOpen.MatchString(after) ||
		!inParens && refBeforeDash.MatchString(after) && !(sameItem && refAfterDash.MatchString(gap))):
		return right, true
	case sameItem && refAfterInParens.MatchString(gap):
		return left, false
	case right >= 0 && introducesQuote(after, inParens):
		return right, true
	case sameItem && (refAfterPlain.MatchString(gap) || refAfterReply.MatchString(gap)):
		return left, false
	case right >= 0 && p.asked(right, after, inParens):
		p.quotes[right].question = true
		return right + 1, true
	}
	return -1, false
}

// asked — цитата right, до которой от ссылки стоит after, — то, на что пользователь ответил следующей цитатой.
func (p *briefRefQuotes) asked(right int, after string, inParens bool) bool {
	if right+1 == len(p.quotes) || !askedThen.MatchString(p.blank[p.quotes[right].end:p.quotes[right+1].open]) {
		return false
	}
	if inParens {
		var closed bool
		if _, after, closed = strings.Cut(after, ")"); !closed {
			return false
		}
	}
	return refBeforeAsked.MatchString(after)
}

// introducesQuote — текст after между ссылкой и цитатой за ней оставляет их вместе: пуст или пояснение с двоеточием.
func introducesQuote(after string, inParens bool) bool {
	prose := refBeforeWord
	if inParens {
		var closed bool
		if _, after, closed = strings.Cut(after, ")"); !closed {
			return false
		}
		prose = refBeforeProse
		if refBeforeClause.MatchString(after) && !notClause.MatchString(after) && lastSpeaker(after) != another {
			return true
		}
	}
	return refBeforePlain.MatchString(after) ||
		prose.MatchString(after) && !sentenceEnd.MatchString(after) && !markerDate.MatchString(after) &&
			lastSpeaker(parenthesized.ReplaceAllString(after, " ")) != another
}

// moveQuestions: ссылка у вопроса агента относится к ответу пользователя рядом с ним, а сам вопрос не сверяется.
func (p *briefRefQuotes) moveQuestions() {
	for i := range p.quotes {
		q := &p.quotes[i]
		if !q.direct {
			continue
		}
		start := 0
		if i > 0 {
			start = p.quotes[i-1].end
		}
		before, after, next := p.blank[start:q.open], "", i+1 < len(p.quotes)
		if next {
			after = p.blank[max(q.end, q.cited):p.quotes[i+1].open]
		}
		if !p.isQuestion(q, before, after, next) {
			continue
		}
		q.question = true
		switch {
		case next && !p.quotes[i+1].direct && answerAfter.MatchString(after) && !sentenceEnd.MatchString(after):
			p.quotes[i+1].refs, p.quotes[i+1].soft = q.refs, true
		case i > 0 && !p.quotes[i-1].direct && onQuestion.MatchString(before) && !strings.Contains(before, ";") && !sentenceEnd.MatchString(before):
			p.quotes[i-1].refs, p.quotes[i-1].cited = q.refs, q.cited
		}
	}
}

func (p *briefRefQuotes) isQuestion(q *refQuote, before, after string, next bool) bool {
	plain := strings.ToLower(parenthesized.ReplaceAllString(before, " "))
	m := questionBefore.FindStringSubmatchIndex(plain)
	if m == nil {
		return next && userAnswerAfter.MatchString(after) && lastSpeaker(p.blank[:q.open]) != theUser
	}
	of := strings.Fields(plain[m[4]:m[5]])
	if slices.ContainsFunc(of, func(w string) bool { return slices.Contains(questionOfUser, w) }) {
		return false
	}
	if m[2] >= 0 && questionReplied.MatchString(plain[m[4]:m[5]]) { // «на вопрос лида ответил «A»», «… пользователь: «A»»
		return false
	}
	// «на вопрос о сроках: «A»», «на предложение лида — «A»» — ответ, если за цитатой не сказано «ответил»
	if m[2] >= 0 && (m[6] < m[7] || questionDash.MatchString(plain[m[4]:m[5]])) {
		return answerVerb.MatchString(strings.TrimLeft(after, ")]` \t\r\n,"))
	}
	asked, _, _ := strings.Cut(plain, "вопрос")
	return m[2] >= 0 || !questionAsked.MatchString(asked) || lastSpeaker(plain) != theUser
}

var (
	questionReplied = regexp.MustCompile(`(?:^|\s)(?:(?:` + replyVerb + `)[а-яё]*|пользователь|автор)(?:\s|$)`)
	questionDash    = regexp.MustCompile(`\s[—–-]$`)
)

// questionOfUser — после слова «вопрос»: спрашивал пользователь, сам или лида.
var questionOfUser = []string{"пользователя", "лиду", "агенту", "мастеру", "бойцу"}

var parenthesized = regexp.MustCompile(`\([^()]*\)`)

// shareRefs: «A», «B» (tl s:10) и (tl s:10): «A», «B» — ссылка на обе цитаты.
func (p *briefRefQuotes) shareRefs() {
	share := func(from, step int, list *regexp.Regexp) {
		q := &p.quotes[from]
		for i := from + step; i >= 0 && i < len(p.quotes); i += step {
			next := &p.quotes[i]
			first, second := min(i, i-step), max(i, i-step)
			if len(next.refs) > 0 || next.question || !list.MatchString(p.blank[p.quotes[first].end:p.quotes[second].open]) {
				return
			}
			next.refs, next.cited, next.soft = q.refs, q.cited, q.soft
		}
	}
	for i := range p.quotes {
		switch q := &p.quotes[i]; {
		case q.question || !q.direct:
		case q.ahead:
			share(i, 1, quoteListForward)
		default:
			share(i, -1, quoteListBack)
		}
	}
}

// briefSpeakerOf — кто говорит цитату, перед которой в абзаце с места from стоит before: названный в её предложении,
// иначе — в заголовке её списка или раздела.
func briefSpeakerOf(text string, from int, before string) speaker {
	item := 0
	if marks := newListItem.FindAllStringIndex(before, -1); marks != nil {
		item = marks[len(marks)-1][0] + 1
	}
	sentence := before[item:]
	if ends := sentenceEnd.FindAllStringIndex(sentence, -1); ends != nil {
		sentence = sentence[ends[len(ends)-1][0]:]
	}
	if who := lastSpeaker(sentence); who != nobody {
		return who
	}
	for row := range backwardLines(text[:from+item]) {
		switch {
		case strings.TrimSpace(row) == "":
		case briefHeader.MatchString(row):
			return lastSpeaker(row)
		case !briefListItem.MatchString(row):
			return nobody
		}
	}
	return nobody
}

func backwardLines(text string) func(func(string) bool) {
	return func(yield func(string) bool) {
		text = strings.TrimSuffix(text, "\n")
		for text != "" {
			at := strings.LastIndexByte(text, '\n')
			if !yield(text[at+1:]) || at < 0 {
				return
			}
			text = text[:at]
		}
	}
}

func emptyQuote(fragment string) bool {
	return strings.TrimFunc(strings.ReplaceAll(fragment, "[…]", "…"), func(r rune) bool { return r == '…' || unicode.IsSpace(r) }) == ""
}

// briefRefEvent — строка транскрипта по ссылке: слова пользователя words или причина, по которой их там нет.
type briefRefEvent struct {
	path    string
	words   *transcript.Event
	whose   string // чьи это слова, если не пользователя
	missing string // ссылка ни на что не указывает
}

// line — слова пользователя по ссылке как строка ответа; words не nil.
func (event briefRefEvent) line() line {
	ev := event.words
	l := line{no: ev.Line, t: ev.Time, user: true, ask: ev.Role == transcript.Ask, text: ev.Text, match: ev.Text}
	if l.ask {
		l.match = ev.Answer
	}
	return l
}

// checkBriefRefs сверяет цитаты со ссылкой tl с их строками, с каждой и со всеми вместе: hit — реплика найдена (у
// цитаты из нескольких — первая), badCause — почему нет. Чужая цитата, которую бриф не называет словами пользователя, из
// слов уходит: unownedRows — строки брифа с такими.
func checkBriefRefs(words []briefWord, e env, until time.Time) (kept []briefWord, unownedRows []int, err error) {
	read := make(map[string]briefRefEvent)
	kept = make([]briefWord, 0, len(words))
	for i := range words {
		word := words[i]
		if word.refs == nil || word.badCause != "" {
			kept = append(kept, word)
			continue
		}
		foreign, err := word.checkRefs(until, func(ref string) (event briefRefEvent, err error) {
			event, known := read[ref]
			if !known {
				if event, err = readBriefRef(e.home, ref); err != nil {
					return event, fmt.Errorf("tl %s: %w", ref, err)
				}
				read[ref] = event
			}
			return event, nil
		})
		if err != nil {
			return nil, nil, err
		}
		if word.hit != nil || !foreign || word.named {
			kept = append(kept, word)
		} else {
			unownedRows = append(unownedRows, word.row)
		}
	}
	return kept, unownedRows, nil
}

// uncheckedRefs — сообщение о цитатах со ссылкой tl на строках брифа rows, которых среди сверенных слов нет.
func uncheckedRefs(rows []int) string {
	if len(rows) == 0 {
		return ""
	}
	slices.Sort(rows)
	noun, lines := "quotes", "lines"
	if len(rows) == 1 {
		noun = "quote"
	}
	unique := slices.Compact(slices.Clone(rows))
	if len(unique) == 1 {
		lines = "line"
	}
	numbers := make([]string, len(unique))
	for i, n := range unique {
		numbers[i] = strconv.Itoa(n)
	}
	return fmt.Sprintf("%d %s with a tl reference not checked, %s %s of the brief", len(rows), noun, lines, strings.Join(numbers, ", "))
}

// checkRefs сверяет цитату со строками всех её ссылок, которые даёт read, и ставит hit или badCause; foreign — все они не
// слова пользователя. Набранное в любой из строк важнее вставки.
func (w *briefWord) checkRefs(until time.Time, read func(ref string) (briefRefEvent, error)) (foreign bool, err error) {
	foreign = true
	var typed, whole []string // слова пользователя по всем ссылкам: набранные и вместе со вставками
	var first *hit
	for _, ref := range w.refs {
		event, err := read(ref)
		if err != nil {
			return false, err
		}
		found, cause, alien := w.checkRef(event, until)
		foreign = foreign && alien
		if found != nil {
			w.hit = found
			if !found.pasted {
				break
			}
		}
		if cause != "" && w.badCause == "" {
			w.badCause = "tl " + ref + ": " + cause
		}
		if event.words != nil && !event.words.Time.After(until) {
			l := event.line()
			typedText, wholeText, _ := pasteTexts(searchableText(l))
			typed, whole = append(typed, typedText), append(whole, wholeText)
			if first == nil {
				first = &hit{path: event.path, line: l}
			}
		}
	}
	switch {
	case w.hit != nil && !w.hit.pasted:
	case w.together(typed):
		w.hit = first
	case w.hit == nil && w.together(whole):
		first.pasted = true
		w.hit = first
	}
	if w.hit != nil {
		w.badCause = ""
	}
	return foreign, nil
}

// together — цитата лежит в нескольких репликах texts. Между ними встаёт «…»: часть цитаты без пропуска — в одной реплике.
func (w *briefWord) together(texts []string) bool {
	return len(texts) > 1 && hasWords(briefTextFragment(strings.Join(texts, " … ")), briefQuoteFragment(w.fragment))
}

// checkRef ищет цитату в словах строки event; cause — почему её там нет, alien — слова не пользователя.
func (w *briefWord) checkRef(event briefRefEvent, until time.Time) (found *hit, cause string, alien bool) {
	if event.missing != "" {
		return nil, event.missing, false
	}
	if event.words == nil {
		return nil, "not the user's words: " + event.whose, true
	}
	l := event.line()
	at := quotePlace(searchableText(l), w.fragment)
	switch {
	case at == nowhere:
		if l.ask && quotePlace(l.text, w.fragment) != nowhere {
			return nil, "not the user's words: the question of the dialog, not the answer", true
		}
		return nil, "the user's line has no such words", false
	case l.t.After(until):
		return nil, "the line is later than the brief time", false
	}
	l.pasted = at == inPaste
	return &hit{path: event.path, line: l}, "", false
}

// readBriefRef читает строку по ссылке: из базы, а если база её не даёт — из файла. Транскрипт, где в роли
// пользователя говорит агент, не читается.
func readBriefRef(home, ref string) (briefRefEvent, error) {
	roots := transcript.EventRootsForHome(home)
	if db := workingWordDB(); db != nil {
		var event briefRefEvent
		err := db.read(func() (err error) {
			event, err = db.briefRef(ref, roots)
			return err
		})
		if err == nil || !errors.Is(err, errReadFile) {
			return event, err
		}
	}
	source, _, err := transcript.ResolveEventRef(ref, roots)
	if err != nil {
		return noBriefRef(err)
	}
	return briefRefEventOf(source, roots, func() ([]transcript.Event, error) {
		_, _, events, err := transcript.FindEvents(ref, roots)
		return events, err
	})
}

// noBriefRef: ссылка ни на что не указывает — ответ, а не ошибка, если файлы прочитаны и база не отказала: транскрипт,
// которого на диске нет, знает только она.
func noBriefRef(err error) (briefRefEvent, error) {
	if activeWordDB != nil && activeWordDB.failed.Load() {
		return briefRefEvent{}, fmt.Errorf("%w: %w", errDatabaseFailed, err)
	}
	var file *fs.PathError
	if errors.As(err, &file) && !errors.Is(err, fs.ErrNotExist) {
		return briefRefEvent{}, err
	}
	return briefRefEvent{missing: err.Error()}, nil
}

func (d *wordDB) briefRef(ref string, roots transcript.EventRoots) (briefRefEvent, error) {
	files, err := transcript.RefFiles(context.Background(), d.client, roots.Home, ref)
	if transcriptdb.IsSourceError(err) {
		return briefRefEvent{}, err
	}
	d.answered()
	source, _, err := transcript.ResolveEventInFiles(ref, roots, files, transcript.EventLookupOptions{})
	if err != nil {
		return briefRefEvent{}, errReadFile // файл ещё не загружен, или ссылка неверна: скажет диск
	}
	return briefRefEventOf(source, roots, func() ([]transcript.Event, error) {
		for i := range files {
			if files[i].Path != source.Path {
				continue
			}
			if err := tailStays(files[i]); err != nil {
				return nil, err
			}
		}
		_, _, events, err := transcript.FindEventsInFiles(context.Background(), ref, roots, files, d.client, transcript.EventLookupOptions{})
		if errors.Is(err, transcript.ErrEventQuery) && !transcriptdb.IsSourceError(err) {
			return nil, errReadFile
		}
		return events, err
	})
}

func briefRefEventOf(source transcript.Source, roots transcript.EventRoots, read func() ([]transcript.Event, error)) (briefRefEvent, error) {
	if _, alien := transcript.UserSession(source.Path, roots.Claude); alien != "" {
		return briefRefEvent{path: source.Path, whose: alien}, nil
	}
	events, err := read()
	if errors.Is(err, fs.ErrNotExist) {
		return noBriefRef(err)
	}
	if err != nil {
		return briefRefEvent{}, err
	}
	words, whose := transcript.UserEvent(events)
	event := briefRefEvent{path: source.Path, words: words, whose: whose}
	if words == nil && whose == "" {
		event.missing = "no words at this line"
	}
	return event, nil
}

// briefRefContext — реплика h, ответ агента перед ней и реплики пользователя после неё: по событиям базы, а если их не
// хватает — по строкам транскрипта.
func briefRefContext(h hit, contexts map[string][]line, until time.Time) ([]line, error) {
	around := func(lines []line) []line {
		at := findLine(lines, h.line)
		for i := at - 1; i >= 0; i-- {
			if !lines[i].user && lines[i].warning == "" {
				return append([]line{lines[i]}, lines[at:]...)
			}
		}
		return lines[max(at, 0):]
	}
	if db := workingWordDB(); db != nil && contexts[h.path] == nil {
		lines, err := db.lines(h.path)
		switch {
		case err == nil && findLine(lines, h.line) >= 0:
			contexts[h.path] = lines
		case err != nil && !errors.Is(err, errReadFile) && !isTranscriptFileError(err):
			setWordFreshnessFailure(err)
		}
	}
	if lines, ok := contexts[h.path]; ok {
		return around(lines), nil
	}
	lines, _, err := readBriefQuoteContext(h.path, h.t, until, math.MaxInt)
	if err != nil {
		return nil, err
	}
	if findLine(lines, h.line) >= 0 {
		return lines, nil
	}
	if lines, err = contextLines(h.path, contexts); err != nil { // вызов окна вопроса был раньше прочитанного
		return nil, err
	}
	return around(lines), nil
}
