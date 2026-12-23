package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	transcriptCacheVersion = 6
	cacheDirMode           = 0700
	accessRead             = 4
	accessWrite            = 2
)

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

// saveCacheBytes replaces a cache file. The sync comes first: these formats do not notice data lost after the rename.
func saveCacheBytes(path string, data []byte) (err error) {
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
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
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
