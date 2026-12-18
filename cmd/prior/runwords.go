package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"unicode"
)

const (
	runWordsName        = "runs-words-v2.bin"
	runWordBatchReports = 2048
	runWordBatchBytes   = 16 << 20
	runWordBlockTokens  = 128
	runWordBlockBloom   = 512
)

// Split after folding, using exactly the same boundaries for reports and queries.
// A literal without a separator occurs on a line iff it occurs inside a token.
func runWordSeparator(r rune) bool {
	return r != '_' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// runWordQueries selects mandatory tokens for each literal. A phrase matches
// only if every one of its tokens occurs; token hits still need verification.
func runWordQueries(q query) ([][]query, bool) {
	if !q.literalOnly || len(q.literals) == 0 {
		return nil, false
	}
	groups := make([][]query, 0, len(q.literals))
	exact := true
	for _, literal := range q.literals {
		var group []query
		for token := range strings.FieldsFuncSeq(literal, runWordSeparator) {
			group = append(group, query{literals: []string{token}, runs: []runNeedle{{{token}}}})
		}
		if len(group) == 0 {
			return nil, false
		}
		if len(group) != 1 || group[0].literals[0] != literal {
			exact = false
		}
		groups = append(groups, group)
	}
	return groups, exact
}

// Each batch has the same hash set for every token search. If any search does
// not know a hash, leave it unknown so the report is checked normally.
func loadRunWordCandidates(groups [][]query) runWords {
	var scans [][]runWords
	var base runWords
	for _, group := range groups {
		var row []runWords
		for i := range group {
			index := loadRunWords(group[i])
			if index.hits == nil {
				return runWords{}
			}
			if base.hits == nil {
				base = index
			}
			row = append(row, index)
		}
		scans = append(scans, row)
	}
	hits := make(map[[16]byte]bool, len(base.hits))
	for hash := range base.hits {
		known, any := true, false
		for _, row := range scans {
			all := true
			for _, index := range row {
				hit, ok := index.hits[hash]
				known = known && ok
				all = all && hit
			}
			any = any || all
		}
		if known {
			hits[hash] = any
		}
	}
	base.hits = hits
	return base
}

// Only complete, verified batches contribute answers. A missing hash is
// unknown, never a negative match. The content lock covers reads and appends.
type runWords struct {
	end  int64
	torn bool
	hits map[[16]byte]bool
}

func loadRunWords(q query) runWords {
	f, err := os.Open(cachePath(runWordsName))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logCacheError(err)
		}
		return runWords{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 || info.Size() > int64(int(^uint(0)>>1)) {
		logCacheError(err)
		return runWords{}
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		logCacheError(err)
		return runWords{}
	}
	defer syscall.Munmap(data)
	index := runWords{hits: make(map[[16]byte]bool)}
	for len(data) >= 8 {
		size := binary.LittleEndian.Uint32(data)
		checksum := binary.LittleEndian.Uint32(data[4:])
		if uint64(size) > uint64(len(data)-8) {
			break
		}
		body := data[8 : 8+int(size)]
		if crc32.ChecksumIEEE(body) != checksum || !index.searchBatch(q, body) {
			break
		}
		index.end += int64(len(body)) + 8
		data = data[8+len(body):]
	}
	index.torn = len(data) != 0
	return index
}

// Each batch starts with the content hashes, followed by length-prefixed
// blocks. Skip a whole block when its trigram filter rules out every literal.
func (index runWords) searchBatch(q query, data []byte) bool {
	count, n := binary.Uvarint(data)
	if n <= 0 || count == 0 || count > runWordBatchReports || count > uint64(len(data)-n)/16 {
		return false
	}
	hashes := data[n : n+int(count)*16]
	data = data[n+len(hashes):]
	found := make([]bool, count)
	for len(data) > 0 {
		block, rest, ok := runWordField(data)
		if !ok || len(block) < runWordBlockBloom {
			return false
		}
		if runFilterMayMatchBloom(q.runs, block[:runWordBlockBloom]) && !searchRunWordBlock(q, block[runWordBlockBloom:], found) {
			return false
		}
		data = rest
	}
	for i, hit := range found {
		index.hits[[16]byte(hashes[i*16:][:16])] = hit
	}
	return true
}

func searchRunWordBlock(q query, data []byte, found []bool) bool {
	for len(data) > 0 {
		word, rest, ok := runWordField(data)
		if !ok || len(word) == 0 {
			return false
		}
		postings, rest, ok := runWordField(rest)
		if !ok {
			return false
		}
		data = rest
		if !runWordContains(word, q.literals) {
			continue
		}
		var id uint64
		for len(postings) > 0 {
			delta, n := binary.Uvarint(postings)
			if n <= 0 || delta >= uint64(len(found))-id {
				return false
			}
			id += delta
			found[id] = true
			postings = postings[n:]
		}
	}
	return true
}

func runWordContains(word []byte, literals []string) bool {
	for _, literal := range literals {
		if bytes.Contains(word, []byte(literal)) {
			return true
		}
	}
	return false
}

func runWordField(data []byte) (field, rest []byte, ok bool) {
	size, n := binary.Uvarint(data)
	if n <= 0 || size > uint64(len(data)-n) {
		return nil, nil, false
	}
	end := n + int(size)
	return data[n:end], data[end:], true
}

// Keep the builder bounded even on the initial import. Repeated occurrences in
// one report and identical reports need only one posting.
type runWordBatch struct {
	inputBytes int
	hashes     [][16]byte
	words      map[string][]uint32
	order      []string
}

func (b *runWordBatch) add(hash [16]byte, data []byte) {
	if b.words == nil {
		b.words = make(map[string][]uint32)
	}
	id := uint32(len(b.hashes))
	b.inputBytes += len(data)
	b.hashes = append(b.hashes, hash)
	for word := range strings.FieldsFuncSeq(foldText(string(data)), runWordSeparator) {
		ids := b.words[word]
		if len(ids) == 0 {
			word = strings.Clone(word)
			b.order = append(b.order, word)
		} else if ids[len(ids)-1] == id {
			continue
		}
		b.words[word] = append(ids, id)
	}
}

// Frame each batch independently so an interrupted append cannot invalidate
// an earlier batch. A block stores tokens and delta-coded local hash IDs.
func (b *runWordBatch) flush(w io.Writer) error {
	if len(b.hashes) == 0 {
		return nil
	}
	data := binary.AppendUvarint(make([]byte, 8), uint64(len(b.hashes)))
	for _, hash := range b.hashes {
		data = append(data, hash[:]...)
	}
	// Group shared prefixes so common trigrams occur in fewer filters.
	slices.Sort(b.order)
	var block, postings []byte
	for len(b.order) > 0 {
		n := min(len(b.order), runWordBlockTokens)
		block = append(block[:0], make([]byte, runWordBlockBloom)...)
		for _, word := range b.order[:n] {
			forEachRuneTrigram(word, func(gram string) { bloomAdd(block[:runWordBlockBloom], gram) })
			block = binary.AppendUvarint(block, uint64(len(word)))
			block = append(block, word...)
			postings = postings[:0]
			var prev uint32
			for _, id := range b.words[word] {
				postings = binary.AppendUvarint(postings, uint64(id-prev))
				prev = id
			}
			block = binary.AppendUvarint(block, uint64(len(postings)))
			block = append(block, postings...)
		}
		data = binary.AppendUvarint(data, uint64(len(block)))
		data = append(data, block...)
		b.order = b.order[n:]
	}
	binary.LittleEndian.PutUint32(data, uint32(len(data)-8))
	binary.LittleEndian.PutUint32(data[4:], crc32.ChecksumIEEE(data[8:]))
	*b = runWordBatch{}
	_, err := w.Write(data)
	return err
}

// Reclaim stale batches when the entire corpus changed or the hash count
// exceeds twice the path count. Oversized reports stay on the gzip path.
func (index runWords) refresh(entries, missing []runIndexEntry, content []byte) {
	if index.hits == nil || len(index.hits) > 2*len(entries) || len(entries) > 0 && len(missing) == len(entries) {
		logCacheError(runWords{}.update(entries, content))
	} else if index.torn || len(missing) != 0 {
		logCacheError(index.update(missing, content))
	}
}

func (index runWords) update(entries []runIndexEntry, content []byte) (err error) {
	f, err := os.OpenFile(cachePath(runWordsName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open report dictionary: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if index.torn || index.end == 0 {
		if err = f.Truncate(index.end); err != nil {
			return fmt.Errorf("truncate report dictionary: %w", err)
		}
	}
	if index.hits == nil {
		index.hits = make(map[[16]byte]bool)
	}
	var batch runWordBatch
	for i := range entries {
		e := &entries[i]
		if _, known := index.hits[e.ContentHash]; known || e.Bloom == nil || e.Size > runWordBatchBytes {
			continue
		}
		if len(batch.hashes) == runWordBatchReports || e.Size > int64(runWordBatchBytes-batch.inputBytes) {
			if err = batch.flush(f); err != nil {
				return err
			}
		}
		compressed := e.Compressed
		if len(compressed) == 0 {
			if e.ContentAt < 0 || e.ContentAt >= int64(len(content)) || e.ContentSize > uint64(len(content))-uint64(e.ContentAt) {
				continue
			}
			compressed = content[e.ContentAt : e.ContentAt+int64(e.ContentSize)]
		}
		body, readErr := decompressRunData(compressed, e.Size, e.ContentHash)
		if readErr != nil {
			logCacheError(readErr)
			continue
		}
		batch.add(e.ContentHash, body)
		index.hits[e.ContentHash] = false
	}
	// Readers discard an incomplete or corrupt batch and refresh its hashes.
	return batch.flush(f)
}

// A selected report may have changed since the index lookup. If its match
// disappears, select again to fill the vacated slot with the right day quota.
func loadSelectedRuns(dir string, files []string, results []runFileResult, read func(int)) {
	for {
		matches := runMatches(io.Discard, dir, files, results)
		selected, _ := selectRuns(matches)
		reselect := false
		for i, m := range matches {
			if selected[i] && results[m.file].deferred {
				read(m.file)
				if results[m.file].line == "" {
					reselect = true
				}
			}
		}
		if !reselect {
			return
		}
	}
}
