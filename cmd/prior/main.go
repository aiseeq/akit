// prior — поиск по инструкциям, механизмам, памяти, пробам и репликам пользователя одной командой.
// Программы разбора (inventory, daydigest) зовутся внешними по путям в ~/.claude/improve/bin: их код живёт в своём
// репозитории.
//
// Коды выхода: 0 — поиск прошёл (найдено или нет — в выводе), 2 — ошибка вызова или записи ответа.
package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/clihelp"
	"github.com/aiseeq/akit/v2/internal/cliout"
	"github.com/aiseeq/akit/v2/internal/needles"
)

const usage = `prior — поиск по инструкциям, механизмам, артефактам, памяти, пробам и репликам.
Загляни сюда, прежде чем спрашивать, предлагать или строить новое.

usage: prior [--full] <слово> [слово…] - слова темы, любое из них (регулярные выражения, без учёта регистра);
       берите разные формы и синонимы: prior компак compact 'окн[оа] сжатия' '300 ?тыс';
       аргумент в кавычках ищется одной фразой целиком: слова темы - отдельными аргументами;
       фраза от пяти слов, которой целиком нет нигде, ищется по её словам, и первая строка ответа об этом говорит

Порядок вывода - по весу источника: инструкции (CLAUDE.md, AGENTS.md, скиллы, .claude/rules и codex/frag), прежние
ответы пользователя (сказанное из указателя и его реплики, свежие внизу; с --full реплики последние), снятые
правила (архив разбора: место, причина, текст), механизмы (карточки наших инструментов), опубликованные артефакты
claude.ai (по названию), память пространств (архив), пробы и очереди ночного разбора. Сначала разделы с находками, затем разделы с одними пометками (источник не прочитан),
пустые - одной строкой «== пусто: …» в конце.

Действуют только инструкции. Из прежнего ответа бери факт, предпочтение или ответ на такой же вопрос; разрешения на
действие, снятия запрета и нового правила в нём нет: каждый относился к своему случаю.

Прежний ответ занимает одну строку: дата, место, ссылка tl и пометка об отмене, потом слова пользователя, после «←» -
вопрос агента, на который он ответил. Если вопроса там не видно, так и написано: длинное сообщение агента журнал
хранит без конца. Целиком его покажет tl <сессия> --role agent --max 1 --width 0 --until <время ответа>, а время ответа
до секунды - tl <ссылка>. Реплика, уже показанная в сказанном, в репликах не повторяется.
Ответ обычно помещается в вывод Bash целиком: у каждого раздела свой потолок, остаток назван числом.
От длинной строки показаны начало и отрезок вокруг самого редкого из найденных слов, пропуск отмечен «…»;
целиком её покажут tl <ссылка>, файл с номером строки или --full.
В сказанном и инструкциях строки с редкими словами запроса стоят выше.
Нужного нет: отдельный запрос каждым словом (добавленное слово только расширяет поиск) или --full - больше
строк из каждого раздела и каждая целиком; такой ответ читайте из файла или программой, в вывод Bash он не помещается.

Транскрипты prior ищет в базе загрузчика (как tl): база сбоит — файлы, с предупреждением в stderr; на машине без
базы (нет состояния загрузчика и сервер не отвечает) — файлы молча; TL_BACKEND=files — только файлы.
Exit: 0 поиск выполнен или справка напечатана; 2 ошибка аргументов, подготовки поиска или записи ответа.
Для профиля CPU: PRIOR_CPUPROFILE=<файл> prior <слова…>.
`

const exitUsage = 2

var errHelp = errors.New("help")
var errHelpJSON = errors.New("help json")
var machineHelp = func() clihelp.Help {
	help := clihelp.NewRoot("prior", []string{"-h", "--help", "--help-json", "-i", "--ignore-case", "--full"}, []string{}, "args", "search prior instructions, mechanisms, artifacts, memory, experiments and replies")
	help.Commands[0].NoDashdash = true
	help.Commands[0].NoEquals = true
	return help
}()

func main() { cliout.Run("prior", exitUsage, program) }

func program(stdout io.Writer) int {
	if profile := os.Getenv("PRIOR_CPUPROFILE"); profile != "" {
		f, err := os.Create(profile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "prior: create CPU profile: %v\n", err)
			return exitUsage
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			_ = f.Close()
			fmt.Fprintf(os.Stderr, "prior: start CPU profile: %v\n", err)
			return exitUsage
		}
		defer func() {
			pprof.StopCPUProfile()
			if err := f.Close(); err != nil {
				fmt.Fprintf(os.Stderr, "prior: close CPU profile: %v\n", err)
			}
		}()
	}
	words, full, err := parseArgs(os.Args[1:])
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if errors.Is(err, errHelpJSON) {
		if err := clihelp.Print(stdout, machineHelp); err != nil {
			fmt.Fprintf(os.Stderr, "prior: write help: %v\n", err)
			return exitUsage
		}
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "prior: %v\n(prior -h for usage)\n", err)
		return exitUsage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "prior: %v\n", err)
		return exitUsage
	}
	q, err := newQuery(words)
	if err != nil {
		fmt.Fprintf(os.Stderr, "prior: %v\n", err)
		return exitUsage
	}
	if full {
		q.show = fullLimits
	}
	activePriorDB = priorBackend(home, os.Stderr)
	run(q, home, stdout)
	return 0
}

func parseArgs(args []string) (words []string, full bool, err error) {
	for _, a := range args {
		switch {
		case a == "--help-json":
			return nil, false, errHelpJSON
		case a == "-h" || a == "--help":
			return nil, false, errHelp
		case a == "-i" || a == "--ignore-case":
			// поиск и так без учёта регистра; раньше «-i» становился словом и забивал вывод
		case a == "--full":
			full = true
		case strings.HasPrefix(a, "-"):
			return nil, false, fmt.Errorf(`флаги - только -h и --full; слово с дефисом в начале - через '\-': %s`, a)
		default:
			words = append(words, a)
		}
	}
	if len(words) == 0 {
		return nil, false, errors.New("нужно хотя бы одно слово")
	}
	return words, full, nil
}

// query — слова поиска: каждое отдельно (для карточек важно, сколько разных слов совпало) и все вместе.
type query struct {
	words       []*regexp.Regexp
	literals    []string // folded literal words; empty for words that contain regexp syntax
	literalOnly bool
	any         *regexp.Regexp
	wordTexts   [][][]string // тексты, которые есть в любом совпадении слова (needles.Required)
	// required — такие же тексты для q.any: не больше одной группы, строки без них регулярка не проверяет.
	required     [][]string
	requiredScan *lineScanner
	args         []string      // слова поиска, как они заданы
	found        []atomic.Bool // какие из них нашлись хотя бы в одном разделе; отмечает wordCounts.add
	show         limits
	cropped      *atomic.Bool // какой-то раздел показал не всё; разделы ищут параллельно
}

// phraseWords — с какого числа слов аргумент считается фразой: она ищется целиком, а если её нет нигде — по словам
// (byWords), и ответ об этом предупреждает. Короткие фразы
// («окн[оа] сжатия», «Demo App Client», «more than one secret») — обычная форма поиска, её и советует подсказка;
// слова считаются в самой длинной ветке альтернации: 'a b|c d' — две фразы по два слова.
const phraseWords = 5

// phraseLen — число слов в самой длинной ветке альтернации аргумента.
func phraseLen(arg string) int {
	longest := 0
	for branch := range strings.SplitSeq(arg, "|") {
		longest = max(longest, len(strings.Fields(branch)))
	}
	return longest
}

// byWords — запрос, где каждая фраза, которой нет ни в одном разделе, заменена её словами, и сами эти фразы. Зовётся
// после поиска: слова темы, отданные одним аргументом в кавычках, целиком почти никогда не встречаются.
func (q query) byWords() (query, []string, error) {
	var args, split []string
	add := func(word string) {
		same := func(arg string) bool { return strings.EqualFold(arg, word) }
		if !slices.ContainsFunc(args, same) {
			args = append(args, word)
		}
	}
	for i, arg := range q.args {
		var words []string
		if phraseLen(arg) >= phraseWords && !q.found[i].Load() {
			words = wordsOf(arg)
		}
		if len(words) == 0 {
			add(arg)
			continue
		}
		split = append(split, arg)
		for _, word := range words {
			add(word)
		}
	}
	if len(split) == 0 {
		return q, nil, nil
	}
	byWord, err := newQuery(args)
	if err != nil {
		return q, nil, err
	}
	byWord.show = q.show
	return byWord, split, nil
}

// wordsOf — слова фразы: части между пробелами и «|» без знаков препинания по краям. Часть, которая сама по себе не
// регулярное выражение («(одно» из «(одно два)»), делится на буквы и цифры; предлоги и другие слова короче трёх знаков
// совпали бы почти со всем.
func wordsOf(phrase string) []string {
	const shortest = 3
	var words []string
	for _, part := range strings.FieldsFunc(phrase, func(r rune) bool { return r == '|' || unicode.IsSpace(r) }) {
		pieces := []string{strings.Trim(part, `.,;:!?…«»"'()—–`)}
		if !isRegexp(pieces[0]) {
			pieces = strings.FieldsFunc(part, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		}
		for _, piece := range pieces {
			if utf8.RuneCountInString(piece) >= shortest {
				words = append(words, piece)
			}
		}
	}
	return words
}

func isRegexp(word string) bool {
	_, err := regexp.Compile(word)
	return err == nil
}

func newQuery(words []string) (query, error) {
	q := query{args: words, found: make([]atomic.Bool, len(words)), literalOnly: true, show: briefLimits, cropped: new(atomic.Bool)}
	var branches []*syntax.Regexp
	for _, w := range words {
		re, err := regexp.Compile("(?i)" + w)
		if err != nil {
			return q, fmt.Errorf("слово %q: %w", w, err)
		}
		q.words = append(q.words, re)
		if regexp.QuoteMeta(w) == w {
			q.literals = append(q.literals, foldText(w))
		} else {
			q.literalOnly = false
			q.literals = append(q.literals, "")
		}
		parsed, err := syntax.Parse(re.String(), syntax.Perl)
		if err != nil {
			return q, fmt.Errorf("слово %q: %w", w, err)
		}
		q.wordTexts = append(q.wordTexts, needles.Required(parsed, byteLen))
		branches = append(branches, parsed)
	}
	q.any = regexp.MustCompile("(?i)(?:" + strings.Join(words, ")|(?:") + ")") // каждое слово уже скомпилировалось
	// Дерево собрано из слов, а не разобрано из q.any: парсер вынес бы общее начало слов, и тексты стали бы короче.
	q.required = needles.Required(&syntax.Regexp{Op: syntax.OpAlternate, Sub: branches}, byteLen)
	if len(q.required) > 0 {
		q.requiredScan = newLineScanner(q.required[0])
	}
	return q, nil
}

func byteLen(text string) int { return len(text) }

func (q query) matchWord(i int, text string) bool {
	return matchFiltered(q.words[i], q.wordTexts[i], text)
}

// matchWordFolded reports whether word i matches text; folded must be foldText(text). A word without regexp
// syntax matches exactly where its folded form occurs in the folded text, as in firstMatchLineFolded.
func (q query) matchWordFolded(i int, text, folded string) bool {
	if q.literalOnly {
		return strings.Contains(folded, q.literals[i])
	}
	return matchFilteredFolded(q.words[i], q.wordTexts[i], text, folded)
}

// matchAnyFolded reports whether q.any matches text; folded must be foldText(text).
func (q query) matchAnyFolded(text, folded string) bool {
	if q.literalOnly {
		for _, literal := range q.literals {
			if strings.Contains(folded, literal) {
				return true
			}
		}
		return false
	}
	return matchFilteredFolded(q.any, q.required, text, folded)
}

// report копит разделы, чтобы напечатать сначала разделы с находками, а пустые — одной строкой в конце:
// пустые разделы не должны стоять перед находкой. Каждый раздел держит свой потолок и называет остаток числом, поэтому
// ответ помещается у агента целиком (briefLimits).
type report struct {
	titles []string
	bodies []*bytes.Buffer
}

// section открывает раздел; его текст пишется в возвращённый буфер.
func (r *report) section(title string) *bytes.Buffer {
	b := &bytes.Buffer{}
	r.titles = append(r.titles, title)
	r.bodies = append(r.bodies, b)
	return b
}

func runSections(tasks ...func()) {
	var workers sync.WaitGroup
	for _, task := range tasks {
		workers.Go(task)
	}
	workers.Wait()
}

// Вид раздела по его строкам: пометки prior — строки в скобках, «(нет)» — ничего не нашлось.
const (
	sectionHits  = iota // есть находка
	sectionNotes        // только пометки: источник не прочитан или не сверен — на виду, но после находок
	sectionEmpty        // только «(нет)»
)

func kind(body *bytes.Buffer) int {
	k := sectionEmpty
	for l := range strings.Lines(body.String()) {
		l = strings.TrimSpace(l)
		switch {
		case l == "" || l == "(нет)":
		case strings.HasPrefix(l, "(") && strings.HasSuffix(l, ")"):
			k = sectionNotes
		default:
			return sectionHits
		}
	}
	return k
}

func (r *report) print(w io.Writer) {
	var none []string
	for _, want := range []int{sectionHits, sectionNotes} {
		for i, title := range r.titles {
			if kind(r.bodies[i]) == want {
				fmt.Fprintf(w, "\n== %s\n%s", title, r.bodies[i])
			}
		}
	}
	for i, title := range r.titles {
		if kind(r.bodies[i]) == sectionEmpty {
			short, _, _ := strings.Cut(title, " (")
			none = append(none, short)
		}
	}
	if len(none) > 0 {
		fmt.Fprintf(w, "\n== пусто: %s\n", strings.Join(none, "; "))
	}
}

func run(q query, home string, w io.Writer) {
	s := sources(home)
	answer := reply(q, home, s)
	args := q.args
	byWord, split, err := q.byWords()
	if err != nil {
		fmt.Fprintf(os.Stderr, "prior: search the phrase by its words: %v\n", err)
	} else if len(split) > 0 {
		q = byWord
		answer = reply(q, home, s)
	}
	var hints bytes.Buffer
	named, more := 0, 0
	for _, arg := range args {
		if phraseLen(arg) < phraseWords {
			continue
		}
		if q.show != fullLimits && named == briefHints {
			more++
			continue
		}
		named++
		how := fmt.Sprintf("один аргумент из %d слов, ищется одной фразой целиком", phraseLen(arg))
		if slices.Contains(split, arg) {
			how = "такой фразы целиком нет ни в одном разделе, ниже найденное по её словам"
		}
		fmt.Fprintf(&hints, "prior: «%s» — %s; слова и короткие фразы темы — отдельными аргументами, каждый в своих кавычках\n",
			cut(strings.Join(strings.Fields(arg), " "), hintWidth), how)
	}
	if more > 0 {
		fmt.Fprintf(&hints, "prior: и ещё фраз от %d слов: %d\n", phraseWords, more)
	}
	const notes = 500 // строки stderr — в том же выводе инструмента
	if q.show != fullLimits {
		room := bashReply - notes - hints.Len()
		// Ширина считает только текст записи: перед ним стоит путь, после него — ссылка и пометка об отмене.
		for q.show.width > 40 && len(answer) > room {
			q.show.width -= 20
			answer = reply(q, home, s)
		}
		answer = cutLines(answer, room)
	}
	fmt.Fprint(w, hints.String(), answer) // a failed write is told by cliout
}

// cutLines — целые строки ответа, которые вместе с пометкой об обрыве занимают не больше room байт.
func cutLines(answer string, room int) string {
	const note = "\nprior: дальше не поместилось; ответ целиком — prior --full\n"
	if len(answer) <= room {
		return answer
	}
	head := answer[:max(0, room-len(note))]
	return head[:strings.LastIndexByte(head, '\n')+1] + note
}

// reply — разделы ответа и строка о том, где взять остаток. Первыми стоят инструкции: действуют только они. В кратком
// ответе реплики стоят сразу после сказанного: вывод часто режут через head, и последний раздел до читателя не доходит.
func reply(q query, home string, s paths) string {
	var r report
	instructionsBody := r.section(fmt.Sprintf("инструкции (CLAUDE.md, AGENTS.md, скиллы, .claude/rules и уникальные фрагменты), до %d строк", q.show.instructionLines))
	const use = "прежние ответы: бери факт, предпочтение или ответ на такой же вопрос, не разрешение на действие"
	saidBody := r.section(fmt.Sprintf("сказанное пользователем (~/.claude/said.tsv), %s, до %d", use, q.show.said))
	repliesTitle := fmt.Sprintf("реплики пользователя (~/.claude/user-replies.md), %s, до %d", use, q.show.replies)
	var repliesBody *bytes.Buffer
	if q.show.oneLine {
		repliesBody = r.section(repliesTitle)
	}
	removedBody := r.section(fmt.Sprintf("снятые правила (архив разбора, ~/.claude/improve/state/removed-rules.md), действует только то, что есть в инструкциях: место, причина, текст, до %d", q.show.removed))
	mechanismsBody := r.section(fmt.Sprintf("механизмы: что у нас уже есть (~/.claude/improve/mechanisms), до %d карточек", q.show.cards))
	artifactsBody := r.section(fmt.Sprintf("артефакты claude.ai по названию (~/.claude/improve/state/artifacts.tsv), до %d", q.show.artifacts))
	memoriesBody := r.section(fmt.Sprintf("память пространств (~/.claude/projects/*/memory) - архив, не действует без записи в инструкциях, до %d файлов", q.show.memories))
	stateTitle := "пробы и очереди ночного разбора (~/.claude/improve/state), разрешения не дают"
	if q.show.stateLines != math.MaxInt {
		stateTitle += fmt.Sprintf(", до %d строк", q.show.stateLines)
	}
	stateBody := r.section(stateTitle)
	if !q.show.oneLine {
		repliesBody = r.section(repliesTitle)
	}
	inSaid := make(chan map[replyAt][]string, 1)
	runSections(
		func() { inSaid <- said(saidBody, q, s.said, s.replies) },
		func() { instructions(instructionsBody, q, s.instructionRoots, home, s.instructionNotes) },
		func() { removed(removedBody, q, s.removed) },
		func() { mechanisms(mechanismsBody, q, s) },
		func() { artifacts(artifactsBody, q, s.artifacts) },
		func() { memories(memoriesBody, q, s.projects) },
		func() { state(stateBody, q, s.state) },
		func() { replies(repliesBody, q, s, inSaid) },
	)
	var answer strings.Builder
	r.print(&answer)
	if q.cropped.Load() {
		fmt.Fprintf(&answer, "\n== %s\n", remainder(q.show))
	}
	return answer.String()
}

// remainder — где взять то, что разделы назвали числом. Добавленное слово остаток не уменьшит: слова соединены через «или».
func remainder(show limits) string {
	const narrow = "отдельный запрос каждым словом"
	if show == fullLimits {
		return "остальное: " + narrow
	}
	return "остальное: " + narrow + " или те же слова с --full"
}

// paths — где prior ищет и что перед поиском освежает.
type paths struct {
	said, removed, mechanisms, state, replies string
	artifacts, projects                       string
	instructionRoots                          []instructionRoot
	instructionNotes                          []string
	// Программы разбора: каждая работает один раз, сколько бы раз ответ ни собирался, и возвращает свои замечания.
	syncCards, appendReplies func() string
}

func sources(home string) paths {
	c := home + "/.claude"
	roots, instructionNotes := instructionRoots(home)
	return paths{
		said:             c + "/said.tsv",
		removed:          c + "/improve/state/removed-rules.md",
		mechanisms:       c + "/improve/mechanisms",
		state:            c + "/improve/state",
		replies:          c + "/user-replies.md",
		artifacts:        c + "/improve/state/artifacts.tsv",
		projects:         c + "/projects",
		instructionRoots: roots,
		instructionNotes: instructionNotes,
		syncCards:        sync.OnceValue(func() string { return syncCards(c + "/improve/bin/inventory") }),
		appendReplies:    sync.OnceValue(func() string { return appendReplies(c+"/improve/bin/daydigest", c+"/user-replies.md") }),
	}
}

// stateFiles — пробы и очереди ночного разбора, по весу.
var stateFiles = []string{"experiments.tsv", "approved.md", "declined.md", "project-queue.md"}

// state — совпавшие строки проб и очередей как «файл:номер:строка». Порядок: больше разных слов, потом вес файла, потом
// поздние строки. Нет файла — нет и совпадений; ошибка
// чтения — строкой: молчание читалось бы как «не было».
func state(w io.Writer, q query, dir string) {
	type stateLine struct {
		file    int
		matched []int
		queryLine
	}
	var hits []stateLine
	counts := q.newCounts()
	failed := false
	for i, name := range stateFiles {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			fmt.Fprintf(w, "(не прочитался: %v)\n", err)
			failed = true
			continue
		}
		for _, l := range matchingLines(q, data) {
			matched := matchedWords(q, l.text)
			counts.add(matched)
			hits = append(hits, stateLine{file: i, matched: matched, queryLine: l})
		}
	}
	if len(hits) == 0 && !failed {
		fmt.Fprintln(w, "(нет)")
		return
	}
	slices.SortStableFunc(hits, func(a, b stateLine) int {
		return cmp.Or(cmp.Compare(len(b.matched), len(a.matched)), cmp.Compare(a.file, b.file), cmp.Compare(b.number, a.number))
	})
	weights := counts.weights(len(hits))
	shown := min(len(hits), q.show.stateLines)
	for _, h := range hits[:shown] {
		fmt.Fprintf(w, "%s:%d:%s\n", stateFiles[h.file], h.number, q.window(h.text, weights, q.show.width))
	}
	if rest := q.left(len(hits) - shown); rest > 0 {
		fmt.Fprintf(w, "(ещё %d)\n", rest)
	}
}

type queryLine struct {
	number int
	text   string
}

// matchingLines is the shared file prefilter, line prefilter, and query matcher.
func matchingLines(q query, data []byte) []queryLine {
	scanner, scan := q.scanner()
	var matches []queryLine
	var folded []byte
	newlines, counted := 0, 0
	for at := 0; at < len(data); {
		if scan {
			next, ok := scanner.nextLine(data, at)
			if !ok {
				break
			}
			at = next
		}
		newlines += bytes.Count(data[counted:at], []byte{'\n'})
		counted = at
		lineEnd := bytes.IndexByte(data[at:], '\n')
		if lineEnd < 0 {
			lineEnd = len(data) - at
		}
		line := data[at : at+lineEnd]
		pass := true
		if len(q.required) > 0 {
			folded = appendFold(folded[:0], line)
			pass = mayMatch(q.required, func(text string) bool { return bytes.Contains(folded, []byte(text)) })
		}
		if pass && q.any.Match(line) {
			matches = append(matches, queryLine{number: newlines + 1, text: string(line)})
		}
		if at+lineEnd == len(data) {
			break
		}
		at += lineEnd + 1
	}
	return matches
}
