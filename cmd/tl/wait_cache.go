package main

import (
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aiseeq/akit/internal/buildcode"
	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
)

const waitCacheMaxAge = 30 * 24 * time.Hour

// afterWaitRead — точка между чтением транскрипта и сверкой его ключа; тест дописывает в ней файл.
var afterWaitRead = func(string) {}

// waitCacheVersion — формат записи кэша ожиданий.
const waitCacheVersion = 11

var errNoBuildCode = errors.New("this tl was built without a cache code (graft build sets it)")

var errWaitCacheDecode = errors.New("invalid wait cache entry")

type cachedWaitEvent struct {
	waitrec.Record
	Calls   []cachedShellCall
	Invalid bool
	// unparsed is the command the tracker parses for Calls when the call needs them; a reader that parses all
	// commands at once, as for the cache, leaves it empty.
	unparsed string
}

type cachedShellCall struct {
	Name       string
	Arg0       string
	HasArg     bool
	Background bool
	Loop       bool
	Reads      bool // a wrapper that reads files itself
}

type waitCacheRecord struct {
	Version int
	Path    string
	Size    int64
	MTime   int64
	Code    string
}

type waitCacheState uint8

const (
	waitCacheMiss waitCacheState = iota
	waitCacheHit
)

type waitCache struct {
	dir      string
	code     string
	stderr   io.Writer
	warnOnce sync.Once
	misses   atomic.Int64 // транскрипты, прочитанные мимо кэша
}

// newWaitCache — кэш под код этой сборки: исходники, от которых зависит запись (buildcode), версия Go и платформа.
// Отпечаток всего бинаря менялся бы с каждой установкой: в бинарь вшита ревизия. Сборка без кода кэш не читает и не
// пишет: чью запись она прочла бы, неизвестно.
func newWaitCache(stderr io.Writer) *waitCache {
	if buildcode.Wait == "" {
		cache := &waitCache{stderr: stderr}
		cache.warn(errNoBuildCode)
		return cache
	}
	dir, err := waitCacheDir()
	if err != nil {
		cache := &waitCache{stderr: stderr}
		cache.warn(err)
		return cache
	}
	return &waitCache{dir: dir, code: buildcode.Wait + " " + runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH, stderr: stderr}
}

func waitCacheDir() (string, error) {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		var err error
		base, err = os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("find user cache directory: %w", err)
		}
	}
	return filepath.Join(base, "akit", "tl-wait"), nil
}

func (c *waitCache) warn(err error) {
	if c == nil || c.stderr == nil {
		return
	}
	c.warnOnce.Do(func() { fmt.Fprintf(c.stderr, "tl: wait cache unavailable: %v\n", err) })
}

func (c *waitCache) recordPath(path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(c.dir, hex.EncodeToString(sum[:])+".gob")
}

func (c *waitCache) key(path string) (waitCacheRecord, error) {
	info, err := os.Stat(path)
	if err != nil {
		return waitCacheRecord{}, fmt.Errorf("stat transcript: %w", err)
	}
	if c == nil || c.dir == "" || c.code == "" {
		return waitCacheRecord{}, fmt.Errorf("cache key unavailable")
	}
	return waitCacheRecord{Version: waitCacheVersion, Path: path, Size: info.Size(), MTime: info.ModTime().UnixNano(), Code: c.code}, nil
}

func (c *waitCache) valid(path string) bool {
	_, state, err := c.load(path, false)
	if err != nil && !errors.Is(err, errWaitCacheDecode) {
		c.warn(err)
	}
	return state == waitCacheHit
}

// load сверяет ключ записи с файлом; события декодирует, только если withEvents: заголовок лежит в записи
// отдельным значением gob, и проверке допуска не нужно разбирать события.
func (c *waitCache) load(path string, withEvents bool) ([]cachedWaitEvent, waitCacheState, error) {
	key, err := c.key(path)
	if err != nil {
		return nil, waitCacheMiss, err
	}
	f, err := os.Open(c.recordPath(path))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, waitCacheMiss, nil
		}
		return nil, waitCacheMiss, fmt.Errorf("read cache entry: %w", err)
	}
	defer f.Close()
	dec := gob.NewDecoder(f)
	var record waitCacheRecord
	if err := dec.Decode(&record); err != nil {
		return nil, waitCacheMiss, fmt.Errorf("%w: %w", errWaitCacheDecode, err)
	}
	if !sameWaitCacheKey(record, key) {
		return nil, waitCacheMiss, nil
	}
	if !withEvents {
		return nil, waitCacheHit, nil
	}
	var events []cachedWaitEvent
	if err := dec.Decode(&events); err != nil {
		return nil, waitCacheMiss, fmt.Errorf("%w: %w", errWaitCacheDecode, err)
	}
	return events, waitCacheHit, nil
}

func sameWaitCacheKey(a, b waitCacheRecord) bool {
	return a.Version == b.Version && a.Path == b.Path && a.Size == b.Size && a.MTime == b.MTime && a.Code == b.Code
}

func (c *waitCache) cleanup(now time.Time) {
	if c == nil || c.dir == "" {
		return
	}
	entries, err := os.ReadDir(c.dir)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		c.warn(err)
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".gob") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			c.warn(err)
			continue
		}
		if now.Sub(info.ModTime()) > waitCacheMaxAge {
			if err := os.Remove(filepath.Join(c.dir, entry.Name())); err != nil && !os.IsNotExist(err) {
				c.warn(err)
			}
		}
	}
}

func (c *waitCache) events(path string) ([]cachedWaitEvent, error) {
	if c.dir == "" {
		return readWaitEvents(path)
	}
	if events, state, err := c.load(path, true); err == nil && state == waitCacheHit {
		return events, nil
	} else if err != nil && !errors.Is(err, errWaitCacheDecode) {
		c.warn(err)
	}
	key, err := c.key(path)
	if err != nil {
		return nil, err
	}
	c.misses.Add(1)
	events, err := readWaitEvents(path)
	if err != nil {
		return nil, err
	}
	afterWaitRead(path)
	// Транскрипт живой: дописанный за время чтения файл дал бы записи неполный список под новым ключом.
	if current, err := c.key(path); err == nil && current.Size == key.Size && current.MTime == key.MTime {
		c.saveRecord(key, events)
	}
	return events, nil
}

// readWaitEvents reads what a wait needs; a codex rollout gets its command
// completions in the same pass, matched to the calls.
func readWaitEvents(path string) ([]cachedWaitEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	defer f.Close()
	return readWaitEventsFrom(path, f)
}

// readWaitEventsFrom is readWaitEvents over the lines r gives for the transcript path.
func readWaitEventsFrom(path string, r io.Reader) ([]cachedWaitEvent, error) {
	var records []waitrec.Record
	var commandResults []transcript.CodexCommandResult
	addEvent := func(ev transcript.Event) {
		if record := waitrec.FromEvent(ev); waitrec.Keep(record) {
			records = append(records, record)
		}
	}
	var addResult func(transcript.CodexCommandResult)
	if waitrec.IsRollout(path) {
		addResult = func(result transcript.CodexCommandResult) { commandResults = append(commandResults, result) }
	}
	_, err := transcript.ReadReaderCalls(path, r, addEvent, addResult)
	if err != nil {
		return nil, err
	}
	return waitEventsOf(records, commandResults, parseWaitCalls), nil
}

// waitEventsOf are the wait events of one transcript: its kept records in the order of its lines, with its Codex
// command completions, none for other transcripts. parse gives the calls of a command; without it the tracker parses
// a command only when its call needs the calls.
func waitEventsOf(records []waitrec.Record, results []transcript.CodexCommandResult, parse func(string) ([]cachedShellCall, bool)) []cachedWaitEvent {
	events := make([]cachedWaitEvent, len(records))
	for i := range records {
		events[i].Record = records[i]
	}
	var matcher codexWaitMatcher
	if len(results) > 0 {
		matcher = matchCodexWaitResults(codexCallsFromCache(events), results)
	}
	for i := range events {
		event := &events[i]
		if command := matcher.applyCached(event); command != "" && parse == nil {
			event.unparsed = command
		} else if command != "" {
			event.Calls, event.Invalid = parse(command)
		}
	}
	return events
}

// saveRecord пишет запись атомарно: временный файл, Sync, переименование — усечённой записи читатель не
// застанет. Своей суммы у записи нет: порчу носителя ловит файловая система, а сбой чтения или разбора —
// промах и перечтение транскрипта.
func (c *waitCache) saveRecord(key waitCacheRecord, events []cachedWaitEvent) {
	if c == nil || c.dir == "" {
		return
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		c.warn(err)
		return
	}
	f, err := os.CreateTemp(c.dir, ".tl-wait-*.tmp")
	if err != nil {
		c.warn(err)
		return
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	enc := gob.NewEncoder(f)
	err = enc.Encode(key)
	if err == nil {
		err = enc.Encode(events)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, c.recordPath(key.Path))
	}
	if err != nil {
		c.warn(err)
	}
}
