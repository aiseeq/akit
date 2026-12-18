package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

// fillChunk bounds the files of one pass of fillStarts: one files insert and one query of raw at most.
const fillChunk = 100

// fillStarts gives start_ts and start_lines to the files rows loaded before the columns. The first lines come
// from the file itself when it is still the one loaded (same inode, same sum of the last loaded bytes): the
// lines of a transcript are only appended, so its loaded head is the one in raw. The other files take them from
// raw. At most rate files a second; it runs under the loader lock, so no loader writes those rows meanwhile.
func (l *loader) fillStarts(rate int) (fromFile, fromRaw int, err error) {
	if err := l.lock(); err != nil {
		return 0, 0, err
	}
	if err := l.ensureSchema(); err != nil {
		return 0, 0, err
	}
	if err := l.loadKnown(); err != nil {
		return 0, 0, err
	}
	var todo []*file
	for _, f := range l.all {
		if f.id != 0 && !startKnown(f) {
			todo = append(todo, f)
		}
	}
	slices.SortFunc(todo, func(a, b *file) int { return compareUint(a.id, b.id) })
	l.logf("fill starts: %d file(s) without one", len(todo))
	chunk := max(min(rate, fillChunk), 1)
	for len(todo) > 0 {
		began := time.Now()
		part := todo[:min(chunk, len(todo))]
		todo = todo[len(part):]
		var raw []*file
		for _, f := range part {
			ok, err := l.startFromFile(f)
			if err != nil {
				l.logf("fill starts: %v; from raw", err)
			}
			if ok {
				fromFile++
			} else {
				raw = append(raw, f)
			}
		}
		if err := l.startsFromRaw(raw); err != nil {
			return fromFile, fromRaw, err
		}
		fromRaw += len(raw)
		gens := make([]uint64, len(part))
		for i, f := range part {
			gens[i] = f.gen
		}
		if err := l.storeFilesKeepSize(part, gens); err != nil {
			return fromFile, fromRaw, err
		}
		select {
		case <-l.stop:
			return fromFile, fromRaw, errStopped
		case <-time.After(time.Until(began.Add(time.Duration(len(part)) * time.Second / time.Duration(max(rate, 1))))):
		}
	}
	return fromFile, fromRaw, nil
}

// startKnown: the row has the start of its file, or a rollout name gives it and tl reads that.
func startKnown(f *file) bool {
	if _, ok := transcript.RolloutStart(f.src.Path); ok {
		return true
	}
	return f.start.found || f.start.lines >= min(f.lines, transcript.SourceStartLines)
}

func compareUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// startFromFile reads the start from the loaded head of the file on disk; false — the file is gone or is not the
// one loaded.
func (l *loader) startFromFile(f *file) (bool, error) {
	st, err := os.Stat(f.src.Path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("start from file: %w", err)
	}
	if transcript.Inode(st) != f.inode || st.Size() < f.ingested {
		return false, nil
	}
	sum, ok, err := tailAt(f.src.Path, f.ingested)
	if err != nil {
		return false, fmt.Errorf("start from file %s: %w", f.src.Path, err)
	}
	if !ok || sum != f.tail {
		return false, nil
	}
	h, err := os.Open(f.src.Path)
	if err != nil {
		return false, fmt.Errorf("start from file: %w", err)
	}
	defer h.Close()
	r := bufio.NewReader(io.LimitReader(h, f.ingested))
	var s startScan
	for n := 1; n <= min(f.lines, transcript.SourceStartLines) && !s.found; n++ {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return false, nil // fewer lines than loaded: not the file of the row
		}
		if err != nil {
			return false, fmt.Errorf("start from file %s: %w", f.src.Path, err)
		}
		s.add(n, line[:len(line)-1])
	}
	f.start = s
	return true, nil
}

// startsFromRaw reads the start of the files from their first lines in raw.
func (l *loader) startsFromRaw(fs []*file) error {
	if len(fs) == 0 {
		return nil
	}
	ids := make([]string, len(fs))
	byID := make(map[uint64]*file, len(fs))
	for i, f := range fs {
		ids[i], byID[f.id] = strconv.FormatUint(f.id, 10), f
		f.start = startScan{}
	}
	q := fmt.Sprintf("SELECT file_id, line, raw FROM %s.raw WHERE file_id IN (%s) AND line <= %d ORDER BY file_id, line FORMAT TabSeparated",
		l.cfg.db, strings.Join(ids, ","), transcript.SourceStartLines)
	var rows [][]string
	if err := l.retry("read first lines", func() error {
		data, err := l.srv.query(context.Background(), q, 10*time.Minute)
		rows = tsvRows(data)
		return err
	}); err != nil {
		return err
	}
	for _, r := range rows {
		if len(r) != 3 {
			return fmt.Errorf("raw row with %d fields", len(r))
		}
		id, err1 := strconv.ParseUint(r[0], 10, 64)
		n, err2 := strconv.Atoi(r[1])
		if err := errors.Join(err1, err2); err != nil {
			return fmt.Errorf("raw row: %w", err)
		}
		if f := byID[id]; f != nil && n <= f.lines {
			f.start.add(n, []byte(r[2]))
		}
	}
	return nil
}
