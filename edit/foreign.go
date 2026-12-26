package edit

import (
	"fmt"
	"strings"
)

// parseForeignSpec accepts the small set of unambiguous edit notations seen by
// callers. Inputs with any of their control lines in text are refused.
func parseForeignSpec(raw []byte, fixed string) ([]Edit, error) {
	lines := strings.Split(string(raw), "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 1 && strings.TrimSpace(lines[0]) == "" {
		return nil, noForeignForm(raw, fixed)
	}
	trim := func(i int) string { return strings.TrimSpace(lines[i]) }
	var edits []Edit
	form := ""
	var err error
	switch {
	case strings.HasPrefix(trim(0), "FILE "):
		form = "FILE OLD/NEW"
		if len(lines) > 1 && trim(1) == "SEARCH" {
			form = "FILE SEARCH/REPLACE"
		}
		edits, err = parseFileOldNew(lines, fixed)
	case strings.HasPrefix(trim(0), "=== "):
		form = "=== path / old / --- / new"
		if len(lines) > 1 && trim(1) == "--- old" {
			form = "=== path / --- old / --- new"
		}
		edits, err = parseEqualsBlocks(lines, fixed)
	default:
		return nil, noForeignForm(raw, fixed)
	}
	if err != nil {
		return nil, ambiguousForeign(raw, fixed, err.Error())
	}
	for i := range edits {
		edits[i].foreign = form
		edits[i].Origin = fmt.Sprintf("foreign:%s, edit %d", form, i+1)
	}
	return edits, nil
}

func parseFileOldNew(lines []string, fixed string) ([]Edit, error) {
	path := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[0]), "FILE "))
	if path == "" {
		return nil, fmt.Errorf("missing FILE path")
	}
	if fixed != "" && !samePath(path, fixed) {
		return nil, fmt.Errorf("path %q differs from the FILE argument %q", path, fixed)
	}
	if len(lines) < 4 {
		return nil, fmt.Errorf("expected OLD/NEW blocks after FILE path")
	}
	oldSeparator, newSeparator := "OLD", "NEW"
	if strings.TrimSpace(lines[1]) == "SEARCH" {
		oldSeparator, newSeparator = "SEARCH", "REPLACE"
	}
	var edits []Edit
	for i := 1; i < len(lines); {
		if strings.TrimSpace(lines[i]) != oldSeparator {
			return nil, fmt.Errorf("expected %s block", oldSeparator)
		}
		oldStart := i + 1
		newMark := oldStart
		for newMark < len(lines) && strings.TrimSpace(lines[newMark]) != newSeparator {
			if isForeignSignal(strings.TrimSpace(lines[newMark])) {
				return nil, fmt.Errorf("control line %q occurs in OLD text", strings.TrimSpace(lines[newMark]))
			}
			newMark++
		}
		if newMark == len(lines) || newMark == oldStart {
			return nil, fmt.Errorf("missing %s or empty OLD text", newSeparator)
		}
		newStart := newMark + 1
		next := newStart
		for next < len(lines) && strings.TrimSpace(lines[next]) != oldSeparator {
			if strings.TrimSpace(lines[next]) == newSeparator || isForeignSignal(strings.TrimSpace(lines[next])) {
				return nil, fmt.Errorf("control line %q occurs in NEW text", strings.TrimSpace(lines[next]))
			}
			next++
		}
		oldLines := trimBlankLines(lines[oldStart:newMark])
		newLines := trimBlankLines(lines[newStart:next])
		if endsWithEndMarker(newLines) {
			return nil, fmt.Errorf("%s text ends with a line END: this form has no terminator, so it would go into the file; drop it, or use SEARCH/REPLACE blocks", newSeparator)
		}
		old := strings.Join(oldLines, "\n")
		if old == "" {
			return nil, fmt.Errorf("empty OLD text")
		}
		edits = append(edits, Edit{Files: []string{path}, Old: old, New: strings.Join(newLines, "\n"), Want: 1})
		i = next
	}
	if len(edits) == 0 {
		return nil, fmt.Errorf("no OLD/NEW blocks")
	}
	return edits, nil
}

func parseEqualsBlocks(lines []string, fixed string) ([]Edit, error) {
	var edits []Edit
	for start := 0; start < len(lines); {
		header := strings.TrimSpace(lines[start])
		if !strings.HasPrefix(header, "=== ") {
			return nil, fmt.Errorf("expected === path")
		}
		path := strings.TrimSpace(strings.TrimPrefix(header, "==="))
		if path == "" {
			return nil, fmt.Errorf("missing === path")
		}
		if fixed != "" && !samePath(path, fixed) {
			return nil, fmt.Errorf("path %q differs from the FILE argument %q", path, fixed)
		}
		end := start + 1
		for end < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[end]), "=== ") {
			end++
		}
		edit, err := parseEqualsBlock(path, lines[start+1:end])
		if err != nil {
			return nil, err
		}
		edits = append(edits, edit)
		start = end
	}
	return edits, nil
}

func parseEqualsBlock(path string, body []string) (Edit, error) {
	plain, oldMark, newMark, err := findEqualsSeparators(body)
	if err != nil {
		return Edit{}, err
	}
	var old, replacement []string
	if oldMark >= 0 {
		if !allBlankLines(body[:oldMark]) || newMark <= oldMark {
			return Edit{}, fmt.Errorf("expected --- old followed by --- new")
		}
		old, replacement = body[oldMark+1:newMark], body[newMark+1:]
	} else if plain >= 0 {
		old, replacement = body[:plain], body[plain+1:]
	} else {
		return Edit{}, fmt.Errorf("missing --- separator")
	}
	old = trimBlankLines(old)
	replacement = trimBlankLines(replacement)
	if err := checkForeignText(old, replacement); err != nil {
		return Edit{}, err
	}
	oldText := strings.Join(old, "\n")
	if oldText == "" {
		return Edit{}, fmt.Errorf("empty old text")
	}
	return Edit{Files: []string{path}, Old: oldText, New: strings.Join(replacement, "\n"), Want: 1}, nil
}

func allBlankLines(lines []string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			return false
		}
	}
	return true
}

func trimBlankLines(lines []string) []string {
	start, end := 0, len(lines)
	for start < end && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	for start < end && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[start:end]
}

func findEqualsSeparators(body []string) (plain, oldMark, newMark int, err error) {
	plain, oldMark, newMark = -1, -1, -1
	for i, line := range body {
		switch strings.TrimSpace(line) {
		case "---":
			if plain >= 0 {
				return 0, 0, 0, fmt.Errorf("--- separator occurs more than once")
			}
			plain = i
		case "--- old":
			if oldMark >= 0 {
				return 0, 0, 0, fmt.Errorf("--- old occurs more than once")
			}
			oldMark = i
		case "--- new":
			if newMark >= 0 {
				return 0, 0, 0, fmt.Errorf("--- new occurs more than once")
			}
			newMark = i
		}
	}
	if plain >= 0 && (oldMark >= 0 || newMark >= 0) {
		return 0, 0, 0, fmt.Errorf("mixed --- separator styles")
	}
	return plain, oldMark, newMark, nil
}

func checkForeignText(parts ...[]string) error {
	for _, part := range parts {
		for _, line := range part {
			if isForeignSignal(strings.TrimSpace(line)) {
				return fmt.Errorf("control line %q occurs in block text", strings.TrimSpace(line))
			}
		}
	}
	return nil
}

// endsWithEndMarker — последняя строка текста NEW — «END»: в чужих формах так закрывают блок, а в форме FILE OLD/NEW
// терминатора нет, и строка ушла бы в файл. Строка END в середине текста (SQL, Pascal) — обычный текст.
func endsWithEndMarker(lines []string) bool {
	return len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "END"
}

func isForeignSignal(line string) bool {
	return line == "OLD" || line == "NEW" || line == "SEARCH" || line == "REPLACE" || line == "---" || line == "--- old" || line == "--- new" || line == "+++" || line == "===" || strings.HasPrefix(line, "=== ") || strings.HasPrefix(line, "FILE ")
}

func noForeignForm(raw []byte, fixed string) error {
	if !containsForeignSignal(raw) {
		return fmt.Errorf("spec has no SEARCH/REPLACE blocks; example in SEARCH/REPLACE form:\n%s", foreignExample(raw, fixed))
	}
	return ambiguousForeign(raw, fixed, "no recognized edit form")
}

func containsForeignSignal(raw []byte) bool {
	for line := range strings.SplitSeq(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if isForeignSignal(line) || strings.HasPrefix(line, "--- ") {
			return true
		}
	}
	return false
}

func ambiguousForeign(raw []byte, fixed, reason string) error {
	sample := foreignExample(raw, fixed)
	return fmt.Errorf("foreign or ambiguous spec (%s); example in SEARCH/REPLACE form:\n%s", reason, sample)
}

func foreignExample(raw []byte, fixed string) string {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if path, old, replacement, ok := fileSample(lines); ok {
		return canonical(path, old, replacement)
	}
	if path, old, replacement, ok := unifiedDiffSample(lines); ok {
		return canonical(path, old, replacement)
	}
	if len(lines) > 0 {
		if old, replacement, ok := sampleText(lines[1:]); ok {
			return canonical(samplePath(lines, fixed), old, replacement)
		}
	}
	path := samplePath(lines, fixed)
	if strings.ContainsAny(path, " \t<>*{}\"'`:") { // a line of text, not a path
		path = pathOrPlaceholder(fixed)
	}
	return canonical(path, "old text", "new text") // no block in the input to show in the right form
}

func fileSample(lines []string) (path, old, replacement string, ok bool) {
	if len(lines) == 0 || !strings.HasPrefix(strings.TrimSpace(lines[0]), "FILE ") {
		return "", "", "", false
	}
	path = samplePath(lines, "")
	oldMarker, newMarker := "OLD", "NEW"
	if len(lines) > 1 && strings.TrimSpace(lines[1]) == "SEARCH" {
		oldMarker, newMarker = "SEARCH", "REPLACE"
	}
	start := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == oldMarker {
			start = i
			break
		}
	}
	if start < 0 {
		return path, "old text", "", true
	}
	separator := start + 1
	for separator < len(lines) && strings.TrimSpace(lines[separator]) != newMarker {
		separator++
	}
	if separator == len(lines) {
		return path, strings.Join(trimBlankLines(lines[start+1:]), "\n"), "", true
	}
	end := separator + 1
	for end < len(lines) {
		mark := strings.TrimSpace(lines[end])
		if mark == oldMarker || strings.HasPrefix(mark, "FILE ") {
			break
		}
		end++
	}
	old = strings.Join(trimBlankLines(lines[start+1:separator]), "\n")
	newLines := trimBlankLines(lines[separator+1 : end])
	if endsWithEndMarker(newLines) {
		newLines = trimBlankLines(newLines[:len(newLines)-1])
	}
	replacement = strings.Join(newLines, "\n")
	if old == "" {
		old = "old text"
	}
	return path, old, replacement, true
}

func unifiedDiffSample(lines []string) (path, old, replacement string, ok bool) {
	// Шапка git diff до «--- a/p»: «diff --git …», «index …», режимы файла.
	for len(lines) > 0 && !strings.HasPrefix(strings.TrimSpace(lines[0]), "--- ") && gitDiffHeader(lines[0]) {
		lines = lines[1:]
	}
	if len(lines) < 2 || !strings.HasPrefix(strings.TrimSpace(lines[0]), "--- ") || !strings.HasPrefix(strings.TrimSpace(lines[1]), "+++ ") {
		return "", "", "", false
	}
	newPath := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[1]), "+++ "))
	path = strings.TrimPrefix(newPath, "b/")
	var oldLines, newLines []string
	inHunk := false
	for _, line := range lines[2:] {
		if strings.HasPrefix(line, "@@") {
			if inHunk {
				break
			}
			inHunk = true
			continue
		}
		if !inHunk {
			continue
		}
		if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "diff --git ") {
			break // заголовок следующего файла: кусок кончился
		}
		if line == "" {
			line = " " // редактор срезал пробел пустой строки контекста
		}
		switch line[0] {
		case ' ':
			oldLines = append(oldLines, line[1:])
			newLines = append(newLines, line[1:])
		case '-':
			oldLines = append(oldLines, line[1:])
		case '+':
			newLines = append(newLines, line[1:])
		}
	}
	if !inHunk {
		return path, "old text", "", true
	}
	old = strings.Join(oldLines, "\n")
	replacement = strings.Join(newLines, "\n")
	if old == "" {
		old = "old text"
	}
	return path, old, replacement, true
}

func samplePath(lines []string, fixed string) string {
	path := fixed
	if len(lines) == 0 {
		return pathOrPlaceholder(path)
	}
	first := strings.TrimSpace(lines[0])
	switch {
	case strings.HasPrefix(first, "FILE "):
		path = strings.TrimSpace(strings.TrimPrefix(first, "FILE "))
	case strings.HasPrefix(first, "=== "):
		path = strings.TrimSpace(strings.TrimPrefix(first, "==="))
	case strings.HasPrefix(first, "--- "):
		path = strings.TrimSpace(strings.TrimPrefix(first, "---"))
	case path == "":
		path = first
	}
	return pathOrPlaceholder(path)
}

func pathOrPlaceholder(path string) string {
	if path == "" {
		return "path/to/file"
	}
	return path
}

// sampleText takes the text of a block from its marks; ok is false without them.
func sampleText(body []string) (text, by string, ok bool) {
	cut := -1
	plus := -1
	minus := -1
	for i, line := range body {
		mark := strings.TrimSpace(line)
		if mark == "---" && minus < 0 {
			minus = i
		}
		if mark == "+++" && plus < 0 {
			plus = i
		}
		if cut < 0 && (mark == "---" || mark == "+++" || mark == "===" || mark == "OLD" || mark == "NEW" || mark == "SEARCH" || mark == "REPLACE") {
			cut = i
		}
	}
	var old, replacement []string
	if minus >= 0 && plus > minus {
		old, replacement = body[minus+1:plus], body[plus+1:]
	} else if cut >= 0 {
		old, replacement = body[:cut], body[cut+1:]
	} else {
		return "", "", false
	}
	if strings.Join(old, "\n") == "" {
		old = []string{"old text"}
	}
	return strings.Join(old, "\n"), strings.Join(replacement, "\n"), true
}

func canonical(path, old, replacement string) string {
	return path + "\n" + markSearch + "\n" + old + "\n" + markDivider + "\n" + replacement + "\n" + markReplace
}

// ForeignNotice returns the canonical translation for an accepted foreign form; the caller puts its name before it.
func ForeignNotice(edits []Edit) (string, bool) {
	if len(edits) == 0 || edits[0].foreign == "" {
		return "", false
	}
	var lines []string
	for _, e := range edits {
		lines = append(lines, canonical(e.Files[0], e.Old, e.New))
	}
	translated := strings.Join(lines, "\n")
	rows := strings.Split(translated, "\n")
	if len(rows) > 20 {
		translated = strings.Join(rows[:20], "\n") + fmt.Sprintf("\n… (+%d lines)", len(rows)-20)
	}
	return fmt.Sprintf("read %s form; translated to SEARCH/REPLACE:\n%s", edits[0].foreign, translated), true
}

func gitDiffHeader(line string) bool {
	for _, prefix := range []string{"diff --git ", "index ", "new file mode ", "deleted file mode ", "old mode ", "new mode ", "similarity index ", "rename from ", "rename to "} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
