// prior — было ли это уже и что у нас уже есть: решения, механизмы, артефакты, память, пробы, бэклог, отчёты
// ночного разбора и реплики пользователя одной командой. Запускается перед вопросом или предложением пользователю и
// перед своим новым механизмом; итог — в строку «Искал: …». Источники — в ~/.claude: журнал решений, карточки
// механизмов, память пространств и состояние ночного разбора (там же список опубликованных артефактов claude.ai).
// Программы разбора (inventory, daydigest) зовутся внешними по путям в ~/.claude/improve/bin: их код живёт в своём
// репозитории.
//
// Коды выхода: 0 — поиск прошёл (найдено или нет — в выводе), 2 — ошибка вызова.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"runtime/pprof"
	"strings"
	"sync"

	"github.com/aiseeq/akit/v2/clihelp"
)

const usage = `prior — было ли это уже и что у нас уже есть: решения, инструкции, механизмы, артефакты, память, пробы, бэклог,
отчёты ночного разбора и реплики.
Запускать перед вопросом или предложением пользователю; итог - в строку «Искал: …».

usage: prior <слово> [слово…] - слова темы, любое из них (регулярные выражения, без учёта регистра);
       берите разные формы и синонимы: prior компак compact 'окн[оа] сжатия' '300 ?тыс';
       аргумент в кавычках ищется одной фразой целиком: слова темы - отдельными аргументами

Порядок вывода - по весу источника: журнал решений, сказанное пользователем (правила, решения и обещания дословно), инструкции (CLAUDE.md, AGENTS.md, скиллы, .claude/rules и codex/frag),
снятые правила (архив разбора: место, причина, текст), механизмы (карточки наших инструментов), опубликованные артефакты claude.ai (по названию), память пространств (архив),
пробы и очереди ночного разбора, его отчёты, реплики (свежие внизу). Сначала разделы с находками, затем разделы
с одними пометками (источник не прочитан), пустые - одной строкой «== пусто: …» в конце.

Транскрипты prior ищет в базе загрузчика (как tl): база сбоит — файлы, с предупреждением в stderr; на машине без
базы (нет состояния загрузчика и сервер не отвечает) — файлы молча; TL_BACKEND=files — только файлы.
Exit: 0 поиск выполнен или справка напечатана; 2 ошибка аргументов, подготовки поиска или записи справки JSON.
Для профиля CPU: PRIOR_CPUPROFILE=<файл> prior <слова…>.
`

const exitUsage = 2

var errHelp = errors.New("help")
var errHelpJSON = errors.New("help json")
var machineHelp = func() clihelp.Help {
	help := clihelp.NewRoot("prior", []string{"-h", "--help", "--help-json", "-i", "--ignore-case"}, []string{}, "args", "search prior decisions, instructions, mechanisms, artifacts, memory, experiments, backlog and replies")
	help.Commands[0].NoDashdash = true
	help.Commands[0].NoEquals = true
	return help
}()

func main() {
	code := runMain()
	if code != 0 {
		os.Exit(code)
	}
}

func runMain() (code int) {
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
	words, err := parseArgs(os.Args[1:])
	if errors.Is(err, errHelp) {
		fmt.Print(usage)
		return
	}
	if errors.Is(err, errHelpJSON) {
		if err := clihelp.Print(os.Stdout, machineHelp); err != nil {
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
	activePriorDB = priorBackend(home, os.Stderr)
	run(q, home, os.Stdout)
	return 0
}

func parseArgs(args []string) ([]string, error) {
	var words []string
	for _, a := range args {
		switch {
		case a == "--help-json":
			return nil, errHelpJSON
		case a == "-h" || a == "--help":
			return nil, errHelp
		case a == "-i" || a == "--ignore-case":
			// поиск и так без учёта регистра; раньше «-i» становился словом и забивал вывод
		case strings.HasPrefix(a, "-"):
			return nil, fmt.Errorf(`флагов нет, кроме -h; слово с дефисом в начале - через '\-': %s`, a)
		default:
			words = append(words, a)
		}
	}
	if len(words) == 0 {
		return nil, errors.New("нужно хотя бы одно слово")
	}
	return words, nil
}

// query — слова поиска: каждое отдельно (для карточек важно, сколько разных слов совпало) и все вместе.
type query struct {
	words       []*regexp.Regexp
	literals    []string // folded literal words; empty for words that contain regexp syntax
	literalOnly bool
	any         *regexp.Regexp
	wordRuns    [][]runNeedle
	// runs — литералы, без которых q.any не совпадёт; по ним отчёты отсеиваются до построчной проверки.
	runs []runNeedle
	// runsScan — сканер строк для runs, готовый к копированию (nil — runs так не ищутся).
	runsScan      *lineScanner
	runsScanTried bool
	// phrases — аргументы, где фраза из phraseWords слов и больше: каждый ищется одной фразой целиком, и слова
	// темы, отданные одним аргументом в кавычках, молча не находят ничего.
	phrases []string
}

// phraseWords — с какого числа слов аргумент считается фразой, о которой стоит предупредить. Короткие фразы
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

func newQuery(words []string) (query, error) {
	q := query{literalOnly: true}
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
		literals, err := newRunFilter(re)
		if err != nil {
			return q, err
		}
		q.wordRuns = append(q.wordRuns, literals)
		if phraseLen(w) >= phraseWords {
			q.phrases = append(q.phrases, w)
		}
	}
	q.any = regexp.MustCompile("(?i)(?:" + strings.Join(words, ")|(?:") + ")") // каждое слово уже скомпилировалось
	q.runs = queryRunFilter(words, q.wordRuns)
	q.runsScan, _ = newLineScanner(q.runs)
	q.runsScanTried = true
	return q, nil
}

func (q query) matchWord(i int, text string) bool {
	return matchFiltered(q.words[i], q.wordRuns[i], text)
}

// matchWordFolded reports whether word i matches text; folded must be foldText(text). A word without regexp
// syntax matches exactly where its folded form occurs in the folded text, as in firstMatchLineFolded.
func (q query) matchWordFolded(i int, text, folded string) bool {
	if q.literalOnly {
		return strings.Contains(folded, q.literals[i])
	}
	return matchFilteredFolded(q.words[i], q.wordRuns[i], text, folded)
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
	return matchFilteredFolded(q.any, q.runs, text, folded)
}

// width — потолок строки вывода в рунах.
const width = 400

func cut(s string) string {
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	return string(r[:width])
}

// report копит разделы, чтобы напечатать сначала разделы с находками, а пустые — одной строкой в конце:
// вывод prior часто обрезают по первым строкам, и пустые разделы не должны вытеснять находку.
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

var runSectionAttemptHook func(string)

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
	for _, p := range q.phrases {
		fmt.Fprintf(w, "prior: «%s» — один аргумент из %d слов, ищется одной фразой целиком; слова и короткие фразы темы — отдельными аргументами, каждый в своих кавычках\n",
			cut(p), phraseLen(p))
	}
	s := sources(home)
	var r report
	b := r.section("журнал решений (~/.claude/decisions.md)")
	decisions := b
	saidBody := r.section("сказанное пользователем (~/.claude/said.tsv): правила, решения, обещания дословно, до 10")
	instructionsBody := r.section(fmt.Sprintf("инструкции (CLAUDE.md, AGENTS.md, скиллы, .claude/rules и уникальные фрагменты), до %d строк", maxInstructionLines))
	removedBody := r.section(fmt.Sprintf("снятые правила (архив разбора, ~/.claude/improve/state/removed-rules.md): место, причина, текст, до %d", maxRemoved))
	mechanismsBody := r.section("механизмы: что у нас уже есть (~/.claude/improve/mechanisms), до 40 строк")
	artifactsBody := r.section(fmt.Sprintf("артефакты claude.ai по названию (~/.claude/improve/state/artifacts.tsv), до %d", maxArtifacts))
	memoriesBody := r.section(fmt.Sprintf("память пространств (~/.claude/projects/*/memory) - архив, не действует без записи в инструкциях, до %d файлов", maxMemories))
	stateBody := r.section("пробы и очереди ночного разбора (~/.claude/improve/state)")
	runsBody := r.section("отчёты ночного разбора (~/.claude/improve/runs), свежие сверху, до 3 за день, затем заполнение до 10 файлов")
	repliesBody := r.section("реплики пользователя (~/.claude/user-replies.md), до 8")
	runSections(
		func() {
			if runSectionAttemptHook != nil {
				runSectionAttemptHook("decisions")
			}
			if !grepReport(decisions, q, s.decisions, "") {
				fmt.Fprintln(decisions, "(нет)")
			}
		},
		func() {
			if runSectionAttemptHook != nil {
				runSectionAttemptHook("said")
			}
			said(saidBody, q, s.said)
		},
		func() { instructions(instructionsBody, q, s.instructionRoots, home, s.instructionNotes) },
		func() { removed(removedBody, q, s.removed) },
		func() { mechanisms(mechanismsBody, q, s) },
		func() { artifacts(artifactsBody, q, s.artifacts) },
		func() { memories(memoriesBody, q, s.projects) },
		func() {
			found := false
			for _, f := range stateFiles {
				if grepReport(stateBody, q, s.state+"/"+f, f+":") {
					found = true
				}
			}
			if !found {
				fmt.Fprintln(stateBody, "(нет)")
			}
		},
		func() { runs(runsBody, q, s.runs) },
		func() { replies(repliesBody, q, s) },
	)
	r.print(w)
}

// paths — где prior ищет и какие программы разбора зовёт.
type paths struct {
	decisions, said, removed, mechanisms, state, runs, replies string
	artifacts, projects                                        string
	inventory, daydigest                                       string
	instructionRoots                                           []instructionRoot
	instructionNotes                                           []string
}

const maxInstructionLines = 40

func sources(home string) paths {
	c := home + "/.claude"
	roots, instructionNotes := instructionRoots(home)
	return paths{
		decisions:        c + "/decisions.md",
		said:             c + "/said.tsv",
		removed:          c + "/improve/state/removed-rules.md",
		mechanisms:       c + "/improve/mechanisms",
		state:            c + "/improve/state",
		runs:             c + "/improve/runs",
		replies:          c + "/user-replies.md",
		artifacts:        c + "/improve/state/artifacts.tsv",
		projects:         c + "/projects",
		instructionRoots: roots,
		instructionNotes: instructionNotes,
		inventory:        c + "/improve/bin/inventory",
		daydigest:        c + "/improve/bin/daydigest",
	}
}

// stateFiles — пробы и очереди ночного разбора, по весу.
var stateFiles = []string{"experiments.tsv", "backlog.md", "approved.md", "declined.md", "project-queue.md", "workarounds.md"}

// grepReport — grepFile, а ошибка чтения — строкой в выводе: молчание читалось бы как «не было».
func grepReport(w io.Writer, q query, path, prefix string) bool {
	found, err := grepFile(w, q, path, prefix)
	if err != nil {
		fmt.Fprintf(w, "(%v)\n", err)
	}
	return found
}

// grepFile печатает совпавшие строки файла как «префикс номер:строка»; нет файла или совпадений — false.
func grepFile(w io.Writer, q query, path, prefix string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("не прочитался: %w", err)
	}
	matches := matchingLines(q, data, nil)
	for _, match := range matches {
		fmt.Fprintln(w, cut(fmt.Sprintf("%s%d:%s", prefix, match.number, match.text)))
	}
	return len(matches) > 0, nil
}

type queryLine struct {
	number int
	text   string
}

// matchingLines is the shared file prefilter, line prefilter, and query matcher.
func matchingLines(q query, data []byte, filter []runNeedle) []queryLine {
	if filter == nil {
		filter = q.runs
	}
	scanner, scan := q.scannerFor(filter)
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
		if len(filter) > 0 {
			folded = appendFold(folded[:0], line)
			pass = runMayMatchBytes(folded, filter)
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
