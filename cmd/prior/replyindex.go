package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"sort"
	"syscall"
	"time"
)

var replyIndexMagic = [8]byte{'P', 'R', 'R', 'P', 'L', 'Y', '0', '1'}

const (
	replyIndexName       = "replies-v1.idx"
	replyIndexHeaderSize = 72
	replyBlockSize       = 16
	replyGramEntrySize   = 15
	replyIndexVersion    = 2
	replyTailBytes       = 64 << 10
	replyIndexMaxAge     = 24 * time.Hour
)

type replyIndex struct {
	data       []byte
	blocks     []replyBlockOffset
	blockAt    int
	blockCount int
	gramAt     int
	gramCount  int
	postingAt  int
	gramTable  []replyGramEntry
	builtAt    int64
	tailCRC    uint32
}

type replyBlockOffset struct{ start, end int64 }
type replyGramEntry struct {
	gram   [3]byte
	offset uint64
	count  uint32
}

func loadReplyIndex(info os.FileInfo) (replyIndex, error) {
	var index replyIndex
	f, err := os.Open(cachePath(replyIndexName))
	if err != nil {
		return index, fmt.Errorf("open reply index: %w", err)
	}
	indexInfo, err := f.Stat()
	if err != nil {
		return index, errors.Join(fmt.Errorf("stat reply index: %w", err), f.Close())
	}
	if indexInfo.Size() < replyIndexHeaderSize || indexInfo.Size() > int64(int(^uint(0)>>1)) {
		return index, errors.Join(io.ErrUnexpectedEOF, f.Close())
	}
	data, mapErr := syscall.Mmap(int(f.Fd()), 0, int(indexInfo.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	closeErr := f.Close()
	if mapErr != nil || closeErr != nil {
		if len(data) > 0 {
			mapErr = errors.Join(mapErr, syscall.Munmap(data))
		}
		return index, errors.Join(mapErr, closeErr)
	}
	index, err = parseReplyIndex(data, info)
	if err != nil {
		return replyIndex{}, errors.Join(err, syscall.Munmap(data))
	}
	return index, nil
}

func parseReplyIndex(data []byte, info os.FileInfo) (replyIndex, error) {
	var index replyIndex
	if len(data) < replyIndexHeaderSize || !bytes.Equal(data[:8], replyIndexMagic[:]) || binary.LittleEndian.Uint32(data[8:12]) != replyIndexVersion || !replySourceMatches(data, info) {
		return index, fmt.Errorf("reply index is stale")
	}
	builtAt := int64(binary.LittleEndian.Uint64(data[60:68]))
	if replyIndexExpired(builtAt, time.Now()) {
		return index, fmt.Errorf("reply index full-build age exceeded")
	}
	blockCount := int(binary.LittleEndian.Uint32(data[52:56]))
	gramCount := int(binary.LittleEndian.Uint32(data[56:60]))
	blockAt := replyIndexHeaderSize
	gramAt := blockAt + blockCount*replyBlockSize
	postingAt := gramAt + gramCount*replyGramEntrySize
	if blockCount < 0 || gramCount < 0 || gramAt > len(data) || postingAt > len(data) {
		return index, fmt.Errorf("reply index bounds are invalid")
	}
	index.data, index.blockAt, index.blockCount = data, blockAt, blockCount
	index.gramAt, index.gramCount, index.postingAt = gramAt, gramCount, postingAt
	index.builtAt = builtAt
	index.tailCRC = binary.LittleEndian.Uint32(data[68:72])
	return index, nil
}

func (index replyIndex) gram(gram [3]byte) (replyGramEntry, bool) {
	i := sort.Search(index.gramCount, func(i int) bool {
		at := index.gramAt + i*replyGramEntrySize
		return bytes.Compare(index.data[at:at+3], gram[:]) >= 0
	})
	if i == index.gramCount {
		return replyGramEntry{}, false
	}
	at := index.gramAt + i*replyGramEntrySize
	if !bytes.Equal(index.data[at:at+3], gram[:]) {
		return replyGramEntry{}, false
	}
	entry := replyGramEntry{gram: gram, offset: binary.LittleEndian.Uint64(index.data[at+3 : at+11]), count: binary.LittleEndian.Uint32(index.data[at+11 : at+15])}
	if entry.offset > uint64(len(index.data)-index.postingAt) || uint64(entry.count) > (uint64(len(index.data)-index.postingAt)-entry.offset)/4 {
		return replyGramEntry{}, false
	}
	return entry, true
}

func (index replyIndex) block(id int, sourceSize int64) (replyBlockOffset, bool) {
	if id < 0 || id >= index.blockCount {
		return replyBlockOffset{}, false
	}
	if len(index.blocks) != 0 {
		block := index.blocks[id]
		return block, block.start >= 0 && block.end >= block.start && block.end <= sourceSize
	}
	at := index.blockAt + id*replyBlockSize
	if at < 0 || at > len(index.data)-replyBlockSize {
		return replyBlockOffset{}, false
	}
	block := replyBlockOffset{int64(binary.LittleEndian.Uint64(index.data[at : at+8])), int64(binary.LittleEndian.Uint64(index.data[at+8 : at+16]))}
	return block, block.start >= 0 && block.end >= block.start && block.end <= sourceSize
}

func replySourceMatches(header []byte, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	device, inode, identityOK := fileIdentity(info)
	return ok && identityOK && info.Mode().IsRegular() &&
		int64(binary.LittleEndian.Uint64(header[12:20])) == info.Size() &&
		int64(binary.LittleEndian.Uint64(header[20:28])) == info.ModTime().UnixNano() &&
		int64(binary.LittleEndian.Uint64(header[28:36])) == stat.Ctim.Sec*1e9+stat.Ctim.Nsec &&
		binary.LittleEndian.Uint64(header[36:44]) == device && binary.LittleEndian.Uint64(header[44:52]) == inode
}

func (index replyIndex) close() error {
	if len(index.data) == 0 {
		return nil
	}
	return syscall.Munmap(index.data)
}

func buildReplyIndex(source *os.File, info os.FileInfo) (replyIndex, []byte, error) {
	data, err := io.ReadAll(io.NewSectionReader(source, 0, info.Size()))
	if err != nil {
		return replyIndex{}, nil, fmt.Errorf("read reply journal for indexing: %w", err)
	}
	after, err := source.Stat()
	if err != nil {
		return replyIndex{}, nil, fmt.Errorf("stat reply journal after indexing: %w", err)
	}
	beforeStat, beforeStatOK := info.Sys().(*syscall.Stat_t)
	afterStat, afterStatOK := after.Sys().(*syscall.Stat_t)
	if !os.SameFile(info, after) || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) ||
		!beforeStatOK || !afterStatOK || beforeStat.Ctim != afterStat.Ctim {
		return replyIndex{}, nil, fmt.Errorf("reply journal changed while indexing")
	}
	return writeReplyIndex(data, info)
}

func writeReplyIndex(data []byte, info os.FileInfo) (replyIndex, []byte, error) {
	starts := []int64{0}
	for at := 0; at < len(data); {
		next := bytes.Index(data[at:], []byte("\n### "))
		if next < 0 {
			break
		}
		start := at + next + 1
		if start < len(data) {
			starts = append(starts, int64(start))
		}
		at = start + 1
	}
	blocks := make([]replyBlockOffset, len(starts))
	for i, start := range starts {
		end := int64(len(data))
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		blocks[i] = replyBlockOffset{start, end}
	}
	postings := make(map[[3]byte]map[uint32]struct{})
	for id, block := range blocks {
		folded := foldText(string(data[block.start:block.end]))
		grams := make(map[[3]byte]struct{})
		for at := 0; at+3 <= len(folded); at++ {
			grams[[3]byte{folded[at], folded[at+1], folded[at+2]}] = struct{}{}
		}
		for gram := range grams {
			if postings[gram] == nil {
				postings[gram] = make(map[uint32]struct{})
			}
			postings[gram][uint32(id)] = struct{}{}
		}
	}
	index, err := persistReplyIndex(info, blocks, postings, time.Now().UnixNano(), replyTailChecksum(data))
	return index, data, err
}

func persistReplyIndex(info os.FileInfo, blocks []replyBlockOffset, postings map[[3]byte]map[uint32]struct{}, builtAt int64, tailCRC uint32) (replyIndex, error) {
	keys := sortedReplyGrams(postings)
	out, err := encodeReplyIndexHeader(info, blocks, keys, builtAt, tailCRC)
	if err != nil {
		return replyIndex{}, err
	}
	table, postData := encodeIndexPostings(keys, postings)
	out = append(out, table...)
	out = append(out, postData...)
	if err := saveCacheBytes(cachePath(replyIndexName), out); err != nil {
		return replyIndex{}, fmt.Errorf("save reply index: %w", err)
	}
	index, err := loadReplyIndex(info)
	if err != nil {
		return replyIndex{}, fmt.Errorf("reopen reply index: %w", err)
	}
	return index, nil
}

func encodeReplyIndexHeader(info os.FileInfo, blocks []replyBlockOffset, keys [][3]byte, builtAt int64, tailCRC uint32) ([]byte, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	device, inode, identityOK := fileIdentity(info)
	if !ok || !identityOK {
		return nil, fmt.Errorf("reply journal identity is unavailable")
	}
	out := append([]byte{}, replyIndexMagic[:]...)
	out = binary.LittleEndian.AppendUint32(out, replyIndexVersion)
	out = binary.LittleEndian.AppendUint64(out, uint64(info.Size()))
	out = binary.LittleEndian.AppendUint64(out, uint64(info.ModTime().UnixNano()))
	out = binary.LittleEndian.AppendUint64(out, uint64(stat.Ctim.Sec*1e9+stat.Ctim.Nsec))
	out = binary.LittleEndian.AppendUint64(out, device)
	out = binary.LittleEndian.AppendUint64(out, inode)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(blocks)))
	out = binary.LittleEndian.AppendUint32(out, uint32(len(keys)))
	out = binary.LittleEndian.AppendUint64(out, uint64(builtAt))
	out = binary.LittleEndian.AppendUint32(out, tailCRC)
	for _, block := range blocks {
		out = binary.LittleEndian.AppendUint64(out, uint64(block.start))
		out = binary.LittleEndian.AppendUint64(out, uint64(block.end))
	}
	return out, nil
}

func sortedReplyGrams(postings map[[3]byte]map[uint32]struct{}) [][3]byte {
	keys := make([][3]byte, 0, len(postings))
	for gram := range postings {
		keys = append(keys, gram)
	}
	sortReplyGrams(keys)
	return keys
}

func sortReplyGrams(keys [][3]byte) {
	sort.Slice(keys, func(i, j int) bool { return bytes.Compare(keys[i][:], keys[j][:]) < 0 })
}

// appendReplyIndex extends a valid prior index when the journal gained complete blocks.
// It reads only the appended bytes and reuses the old gram postings.
func appendReplyIndex(source *os.File, info os.FileInfo) (replyIndex, bool, error) {
	old, err := loadReplyIndexForAppend(info)
	if err != nil || len(old.data) == 0 || len(old.blocks) == 0 {
		return replyIndex{}, false, err
	}
	defer func() { logCacheError(old.close()) }()
	oldSize := int64(binary.LittleEndian.Uint64(old.data[12:20]))
	if oldSize >= info.Size() || old.blocks[len(old.blocks)-1].end != oldSize {
		return replyIndex{}, false, nil
	}
	needsRebuild, err := replyAppendNeedsRebuild(source, old, oldSize)
	if err != nil {
		return replyIndex{}, false, err
	}
	if needsRebuild {
		return replyIndex{}, false, nil
	}
	tail := make([]byte, info.Size()-oldSize)
	if _, err := source.ReadAt(tail, oldSize); err != nil {
		return replyIndex{}, false, fmt.Errorf("read appended reply journal: %w", err)
	}
	if !bytes.HasPrefix(tail, []byte("### ")) && !bytes.HasPrefix(tail, []byte("\n### ")) {
		return replyIndex{}, false, nil
	}
	starts, ok := replyAppendBlockStarts(tail, oldSize)
	if !ok {
		return replyIndex{}, false, nil
	}
	blocks := append([]replyBlockOffset(nil), old.blocks...)
	blocks[len(blocks)-1].end = starts[0]
	for i, start := range starts {
		end := info.Size()
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		blocks = append(blocks, replyBlockOffset{start, end})
	}
	postings := make(map[[3]byte][]uint32)
	for i, start := range starts {
		end := info.Size()
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		from, to := int(start-oldSize), int(end-oldSize)
		folded := foldText(string(tail[from:to]))
		grams := make(map[[3]byte]struct{})
		for at := 0; at+3 <= len(folded); at++ {
			grams[[3]byte{folded[at], folded[at+1], folded[at+2]}] = struct{}{}
		}
		for gram := range grams {
			postings[gram] = append(postings[gram], uint32(len(blocks)-len(starts)+i))
		}
	}
	currentTailCRC, err := replySourceTailChecksum(source, info.Size())
	if err != nil {
		return replyIndex{}, false, fmt.Errorf("checksum appended reply journal tail: %w", err)
	}
	index, err := persistAppendedReplyIndex(info, blocks, old, postings, currentTailCRC)
	return index, true, err
}

func replyAppendBlockStarts(tail []byte, oldSize int64) ([]int64, bool) {
	starts := make([]int64, 0)
	if bytes.HasPrefix(tail, []byte("### ")) {
		starts = append(starts, oldSize)
	} else {
		starts = append(starts, oldSize+1)
	}
	scanAt := 0
	if bytes.HasPrefix(tail, []byte("\n### ")) {
		scanAt = 1
	}
	for at := scanAt; at < len(tail); {
		next := bytes.Index(tail[at:], []byte("\n### "))
		if next < 0 {
			break
		}
		start := at + next + 1
		if start < len(tail) {
			starts = append(starts, oldSize+int64(start))
		}
		at = start + 1
	}
	return starts, len(starts) > 0
}

func replyAppendNeedsRebuild(source *os.File, old replyIndex, oldSize int64) (bool, error) {
	// The journal writer uses O_APPEND. Check the previous tail as protection against
	// an in-place edit near the append point; edits farther back are caught by the
	// 24-hour full-rebuild limit.
	previousTailCRC, err := replySourceTailChecksum(source, oldSize)
	if err != nil {
		return false, fmt.Errorf("check previous reply journal tail: %w", err)
	}
	return previousTailCRC != old.tailCRC || replyIndexExpired(old.builtAt, time.Now()), nil
}

func persistAppendedReplyIndex(info os.FileInfo, blocks []replyBlockOffset, old replyIndex, appended map[[3]byte][]uint32, tailCRC uint32) (replyIndex, error) {
	keys := make([][3]byte, 0, len(old.gramTable)+len(appended))
	for _, entry := range old.gramTable {
		keys = append(keys, entry.gram)
	}
	for gram := range appended {
		i := sort.Search(len(old.gramTable), func(i int) bool { return bytes.Compare(old.gramTable[i].gram[:], gram[:]) >= 0 })
		if i == len(old.gramTable) || old.gramTable[i].gram != gram {
			keys = append(keys, gram)
		}
	}
	sortReplyGrams(keys)

	out, err := encodeReplyIndexHeader(info, blocks, keys, old.builtAt, tailCRC)
	if err != nil {
		return replyIndex{}, err
	}
	postingAt := len(out) + len(keys)*replyGramEntrySize
	postingData := make([]byte, 0)
	for _, gram := range keys {
		i := sort.Search(len(old.gramTable), func(i int) bool { return bytes.Compare(old.gramTable[i].gram[:], gram[:]) >= 0 })
		count := 0
		if i < len(old.gramTable) && old.gramTable[i].gram == gram {
			count += int(old.gramTable[i].count)
		}
		count += len(appended[gram])
		out = append(out, gram[:]...)
		out = binary.LittleEndian.AppendUint64(out, uint64(len(postingData)))
		out = binary.LittleEndian.AppendUint32(out, uint32(count))
		if i < len(old.gramTable) && old.gramTable[i].gram == gram {
			entry := old.gramTable[i]
			start := old.postingAt + int(entry.offset)
			end := start + int(entry.count)*4
			postingData = append(postingData, old.data[start:end]...)
		}
		for _, id := range appended[gram] {
			postingData = binary.LittleEndian.AppendUint32(postingData, id)
		}
	}
	if len(out) != postingAt {
		return replyIndex{}, fmt.Errorf("reply index posting offset is invalid")
	}
	out = append(out, postingData...)
	if err := saveCacheBytes(cachePath(replyIndexName), out); err != nil {
		return replyIndex{}, fmt.Errorf("save reply index: %w", err)
	}
	index, err := loadReplyIndex(info)
	if err != nil {
		return replyIndex{}, fmt.Errorf("reopen reply index: %w", err)
	}
	return index, nil
}

func loadReplyIndexForAppend(info os.FileInfo) (replyIndex, error) {
	var index replyIndex
	f, err := os.Open(cachePath(replyIndexName))
	if err != nil {
		return index, fmt.Errorf("open reply append index: %w", err)
	}
	stat, err := f.Stat()
	if err != nil {
		return index, errors.Join(fmt.Errorf("stat reply append index: %w", err), f.Close())
	}
	if stat.Size() < replyIndexHeaderSize || stat.Size() > int64(int(^uint(0)>>1)) {
		return index, errors.Join(fmt.Errorf("reply append index size is invalid: %w", io.ErrUnexpectedEOF), f.Close())
	}
	data, mapErr := syscall.Mmap(int(f.Fd()), 0, int(stat.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	closeErr := f.Close()
	if mapErr != nil || closeErr != nil {
		if len(data) > 0 {
			mapErr = errors.Join(mapErr, syscall.Munmap(data))
		}
		return index, errors.Join(mapErr, closeErr)
	}
	index, err = parseReplyAppendIndex(data, info)
	if err != nil {
		return replyIndex{}, errors.Join(err, syscall.Munmap(data))
	}
	return index, nil
}

func parseReplyAppendIndex(data []byte, info os.FileInfo) (replyIndex, error) {
	var index replyIndex
	if len(data) < replyIndexHeaderSize {
		return index, fmt.Errorf("reply append index header is truncated")
	}
	oldSize := int64(binary.LittleEndian.Uint64(data[12:20]))
	if !bytes.Equal(data[:8], replyIndexMagic[:]) || binary.LittleEndian.Uint32(data[8:12]) != replyIndexVersion || oldSize >= info.Size() {
		return index, fmt.Errorf("reply index cannot be appended")
	}
	builtAt := int64(binary.LittleEndian.Uint64(data[60:68]))
	if replyIndexExpired(builtAt, time.Now()) {
		return index, fmt.Errorf("reply index full-build age exceeded")
	}
	if _, ok := info.Sys().(*syscall.Stat_t); !ok {
		return index, fmt.Errorf("reply source stat is unavailable")
	}
	device, inode, identityOK := fileIdentity(info)
	if !identityOK || binary.LittleEndian.Uint64(data[36:44]) != device || binary.LittleEndian.Uint64(data[44:52]) != inode {
		return index, fmt.Errorf("reply source identity changed")
	}
	blocksN, gramsN, blockAt, gramAt, postingAt, err := replyIndexLayout(data)
	if err != nil {
		return index, fmt.Errorf("reply append index bounds: %w", err)
	}
	if int64(binary.LittleEndian.Uint64(data[28:36])) == 0 {
		return index, fmt.Errorf("reply append index timestamp is invalid")
	}
	blocks := make([]replyBlockOffset, blocksN)
	for i := range blocks {
		at := blockAt + i*replyBlockSize
		blocks[i] = replyBlockOffset{int64(binary.LittleEndian.Uint64(data[at : at+8])), int64(binary.LittleEndian.Uint64(data[at+8 : at+16]))}
		if blocks[i].start < 0 || blocks[i].end < blocks[i].start || blocks[i].end > oldSize {
			return index, fmt.Errorf("reply append block bounds are invalid")
		}
	}
	table := make([]replyGramEntry, gramsN)
	for i := range table {
		at := gramAt + i*replyGramEntrySize
		copy(table[i].gram[:], data[at:at+3])
		table[i].offset = binary.LittleEndian.Uint64(data[at+3 : at+11])
		table[i].count = binary.LittleEndian.Uint32(data[at+11 : at+15])
		if table[i].offset > uint64(len(data)-postingAt) || uint64(table[i].count) > (uint64(len(data)-postingAt)-table[i].offset)/4 {
			return index, fmt.Errorf("reply append postings bounds are invalid")
		}
	}
	return replyIndex{data: data, blocks: blocks, blockAt: blockAt, blockCount: blocksN, gramAt: gramAt, gramCount: gramsN, postingAt: postingAt, gramTable: table, builtAt: builtAt, tailCRC: binary.LittleEndian.Uint32(data[68:72])}, nil
}

func replyIndexExpired(builtAt int64, now time.Time) bool {
	return builtAt <= 0 || now.Sub(time.Unix(0, builtAt)) > replyIndexMaxAge
}

func replyTailChecksum(data []byte) uint32 {
	if len(data) > replyTailBytes {
		data = data[len(data)-replyTailBytes:]
	}
	return crc32.ChecksumIEEE(data)
}

func replySourceTailChecksum(source *os.File, end int64) (uint32, error) {
	start := max(end-replyTailBytes, 0)
	data := make([]byte, end-start)
	n, err := source.ReadAt(data, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	if n != len(data) {
		return 0, io.ErrUnexpectedEOF
	}
	return crc32.ChecksumIEEE(data), nil
}

func replyIndexLayout(data []byte) (blocksN, gramsN, blockAt, gramAt, postingAt int, err error) {
	blocksN, gramsN = int(binary.LittleEndian.Uint32(data[52:56])), int(binary.LittleEndian.Uint32(data[56:60]))
	blockAt = replyIndexHeaderSize
	gramAt = blockAt + blocksN*replyBlockSize
	postingAt = gramAt + gramsN*replyGramEntrySize
	if gramAt > len(data) || postingAt > len(data) {
		return 0, 0, 0, 0, 0, fmt.Errorf("reply append index sections exceed file size")
	}
	return blocksN, gramsN, blockAt, gramAt, postingAt, nil
}

func (index replyIndex) candidateBlocks(q query) ([]int, bool) {
	if !q.literalOnly {
		return nil, false
	}
	type postingRange struct {
		offset uint64
		count  uint32
	}
	selected := make(map[uint32]struct{})
	for _, literal := range q.literals {
		if len(literal) < 3 {
			return nil, false
		}
		var postings []postingRange
		var smallest postingRange
		smallestIndex := -1
		missing := false
		for at := 0; at+3 <= len(literal); at++ {
			gram := [3]byte{literal[at], literal[at+1], literal[at+2]}
			entry, ok := index.gram(gram)
			if !ok {
				missing = true
				break
			}
			posting := postingRange{offset: entry.offset, count: entry.count}
			postings = append(postings, posting)
			if len(postings) == 1 || posting.count < smallest.count {
				smallest = posting
				smallestIndex = len(postings) - 1
			}
		}
		if missing || len(postings) == 0 {
			continue
		}
		cursors := make([]uint32, len(postings))
		for i := uint32(0); i < smallest.count; i++ {
			at := index.postingAt + int(smallest.offset) + int(i)*4
			id := binary.LittleEndian.Uint32(index.data[at : at+4])
			for postingIndex, posting := range postings {
				if postingIndex == smallestIndex {
					continue
				}
				start := index.postingAt + int(posting.offset)
				entries := index.data[start : start+int(posting.count)*4]
				for cursors[postingIndex] < posting.count && binary.LittleEndian.Uint32(entries[int(cursors[postingIndex])*4:]) < id {
					cursors[postingIndex]++
				}
				if cursors[postingIndex] == posting.count || binary.LittleEndian.Uint32(entries[int(cursors[postingIndex])*4:]) != id {
					goto nextID
				}
			}
			selected[id] = struct{}{}
		nextID:
		}
	}
	ids := make([]int, 0, len(selected))
	for id := range selected {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	return ids, true
}

func indexedReplyBlocks(path string, q query) ([]replyHit, []byte, error) {
	source, err := openPriorSource(path)
	if err != nil {
		return nil, nil, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("stat reply journal: %w", err)
	}
	index, err := loadReplyIndex(info)
	var full []byte
	if err != nil {
		var appended bool
		index, appended, err = appendReplyIndex(source, info)
		if err != nil || !appended {
			index, full, err = buildReplyIndex(source, info)
		}
	}
	if err != nil {
		return nil, full, err
	}
	defer func() { logCacheError(index.close()) }()
	ids, ok := index.candidateBlocks(q)
	if !ok {
		if full == nil {
			full, err = io.ReadAll(io.NewSectionReader(source, 0, info.Size()))
		}
		if err != nil {
			return nil, full, fmt.Errorf("read complete reply journal: %w", err)
		}
		return replyBlocksOf(string(full), full, q), full, nil
	}
	var mapped []byte
	if len(ids) > 0 && info.Size() > 0 {
		if info.Size() > int64(int(^uint(0)>>1)) {
			return nil, full, fmt.Errorf("reply journal is too large to map")
		}
		mapped, err = syscall.Mmap(int(source.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
		if err != nil {
			return nil, full, fmt.Errorf("map reply journal candidates: %w", err)
		}
		defer func() { logCacheError(syscall.Munmap(mapped)) }()
	}
	var hits []replyHit
	for _, id := range ids {
		block, ok := index.block(id, info.Size())
		if !ok {
			return nil, full, fmt.Errorf("reply index block id out of range")
		}
		if block.start == block.end {
			continue
		}
		data := mapped[int(block.start):int(block.end)]
		hits = append(hits, replyBlocksOf(string(data), data, q)...)
	}
	return hits, full, nil
}
