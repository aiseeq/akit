// Package edit — правка файлов точным текстом с ожидаемым числом совпадений: все правки считаются в памяти, и файлы
// меняются только если у каждой правки число совпадений сошлось с ожидаемым. Иначе не меняется ни один файл, а
// Report говорит, где расхождение.
package edit

import (
	"bytes"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Edit — одна правка: заменить Old на New во всех Files; совпадений по всем файлам вместе должно быть ровно Want.
type Edit struct {
	Files  []string
	Old    string
	New    string
	Want   int
	Origin string // откуда правка, для ответа: «аргументы» или «блок 2 (строка 7)»
	Create bool   // New — всё содержимое одного отсутствующего или пустого обычного файла; Old пуст

	// anyEOL — все строки задания кончались на CRLF: это перевод строк самого задания, и файл может быть с любым.
	// Old и New держат LF, для файла с CRLF TextsFor вернёт CRLF.
	anyEOL bool

	foreign string // the form the edit was written in when it is not SEARCH/REPLACE
}

// Apply — содержимое файла после правки: первые Want вхождений Old заменены на New.
func (e Edit) Apply(content []byte) []byte {
	old, repl := e.TextsFor(string(content))
	return bytes.Replace(content, []byte(old), []byte(repl), e.Want)
}

// TextsFor — искомый и новый текст правки для файла с содержимым content. Если все строки задания кончались на CRLF, а
// файл держит CRLF, то и тексты с CRLF; иначе Old и New как есть. Нужен тому, кто ищет место правки сам, без Apply.
func (e Edit) TextsFor(content string) (old, repl string) {
	if e.anyEOL && strings.Contains(content, "\r\n") {
		return strings.ReplaceAll(e.Old, "\n", "\r\n"), strings.ReplaceAll(e.New, "\n", "\r\n")
	}
	return e.Old, e.New
}

// Relative — та же правка с путями файлов от папки dir: в другой копии дерева абсолютный путь неверен.
func (e Edit) Relative(dir string) Edit {
	e.Files = slices.Clone(e.Files)
	for i, file := range e.Files {
		if !filepath.IsAbs(file) {
			continue
		}
		if rel, err := filepath.Rel(dir, file); err == nil {
			e.Files[i] = rel
		}
	}
	return e
}

// Маркеры блока — как в SEARCH/REPLACE-блоках aider: этот вид агентам привычен.
const (
	markSearch  = "<<<<<<< SEARCH"
	markDivider = "======="
	markReplace = ">>>>>>> REPLACE"
)

// SpecHelp — описание формата задания для справки утилиты.
const SpecHelp = `Spec format (stdin or -F file), one or more blocks:

  path/to/file.go
  <<<<<<< SEARCH
  exact old text, any number of lines
  =======
  new text (may be empty)
  >>>>>>> REPLACE

The path line names the file for the blocks after it, until the next path line;
any other text outside a block is an error.
"<<<<<<< SEARCH 3" expects exactly 3 matches (default 1). Text is matched
exactly, as a substring: whitespace and indentation count. A line that is a
marker (spaces around it ignored) cannot be part of the text; use the OLD NEW
argument form for such edits. A few unambiguous foreign forms are accepted;
SEARCH/REPLACE remains the recommended form.
`

// ParseSpec разбирает задание из блоков SEARCH/REPLACE или однозначной поддерживаемой чужой формы. Неизвестная
// разметка завершается ошибкой с образцом, чтобы опечатка не превратилась в молча пропущенную правку.
func ParseSpec(r io.Reader) ([]Edit, error) {
	return parseSpec(r, "")
}

// ParseSpecFor разбирает задание, все блоки которого правят file: строка пути не нужна для SEARCH/REPLACE,
// а если есть — должна называть тот же файл.
func ParseSpecFor(r io.Reader, file string) ([]Edit, error) {
	return parseSpec(r, file)
}

// LooksLikeSubFlag reports whether arg matches the flag spelling used by sub.
func LooksLikeSubFlag(arg string) bool {
	rest := strings.TrimLeft(arg, "-")
	if dashes := len(arg) - len(rest); dashes < 1 || dashes > 2 {
		return false
	}
	name, _, _ := strings.Cut(rest, "=")
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-') {
			return false
		}
	}
	return true
}

func parseSpec(r io.Reader, fixed string) ([]Edit, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read spec: %w", err)
	}
	// CRLF у части строк — это текст: его написали ради файла с CRLF.
	anyEOL := bytes.Contains(raw, []byte("\r\n")) && bytes.Count(raw, []byte("\r\n")) == bytes.Count(raw, []byte("\n"))
	if anyEOL {
		raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	}
	edits, err := parseBlocks(raw, fixed)
	for i := range edits {
		edits[i].anyEOL = anyEOL
	}
	return edits, err
}

func parseBlocks(raw []byte, fixed string) ([]Edit, error) {
	if !hasSearchMarkers(raw) {
		return parseForeignSpec(raw, fixed)
	}
	p := &specParser{file: fixed, fixed: fixed}
	for line := range strings.SplitSeq(string(raw), "\n") {
		p.lineNo++
		if err := p.line(line); err != nil {
			return nil, err
		}
	}
	if p.divider != 0 {
		return nil, p.dividerErr()
	}
	if p.section != outside {
		return nil, fmt.Errorf("%s: not closed with %q", p.cur.Origin, markReplace)
	}
	if len(p.edits) == 0 {
		return nil, fmt.Errorf("spec has no SEARCH/REPLACE blocks")
	}
	if err := p.unusedPath(); err != nil {
		return nil, err
	}
	return p.edits, nil
}

func hasSearchMarkers(spec []byte) bool {
	for line := range bytes.SplitSeq(spec, []byte("\n")) {
		mark := strings.TrimSpace(string(line))
		if mark == markSearch || mark == markDivider || mark == markReplace || strings.HasPrefix(mark, markSearch+" ") {
			return true
		}
	}
	return false
}

// Где разбор задания: вне блока, в части SEARCH или в части REPLACE.
const (
	outside = iota
	inSearch
	inReplace
)

type specParser struct {
	edits   []Edit
	file    string
	pathAt  int    // строка пути, после которой ещё не было блока; 0 — такой нет
	fixed   string // файл из аргумента: строка пути может быть только им
	cur     Edit
	section int
	oldBuf  []string
	newBuf  []string
	lineNo  int
	divider int // строка лишнего ======= в части REPLACE: ошибка ждёт следующей строки ради подсказки
}

func (p *specParser) line(line string) error {
	// Маркер узнаётся и с отступом: пример в инструкциях агента стоит внутри списка, и его копируют как есть.
	mark := strings.TrimSpace(line)
	switch p.section {
	case inSearch:
		return p.searchLine(line, mark)
	case inReplace:
		return p.replaceLine(line, mark)
	}
	if mark == "" {
		return nil
	}
	if want, ok, err := parseSearchMark(mark); ok {
		if err != nil {
			return fmt.Errorf("line %d: %w", p.lineNo, err)
		}
		if p.file == "" {
			return fmt.Errorf("line %d: SEARCH block without a file path line before it", p.lineNo)
		}
		p.cur = Edit{Files: []string{p.file}, Want: want, Origin: fmt.Sprintf("block %d (line %d)", len(p.edits)+1, p.lineNo)}
		p.section, p.oldBuf, p.newBuf, p.pathAt = inSearch, nil, nil, 0
		return nil
	}
	if mark == markDivider || mark == markReplace {
		return fmt.Errorf("line %d: %q outside a SEARCH block", p.lineNo, mark)
	}
	path := strings.TrimSpace(line)
	if p.fixed != "" {
		if !samePath(path, p.fixed) {
			return fmt.Errorf("line %d: path %q differs from the FILE argument %q", p.lineNo, path, p.fixed)
		}
		return nil
	}
	if err := p.unusedPath(); err != nil {
		return err
	}
	p.file, p.pathAt = path, p.lineNo
	return nil
}

// unusedPath — отказ, если после строки пути не было блока: это правка в другой разметке или хвост нового текста,
// и молча пропустить её значит потерять.
func (p *specParser) unusedPath() error {
	if p.pathAt == 0 {
		return nil
	}
	return fmt.Errorf("line %d: %s is outside a block, and no %q follows it as a file path", p.pathAt, quoteShort(p.file), markSearch)
}

// samePath — два написания одного пути: ./a.go и a.go, относительный и абсолютный.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	return errA == nil && errB == nil && absA == absB
}

func (p *specParser) searchLine(line, mark string) error {
	if mark == markDivider {
		p.section = inReplace
		return nil
	}
	if mark == markReplace && p.splitGlued() {
		return p.closeBlock()
	}
	if mark == markReplace || strings.HasPrefix(mark, markSearch) {
		return fmt.Errorf("line %d: %q before %q in %s", p.lineNo, mark, markDivider, p.cur.Origin)
	}
	p.oldBuf = append(p.oldBuf, line)
	return nil
}

// splitGlued делит блок без строки ======= там, где разделитель склеен с первой строкой нового текста:
// «=======<код>». Такая строка должна быть одна; пробел или ещё один = после семи знаков и строка
// без букв и цифр (граница таблицы) — не она.
func (p *specParser) splitGlued() bool {
	at := -1
	for i, line := range p.oldBuf {
		if rest, ok := strings.CutPrefix(line, markDivider); ok && strings.ContainsFunc(rest, isWord) && rest[0] != '=' && rest[0] != ' ' {
			if at >= 0 {
				return false
			}
			at = i
		}
	}
	if at < 0 {
		return false
	}
	p.newBuf = slices.Clone(p.oldBuf[at:])
	p.newBuf[0] = strings.TrimPrefix(p.newBuf[0], markDivider)
	p.oldBuf = p.oldBuf[:at]
	return true
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func (p *specParser) dividerErr() error {
	return fmt.Errorf("line %d: %q inside the REPLACE part of %s", p.divider, markDivider, p.cur.Origin)
}

func (p *specParser) replaceLine(line, mark string) error {
	if p.divider != 0 {
		if mark == markReplace {
			return fmt.Errorf("%s; the REPLACE part ends with %q alone, drop this %q line", p.dividerErr(), markReplace, markDivider)
		}
		return p.dividerErr()
	}
	if mark == markDivider {
		p.divider = p.lineNo
		return nil
	}
	if strings.HasPrefix(mark, markSearch) {
		return fmt.Errorf("line %d: %q inside the REPLACE part of %s", p.lineNo, mark, p.cur.Origin)
	}
	if mark != markReplace {
		p.newBuf = append(p.newBuf, line)
		return nil
	}
	return p.closeBlock()
}

func (p *specParser) closeBlock() error {
	p.cur.Old, p.cur.New = strings.Join(p.oldBuf, "\n"), strings.Join(p.newBuf, "\n")
	if p.cur.Old == "" {
		return fmt.Errorf("%s: empty SEARCH text", p.cur.Origin)
	}
	p.edits = append(p.edits, p.cur)
	p.section = outside
	return nil
}

// parseSearchMark узнаёт строку «<<<<<<< SEARCH [N]»; ok — строка начинается с маркера.
func parseSearchMark(mark string) (want int, ok bool, err error) {
	rest, found := strings.CutPrefix(mark, markSearch)
	if !found {
		return 0, false, nil
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return 1, true, nil
	}
	want, err = ParseWant(rest)
	return want, true, err
}

// ParseWant разбирает ожидаемое число совпадений: целое не меньше 1.
func ParseWant(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("expected match count must be an integer >= 1, got %q", s)
	}
	return n, nil
}
