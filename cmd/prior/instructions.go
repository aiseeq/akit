package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

type instructionRoot struct {
	path     string
	fragment bool
	anyFile  bool
}

type instructionFile struct {
	path     string
	fragment bool
}

type instructionLine struct {
	number int
	text   string
}

type instructionDoc struct {
	path     string
	fragment bool
	lines    []instructionLine
	data     []byte
}

type instructionHit struct {
	path      string
	firstLine int
	matched   []int
	weight    float64 // сумма весов совпавших слов (wordCounts.weights)
	rows      []instructionLine
}

const instructionCacheVersion = 5

type instructionCache struct {
	Version    int                          `json:"version"`
	Generation uint64                       `json:"generation"`
	Files      map[string]instructionCached `json:"files"`
}

type instructionCached struct {
	Size       int64  `json:"size"`
	ModTime    int64  `json:"mtime"`
	ChangeTime int64  `json:"ctime"`
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	BlobAt     int64  `json:"blob_at"`
	BlobSize   int64  `json:"blob_size"`
	Data       []byte `json:"-"`
}

const instructionCacheName = "instructions-v3.json"

func addInstructionFileRoots(roots *[]instructionRoot, dir string) {
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		*roots = append(*roots, instructionRoot{path: filepath.Join(dir, name)})
	}
}

func addInstructionTree(roots *[]instructionRoot, path string, fragment, anyFile bool) {
	*roots = append(*roots, instructionRoot{path: path, fragment: fragment, anyFile: anyFile})
}

// instructionRoots enumerates global files and workspace files, with projects
// limited to one directory below work/ and git/.
func instructionRoots(home string) ([]instructionRoot, []string) {
	var roots []instructionRoot
	var notes []string
	addInstructionFileRoots(&roots, home)
	claude := filepath.Join(home, ".claude")
	addInstructionFileRoots(&roots, claude)
	addInstructionTree(&roots, filepath.Join(claude, "skills"), false, false)
	addInstructionTree(&roots, filepath.Join(claude, "codex", "frag"), true, false)
	addInstructionTree(&roots, filepath.Join(claude, "rules"), false, true)
	for _, base := range []string{filepath.Join(home, "work"), filepath.Join(home, "git")} {
		notes = append(notes, addWorkspaceInstructionRoots(&roots, base)...)
	}
	return roots, uniqueStrings(notes)
}

func addWorkspaceInstructionRoots(roots *[]instructionRoot, base string) []string {
	addInstructionFileRoots(roots, base)
	addInstructionTree(roots, filepath.Join(base, ".claude", "rules"), false, true)
	entries, err := os.ReadDir(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return []string{fmt.Sprintf("(каталог инструкций не прочитался: %s: %v)", base, err)}
	}
	var notes []string
	for _, entry := range entries {
		project, isDir, statErr := workspaceProjectDir(base, entry)
		if statErr != nil {
			notes = append(notes, fmt.Sprintf("(каталог пространства не прочитался: %s: %v)", project, statErr))
		} else if isDir {
			addProjectInstructionRoots(roots, project)
		}
	}
	return notes
}

func workspaceProjectDir(base string, entry fs.DirEntry) (string, bool, error) {
	path := filepath.Join(base, entry.Name())
	if entry.IsDir() {
		return path, true, nil
	}
	if entry.Type()&fs.ModeSymlink == 0 {
		return path, false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return path, false, fmt.Errorf("stat workspace project %s: %w", path, err)
	}
	return path, info.IsDir(), nil
}

func addProjectInstructionRoots(roots *[]instructionRoot, project string) {
	addInstructionFileRoots(roots, project)
	addInstructionTree(roots, filepath.Join(project, ".claude", "rules"), false, true)
}

func instructions(w io.Writer, q query, roots []instructionRoot, home string, notes []string) {
	files, fileNotes := instructionFiles(roots)
	allNotes := append(slicesClone(notes), fileNotes...)
	docs := readInstructionDocs(files, home, q, &allNotes)
	hits, weights := instructionMatches(q, docs, builtInstructionLines(docs))
	for _, note := range uniqueStrings(allNotes) {
		fmt.Fprintln(w, note)
	}
	shown, rest := 0, 0
	printed := make(map[string]bool)
	for _, hit := range hits {
		var rows []instructionLine
		for _, row := range hit.rows {
			key := fmt.Sprintf("%s:%d", hit.path, row.number)
			if !printed[key] {
				rows = append(rows, row)
			}
		}
		if len(rows) == 0 {
			continue
		}
		for _, row := range rows {
			printed[fmt.Sprintf("%s:%d", hit.path, row.number)] = true
		}
		if rest > 0 || shown+len(rows) > q.show.instructionLines { // правило не отрывается от своего «Зачем»
			rest += len(rows)
			continue
		}
		for _, row := range rows {
			fmt.Fprintf(w, "%s:%d:%s\n", hit.path, row.number, q.window(row.text, weights, q.show.width))
			shown++
		}
	}
	if q.left(rest) > 0 {
		fmt.Fprintf(w, "(ещё %d)\n", rest)
	}
	if shown == 0 && len(allNotes) == 0 {
		fmt.Fprintln(w, "(нет)")
	}
}

func instructionFiles(roots []instructionRoot) ([]instructionFile, []string) {
	byPath := make(map[string]instructionFile)
	var notes []string
	addResolved := func(real string, root instructionRoot) {
		real = filepath.Clean(real)
		if existing, ok := byPath[real]; !ok || (existing.fragment && !root.fragment) {
			byPath[real] = instructionFile{path: real, fragment: root.fragment}
		}
	}
	add := func(path string, root instructionRoot) {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				notes = append(notes, fmt.Sprintf("(путь инструкции не разрешился: %s: %v)", path, err))
			}
			return
		}
		addResolved(real, root)
	}
	for _, root := range roots {
		info, err := os.Stat(root.path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				notes = append(notes, fmt.Sprintf("(каталог инструкций не прочитался: %s: %v)", root.path, err))
			}
			continue
		}
		if !info.IsDir() {
			if filepath.Ext(root.path) == ".md" {
				add(root.path, root)
			}
			continue
		}
		walkInstructionRoot(root, addResolved, add, func(note string) { notes = append(notes, note) })
	}
	files := make([]instructionFile, 0, len(byPath))
	for _, file := range byPath {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].fragment != files[j].fragment {
			return !files[i].fragment
		}
		return files[i].path < files[j].path
	})
	return files, uniqueStrings(notes)
}

// walkInstructionRoot adds the instruction files below a directory root and passes what did not read to note, in
// walk order. addResolved takes a path already free of links, add one that may still be or contain a link.
func walkInstructionRoot(root instructionRoot, addResolved, add func(string, instructionRoot), note func(string)) {
	// WalkDir does not descend into linked directories, so below the resolved root only a linked file itself
	// needs EvalSymlinks; resolving every path would lstat each of its components.
	realRoot, rootErr := filepath.EvalSymlinks(root.path)
	walkErr := filepath.WalkDir(root.path, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			note(fmt.Sprintf("(каталог инструкций не прочитался: %s: %v)", path, err))
			return nil
		}
		if entry.IsDir() || (!root.anyFile && filepath.Ext(path) != ".md") {
			return nil
		}
		if rel, relErr := filepath.Rel(root.path, path); rootErr == nil && relErr == nil && entry.Type()&fs.ModeSymlink == 0 {
			addResolved(filepath.Join(realRoot, rel), root)
			return nil
		}
		add(path, root)
		return nil
	})
	if walkErr != nil {
		note(fmt.Sprintf("(каталог инструкций не прочитался: %s: %v)", root.path, walkErr))
	}
}

func readInstructionDocs(files []instructionFile, home string, q query, notes *[]string) []instructionDoc {
	canonicalHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		*notes = append(*notes, fmt.Sprintf("(путь HOME не разрешился: %s: %v)", home, err))
		return nil
	}
	lock, lockErr := lockInstructionCache()
	if lockErr != nil {
		*notes = append(*notes, fmt.Sprintf("(блокировка индекса инструкций не установилась: %v)", lockErr))
		return nil
	}
	defer func() {
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
			logCacheError(err)
		}
		if err := lock.Close(); err != nil {
			logCacheError(err)
		}
	}()
	index, indexedFiles, indexErr := loadCurrentInstructionIndex(files, notes)
	if indexErr != nil {
		logCacheError(indexErr)
		return nil
	}
	defer func() { logCacheError(index.close()) }()
	return readInstructionCandidates(indexedFiles, canonicalHome, q, index, notes)
}

func loadCurrentInstructionIndex(files []instructionFile, notes *[]string) (instructionIndex, []instructionFile, error) {
	index, indexErr := loadInstructionIndex()
	dataGeneration, dataErr := instructionDataGeneration()
	valid := indexErr == nil && dataErr == nil && dataGeneration == index.generation && instructionIndexValid(files, index)
	if !valid {
		cache := loadInstructionCache()
		files = readableInstructionFiles(files, notes)
		oldIndex := index
		_, rebuilt, rebuildErr := rebuildInstructionIndex(files, cache, index)
		index, indexErr = rebuilt, rebuildErr
		logCacheError(oldIndex.close())
	}
	if indexErr != nil {
		*notes = append(*notes, fmt.Sprintf("(индекс инструкций не прочитался: %v)", indexErr))
		return index, files, indexErr
	}
	return index, files, nil
}

func readableInstructionFiles(files []instructionFile, notes *[]string) []instructionFile {
	readable := make([]instructionFile, 0, len(files))
	for _, file := range files {
		if err := syscall.Access(file.path, accessRead); err != nil {
			*notes = append(*notes, fmt.Sprintf("(инструкция не прочиталась: %s: %v)", file.path, err))
			continue
		}
		readable = append(readable, file)
	}
	return readable
}

func readInstructionCandidates(files []instructionFile, canonicalHome string, q query, index instructionIndex, notes *[]string) []instructionDoc {
	candidates := instructionCandidateIDs(q, index)
	dataMap, dataErr := mapInstructionData()
	if dataErr != nil {
		*notes = append(*notes, fmt.Sprintf("(кэш инструкций не прочитался: %v)", dataErr))
		return nil
	}
	defer func() { logCacheError(syscall.Munmap(dataMap)) }()
	var docs []instructionDoc
	for id, file := range files {
		if id >= len(candidates) || !candidates[id] {
			continue
		}
		cached := index.files[id]
		data, err := readInstructionCachedFromMap(dataMap, cached)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				*notes = append(*notes, fmt.Sprintf("(инструкция не прочиталась: %s: %v)", file.path, err))
			}
			continue
		}
		doc, include, err := instructionDocument(file, canonicalHome, data)
		if err != nil {
			*notes = append(*notes, fmt.Sprintf("(путь инструкции не вычислился: %s: %v)", file.path, err))
		} else if include {
			docs = append(docs, doc)
		}
	}
	return docs
}

func mapInstructionData() ([]byte, error) {
	f, err := os.Open(cachePath(instructionDataName))
	if err != nil {
		return nil, fmt.Errorf("open instruction data cache: %w", err)
	}
	info, statErr := f.Stat()
	if statErr != nil {
		return nil, errors.Join(statErr, f.Close())
	}
	if info.Size() < instructionDataHeaderBytes || info.Size() > int64(int(^uint(0)>>1)) {
		return nil, errors.Join(fmt.Errorf("instruction data cache size is invalid"), f.Close())
	}
	data, mapErr := syscall.Mmap(int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	closeErr := f.Close()
	if mapErr != nil || closeErr != nil {
		if len(data) > 0 {
			mapErr = errors.Join(mapErr, syscall.Munmap(data))
		}
		return nil, errors.Join(mapErr, closeErr)
	}
	return data, nil
}

func readInstructionCachedFromMap(data []byte, entry instructionCached) ([]byte, error) {
	if entry.BlobAt < 0 || entry.BlobSize < 0 || entry.BlobAt > int64(len(data)) || entry.BlobSize > int64(len(data))-entry.BlobAt {
		return nil, fmt.Errorf("instruction cache record is out of bounds")
	}
	start, end := int(entry.BlobAt), int(entry.BlobAt+entry.BlobSize)
	compressed := data[start:end]
	decoded, err := decompressInstructionData(compressed, entry.Size)
	if err != nil {
		return nil, err
	}
	if compressed[0] == 0 {
		decoded = bytes.Clone(decoded)
	}
	return decoded, nil
}

func instructionDocument(file instructionFile, home string, data []byte) (instructionDoc, bool, error) {
	rel, err := filepath.Rel(home, file.path)
	if err != nil {
		return instructionDoc{}, false, fmt.Errorf("путь инструкции не вычислился относительно корня: %w", err)
	}
	lines := splitInstructionLines(data)
	firstLine := 1
	if file.fragment {
		originalLineCount := len(lines)
		var skip bool
		lines, skip = fragmentBody(lines)
		if skip {
			return instructionDoc{}, false, nil
		}
		if len(lines) > 0 {
			firstLine = lines[0].number
		} else {
			firstLine = originalLineCount + 1
		}
	}
	bodyOffset := 0
	for line := 1; line < firstLine; line++ {
		newline := bytes.IndexByte(data[bodyOffset:], '\n')
		if newline < 0 {
			bodyOffset = len(data)
			break
		}
		bodyOffset += newline + 1
	}
	return instructionDoc{path: filepath.ToSlash(rel), fragment: file.fragment, lines: lines, data: data[bodyOffset:]}, true, nil
}

func instructionData(path string, info os.FileInfo, cached instructionCached) ([]byte, instructionCached, bool, bool, error) {
	device, inode, identityOK := fileIdentity(info)
	stat, statOK := info.Sys().(*syscall.Stat_t)
	changeTime := int64(0)
	if statOK {
		changeTime = stat.Ctim.Sec*1e9 + stat.Ctim.Nsec
	}
	valid := identityOK && info.Mode().IsRegular() && cached.Size == info.Size() &&
		statOK && cached.ModTime == info.ModTime().UnixNano() && cached.ChangeTime == changeTime && cached.Device == device && cached.Inode == inode
	if valid && syscall.Access(path, accessRead) == nil {
		data, err := decompressInstructionData(cached.Data, info.Size())
		if err == nil {
			return data, cached, true, false, nil
		}
		slog.Debug("prior instruction cache entry invalid", "path", path, "error", err)
	}
	data, err := readFileRaw(path)
	if err != nil {
		return nil, instructionCached{}, false, true, err
	}
	if !identityOK || !info.Mode().IsRegular() {
		return data, instructionCached{}, false, true, nil
	}
	compressed, err := compressInstructionData(data)
	if err != nil {
		return nil, instructionCached{}, false, true, err
	}
	return data, instructionCached{Size: info.Size(), ModTime: info.ModTime().UnixNano(), ChangeTime: changeTime, Device: device, Inode: inode, Data: compressed}, true, true, nil
}

func compressInstructionData(data []byte) ([]byte, error) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(data); err != nil {
		return nil, fmt.Errorf("инструкция не сжалась: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("сжатие инструкции не завершилось: %w", err)
	}
	if compressed.Len() >= len(data)+1 {
		return append([]byte{0}, data...), nil
	}
	return append([]byte{1}, compressed.Bytes()...), nil
}

func decompressInstructionData(data []byte, expectedSize int64) ([]byte, error) {
	if len(data) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if data[0] == 0 {
		return data[1:], nil
	}
	if data[0] != 1 {
		return nil, fmt.Errorf("неподдерживаемое сжатие кэша инструкций")
	}
	r, err := gzip.NewReader(bytes.NewReader(data[1:]))
	if err != nil {
		return nil, fmt.Errorf("кэш инструкций не распаковался: %w", err)
	}
	decoded, readErr := io.ReadAll(io.LimitReader(r, expectedSize+1))
	closeErr := r.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, fmt.Errorf("кэш инструкций не распаковался: %w", err)
	}
	if int64(len(decoded)) != expectedSize {
		return nil, fmt.Errorf("размер кэша инструкций не совпадает с источником")
	}
	return decoded, nil
}

func loadInstructionCache() instructionCache {
	cache := instructionCache{Version: instructionCacheVersion, Files: make(map[string]instructionCached)}
	data, err := os.ReadFile(cachePath(instructionCacheName))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logCacheError(fmt.Errorf("кэш инструкций не прочитался: %w", err))
		}
		return cache
	}
	var loaded instructionCache
	if json.Unmarshal(data, &loaded) == nil && loaded.Version == instructionCacheVersion && loaded.Files != nil {
		return loaded
	}
	return cache
}

func splitInstructionLines(data []byte) []instructionLine {
	text := strings.TrimSuffix(string(data), "\n")
	parts := strings.Split(text, "\n")
	lines := make([]instructionLine, len(parts))
	for i, part := range parts {
		lines[i] = instructionLine{number: i + 1, text: part}
	}
	return lines
}

func fragmentBody(lines []instructionLine) ([]instructionLine, bool) {
	if len(lines) == 0 || strings.TrimSpace(lines[0].text) != "---" {
		return lines, false
	}
	end := -1
	record := false
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i].text)
		if line == "---" {
			end = i
			break
		}
		if strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(line, "запись:")), "true") {
			record = true
		}
	}
	if record {
		return nil, true
	}
	if end < 0 {
		return lines, false
	}
	return lines[end+1:], false
}

// builtInstructionLines returns a lookup of normalized lines of non-fragment documents, built on first use:
// only a matched fragment line needs it.
func builtInstructionLines(docs []instructionDoc) func(string) bool {
	var built map[string]bool
	return func(normalized string) bool {
		if built == nil {
			built = make(map[string]bool)
			for _, doc := range docs {
				if !doc.fragment {
					for _, line := range doc.lines {
						built[normalizeInstruction(line.text)] = true
					}
				}
			}
		}
		return built[normalized]
	}
}

// contextInstructions — общие инструкции: у агента они уже в контексте, поэтому при равном весе строка из них уступает
// место строке, которой агент не видел.
const contextInstructions = ".claude/CLAUDE.md"

// instructionMatches — совпавшие строки по порядку выдачи и веса слов запроса. Порядок: больший вес совпавших слов, потом
// общие инструкции после остальных, потом по пути. По числу слов первыми шли строки с самыми частыми словами запроса.
func instructionMatches(q query, docs []instructionDoc, builtLines func(string) bool) ([]instructionHit, []float64) {
	var hits []instructionHit
	counts := q.newCounts()
	lines := 0
	for _, doc := range docs {
		lines += len(doc.lines)
		data := doc.data
		if data == nil {
			body := make([]string, len(doc.lines))
			for i, line := range doc.lines {
				body[i] = line.text
			}
			data = []byte(strings.Join(body, "\n"))
		}
		matches := matchingLines(q, data)
		for _, match := range matches {
			lineIndex := match.number - 1
			if lineIndex < 0 || lineIndex >= len(doc.lines) {
				continue
			}
			line := doc.lines[lineIndex]
			if doc.fragment && builtLines(normalizeInstruction(line.text)) {
				continue
			}
			rows := []instructionLine{line}
			if isWhyLine(line.text) {
				if previous := previousRuleLine(doc.lines, match.number-1); previous != nil {
					rows = append([]instructionLine{*previous}, rows...)
				}
			}
			texts := make([]string, len(rows))
			for i, row := range rows {
				texts[i] = row.text
			}
			matched := matchedWords(q, texts...)
			counts.add(matched)
			hits = append(hits, instructionHit{path: doc.path, firstLine: rows[0].number, matched: matched, rows: rows})
		}
	}
	weights := counts.weights(lines)
	for i := range hits {
		hits[i].weight = weigh(hits[i].matched, weights)
	}
	slices.SortStableFunc(hits, func(a, b instructionHit) int {
		return cmp.Or(cmp.Compare(b.weight, a.weight), inContext(a)-inContext(b), cmp.Compare(a.path, b.path),
			cmp.Compare(a.firstLine, b.firstLine))
	})
	return hits, weights
}

func inContext(hit instructionHit) int {
	if hit.path == contextInstructions {
		return 1
	}
	return 0
}

func isWhyLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "Зачем:")
}

func previousRuleLine(lines []instructionLine, before int) *instructionLine {
	for i := before - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i].text) != "" {
			line := lines[i]
			return &line
		}
	}
	return nil
}

// normalizeInstruction is strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(line, "`", "")), " "))
// in one pass: fields split at Unicode spaces, runes lowered one by one, invalid bytes become U+FFFD.
func normalizeInstruction(line string) string {
	if strings.IndexByte(line, '`') >= 0 {
		line = strings.ReplaceAll(line, "`", "")
	}
	out := make([]byte, 0, len(line))
	space := false
	for i := 0; i < len(line); {
		c := line[i]
		if c < utf8.RuneSelf {
			i++
			if c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r' {
				space = len(out) > 0
				continue
			}
			if space {
				out, space = append(out, ' '), false
			}
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			out = append(out, c)
			continue
		}
		r, n := utf8.DecodeRuneInString(line[i:])
		i += n
		if unicode.IsSpace(r) {
			space = len(out) > 0
			continue
		}
		if space {
			out, space = append(out, ' '), false
		}
		out = utf8.AppendRune(out, unicode.ToLower(r))
	}
	return string(out)
}

func slicesClone(values []string) []string {
	return append([]string(nil), values...)
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	return result
}
