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
	"syscall"
)

var instructionIndexMagic = [8]byte{'P', 'R', 'I', 'N', 'S', '0', '0', '1'}
var instructionDataMagic = [8]byte{'P', 'R', 'I', 'D', 'A', 'T', '0', '1'}

const instructionIndexName = "instructions-v3.idx"
const instructionDataName = "instructions-v3.dat"
const instructionIndexHeaderBytes = 28
const instructionDataHeaderBytes = 16
const instructionRecordBytes = fileStampBytes + 16 // the stamp, blob_at and blob_size

type instructionIndex struct {
	mapData    []byte
	paths      []string
	files      []instructionCached
	generation uint64
	grams      gramTable
}

func loadInstructionIndex() (instructionIndex, error) {
	data, err := mapCacheFile(instructionIndexName)
	if errors.Is(err, fs.ErrNotExist) {
		return instructionIndex{}, nil
	}
	if err != nil {
		return instructionIndex{}, err
	}
	index, err := parseInstructionIndex(data)
	if err != nil {
		return instructionIndex{}, errors.Join(err, syscall.Munmap(data))
	}
	return index, nil
}

func parseInstructionIndex(data []byte) (instructionIndex, error) {
	index := instructionIndex{mapData: data}
	if len(data) < instructionIndexHeaderBytes || !bytes.Equal(data[:8], instructionIndexMagic[:]) || binary.LittleEndian.Uint32(data[8:12]) != instructionCacheVersion {
		return index, fmt.Errorf("instruction index version is invalid")
	}
	pathCount := int(binary.LittleEndian.Uint32(data[12:16]))
	gramCount := int(binary.LittleEndian.Uint32(data[16:20]))
	index.generation = binary.LittleEndian.Uint64(data[20:28])
	if index.generation == 0 || pathCount > (len(data)-instructionIndexHeaderBytes)/4 {
		return index, fmt.Errorf("instruction index counts are invalid")
	}
	var at int
	var err error
	if index.paths, index.files, at, err = parseInstructionIndexFiles(data, pathCount, instructionIndexHeaderBytes); err != nil {
		return index, err
	}
	if index.grams, err = newGramTable(data, at, gramCount); err != nil {
		return index, err
	}
	return index, index.grams.validate()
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
		if n > len(data)-at || instructionRecordBytes > len(data)-at-n {
			return nil, nil, at, io.ErrUnexpectedEOF
		}
		path := string(data[at : at+n])
		at += n
		blob := data[at+fileStampBytes:]
		entry := instructionCached{fileStamp: readStamp(data[at:]),
			BlobAt: int64(binary.LittleEndian.Uint64(blob)), BlobSize: int64(binary.LittleEndian.Uint64(blob[8:]))}
		at += instructionRecordBytes
		paths = append(paths, path)
		files = append(files, entry)
	}
	return paths, files, at, nil
}

func (index instructionIndex) close() error {
	if len(index.mapData) == 0 {
		return nil
	}
	return syscall.Munmap(index.mapData)
}

// instructionCandidateIDs marks the files that may hold a word of the query.
func instructionCandidateIDs(q query, index instructionIndex) []bool {
	selected := make([]bool, len(index.paths))
	ids, ok := index.grams.candidates(q)
	if !ok {
		for i := range selected {
			selected[i] = true
		}
		return selected
	}
	for _, id := range ids {
		if id < len(selected) {
			selected[id] = true
		}
	}
	return selected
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
		info, err := os.Stat(file.path)
		if err != nil {
			logCacheError(err)
			return false
		}
		if stamp, ok := stampOf(info); !ok || stamp != index.files[i].fileStamp {
			return false
		}
	}
	return true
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
	stamp, ok := stampOf(info)
	if !ok {
		return nil
	}
	entry, wasCached := previous.Files[file.path]
	oldID, hadIndex := state.oldIDs[file.path]
	if state.append && wasCached && hadIndex && stamp == entry.fileStamp {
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
	current := instructionCached{fileStamp: stamp, BlobSize: int64(len(compressed))}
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
	grams := textGrams(foldText(string(data)))
	for _, line := range splitInstructionLines(data) {
		maps.Copy(grams, textGrams(foldText(normalizeInstruction(line.text))))
	}
	return grams
}

func (state *instructionBuildState) preserveUnchangedPostings(old instructionIndex) {
	for i := range old.grams.count {
		gram, list, _ := old.grams.postings(i)
		for ; len(list) > 0; list = list[4:] {
			if oldID := binary.LittleEndian.Uint32(list); int(oldID) < len(old.paths) {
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
	keys := sortedGrams(state.postings)
	index := append([]byte{}, instructionIndexMagic[:]...)
	index = binary.LittleEndian.AppendUint32(index, instructionCacheVersion)
	index = binary.LittleEndian.AppendUint32(index, uint32(len(state.paths)))
	index = binary.LittleEndian.AppendUint32(index, uint32(len(keys)))
	index = binary.LittleEndian.AppendUint64(index, generation)
	for _, path := range state.paths {
		index = binary.LittleEndian.AppendUint32(index, uint32(len(path)))
		index = append(index, path...)
		entry := state.cache.Files[path]
		index = appendStamp(index, entry.fileStamp)
		index = binary.LittleEndian.AppendUint64(index, uint64(entry.BlobAt))
		index = binary.LittleEndian.AppendUint64(index, uint64(entry.BlobSize))
	}
	return appendGramTable(index, keys, func(gram [3]byte) []byte { return postingList(state.postings[gram]) })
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
