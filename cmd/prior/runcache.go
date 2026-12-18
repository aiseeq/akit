package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	runCacheVersion        = 15
	transcriptCacheVersion = 6
	cacheDirMode           = 0700
	// The index keeps the full per-report bloom, so rejected reports need no per-report cache files.
	runBloomBytes      = 4096
	runIndexBloomBytes = runBloomBytes
	// Two probes reduce false positives for long reports at the fixed index size.
	runBloomHashes        = 2
	runIndexKeyBytes      = 32
	runIndexMetadataBytes = 76
	runIndexHeaderBytes   = runIndexKeyBytes + runIndexMetadataBytes + 4 // metadata CRC
	runIndexRecordBytes   = runIndexHeaderBytes + runIndexBloomBytes
	bloomFnvPrime         = uint64(1099511628211)
	accessRead            = 4
	accessWrite           = 2
)

var runIndexMagic = [8]byte{'P', 'R', 'I', 'D', 'X', '0', '2', '0'}

// runIndexName is the report index file. Its absence marks a cache that may still hold files of earlier layouts:
// the call that writes the index first removes them (removeOldLayoutCacheFiles).
const runIndexName = "runs-index-v18.bin"
const runContentName = "runs-content-v18.bin"

var openPriorSource = os.Open

type transcriptLinesCache struct {
	Version      int            `json:"version"`
	Path         string         `json:"path"`
	Size         int64          `json:"size"`
	ModTime      int64          `json:"mtime"`
	Device       uint64         `json:"device"`
	Inode        uint64         `json:"inode"`
	ScannedBytes int64          `json:"scanned_bytes"`
	PrefixHash   []byte         `json:"prefix_hash"`
	LineCount    int            `json:"line_count"`
	Lines        map[string]int `json:"lines"`
}

type replyPrewarmCache struct {
	Version      int    `json:"version"`
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	ModTime      int64  `json:"mtime"`
	Device       uint64 `json:"device"`
	Inode        uint64 `json:"inode"`
	ScannedBytes int64  `json:"scanned_bytes"`
	PrefixHash   []byte `json:"prefix_hash"`
}

// runIndexManifest is the report index. A loaded index keeps the file's records as they are, sorted by path
// hash, and decodes only the entry a report looks up; an index being built keeps its entries in Files.
type runIndexManifest struct {
	Version  int                      `json:"version"`
	Files    map[string]runIndexEntry `json:"files"`
	records  []byte
	blooms   []byte
	indexMap []byte
	content  []byte
}

func (index runIndexManifest) count() int {
	return len(index.Files) + len(index.records)/runIndexHeaderBytes
}

// Only the Bloom prefilter needs the separate Bloom pages. The word index
// checks the protected path, source identity and content hash on every lookup.
func (index runIndexManifest) lookup(path string) (runIndexEntry, bool) {
	entry, ok := index.metadata(path)
	return entry, ok && entry.validBloom()
}

func (entry runIndexEntry) validBloom() bool {
	return len(entry.Bloom) == runIndexBloomBytes && crc32.ChecksumIEEE(entry.Bloom) == entry.CRC
}

func validRunRecord(record []byte) bool {
	return crc32.ChecksumIEEE(record[:runIndexHeaderBytes-4]) == binary.LittleEndian.Uint32(record[runIndexHeaderBytes-4:])
}

func (index runIndexManifest) metadata(path string) (runIndexEntry, bool) {
	if index.Files != nil {
		if entry, ok := index.Files[runIndexKey(path)]; ok {
			return entry, true
		}
	}
	key := sha256.Sum256([]byte(path))
	n := len(index.records) / runIndexHeaderBytes
	i := sort.Search(n, func(i int) bool {
		return bytes.Compare(index.records[i*runIndexHeaderBytes:i*runIndexHeaderBytes+runIndexKeyBytes], key[:]) >= 0
	})
	if i == n {
		return runIndexEntry{}, false
	}
	record := index.records[i*runIndexHeaderBytes : (i+1)*runIndexHeaderBytes]
	if !bytes.Equal(record[:runIndexKeyBytes], key[:]) {
		return runIndexEntry{}, false
	}
	metadata := record[runIndexKeyBytes : runIndexKeyBytes+runIndexMetadataBytes]
	if !validRunRecord(record) {
		return runIndexEntry{}, false
	}
	bloom := index.blooms[i*runIndexBloomBytes : (i+1)*runIndexBloomBytes]
	entry := runIndexEntry{
		Size: int64(binary.LittleEndian.Uint64(metadata[:8])), ModTime: int64(binary.LittleEndian.Uint64(metadata[8:16])),
		ChangeTime: int64(binary.LittleEndian.Uint64(metadata[68:76])),
		Device:     binary.LittleEndian.Uint64(metadata[16:24]), Inode: binary.LittleEndian.Uint64(metadata[24:32]),
		CRC: binary.LittleEndian.Uint32(metadata[32:36]), Bloom: bloom[:len(bloom):len(bloom)],
	}
	copy(entry.ContentHash[:], metadata[36:52])
	entry.ContentAt = int64(binary.LittleEndian.Uint64(metadata[52:60]))
	entry.ContentSize = binary.LittleEndian.Uint64(metadata[60:68])
	if entry.Size < 0 {
		return runIndexEntry{}, false
	}
	return entry, true
}

type runIndexEntry struct {
	Size        int64    `json:"size"`
	ModTime     int64    `json:"mtime"`
	ChangeTime  int64    `json:"ctime"`
	Device      uint64   `json:"device"`
	Inode       uint64   `json:"inode"`
	ContentHash [16]byte `json:"content_hash"`
	Bloom       []byte   `json:"bloom"`
	CRC         uint32   `json:"crc"`
	ContentAt   int64    `json:"content_at"`
	ContentSize uint64   `json:"content_size"`
	Compressed  []byte   `json:"-"`
}

func fileIdentity(info os.FileInfo) (device, inode uint64, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(stat.Dev), stat.Ino, true
}

// filePrefixHash fingerprints the cache prefix using five 4 KiB windows at the start, quarter points, and end;
// an in-place edit outside those windows can evade freshness checks, including before a later append.
func filePrefixHash(source io.ReaderAt, size int64) ([]byte, error) {
	if size < 0 {
		return nil, fmt.Errorf("размер префикса файла отрицательный")
	}
	h := sha256.New()
	if size == 0 {
		return h.Sum(nil), nil
	}
	const window = int64(4096)
	maxStart := max(int64(0), size-window)
	starts := []int64{0, size / 4, size / 2, (size * 3) / 4, maxStart}
	seen := make(map[int64]struct{}, len(starts))
	for _, start := range starts {
		start = min(start, maxStart)
		if _, ok := seen[start]; ok {
			continue
		}
		seen[start] = struct{}{}
		length := min(window, size-start)
		var meta [16]byte
		binary.LittleEndian.PutUint64(meta[:8], uint64(start))
		binary.LittleEndian.PutUint64(meta[8:], uint64(length))
		_, _ = h.Write(meta[:])
		buf := make([]byte, length)
		n, err := source.ReadAt(buf, start)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("окно префикса файла не прочиталось: %w", err)
		}
		if int64(n) != length {
			return nil, io.ErrUnexpectedEOF
		}
		_, _ = h.Write(buf)
	}
	return h.Sum(nil), nil
}

func sameFileIdentity(info os.FileInfo, device, inode uint64) bool {
	actualDevice, actualInode, ok := fileIdentity(info)
	return ok && actualDevice == device && actualInode == inode
}

func cachePath(name string) string {
	root := os.Getenv("AKIT_PRIOR_CACHE_DIR")
	if root == "" {
		var err error
		root, err = os.UserCacheDir()
		if err != nil {
			logCacheError(err)
			return ""
		}
		root = filepath.Join(root, "akit", "prior")
	}
	return filepath.Join(root, name)
}

func logCacheError(err error) {
	if err != nil {
		slog.Debug("prior cache unavailable", "error", err)
	}
}

func saveJSONCache(path, description string, value any) error {
	if path == "" {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("%s не сериализовался: %w", description, err)
	}
	return saveCacheBytes(path, data)
}

func transcriptLinesCachePath(path string) string {
	hash := sha256.Sum256([]byte(path))
	return cachePath("transcript-" + hex.EncodeToString(hash[:]) + ".json")
}

func loadTranscriptLines(path string) (transcriptLinesCache, bool, error) {
	cacheFile := transcriptLinesCachePath(path)
	if cacheFile == "" {
		return transcriptLinesCache{}, false, nil
	}
	data, err := os.ReadFile(cacheFile)
	if os.IsNotExist(err) {
		return transcriptLinesCache{}, false, nil
	}
	if err != nil {
		return transcriptLinesCache{}, false, fmt.Errorf("индекс транскрипта не прочитался: %w", err)
	}
	var cache transcriptLinesCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return transcriptLinesCache{}, false, fmt.Errorf("индекс транскрипта повреждён: %w", err)
	}
	if cache.Version != transcriptCacheVersion || cache.Path != path || cache.Lines == nil ||
		cache.Size < 0 || cache.ScannedBytes < 0 || cache.ScannedBytes > cache.Size || cache.LineCount < 0 ||
		len(cache.PrefixHash) != sha256.Size || cache.Device == 0 || cache.Inode == 0 {
		return transcriptLinesCache{}, false, fmt.Errorf("версия или данные индекса транскрипта не подходят")
	}
	return cache, true, nil
}

func saveTranscriptLines(cache transcriptLinesCache) error {
	cacheFile := transcriptLinesCachePath(cache.Path)
	if cacheFile == "" {
		return nil
	}
	data, err := json.Marshal(cache)
	if err != nil {
		return fmt.Errorf("индекс транскрипта не сериализовался: %w", err)
	}
	return saveCacheBytes(cacheFile, data)
}

func loadReplyPrewarmCache() (replyPrewarmCache, bool, error) {
	path := cachePath("reply-prewarm.json")
	if path == "" {
		return replyPrewarmCache{}, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return replyPrewarmCache{}, false, nil
		}
		return replyPrewarmCache{}, false, fmt.Errorf("индекс прогрева реплик не прочитался: %w", err)
	}
	var cache replyPrewarmCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return replyPrewarmCache{}, false, fmt.Errorf("индекс прогрева реплик повреждён: %w", err)
	}
	if cache.Version != 2 || cache.Size < 0 || cache.ScannedBytes < 0 || cache.ScannedBytes > cache.Size ||
		len(cache.PrefixHash) != sha256.Size || cache.Device == 0 || cache.Inode == 0 {
		return replyPrewarmCache{}, false, fmt.Errorf("версия или данные индекса прогрева реплик не подходят")
	}
	return cache, true, nil
}

func saveReplyPrewarmCache(cache replyPrewarmCache) error {
	cache.Version = 2
	return saveJSONCache(cachePath("reply-prewarm.json"), "индекс прогрева реплик", cache)
}

func canWritePriorCache() bool {
	root := filepath.Dir(cachePath(".write-probe"))
	if root == "." || root == "" {
		return false
	}
	if err := os.MkdirAll(root, cacheDirMode); err != nil {
		logCacheError(err)
		return false
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() || syscall.Access(root, accessWrite) != nil {
		if err == nil {
			err = fmt.Errorf("каталог кэша недоступен для записи")
		}
		logCacheError(err)
		return false
	}
	return true
}

func saveCacheBytes(path string, data []byte) error {
	return replaceCacheBytes(path, data, true)
}

// syncCacheFile is a variable so that a test can count the waits for the disk.
var syncCacheFile = (*os.File).Sync

// Only caches that verify their data before use can recover from a lost
// write after rename. Keep the sync for formats without that protection.
func replaceCacheBytes(path string, data []byte, syncData bool) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), cacheDirMode); err != nil {
		return fmt.Errorf("каталог кэша не создался: %w", err)
	}
	if err := removeInterruptedCacheTemps(filepath.Dir(path)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".prior-cache-*.tmp")
	if err != nil {
		return fmt.Errorf("временный кэш не создался: %w", err)
	}
	name := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			removeErr := os.Remove(name)
			if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("временный кэш не удалился: %w", removeErr))
			}
		}
	}()
	if _, err = tmp.Write(data); err == nil && syncData {
		err = syncCacheFile(tmp)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		if err = os.Rename(name, path); err == nil {
			renamed = true
		}
	}
	if err != nil {
		return fmt.Errorf("кэш не сохранился: %w", err)
	}
	return nil
}

// removeInterruptedCacheTemps removes the temporary files of killed processes: those an hour old, for a write takes
// seconds.
func removeInterruptedCacheTemps(dir string) error {
	paths, err := filepath.Glob(filepath.Join(dir, ".prior-cache-*.tmp"))
	if err != nil {
		return fmt.Errorf("временный кэш не перечислился: %w", err)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err == nil && time.Since(info.ModTime()) > time.Hour {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("временный кэш не очистился: %w", err)
		}
	}
	return nil
}

// readReplies reads the reply journal and returns a snapshot that did not change while it was read. The
// journal is read from its file every time: a full read costs less than unpacking a compressed copy of it.
func readReplies(path string) ([]byte, error) {
	var lastData []byte
	for attempt := 1; attempt <= 3; attempt++ {
		source, err := openPriorSource(path)
		if err != nil {
			return nil, err
		}
		info, err := source.Stat()
		if err != nil {
			return nil, errors.Join(fmt.Errorf("журнал ответов не прочитался: %w", err), source.Close())
		}
		_, _, identityOK := fileIdentity(info)
		if !identityOK || !info.Mode().IsRegular() {
			data, readErr := io.ReadAll(source)
			closeErr := source.Close()
			if readErr != nil {
				return nil, fmt.Errorf("журнал ответов не прочитался: %w", readErr)
			}
			if closeErr != nil {
				return nil, fmt.Errorf("журнал ответов не закрылся: %w", closeErr)
			}
			return data, nil
		}
		beforeHash, err := filePrefixHash(source, info.Size())
		if err != nil {
			return nil, errors.Join(fmt.Errorf("журнал ответов не прочитался: %w", err), source.Close())
		}
		data := make([]byte, 0, info.Size()+bytes.MinRead)
		buf := bytes.NewBuffer(data)
		if _, err := buf.ReadFrom(io.NewSectionReader(source, 0, math.MaxInt64)); err != nil {
			return nil, errors.Join(fmt.Errorf("журнал ответов не прочитался: %w", err), source.Close())
		}
		data = buf.Bytes()
		lastData = data // each attempt reads into a buffer of its own
		if replyReadAttemptHook != nil {
			replyReadAttemptHook(path, attempt)
		}
		stable, stableErr := replySourceStable(path, source, info, data, beforeHash)
		closeErr := source.Close()
		if closeErr != nil {
			return nil, fmt.Errorf("журнал ответов не закрылся: %w", closeErr)
		}
		if stableErr != nil {
			return nil, stableErr
		}
		if !stable {
			continue
		}
		return data, nil
	}
	return lastData, nil
}

var replyReadAttemptHook func(string, int)

func replySourceStable(path string, source *os.File, info os.FileInfo, data, beforeHash []byte) (bool, error) {
	after, statErr := source.Stat()
	pathInfo, pathErr := os.Stat(path)
	afterHash, hashErr := filePrefixHash(source, info.Size())
	if err := errors.Join(statErr, pathErr, hashErr); err != nil {
		return false, err
	}
	return os.SameFile(info, after) && os.SameFile(info, pathInfo) && after.Size() == info.Size() &&
		after.ModTime().Equal(info.ModTime()) && int64(len(data)) == info.Size() && bytes.Equal(beforeHash, afterHash), nil
}

func runIndexKey(path string) string {
	hash := sha256.Sum256([]byte(path))
	return hex.EncodeToString(hash[:])
}

// loadRunIndex reads the index in one piece and checks only its header and length; entries are decoded on lookup.
// The length follows from the number of records, so the index has no size limit that a growing report tree
// could reach.
func loadRunIndex() (runIndexManifest, error) {
	index := runIndexManifest{Version: runCacheVersion}
	path := cachePath(runIndexName)
	if path == "" {
		return index, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return index, nil
	}
	if err != nil {
		return index, fmt.Errorf("отчётный индекс не прочитался: %w", err)
	}
	info, statErr := f.Stat()
	if statErr != nil {
		return index, errors.Join(fmt.Errorf("отчётный индекс не прочитался: %w", statErr), f.Close())
	}
	if info.Size() < 16 || info.Size() > int64(int(^uint(0)>>1)) {
		return index, errors.Join(fmt.Errorf("размер отчётного индекса недопустим"), f.Close())
	}
	data, mapErr := syscall.Mmap(int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	closeErr := f.Close()
	if mapErr != nil || closeErr != nil {
		if len(data) > 0 {
			mapErr = errors.Join(mapErr, syscall.Munmap(data))
		}
		return index, fmt.Errorf("отчётный индекс не отобразился: %w", errors.Join(mapErr, closeErr))
	}
	if len(data) < 16 {
		return index, errors.Join(fmt.Errorf("заголовок отчётного индекса не прочитался: %w", io.ErrUnexpectedEOF), syscall.Munmap(data))
	}
	if !bytes.Equal(data[:8], runIndexMagic[:]) || binary.LittleEndian.Uint32(data[8:12]) != runCacheVersion {
		return index, errors.Join(fmt.Errorf("версия отчётного индекса не подходит"), syscall.Munmap(data))
	}
	count := uint64(binary.LittleEndian.Uint32(data[12:16]))
	if uint64(len(data)-16) != count*runIndexRecordBytes {
		return index, errors.Join(fmt.Errorf("размер отчётного индекса не совпадает с числом записей"), syscall.Munmap(data))
	}
	index.indexMap = data
	end := 16 + int(count)*runIndexHeaderBytes
	index.records = data[16:end]
	index.blooms = data[end:]
	return index, nil
}

func saveRunIndex(index runIndexManifest) error {
	path := cachePath(runIndexName)
	if path == "" {
		return nil
	}
	keys := slices.Sorted(maps.Keys(index.Files))
	data := make([]byte, 16, 16+len(keys)*runIndexRecordBytes)
	copy(data[:8], runIndexMagic[:])
	binary.LittleEndian.PutUint32(data[8:12], runCacheVersion)
	binary.LittleEndian.PutUint32(data[12:16], uint32(len(keys)))
	for _, key := range keys {
		entry := index.Files[key]
		pathHash, err := hex.DecodeString(key)
		if err != nil || len(pathHash) != runIndexKeyBytes || len(entry.Bloom) != runIndexBloomBytes {
			return fmt.Errorf("запись отчётного индекса недопустима")
		}
		start := len(data)
		data = append(data, pathHash...)
		metadata := make([]byte, runIndexMetadataBytes)
		binary.LittleEndian.PutUint64(metadata[:8], uint64(entry.Size))
		binary.LittleEndian.PutUint64(metadata[8:16], uint64(entry.ModTime))
		binary.LittleEndian.PutUint64(metadata[16:24], entry.Device)
		binary.LittleEndian.PutUint64(metadata[24:32], entry.Inode)
		binary.LittleEndian.PutUint32(metadata[32:36], entry.CRC)
		copy(metadata[36:52], entry.ContentHash[:])
		binary.LittleEndian.PutUint64(metadata[52:60], uint64(entry.ContentAt))
		binary.LittleEndian.PutUint64(metadata[60:68], entry.ContentSize)
		binary.LittleEndian.PutUint64(metadata[68:76], uint64(entry.ChangeTime))
		data = append(data, metadata...)
		data = binary.LittleEndian.AppendUint32(data, crc32.ChecksumIEEE(data[start:]))
	}
	for _, key := range keys {
		data = append(data, index.Files[key].Bloom...)
	}
	return replaceCacheBytes(path, data, false)
}

func compactRunContents(entries []runIndexEntry, old runIndexManifest) error {
	var content bytes.Buffer
	for i := range entries {
		entry := &entries[i]
		var compressed []byte
		if len(entry.Compressed) != 0 {
			compressed = entry.Compressed
		} else if old.content != nil && entry.ContentAt >= 0 && entry.ContentSize > 0 &&
			entry.ContentSize <= uint64(len(old.content)) && uint64(entry.ContentAt)+entry.ContentSize <= uint64(len(old.content)) {
			compressed = old.content[int(entry.ContentAt):int(uint64(entry.ContentAt)+entry.ContentSize)]
		}
		if len(compressed) == 0 || !validRunContent(entry, compressed) {
			entry.Bloom = nil
			continue
		}
		entry.ContentAt = int64(content.Len())
		entry.ContentSize = uint64(len(compressed))
		_, _ = content.Write(compressed)
		entry.Compressed = nil
	}
	if err := replaceCacheBytes(cachePath(runContentName), content.Bytes(), false); err != nil {
		return fmt.Errorf("уплотнённый кэш содержимого отчётов не сохранился: %w", err)
	}
	return nil
}

func appendRunContents(entries []runIndexEntry) (resultErr error) {
	path := cachePath(runContentName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("кэш содержимого отчётов не открылся для добавления: %w", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("кэш содержимого отчётов не закрылся: %w", err))
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("размер кэша содержимого отчётов не прочитался: %w", err)
	}
	offset := info.Size()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return fmt.Errorf("позиция кэша содержимого отчётов не установилась: %w", err)
	}
	for i := range entries {
		entry := &entries[i]
		if len(entry.Compressed) == 0 {
			continue
		}
		written, err := file.Write(entry.Compressed)
		if err != nil {
			return fmt.Errorf("новое содержимое отчёта не добавилось: %w", err)
		}
		if written != len(entry.Compressed) {
			return fmt.Errorf("новое содержимое отчёта записалось не полностью: %w", io.ErrShortWrite)
		}
		entry.ContentAt = offset
		entry.ContentSize = uint64(written)
		offset += int64(written)
		entry.Compressed = nil
	}
	return nil
}

func shouldCompactRunContents(entries []runIndexEntry, old runIndexManifest) bool {
	if len(old.content) == 0 {
		return false
	}
	var retained, appended uint64
	for _, entry := range entries {
		if len(entry.Compressed) != 0 {
			appended += uint64(len(entry.Compressed))
		} else {
			retained += entry.ContentSize
		}
	}
	dead := uint64(len(old.content)) - min(uint64(len(old.content)), retained)
	live := retained + appended
	return dead > live
}

func lockRunContentCache() (*os.File, error) {
	path := cachePath("runs-content.lock")
	if err := os.MkdirAll(filepath.Dir(path), cacheDirMode); err != nil {
		return nil, fmt.Errorf("каталог блокировки кэша отчётов не создался: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("файл блокировки кэша отчётов не открылся: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		closeErr := file.Close()
		return nil, errors.Join(fmt.Errorf("блокировка кэша отчётов не установилась: %w", err), closeErr)
	}
	return file, nil
}

func validRunContent(entry *runIndexEntry, compressed []byte) bool {
	_, err := decompressRunData(compressed, entry.Size, entry.ContentHash)
	return err == nil
}

func searchRunFiles(q query, files []string, dir string) []runFileResult {
	lock, err := lockRunContentCache()
	if err != nil {
		logCacheError(err)
		return matchRunFiles(q, files, q.runs)
	}
	defer func() {
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
			logCacheError(fmt.Errorf("блокировка кэша отчётов не снялась: %w", err))
		}
		if err := lock.Close(); err != nil {
			logCacheError(fmt.Errorf("файл блокировки кэша отчётов не закрылся: %w", err))
		}
	}()
	return matchRunFilesCachedLocked(q, files, dir)
}

// Express both costs in source bytes. With four workers, rebuilding reports
// took about 180 us per file plus 38 ns per byte. Serializing and replacing
// a 21k-record index without fsync took 15.5 us per record.
const (
	runFixedBytes = 4700
	runSaveBytes  = 410
)

// Until the next snapshot, every changed report is read from its source on
// each search. Only those reports have freshly compressed data. Do not append
// it without publishing the corresponding offsets in a new index.
func (index runIndexManifest) shouldSave(entries []runIndexEntry) bool {
	var live, changed, input int64
	for i := range entries {
		entry := &entries[i]
		if entry.Bloom != nil {
			live++
		}
		if len(entry.Compressed) != 0 {
			changed++
			input += entry.Size
		}
	}
	// Only current paths are searched. Reclaim stale records when they
	// outnumber live ones, as in the content and word caches.
	if int64(index.count()) > 2*live {
		return true
	}
	if changed == 0 {
		return false
	}
	if input+changed*runFixedBytes >= live*runSaveBytes {
		return true
	}
	// A corrupt key can look like a new path. Before deferring a small
	// update, check the compact headers without touching the Bloom pages.
	for record := range slices.Chunk(index.records, runIndexHeaderBytes) {
		if !validRunRecord(record) {
			return true
		}
	}
	return false
}

func matchRunFilesCachedLocked(q query, files []string, dir string) []runFileResult {
	index, indexErr := loadRunIndex()
	if len(index.indexMap) > 0 {
		defer syscall.Munmap(index.indexMap)
	}
	if indexErr == nil {
		index, indexErr = mapRunIndexContents(index)
	}
	if len(index.content) > 0 {
		defer syscall.Munmap(index.content)
	}
	logCacheError(indexErr)
	var repair atomic.Bool
	results, nextEntries := index.searchRuns(q, files, dir, &repair)
	if indexErr != nil || repair.Load() || index.shouldSave(nextEntries) {
		next := runIndexManifest{Version: runCacheVersion, Files: make(map[string]runIndexEntry, len(files))}
		var appendErr error
		if shouldCompactRunContents(nextEntries, index) {
			appendErr = compactRunContents(nextEntries, index)
		} else {
			appendErr = appendRunContents(nextEntries)
		}
		if appendErr != nil {
			logCacheError(appendErr)
		} else {
			for i, entry := range nextEntries {
				if len(entry.Bloom) == runIndexBloomBytes {
					next.Files[runIndexKey(files[i])] = entry
				}
			}
			saveErr := saveRunIndex(next)
			logCacheError(saveErr)
		}
	}
	logCacheError(ensureOldLayoutCacheCleanup())
	return results
}

func (index runIndexManifest) searchRuns(q query, files []string, dir string, repair *atomic.Bool) ([]runFileResult, []runIndexEntry) {
	results := make([]runFileResult, len(files))
	nextEntries := make([]runIndexEntry, len(files))
	contentReads := &runContentReads{entries: make(map[[16]byte]*runContentRead)}
	var missing []runIndexEntry
	var missingMu sync.Mutex
	wordQueries, exactWords := runWordQueries(q)
	useWords := dir != "" && len(wordQueries) > 0
	var words runWords
	if useWords {
		if exactWords {
			words = loadRunWords(q)
		} else {
			words = loadRunWordCandidates(wordQueries)
		}
	}
	read := func(i int) {
		line, entry, hasEntry, err := matchRunFileCached(q, files[i], index, repair, contentReads)
		results[i] = runFileResult{line: line, err: err}
		if hasEntry {
			nextEntries[i] = entry
		} else {
			nextEntries[i] = runIndexEntry{}
		}
	}
	check := func(i int) {
		if words.hits != nil {
			entry, ok, err := index.current(files[i])
			if err != nil {
				results[i].err = err
				return
			}
			hit, known := words.hits[entry.ContentHash]
			if ok && known && (!hit || exactWords) {
				nextEntries[i] = entry
				results[i].deferred = hit
				return
			}
		}
		read(i)
		// The dictionary may already know the new hash of a deferred edit.
		entry := nextEntries[i]
		if _, known := words.hits[entry.ContentHash]; !known && words.hits != nil && entry.Bloom != nil && entry.Size <= runWordBatchBytes {
			missingMu.Lock()
			missing = append(missing, entry)
			missingMu.Unlock()
		}
	}
	checkRunFiles(len(files), check)
	if words.hits != nil {
		loadSelectedRuns(dir, files, results, read)
	}
	if useWords {
		words.refresh(nextEntries, missing, index.content)
	}
	return results, nextEntries
}

func checkRunFiles(count int, check func(int)) {
	n := min(count, runtime.GOMAXPROCS(0), 4)
	if n < 2 {
		for i := range count {
			check(i)
		}
		return
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range n {
		workers.Go(func() {
			for i := range jobs {
				check(i)
			}
		})
	}
	for i := range count {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
}

func mapRunIndexContents(index runIndexManifest) (runIndexManifest, error) {
	contentFile, err := os.Open(cachePath(runContentName))
	if err != nil {
		if index.count() == 0 && errors.Is(err, fs.ErrNotExist) {
			return index, nil
		}
		return runIndexManifest{Version: runCacheVersion}, fmt.Errorf("кэш содержимого отчётов не открылся: %w", err)
	}
	info, statErr := contentFile.Stat()
	if statErr == nil && info.Size() > 0 {
		index.content, statErr = syscall.Mmap(int(contentFile.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	}
	closeErr := contentFile.Close()
	if err := errors.Join(statErr, closeErr); err != nil {
		if len(index.content) > 0 {
			err = errors.Join(err, syscall.Munmap(index.content))
		}
		return runIndexManifest{Version: runCacheVersion}, fmt.Errorf("кэш содержимого отчётов не открылся: %w", err)
	}
	return index, nil
}

// oldLayoutCacheFile matches the cache files of earlier prior layouts: per-report entries, compressed reply
// journals and report indexes before runIndexName.
var oldLayoutCacheFile = regexp.MustCompile(`^(?:run-[0-9a-f]{64}\.bin|replies-[0-9a-f]{64}\.bin|runs-index-v(?:[2-9]|1[0-7])\.(?:bin|json)|runs-content-v(?:15|16|17)\.bin|runs-words-v1\.bin|runs-tree-[0-9a-f]{64}\.json|runs-v1\.gob|runs-data-v1\.bin)$`)

var removeOldLayoutCacheFile = os.Remove

const oldLayoutCleanupMarker = "runs-index-v18-cleanup.done"

// ensureOldLayoutCacheCleanup retries the idempotent removal until every old-layout file is gone.
func ensureOldLayoutCacheCleanup() error {
	marker := cachePath(oldLayoutCleanupMarker)
	if marker == "" {
		return nil
	}
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("маркер очистки старого кэша не прочитался: %w", err)
	}
	if err := removeOldLayoutCacheFiles(); err != nil {
		return err
	}
	if err := saveCacheBytes(marker, []byte("complete\n")); err != nil {
		return fmt.Errorf("маркер очистки старого кэша не сохранился: %w", err)
	}
	return nil
}

// removeOldLayoutCacheFiles deletes files of earlier layouts from the prior cache directory. Missing files are
// harmless; other errors leave the success marker absent so the next call can retry.
func removeOldLayoutCacheFiles() error {
	dir := filepath.Dir(cachePath(runIndexName))
	entries, errs := readDirEntries(dir)
	allErrs := slices.Clone(errs)
	for _, entry := range entries {
		if entry.dir || !oldLayoutCacheFile.MatchString(entry.name) {
			continue
		}
		if err := removeOldLayoutCacheFile(filepath.Join(dir, entry.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			allErrs = append(allErrs, err)
		}
	}
	return errors.Join(allErrs...)
}

type runContentRead struct {
	done chan struct{}
	line string
	err  error
}

// runContentReads shares one cached report scan per content fingerprint within a query.
type runContentReads struct {
	mu      sync.Mutex
	entries map[[16]byte]*runContentRead
}

// errRunSourceChanged is returned by a load whose report changed while it was read: its result belongs to no
// fingerprint, so it is not shared and every other report with that fingerprint loads its own.
var errRunSourceChanged = errors.New("отчёт изменился во время чтения")

func (reads *runContentReads) get(hash [16]byte, load func() (string, error)) (string, error) {
	reads.mu.Lock()
	if cached := reads.entries[hash]; cached != nil {
		reads.mu.Unlock()
		<-cached.done
		if errors.Is(cached.err, errRunSourceChanged) {
			return load()
		}
		return cached.line, cached.err
	}
	cached := &runContentRead{done: make(chan struct{})}
	reads.entries[hash] = cached
	reads.mu.Unlock()

	cached.line, cached.err = load()
	if errors.Is(cached.err, errRunSourceChanged) {
		reads.mu.Lock()
		delete(reads.entries, hash)
		reads.mu.Unlock()
	}
	close(cached.done)
	return cached.line, cached.err
}

// runSource is a report opened by a raw descriptor. Regular files gain nothing from the runtime poller, and
// os.Open spends five more system calls per file on it; thousands of reports are opened per query.
type runSource struct {
	fd           int
	path         string
	file         *os.File
	stat         syscall.Stat_t
	modTimeNanos int64
	changeNanos  int64
}

var openRunSource = func(path string) (int, error) {
	fd, err := openRaw(path, 0)
	if err != nil {
		return -1, pathError("open", path, err)
	}
	return fd, nil
}

func (s *runSource) fstat(stat *syscall.Stat_t) error {
	info, err := s.file.Stat()
	if err != nil {
		return pathError("stat", s.path, err)
	}
	actual, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: stat result has no system identity", s.path)
	}
	*stat = *actual
	s.modTimeNanos = info.ModTime().UnixNano()
	s.changeNanos = actual.Ctim.Sec*1e9 + actual.Ctim.Nsec
	return nil
}

// unchanged reports whether the open report still has the identity, size and mtime seen before reading it.
func (s *runSource) unchanged() bool {
	modTime, changeTime := s.modTimeNanos, s.changeNanos
	var current syscall.Stat_t
	return s.fstat(&current) == nil && current.Dev == s.stat.Dev && current.Ino == s.stat.Ino &&
		current.Size == s.stat.Size && s.modTimeNanos == modTime && s.changeNanos == changeTime
}

func (s *runSource) size() int64 { return s.stat.Size }

func (s *runSource) modTime() int64 { return s.modTimeNanos }

// readAll reads the report from its start into buf until end of file, or until stop bytes when stop is not
// negative: callers that stop early check afterwards that the report has not changed.
func (s *runSource) readAll(buf []byte, stop int64) ([]byte, error) {
	data := buf[:0]
	if want := int(max(s.size(), 0)) + 512; cap(data) < want {
		data = make([]byte, 0, want)
	}
	for stop < 0 || int64(len(data)) < stop {
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
		end := cap(data)
		if stop >= 0 && int64(end) > stop {
			end = int(stop)
		}
		n, err := syscall.Pread(s.fd, data[len(data):end], int64(len(data)))
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, pathError("read", s.path, err)
		}
		if n == 0 {
			break
		}
		data = data[:len(data)+n]
	}
	return data, nil
}

// runBufferPool keeps report read buffers between reports; it holds only *[]byte.
type runBufferPool struct{ pool sync.Pool }

func (p *runBufferPool) get() *[]byte {
	if buf, ok := p.pool.Get().(*[]byte); ok {
		return buf
	}
	return new([]byte) // an empty pool
}

func (p *runBufferPool) put(buf *[]byte) { p.pool.Put(buf) }

var runBuffers runBufferPool

func (index runIndexManifest) current(path string) (runIndexEntry, bool, error) {
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		return runIndexEntry{}, false, fmt.Errorf("отчёт не прочитался: %w", pathError("stat", path, err))
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return runIndexEntry{}, false, nil
	}
	entry, ok := index.metadata(path)
	return entry, ok && runIndexMetadataMatchesStat(entry, &stat) && syscall.Access(path, accessRead) == nil, nil
}

func matchRunFileCached(q query, path string, index runIndexManifest, repair *atomic.Bool, contentReads *runContentReads) (string, runIndexEntry, bool, error) {
	// A warm index is validated with stat metadata before opening the report. This lets a Bloom rejection
	// avoid both open and content reads while still noticing ordinary edits, replacements, and removals.
	entry, current, err := index.current(path)
	if err != nil {
		return "", runIndexEntry{}, false, err
	}
	if current {
		if entry.validBloom() {
			if line, valid := matchWarmRunIndex(q, path, entry, index, contentReads); valid {
				return line, entry, true, nil
			}
		}
		repair.Store(true)
	}
	fd, err := openRunSource(path)
	if err != nil {
		return "", runIndexEntry{}, false, fmt.Errorf("отчёт не прочитался: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	source := &runSource{fd: fd, path: path, file: file}
	if err := source.fstat(&source.stat); err != nil {
		return "", runIndexEntry{}, false, fmt.Errorf("отчёт не прочитался: %w", err)
	}
	if source.stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return matchIrregularRunFile(q, file)
	}
	// Never carry a failed Bloom or gzip reference into the replacement index.
	if current {
		return readRunSource(q, source)
	}
	if entry, ok := index.lookup(path); ok && runIndexMetadataMatches(entry, source) &&
		!runFilterMayMatchBloom(q.runs, entry.Bloom) {
		// The opened descriptor and its stat validate the index; no second stat is needed to reject this report.
		return "", entry, true, nil
	}
	if line, entry, hit := cachedRunFileHit(q, path, index, source, contentReads); hit {
		return line, entry, true, nil
	}
	return readRunSource(q, source)
}

func matchWarmRunIndex(q query, path string, entry runIndexEntry, index runIndexManifest, contentReads *runContentReads) (string, bool) {
	if !runFilterMayMatchBloom(q.runs, entry.Bloom) {
		return "", true
	}
	if index.content == nil || entry.ContentAt < 0 || entry.ContentSize == 0 || entry.ContentSize > 1<<30 {
		return "", false
	}
	line, err := contentReads.get(entry.ContentHash, func() (string, error) {
		if runEntryReadHook != nil {
			runEntryReadHook(path)
		}
		if entry.ContentAt < 0 || entry.ContentAt > int64(len(index.content)) || uint64(entry.ContentAt)+entry.ContentSize > uint64(len(index.content)) {
			return "", fmt.Errorf("содержимое отчёта из кэша выходит за границы")
		}
		compressed := index.content[int(entry.ContentAt):int(uint64(entry.ContentAt)+entry.ContentSize)]
		data, err := decompressRunData(compressed, entry.Size, entry.ContentHash)
		if err != nil {
			return "", err
		}
		return firstMatchDataFiltered(q, data, q.runs), nil
	})
	if err != nil {
		logCacheError(err)
		return "", false
	}
	var after syscall.Stat_t
	if syscall.Stat(path, &after) != nil || !runIndexMetadataMatchesStat(entry, &after) {
		return "", false
	}
	return line, true
}

func decompressRunData(compressed []byte, expectedSize int64, expectedHash [16]byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("содержимое отчёта не распаковалось: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(r, expectedSize+1))
	closeErr := r.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, fmt.Errorf("содержимое отчёта не распаковалось: %w", err)
	}
	if int64(len(data)) != expectedSize {
		return nil, fmt.Errorf("размер содержимого отчёта не совпадает с источником")
	}
	hash := sha256.Sum256(data)
	if !bytes.Equal(hash[:16], expectedHash[:]) {
		return nil, fmt.Errorf("хэш содержимого отчёта не совпадает с индексом")
	}
	return data, nil
}

// matchIrregularRunFile reads a report that is not a regular file through its already opened descriptor.
func matchIrregularRunFile(q query, source io.Reader) (string, runIndexEntry, bool, error) {
	data, readErr := io.ReadAll(source)
	if readErr != nil {
		return "", runIndexEntry{}, false, fmt.Errorf("отчёт не прочитался: %w", readErr)
	}
	return firstMatchDataFiltered(q, data, q.runs), runIndexEntry{}, false, nil
}

func cachedRunFileHit(q query, path string, index runIndexManifest, source *runSource, contentReads *runContentReads) (string, runIndexEntry, bool) {
	entry, ok := index.lookup(path)
	if !ok || !runIndexMetadataMatches(entry, source) {
		return "", runIndexEntry{}, false
	}
	line := ""
	if runFilterMayMatchBloom(q.runs, entry.Bloom) {
		var readErr error
		line, readErr = contentReads.get(entry.ContentHash, func() (string, error) {
			found, err := readRunSourceMatch(q, source)
			if err == nil && !source.unchanged() {
				return "", errRunSourceChanged
			}
			return found, err
		})
		if errors.Is(readErr, errRunSourceChanged) {
			return "", runIndexEntry{}, false
		}
		if readErr != nil {
			logCacheError(readErr)
			return "", runIndexEntry{}, false
		}
	}
	// The source is checked again before the indexed result is used.
	if source.unchanged() {
		return line, entry, true
	}
	return "", runIndexEntry{}, false
}

func readRunSourceMatch(q query, source *runSource) (string, error) {
	if runEntryReadHook != nil {
		runEntryReadHook(source.path)
	}
	buf := runBuffers.get()
	defer runBuffers.put(buf)
	data, err := source.readAll((*buf)[:0], source.size())
	if err != nil {
		return "", err
	}
	*buf = data[:0]
	return firstMatchDataFiltered(q, data, q.runs), nil
}

func readRunSource(q query, source *runSource) (string, runIndexEntry, bool, error) {
	buf := runBuffers.get()
	defer runBuffers.put(buf)
	data, err := source.readAll((*buf)[:0], -1)
	if err != nil {
		return "", runIndexEntry{}, false, fmt.Errorf("отчёт не прочитался: %w", err)
	}
	*buf = data[:0]
	if runSourceReadHook != nil {
		runSourceReadHook(source.path)
	}
	var after syscall.Stat_t
	if err := source.fstat(&after); err != nil {
		return "", runIndexEntry{}, false, fmt.Errorf("отчёт после чтения не stat-нулся: %w", err)
	}
	line := firstMatchDataFiltered(q, data, q.runs)
	if int64(len(data)) != after.Size || !sameRunStat(&source.stat, &after) {
		return line, runIndexEntry{}, false, nil
	}
	source.stat = after
	entry := newRunIndexEntry(source, data)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(data); err != nil {
		return line, runIndexEntry{}, false, fmt.Errorf("отчёт не сжался для кэша: %w", err)
	}
	if err := writer.Close(); err != nil {
		return line, runIndexEntry{}, false, fmt.Errorf("сжатие отчёта не завершилось: %w", err)
	}
	entry.Compressed = compressed.Bytes()
	return line, entry, true, nil
}

func runIndexMetadataMatches(entry runIndexEntry, source *runSource) bool {
	return runIndexMetadataMatchesStat(entry, &source.stat)
}

func runIndexMetadataMatchesStat(entry runIndexEntry, stat *syscall.Stat_t) bool {
	return entry.Size == stat.Size && entry.ModTime == stat.Mtim.Sec*1e9+stat.Mtim.Nsec &&
		entry.ChangeTime == stat.Ctim.Sec*1e9+stat.Ctim.Nsec && entry.Device == uint64(stat.Dev) && entry.Inode == stat.Ino
}

func sameRunStat(a, b *syscall.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Size == b.Size && a.Mode == b.Mode &&
		a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

var runEntryReadHook func(string)

// runSourceReadHook runs between reading a report that is indexed anew and checking that it did not change.
var runSourceReadHook func(string)

func newRunIndexEntry(source *runSource, data []byte) runIndexEntry {
	contentHashFull := sha256.Sum256(data)
	var contentHash [16]byte
	copy(contentHash[:], contentHashFull[:len(contentHash)])
	bloom := runTextBloom(data)
	return runIndexEntry{Size: source.size(), ModTime: source.modTime(), ChangeTime: source.changeNanos, Device: uint64(source.stat.Dev), Inode: source.stat.Ino, ContentHash: contentHash, Bloom: bloom, CRC: crc32.ChecksumIEEE(bloom)}
}

func runTextBloom(data []byte) []byte {
	return runTextBloomSize(data, runBloomBytes)
}

// runTextBloomSize records every run of three runes of each folded line. Rune trigrams separate Cyrillic
// words far better than byte trigrams: those of two-byte text are mostly pairs of letters.
func runTextBloomSize(data []byte, size int) []byte {
	bloom := make([]byte, size)
	var folded []byte
	for at := 0; at < len(data); {
		end := bytes.IndexByte(data[at:], '\n')
		if end < 0 {
			end = len(data) - at
		}
		folded = appendFold(folded[:0], data[at:at+end])
		forEachRuneTrigram(string(folded), func(gram string) { bloomAdd(bloom, gram) })
		if at+end == len(data) {
			break
		}
		at += end + 1
	}
	return bloom
}

// forEachRuneTrigram calls fn with every substring of text that holds three consecutive runes.
func forEachRuneTrigram(text string, fn func(string)) {
	var starts [3]int
	n := 0
	for i := range text {
		if n >= 3 {
			fn(text[starts[n%3]:i])
		}
		starts[n%3] = i
		n++
	}
	if n >= 3 {
		fn(text[starts[n%3]:])
	}
}

func bloomAdd(bloom []byte, gram string) {
	base := bloomHash(gram)
	bits := uint64(len(bloom) * 8)
	for i := range uint64(runBloomHashes) {
		bit := (base + i*0x9e3779b97f4a7c15) % bits
		bloom[bit/8] |= 1 << (bit % 8)
	}
}

func bloomHas(bloom []byte, gram string) bool {
	base := bloomHash(gram)
	bits := uint64(len(bloom) * 8)
	for i := range uint64(runBloomHashes) {
		bit := (base + i*0x9e3779b97f4a7c15) % bits
		if bloom[bit/8]&(1<<(bit%8)) == 0 {
			return false
		}
	}
	return true
}

func bloomHash(gram string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(gram); i++ {
		h ^= uint64(gram[i])
		h *= bloomFnvPrime
	}
	return h
}

func runFilterMayMatchBloom(filter []runNeedle, bloom []byte) bool {
	if len(filter) == 0 {
		return true
	}
	for _, needle := range filter {
		if bloomMayMatchNeedle(needle, bloom) {
			return true
		}
	}
	return false
}

func bloomMayMatchNeedle(needle runNeedle, bloom []byte) bool {
	for _, variants := range needle {
		if !bloomMayMatchComponent(variants, bloom) {
			return false
		}
	}
	return true
}

func bloomMayMatchComponent(variants []string, bloom []byte) bool {
	for _, variant := range variants {
		if utf8.RuneCountInString(variant) < 3 || bloomHasVariant(variant, bloom) {
			return true
		}
	}
	return false
}

// bloomHasVariant reports whether every rune trigram of the folded variant may be in the bloom. Each line is
// folded rune by rune, so a line that contains the variant contains all of its trigrams.
func bloomHasVariant(variant string, bloom []byte) bool {
	found := true
	forEachRuneTrigram(variant, func(gram string) {
		if found && !bloomHas(bloom, gram) {
			found = false
		}
	})
	return found
}
