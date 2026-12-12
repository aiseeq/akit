package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"strings"
	"unicode"
)

const runWordsName = "runs-words-v1.bin"

// Split after folding, using exactly the same boundaries for reports and queries.
// A literal without a separator occurs on a line iff it occurs inside a token.
func runWordSeparator(r rune) bool {
	return r != '_' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func canSearchRunWords(q query) bool {
	if !q.literalOnly || len(q.literals) == 0 {
		return false
	}
	for _, literal := range q.literals {
		if literal == "" || strings.IndexFunc(literal, runWordSeparator) >= 0 {
			return false
		}
	}
	return true
}

// Each batch has its own dictionary so adding reports never requires decoding
// previous posting lists. Content hashes survive path changes and compaction.
// A missing hash means "unknown", distinct from an indexed miss.
type runWords struct {
	data []byte
	hits map[[16]byte]bool
}

func loadRunWords(q query) runWords {
	data, err := os.ReadFile(cachePath(runWordsName))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logCacheError(err)
		}
		return runWords{}
	}
	if len(data) < 4 || binary.LittleEndian.Uint32(data[:4]) != crc32.ChecksumIEEE(data[4:]) {
		return runWords{}
	}
	index := runWords{data: data, hits: make(map[[16]byte]bool)}
	if !index.search(q, data[4:]) {
		return runWords{}
	}
	return index
}

// A batch starts with a count and that many 16-byte hashes. Each dictionary
// record is a length-prefixed token and a length-prefixed list of delta-coded
// hash IDs. A zero token length ends the batch.
func (index runWords) search(q query, data []byte) bool {
	for len(data) > 0 {
		count, n := binary.Uvarint(data)
		if n <= 0 || count > uint64(len(data)-n)/16 {
			return false
		}
		hashes := data[n : n+int(count)*16]
		data = data[n+len(hashes):]
		found := make([]bool, count)
		for {
			word, rest, ok := runWordField(data)
			if !ok {
				return false
			}
			if len(word) == 0 {
				data = rest
				break
			}
			var postings []byte
			postings, data, ok = runWordField(rest)
			if !ok {
				return false
			}
			if !runWordContains(word, q.literals) {
				continue
			}
			var id uint64
			for len(postings) > 0 {
				delta, n := binary.Uvarint(postings)
				if n <= 0 || delta >= count-id {
					return false
				}
				id += delta
				found[id] = true
				postings = postings[n:]
			}
		}
		for i, hit := range found {
			index.hits[[16]byte(hashes[i*16:][:16])] = hit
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
	hashes [][16]byte
	words  map[string][]uint32
	order  []string
}

func (b *runWordBatch) add(hash [16]byte, data []byte) {
	if b.words == nil {
		b.words = make(map[string][]uint32)
	}
	id := uint32(len(b.hashes))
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

func (b *runWordBatch) appendTo(data []byte) []byte {
	if len(b.hashes) == 0 {
		return data
	}
	data = binary.AppendUvarint(data, uint64(len(b.hashes)))
	for _, hash := range b.hashes {
		data = append(data, hash[:]...)
	}
	var postings []byte
	for _, word := range b.order {
		data = binary.AppendUvarint(data, uint64(len(word)))
		data = append(data, word...)
		postings = postings[:0]
		var prev uint32
		for _, id := range b.words[word] {
			postings = binary.AppendUvarint(postings, uint64(id-prev))
			prev = id
		}
		data = binary.AppendUvarint(data, uint64(len(postings)))
		data = append(data, postings...)
	}
	*b = runWordBatch{}
	return append(data, 0)
}

// Reclaim obsolete batches once most of the indexed contents are gone.
// Only verified bodies enter the dictionary, including on upgrade from a
// cache that predates this index.
func (index runWords) update(entries []runIndexEntry, content []byte) {
	live := make(map[[16]byte]bool)
	for i := range entries {
		if entries[i].Bloom != nil {
			live[entries[i].ContentHash] = true
		}
	}
	kept := 0
	for hash := range live {
		if _, ok := index.hits[hash]; ok {
			kept++
		}
	}
	if kept*2 < len(index.hits) {
		index = runWords{}
	} else if kept == len(live) {
		return
	}
	if index.data == nil {
		index.data = make([]byte, 4)
	}
	var batch runWordBatch
	for i := range entries {
		e := &entries[i]
		if e.Bloom == nil || !live[e.ContentHash] {
			continue
		}
		if _, ok := index.hits[e.ContentHash]; ok {
			continue
		}
		compressed := e.Compressed
		if len(compressed) == 0 {
			if e.ContentAt < 0 || e.ContentAt >= int64(len(content)) || e.ContentSize > uint64(len(content))-uint64(e.ContentAt) {
				continue
			}
			compressed = content[e.ContentAt : e.ContentAt+int64(e.ContentSize)]
		}
		body, err := decompressRunData(compressed, e.Size, e.ContentHash)
		if err != nil {
			logCacheError(err)
			continue
		}
		delete(live, e.ContentHash)
		batch.add(e.ContentHash, body)
		if len(batch.hashes) == 2048 {
			index.data = batch.appendTo(index.data)
		}
	}
	index.data = batch.appendTo(index.data)
	binary.LittleEndian.PutUint32(index.data, crc32.ChecksumIEEE(index.data[4:]))
	logCacheError(saveCacheBytes(cachePath(runWordsName), index.data))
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
