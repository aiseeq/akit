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
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/grown"
)

var replyIndexMagic = [8]byte{'P', 'R', 'R', 'P', 'L', 'Y', '0', '1'}

const (
	replyIndexName       = "replies-v1.idx"
	replyIndexHeaderSize = 72
	replyBlockSize       = 16
	replyIndexVersion    = 3
	replyTailBytes       = 64 << 10
	replyIndexMaxAge     = 24 * time.Hour
)

type replyIndex struct {
	data       []byte
	blocks     []replyBlockOffset
	blockCount int
	grams      gramTable
	builtAt    int64
	tailCRC    uint32
}

type replyBlockOffset struct{ start, end int64 }

func loadReplyIndex(info os.FileInfo) (replyIndex, error) {
	return mapReplyIndex(info, parseReplyIndex)
}

func mapReplyIndex(info os.FileInfo, parse func([]byte, os.FileInfo) (replyIndex, error)) (replyIndex, error) {
	data, err := mapCacheFile(replyIndexName)
	if err != nil {
		return replyIndex{}, err
	}
	index, err := parse(data, info)
	if err != nil {
		return replyIndex{}, errors.Join(err, syscall.Munmap(data))
	}
	return index, nil
}

func parseReplyIndex(data []byte, info os.FileInfo) (replyIndex, error) {
	index, source, err := readReplyIndexHeader(data)
	if err != nil {
		return replyIndex{}, err
	}
	if stamp, ok := stampOf(info); !ok || stamp != source {
		return replyIndex{}, fmt.Errorf("reply index is stale")
	}
	return index, nil
}

// readReplyIndexHeader is the index and the stamp of the journal it was built from.
func readReplyIndexHeader(data []byte) (replyIndex, fileStamp, error) {
	if len(data) < replyIndexHeaderSize || !bytes.Equal(data[:8], replyIndexMagic[:]) || binary.LittleEndian.Uint32(data[8:12]) != replyIndexVersion {
		return replyIndex{}, fileStamp{}, fmt.Errorf("reply index version is invalid")
	}
	index := replyIndex{data: data, blockCount: int(binary.LittleEndian.Uint32(data[52:56])),
		builtAt: int64(binary.LittleEndian.Uint64(data[60:68])), tailCRC: binary.LittleEndian.Uint32(data[68:72])}
	if replyIndexExpired(index.builtAt, time.Now()) {
		return replyIndex{}, fileStamp{}, fmt.Errorf("reply index full-build age exceeded")
	}
	var err error
	index.grams, err = newGramTable(data, replyIndexHeaderSize+index.blockCount*replyBlockSize, int(binary.LittleEndian.Uint32(data[56:60])))
	return index, readStamp(data[12:]), err
}

func (index replyIndex) block(id int, sourceSize int64) (replyBlockOffset, bool) {
	if id < 0 || id >= index.blockCount {
		return replyBlockOffset{}, false
	}
	if len(index.blocks) != 0 {
		block := index.blocks[id]
		return block, block.start >= 0 && block.end >= block.start && block.end <= sourceSize
	}
	at := replyIndexHeaderSize + id*replyBlockSize
	block := replyBlockOffset{int64(binary.LittleEndian.Uint64(index.data[at : at+8])), int64(binary.LittleEndian.Uint64(index.data[at+8 : at+16]))}
	return block, block.start >= 0 && block.end >= block.start && block.end <= sourceSize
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
		for gram := range textGrams(foldText(string(data[block.start:block.end]))) {
			if postings[gram] == nil {
				postings[gram] = make(map[uint32]struct{})
			}
			postings[gram][uint32(id)] = struct{}{}
		}
	}
	list := func(gram [3]byte) []byte { return postingList(postings[gram]) }
	index, err := persistReplyIndex(info, blocks, sortedGrams(postings), list, time.Now().UnixNano(), replyTailChecksum(data))
	return index, data, err
}

func persistReplyIndex(info os.FileInfo, blocks []replyBlockOffset, grams [][3]byte, postings func([3]byte) []byte, builtAt int64, tailCRC uint32) (replyIndex, error) {
	out, err := encodeReplyIndexHeader(info, blocks, len(grams), builtAt, tailCRC)
	if err != nil {
		return replyIndex{}, err
	}
	out = appendGramTable(out, grams, postings)
	if err := saveCacheBytes(cachePath(replyIndexName), out); err != nil {
		return replyIndex{}, fmt.Errorf("save reply index: %w", err)
	}
	index, err := loadReplyIndex(info)
	if err != nil {
		return replyIndex{}, fmt.Errorf("reopen reply index: %w", err)
	}
	return index, nil
}

func encodeReplyIndexHeader(info os.FileInfo, blocks []replyBlockOffset, grams int, builtAt int64, tailCRC uint32) ([]byte, error) {
	stamp, ok := stampOf(info)
	if !ok {
		return nil, fmt.Errorf("reply journal identity is unavailable")
	}
	out := append([]byte{}, replyIndexMagic[:]...)
	out = binary.LittleEndian.AppendUint32(out, replyIndexVersion)
	out = appendStamp(out, stamp)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(blocks)))
	out = binary.LittleEndian.AppendUint32(out, uint32(grams))
	out = binary.LittleEndian.AppendUint64(out, uint64(builtAt))
	out = binary.LittleEndian.AppendUint32(out, tailCRC)
	for _, block := range blocks {
		out = binary.LittleEndian.AppendUint64(out, uint64(block.start))
		out = binary.LittleEndian.AppendUint64(out, uint64(block.end))
	}
	return out, nil
}

// appendReplyIndex extends a valid prior index when the journal gained complete blocks.
// It reads only the appended bytes and reuses the old gram postings.
func appendReplyIndex(source *os.File, info os.FileInfo) (replyIndex, bool, error) {
	old, err := mapReplyIndex(info, parseReplyAppendIndex)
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
		for gram := range textGrams(foldText(string(tail[from:to]))) {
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
	state, err := grown.Check(source, readStamp(old.data[12:]).Inode, oldSize, func(r io.ReaderAt) (bool, error) {
		sum, err := replySourceTailChecksum(r, oldSize)
		return sum == old.tailCRC, err
	})
	if err != nil {
		return false, fmt.Errorf("check previous reply journal tail: %w", err)
	}
	return state != grown.Appended || replyIndexExpired(old.builtAt, time.Now()), nil
}

func persistAppendedReplyIndex(info os.FileInfo, blocks []replyBlockOffset, old replyIndex, appended map[[3]byte][]uint32, tailCRC uint32) (replyIndex, error) {
	merged := make(map[[3]byte][]byte, old.grams.count+len(appended))
	for i := range old.grams.count {
		gram, list, _ := old.grams.postings(i)
		merged[gram] = list
	}
	for gram, ids := range appended {
		merged[gram] = appendPostings(slices.Clip(merged[gram]), ids)
	}
	list := func(gram [3]byte) []byte { return merged[gram] }
	return persistReplyIndex(info, blocks, sortedGrams(merged), list, old.builtAt, tailCRC)
}

// parseReplyAppendIndex reads the index of a journal that has grown since.
func parseReplyAppendIndex(data []byte, info os.FileInfo) (replyIndex, error) {
	index, source, err := readReplyIndexHeader(data)
	if err != nil {
		return replyIndex{}, err
	}
	stamp, ok := stampOf(info)
	if !ok || source.Size >= stamp.Size || source.Device != stamp.Device {
		return replyIndex{}, fmt.Errorf("reply index cannot be appended")
	}
	if err := index.grams.validate(); err != nil {
		return replyIndex{}, err
	}
	blocks := make([]replyBlockOffset, index.blockCount)
	for i := range blocks {
		if blocks[i], ok = index.block(i, source.Size); !ok {
			return replyIndex{}, fmt.Errorf("reply append block bounds are invalid")
		}
	}
	index.blocks = blocks
	return index, nil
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

func replySourceTailChecksum(source io.ReaderAt, end int64) (uint32, error) {
	data, ok, err := grown.Tail(source, end, replyTailBytes)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, io.ErrUnexpectedEOF
	}
	return crc32.ChecksumIEEE(data), nil
}

// candidateBlocks are the blocks that may hold a word of the query, false when all of them have to be read.
func (index replyIndex) candidateBlocks(q query) ([]int, bool) { return index.grams.candidates(q) }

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
		if mapped, err = mapFile(source, info.Size()); err != nil {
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
