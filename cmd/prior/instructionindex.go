package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"syscall"
)

var instructionIndexMagic = [8]byte{'P', 'R', 'I', 'N', 'S', '0', '0', '1'}
var instructionDataMagic = [8]byte{'P', 'R', 'I', 'D', 'A', 'T', '0', '1'}

const instructionIndexName = "instructions-v3.idx"
const instructionDataName = "instructions-v3.dat"
const instructionGramEntryBytes = 15
const instructionIndexHeaderBytes = 28
const instructionDataHeaderBytes = 16
const instructionFingerprintBytes = 56
const (
	instructionSizeOffset     = 0
	instructionModTimeOffset  = 8
	instructionChangeOffset   = 16
	instructionDeviceOffset   = 24
	instructionInodeOffset    = 32
	instructionBlobAtOffset   = 40
	instructionBlobSizeOffset = 48
	instructionFingerprintEnd = 56
)

func encodeIndexPostings(keys [][3]byte, postings map[[3]byte]map[uint32]struct{}) ([]byte, []byte) {
	table := make([]byte, 0, len(keys)*instructionGramEntryBytes)
	data := make([]byte, 0)
	for _, gram := range keys {
		ids := slices.Sorted(maps.Keys(postings[gram]))
		table = append(table, gram[:]...)
		table = binary.LittleEndian.AppendUint64(table, uint64(len(data)))
		table = binary.LittleEndian.AppendUint32(table, uint32(len(ids)))
		for _, id := range ids {
			data = binary.LittleEndian.AppendUint32(data, id)
		}
	}
	return table, data
}

type instructionIndex struct {
	mapData    []byte
	paths      []string
	files      []instructionCached
	generation uint64
	gramAt     int
	gramCount  int
	postingsAt int
}

func lockInstructionCache() (*os.File, error) {
	path := cachePath("instructions.lock")
	if err := os.MkdirAll(filepath.Dir(path), cacheDirMode); err != nil {
		return nil, fmt.Errorf("create instruction cache directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instruction cache lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return nil, errors.Join(fmt.Errorf("lock instruction cache: %w", err), file.Close())
	}
	return file, nil
}

func loadInstructionIndex() (instructionIndex, error) {
	var index instructionIndex
	path := cachePath(instructionIndexName)
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return index, nil
	}
	if err != nil {
		return index, fmt.Errorf("open instruction index %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		return index, errors.Join(fmt.Errorf("stat instruction index: %w", err), f.Close())
	}
	if info.Size() < instructionIndexHeaderBytes || info.Size() > int64(int(^uint(0)>>1)) {
		return index, errors.Join(fmt.Errorf("instruction index size is invalid"), f.Close())
	}
	data, mapErr := syscall.Mmap(int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	closeErr := f.Close()
	if mapErr != nil || closeErr != nil {
		if len(data) > 0 {
			mapErr = errors.Join(mapErr, syscall.Munmap(data))
		}
		return index, errors.Join(mapErr, closeErr)
	}
	if !bytes.Equal(data[:8], instructionIndexMagic[:]) || binary.LittleEndian.Uint32(data[8:12]) != instructionCacheVersion {
		return index, errors.Join(fmt.Errorf("instruction index version is invalid"), syscall.Munmap(data))
	}
	pathCount := int(binary.LittleEndian.Uint32(data[12:16]))
	gramCount := int(binary.LittleEndian.Uint32(data[16:20]))
	generation := binary.LittleEndian.Uint64(data[20:28])
	if generation == 0 || pathCount < 0 || gramCount < 0 || pathCount > (len(data)-instructionIndexHeaderBytes)/4 {
		return index, errors.Join(fmt.Errorf("instruction index counts are invalid"), syscall.Munmap(data))
	}
	paths, files, at, err := parseInstructionIndexFiles(data, pathCount, instructionIndexHeaderBytes)
	if err != nil {
		return index, errors.Join(err, syscall.Munmap(data))
	}
	if gramCount > (len(data)-at)/instructionGramEntryBytes {
		return index, errors.Join(fmt.Errorf("instruction gram table is invalid"), syscall.Munmap(data))
	}
	tableAt := at
	postingsAt := tableAt + gramCount*instructionGramEntryBytes
	if err := validateInstructionGramTable(data, tableAt, postingsAt, gramCount); err != nil {
		return index, errors.Join(err, syscall.Munmap(data))
	}
	index.mapData, index.paths, index.files, index.generation, index.gramAt, index.gramCount, index.postingsAt = data, paths, files, generation, tableAt, gramCount, postingsAt
	return index, nil
}

func parseInstructionIndexFiles(data []byte, count, at int) ([]string, []instructionCached, int, error) {
	paths := make([]string, 0, count)
	files := make([]instructionCached, 0, count)
	for range count {
		if len(data)-at < 4 {
			return nil, nil, at, io.ErrUnexpectedEOF
		}
		n := int(binary.LittleEndian.Uint32(data[at : at+4]))
		at += 4
		if n > len(data)-at || instructionFingerprintBytes > len(data)-at-n {
			return nil, nil, at, io.ErrUnexpectedEOF
		}
		path := string(data[at : at+n])
		at += n
		entry := instructionCached{
			Size:       int64(binary.LittleEndian.Uint64(data[at+instructionSizeOffset : at+instructionModTimeOffset])),
			ModTime:    int64(binary.LittleEndian.Uint64(data[at+instructionModTimeOffset : at+instructionChangeOffset])),
			ChangeTime: int64(binary.LittleEndian.Uint64(data[at+instructionChangeOffset : at+instructionDeviceOffset])),
			Device:     binary.LittleEndian.Uint64(data[at+instructionDeviceOffset : at+instructionInodeOffset]),
			Inode:      binary.LittleEndian.Uint64(data[at+instructionInodeOffset : at+instructionBlobAtOffset]),
			BlobAt:     int64(binary.LittleEndian.Uint64(data[at+instructionBlobAtOffset : at+instructionBlobSizeOffset])),
			BlobSize:   int64(binary.LittleEndian.Uint64(data[at+instructionBlobSizeOffset : at+instructionFingerprintEnd])),
		}
		at += instructionFingerprintBytes
		paths = append(paths, path)
		files = append(files, entry)
	}
	return paths, files, at, nil
}

func validateInstructionGramTable(data []byte, tableAt, postingsAt, gramCount int) error {
	var previous [3]byte
	postingBytes := uint64(len(data) - postingsAt)
	for i := range gramCount {
		record := data[tableAt+i*instructionGramEntryBytes : tableAt+(i+1)*instructionGramEntryBytes]
		var gram [3]byte
		copy(gram[:], record[:3])
		if i > 0 && bytes.Compare(previous[:], gram[:]) >= 0 {
			return fmt.Errorf("instruction gram table is unsorted")
		}
		previous = gram
		offset := binary.LittleEndian.Uint64(record[3:11])
		count := uint64(binary.LittleEndian.Uint32(record[11:15]))
		if offset > postingBytes || count > (postingBytes-offset)/4 {
			return fmt.Errorf("instruction gram posting is invalid")
		}
	}
	return nil
}

func (index instructionIndex) close() error {
	if len(index.mapData) == 0 {
		return nil
	}
	return syscall.Munmap(index.mapData)
}

func instructionCandidates(q query, index instructionIndex) map[string]bool {
	ids := instructionCandidateIDs(q, index)
	out := make(map[string]bool)
	for id, selected := range ids {
		if selected {
			out[index.paths[id]] = true
		}
	}
	return out
}

func instructionCandidateIDs(q query, index instructionIndex) []bool {
	selected := make([]bool, len(index.paths))
	if !q.literalOnly {
		clear(selected)
		for i := range selected {
			selected[i] = true
		}
		return selected
	}
	for _, literal := range q.literals {
		if len(literal) < 3 {
			for i := range selected {
				selected[i] = true
			}
			return selected
		}
		type postingRange struct {
			offset uint64
			count  int
		}
		var postings []postingRange
		var smallestOffset uint64
		smallestCount := int(^uint(0) >> 1)
		smallestIndex := -1
		missing := false
		for at := 0; at+3 <= len(literal); at++ {
			gram := [3]byte{literal[at], literal[at+1], literal[at+2]}
			offset, count, ok := index.instructionPostingRange(gram)
			if !ok {
				missing = true
				break
			}
			postings = append(postings, postingRange{offset, count})
			if count < smallestCount {
				smallestOffset, smallestCount, smallestIndex = offset, count, len(postings)-1
			}
		}
		if missing || smallestCount == 0 {
			continue
		}
		cursors := make([]int, len(postings))
		for i := 0; i < smallestCount; i++ {
			id := binary.LittleEndian.Uint32(index.mapData[index.postingsAt+int(smallestOffset)+i*4:])
			if id >= uint32(len(selected)) {
				continue
			}
			for postingIndex, posting := range postings {
				if postingIndex == smallestIndex {
					continue
				}
				entries := index.mapData[index.postingsAt+int(posting.offset):]
				for cursors[postingIndex] < posting.count && binary.LittleEndian.Uint32(entries[cursors[postingIndex]*4:]) < id {
					cursors[postingIndex]++
				}
				if cursors[postingIndex] == posting.count || binary.LittleEndian.Uint32(entries[cursors[postingIndex]*4:]) != id {
					goto nextID
				}
			}
			selected[id] = true
		nextID:
		}
	}
	return selected
}

func (index instructionIndex) instructionPostingRange(gram [3]byte) (uint64, int, bool) {
	i := sort.Search(index.gramCount, func(i int) bool {
		record := index.mapData[index.gramAt+i*instructionGramEntryBytes:]
		return bytes.Compare(record[:3], gram[:]) >= 0
	})
	if i == index.gramCount {
		return 0, 0, false
	}
	record := index.mapData[index.gramAt+i*instructionGramEntryBytes:]
	if !bytes.Equal(record[:3], gram[:]) {
		return 0, 0, false
	}
	return binary.LittleEndian.Uint64(record[3:11]), int(binary.LittleEndian.Uint32(record[11:15])), true
}

func (index instructionIndex) instructionPosting(gram [3]byte) ([]uint32, bool) {
	i := sort.Search(index.gramCount, func(i int) bool {
		record := index.mapData[index.gramAt+i*instructionGramEntryBytes:]
		return bytes.Compare(record[:3], gram[:]) >= 0
	})
	if i == index.gramCount {
		return nil, false
	}
	record := index.mapData[index.gramAt+i*instructionGramEntryBytes:]
	if !bytes.Equal(record[:3], gram[:]) {
		return nil, false
	}
	offset := binary.LittleEndian.Uint64(record[3:11])
	count := int(binary.LittleEndian.Uint32(record[11:15]))
	posting := make([]uint32, count)
	for j := range posting {
		posting[j] = binary.LittleEndian.Uint32(index.mapData[index.postingsAt+int(offset)+j*4:])
		if posting[j] >= uint32(len(index.paths)) {
			return nil, false
		}
	}
	return posting, true
}

func instructionIndexValid(files []instructionFile, index instructionIndex) bool {
	if index.generation == 0 || len(index.files) != len(files) || len(index.paths) != len(files) {
		return false
	}
	for i, file := range files {
		if index.paths[i] != file.path {
			return false
		}
	}
	for i, file := range files {
		var stat syscall.Stat_t
		if err := syscall.Stat(file.path, &stat); err != nil || !instructionFingerprintMatchesStat(&stat, index.files[i]) {
			return false
		}
	}
	return true
}

func instructionFingerprintMatchesStat(stat *syscall.Stat_t, cached instructionCached) bool {
	if stat == nil || stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return false
	}
	return cached.Size == stat.Size && cached.ModTime == stat.Mtim.Sec*1e9+stat.Mtim.Nsec &&
		cached.ChangeTime == stat.Ctim.Sec*1e9+stat.Ctim.Nsec && cached.Device == uint64(stat.Dev) && cached.Inode == stat.Ino
}

func instructionFingerprintMatches(info os.FileInfo, cached instructionCached) bool {
	device, inode, identityOK := fileIdentity(info)
	stat, statOK := info.Sys().(*syscall.Stat_t)
	changeTime := int64(0)
	if statOK {
		changeTime = stat.Ctim.Sec*1e9 + stat.Ctim.Nsec
	}
	return identityOK && info.Mode().IsRegular() && statOK && cached.Size == info.Size() &&
		cached.ModTime == info.ModTime().UnixNano() && cached.ChangeTime == changeTime && cached.Device == device && cached.Inode == inode
}

func instructionDataGeneration() (uint64, error) {
	f, err := os.Open(cachePath(instructionDataName))
	if err != nil {
		return 0, fmt.Errorf("open instruction cache data: %w", err)
	}
	defer f.Close()
	var header [instructionDataHeaderBytes]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return 0, fmt.Errorf("read instruction cache header: %w", err)
	}
	if !bytes.Equal(header[:8], instructionDataMagic[:]) {
		return 0, fmt.Errorf("instruction data header is invalid")
	}
	generation := binary.LittleEndian.Uint64(header[8:])
	if generation == 0 {
		return 0, fmt.Errorf("instruction data generation is invalid")
	}
	return generation, nil
}

func rebuildInstructionIndex(files []instructionFile, previous instructionCache, oldIndex instructionIndex) (instructionCache, instructionIndex, error) {
	generation := previous.Generation + 1
	if generation == 0 {
		generation = 1
	}
	cache := instructionCache{Version: instructionCacheVersion, Generation: generation, Files: make(map[string]instructionCached, len(files))}
	appendData, appendAt, err := instructionAppendOffset(previous, oldIndex)
	if err != nil {
		return cache, instructionIndex{}, err
	}
	state := newInstructionBuildState(files, cache, appendData, appendAt)
	for id, path := range oldIndex.paths {
		state.oldIDs[path] = uint32(id)
	}
	for _, file := range files {
		if err := state.addFile(file, previous); err != nil {
			return cache, instructionIndex{}, err
		}
	}
	state.preserveUnchangedPostings(oldIndex)
	indexData := state.encodeIndex(generation)
	if err := state.save(indexData, generation); err != nil {
		return cache, instructionIndex{}, err
	}
	if err := removeOldInstructionCache(); err != nil {
		return cache, instructionIndex{}, err
	}
	loaded, err := loadInstructionIndex()
	if err != nil {
		return cache, instructionIndex{}, fmt.Errorf("instruction index reopen: %w", err)
	}
	return loadInstructionCache(), loaded, nil
}

type instructionBuildState struct {
	cache     instructionCache
	append    bool
	appendAt  int64
	blob      *bytes.Buffer
	newBlobs  *bytes.Buffer
	paths     []string
	newIDs    map[string]uint32
	unchanged map[string]uint32
	postings  map[[3]byte]map[uint32]struct{}
	oldIDs    map[string]uint32
}

func newInstructionBuildState(files []instructionFile, cache instructionCache, appendData bool, appendAt int64) *instructionBuildState {
	blob := bytes.NewBuffer(nil)
	blob.Write(instructionDataMagic[:])
	blob.Write(binary.LittleEndian.AppendUint64(nil, cache.Generation))
	return &instructionBuildState{cache: cache, append: appendData, appendAt: appendAt, blob: blob,
		newBlobs: bytes.NewBuffer(nil), paths: make([]string, 0, len(files)), newIDs: make(map[string]uint32, len(files)),
		unchanged: make(map[string]uint32, len(files)), postings: make(map[[3]byte]map[uint32]struct{}),
		oldIDs: make(map[string]uint32, len(files))}
}

func instructionAppendOffset(previous instructionCache, old instructionIndex) (bool, int64, error) {
	valid := previous.Version == instructionCacheVersion && previous.Generation == old.generation && len(old.paths) > 0 && len(old.mapData) > 0
	if !valid {
		return false, 0, nil
	}
	generation, err := instructionDataGeneration()
	if errors.Is(err, fs.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("check instruction data generation: %w", err)
	}
	if generation != previous.Generation {
		return false, 0, nil
	}
	info, err := os.Stat(cachePath(instructionDataName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, 0, nil
		}
		return false, 0, fmt.Errorf("stat instruction data cache: %w", err)
	}
	return true, info.Size(), nil
}

func (state *instructionBuildState) addFile(file instructionFile, previous instructionCache) error {
	info, err := os.Stat(file.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("instruction stat %s: %w", file.path, err)
	}
	device, inode, identityOK := fileIdentity(info)
	stat, statOK := info.Sys().(*syscall.Stat_t)
	if !identityOK || !statOK || !info.Mode().IsRegular() {
		return nil
	}
	entry, wasCached := previous.Files[file.path]
	oldID, hadIndex := state.oldIDs[file.path]
	if state.append && wasCached && hadIndex && instructionFingerprintMatches(info, entry) {
		state.reuseFile(file.path, entry, oldID)
		return nil
	}
	data, err := readFileRaw(file.path)
	if err != nil {
		return fmt.Errorf("instruction read %s: %w", file.path, err)
	}
	compressed, err := compressInstructionData(data)
	if err != nil {
		return fmt.Errorf("compress instruction %s: %w", file.path, err)
	}
	current := instructionCached{Size: info.Size(), ModTime: info.ModTime().UnixNano(), ChangeTime: stat.Ctim.Sec*1e9 + stat.Ctim.Nsec,
		Device: device, Inode: inode, BlobSize: int64(len(compressed))}
	if state.append {
		current.BlobAt = state.appendAt + int64(state.newBlobs.Len())
		state.newBlobs.Write(compressed)
	} else {
		current.BlobAt = int64(state.blob.Len())
		state.blob.Write(compressed)
	}
	state.cache.Files[file.path] = current
	state.addFileIndex(file.path, data)
	return nil
}

func (state *instructionBuildState) reuseFile(path string, entry instructionCached, oldID uint32) {
	state.cache.Files[path] = entry
	state.newIDs[path] = uint32(len(state.paths))
	state.unchanged[path] = oldID
	state.paths = append(state.paths, path)
}

func (state *instructionBuildState) addFileIndex(path string, data []byte) {
	id := uint32(len(state.paths))
	state.newIDs[path] = id
	state.paths = append(state.paths, path)
	grams := instructionTextGrams(data)
	for gram := range grams {
		if state.postings[gram] == nil {
			state.postings[gram] = make(map[uint32]struct{})
		}
		state.postings[gram][id] = struct{}{}
	}
}

func instructionTextGrams(data []byte) map[[3]byte]struct{} {
	grams := make(map[[3]byte]struct{})
	add := func(text string) {
		for at := 0; at+3 <= len(text); at++ {
			grams[[3]byte{text[at], text[at+1], text[at+2]}] = struct{}{}
		}
	}
	add(foldText(string(data)))
	for _, line := range splitInstructionLines(data) {
		add(foldText(normalizeInstruction(line.text)))
	}
	return grams
}

func (state *instructionBuildState) preserveUnchangedPostings(old instructionIndex) {
	for i := range old.gramCount {
		record := old.mapData[old.gramAt+i*instructionGramEntryBytes:]
		var gram [3]byte
		copy(gram[:], record[:3])
		ids, _ := old.instructionPosting(gram)
		for _, oldID := range ids {
			if int(oldID) < len(old.paths) {
				state.addUnchangedPosting(gram, old.paths[oldID], oldID)
			}
		}
	}
}

func (state *instructionBuildState) addUnchangedPosting(gram [3]byte, path string, oldID uint32) {
	id, exists := state.newIDs[path]
	if !exists {
		return
	}
	unchangedID, unchanged := state.unchanged[path]
	if !unchanged || unchangedID != oldID {
		return
	}
	if state.postings[gram] == nil {
		state.postings[gram] = make(map[uint32]struct{})
	}
	state.postings[gram][id] = struct{}{}
}

func (state *instructionBuildState) encodeIndex(generation uint64) []byte {
	keys := make([][3]byte, 0, len(state.postings))
	for gram := range state.postings {
		keys = append(keys, gram)
	}
	sort.Slice(keys, func(i, j int) bool { return bytes.Compare(keys[i][:], keys[j][:]) < 0 })
	index := append([]byte{}, instructionIndexMagic[:]...)
	index = binary.LittleEndian.AppendUint32(index, instructionCacheVersion)
	index = binary.LittleEndian.AppendUint32(index, uint32(len(state.paths)))
	index = binary.LittleEndian.AppendUint32(index, uint32(len(keys)))
	index = binary.LittleEndian.AppendUint64(index, generation)
	for _, path := range state.paths {
		index = binary.LittleEndian.AppendUint32(index, uint32(len(path)))
		index = append(index, path...)
		entry := state.cache.Files[path]
		for _, value := range []uint64{uint64(entry.Size), uint64(entry.ModTime), uint64(entry.ChangeTime), entry.Device, entry.Inode, uint64(entry.BlobAt), uint64(entry.BlobSize)} {
			index = binary.LittleEndian.AppendUint64(index, value)
		}
	}
	table, postingBytes := encodeIndexPostings(keys, state.postings)
	index = append(index, table...)
	return append(index, postingBytes...)
}

func (state *instructionBuildState) save(indexData []byte, generation uint64) error {
	dataPath := cachePath(instructionDataName)
	if state.append {
		if state.newBlobs.Len() > 0 {
			f, err := os.OpenFile(dataPath, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				return fmt.Errorf("open instruction cache data for append: %w", err)
			}
			_, writeErr := f.Write(state.newBlobs.Bytes())
			if err := errors.Join(writeErr, f.Close()); err != nil {
				return fmt.Errorf("append instruction cache data: %w", err)
			}
		}
		f, err := os.OpenFile(dataPath, os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("open instruction cache data header: %w", err)
		}
		_, writeErr := f.WriteAt(binary.LittleEndian.AppendUint64(nil, generation), 8)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			return fmt.Errorf("update instruction cache generation: %w", err)
		}
	} else if err := saveCacheBytes(dataPath, state.blob.Bytes()); err != nil {
		return fmt.Errorf("save instruction data cache: %w", err)
	}
	if err := saveCacheBytes(cachePath(instructionIndexName), indexData); err != nil {
		return fmt.Errorf("save instruction index: %w", err)
	}
	return saveJSONCache(cachePath(instructionCacheName), "instruction cache", state.cache)
}

func removeOldInstructionCache() error {
	err := os.Remove(cachePath("instructions-v1.json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove old instruction cache: %w", err)
	}
	return nil
}
