package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

// storedList holds the events of a listing without a limit, a million and more of them. In memory it keeps what orders
// and names an event, tens of bytes; the text goes to texts cut to the width, and is masked with its line like the rest of
// the output (heldOutput). For --json there are no texts.
type storedList struct {
	sources []source
	names   []string
	byName  map[string]uint32
	rows    [][]storedRow // of listChunk each: a slice that grows is copied, and both copies are held then
	total   int
	order   []uint32 // of the rows as they are printed
	texts   spill
}

type storedRow struct {
	ms       int64
	seq, off uint64
	text     int64 // where it is in texts
	size     uint32
	line     uint32
	source   uint32
	role     uint32 // this one and the next three are in names
	who      uint32
	subtype  uint32
	part     uint32
	cut      bool // the text is in texts
}

const listChunk = 1 << 16

// listTimeout bounds the query of the events: they are cut while its answer is read, most of a minute for a million and
// a half of them.
const listTimeout = 5 * time.Minute

// listBatch is how many texts are cut at once, on all processors; a variable for the tests.
var listBatch = 1 << 12

// listsAll tells that the listing takes every event the query finds, however many (storedList).
func (d *dbPath) listsAll() bool {
	return (d.opts.max == 0 || d.opts.max > maxLast) && !d.opts.usage && d.opts.around == 0 && d.opts.context == 0
}

type textStart struct {
	text string
	flat int
}

// listRows fills list with the events of the files. Their texts are cut as they come: none is kept whole.
func (d *dbPath) listRows(list *storedList, ids []uint64, kinds []string, byID map[uint64]stored) error {
	w, err := d.where(ids, kinds)
	if err != nil {
		return err
	}
	q := d.eventQuery(d.opts.width)(w)
	q.Name = "events"
	list.byName = map[string]uint32{}
	sourceOf := make(map[uint64]uint32, len(ids))
	for _, id := range ids {
		sourceOf[id] = uint32(len(list.sources))
		list.sources = append(list.sources, byID[id].src)
	}
	batch := make([]textStart, 0, listBatch)
	began := time.Now()
	err = d.c.EachTSV(context.WithValue(d.ctx, dbTimeoutKey{}, listTimeout), q, func(row []string) error {
		if len(row) != 11 {
			return fmt.Errorf("events: %d fields in a row, want 11", len(row))
		}
		p := fields{row: row}
		id, flat := p.uint(0), p.int(8)
		r := storedRow{line: uint32(p.uint(1)), seq: p.uint(2), ms: int64(p.uint(3)), off: p.uint(10)}
		if p.err != nil {
			return fmt.Errorf("events: %w", p.err)
		}
		source, ok := sourceOf[id]
		if !ok {
			return nil
		}
		r.source, r.role, r.who, r.subtype, r.part = source, list.name(row[4]), list.name(row[5]), list.name(row[6]), list.name(row[9])
		list.add(r)
		if d.opts.json {
			return nil
		}
		batch = append(batch, textStart{text: row[7], flat: flat})
		if len(batch) < listBatch {
			return nil
		}
		err := list.cutTexts(batch, d.opts.width)
		batch = batch[:0]
		return err
	})
	d.tracef("events", began, list.total)
	if err != nil || d.opts.json {
		return err
	}
	if err := list.cutTexts(batch, d.opts.width); err != nil {
		return err
	}
	return d.listWholeTexts(list)
}

// listWholeTexts reads whole the texts whose start masking shrank below the cut.
func (d *dbPath) listWholeTexts(list *storedList) error {
	var at, idx []int
	var hits []sortedHit
	for i := range list.total {
		if row := list.row(i); !row.cut {
			h := list.hit(row)
			at, idx = append(at, i), append(idx, len(hits))
			hits = append(hits, sortedHit{hit: h, seq: row.seq, fileID: d.files[h.src.Path].id})
		}
	}
	var failed error
	err := d.eachText(hits, idx, false, func(i int, text string, _ int) {
		if failed == nil {
			failed = list.setText(at[i], maskedShort(text, d.opts.width))
		}
	})
	if err != nil {
		return err
	}
	return failed
}

func (l *storedList) add(row storedRow) {
	if l.total%listChunk == 0 {
		l.rows = append(l.rows, nil)
	}
	last := &l.rows[len(l.rows)-1]
	*last = append(*last, row)
	l.total++
}

func (l *storedList) row(i int) *storedRow { return &l.rows[i/listChunk][i%listChunk] }

func (l *storedList) name(text string) uint32 {
	at, ok := l.byName[text]
	if !ok {
		at = uint32(len(l.names))
		text = strings.Clone(text) // a field holds the whole row it came in
		l.byName[text], l.names = at, append(l.names, text)
	}
	return at
}

// cutTexts cuts and masks the texts of the last rows.
func (l *storedList) cutTexts(batch []textStart, width int) error {
	cuts, done := make([]string, len(batch)), make([]bool, len(batch))
	eachParallel(len(batch), func(i int) {
		switch s := batch[i]; {
		case s.flat == 0:
			cuts[i], done[i] = maskedShort(s.text, width), true
		case s.flat > width:
			flat, _ := flatten(s.text, -1)
			cuts[i], done[i] = maskedCut(flat, s.flat, width)
		}
	})
	first := l.total - len(batch)
	for i := range batch {
		if done[i] {
			if err := l.setText(first+i, cuts[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *storedList) setText(i int, text string) error {
	at, err := l.texts.add(text)
	if err != nil {
		return err
	}
	row := l.row(i)
	row.text, row.size, row.cut = at, uint32(len(text)), true
	return nil
}

// sort puts the events in the order of sortHits.
func (l *storedList) sort() {
	l.order = make([]uint32, l.total)
	for i := range l.order {
		l.order[i] = uint32(i)
	}
	slices.SortFunc(l.order, func(i, j uint32) int {
		a, b := l.row(int(i)), l.row(int(j))
		if c := cmp.Compare(max(0, a.ms), max(0, b.ms)); c != 0 {
			return c
		}
		if a.source != b.source {
			if c := cmp.Compare(l.sources[a.source].Path, l.sources[b.source].Path); c != 0 {
				return c
			}
		}
		return cmp.Or(cmp.Compare(a.line, b.line), cmp.Compare(a.seq, b.seq), cmp.Compare(l.rank(a), l.rank(b)),
			cmp.Compare(l.names[a.part], l.names[b.part]), cmp.Compare(a.off, b.off), cmp.Compare(i, j))
	})
}

func (l *storedList) rank(row *storedRow) int { return roleRank[transcript.Role(l.names[row.role])] }

func (l *storedList) hit(row *storedRow) hit {
	h := hit{src: l.sources[row.source], ev: dbEvent(int(row.line), row.ms, l.names[row.role], l.names[row.who], "")}
	h.ev.Subtype = l.names[row.subtype]
	return h
}

// printed is the event at i of the answer with the text of its line.
func (l *storedList) printed(i int) (hit, error) {
	row := l.row(int(l.order[i]))
	h := l.hit(row)
	text, err := l.texts.read(row.text, int(row.size))
	h.cut = &text
	return h, err
}

// spillPart is how much of the texts stays in memory before it goes to the file; a variable for the tests.
var spillPart = 4 << 20

// spill keeps texts in a file without a name, those of a short listing in memory alone. The file is in the cache
// folder: the folder of temporary files is often in memory itself.
type spill struct {
	last   []byte
	file   *os.File
	before int64 // the bytes in the file
}

func (s *spill) add(text string) (int64, error) {
	if len(s.last) > 0 && len(s.last)+len(text) > spillPart {
		if err := s.flush(); err != nil {
			return 0, fmt.Errorf("keep the texts of a long listing: %w", err)
		}
	}
	at := s.before + int64(len(s.last))
	s.last = append(s.last, text...)
	return at, nil
}

func (s *spill) flush() error {
	if s.file == nil {
		cache, err := os.UserCacheDir()
		if err != nil {
			return fmt.Errorf("find the cache folder: %w", err)
		}
		dir := filepath.Join(cache, "akit")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("make the cache folder: %w", err)
		}
		if s.file, err = os.CreateTemp(dir, "tl-texts-*"); err != nil {
			return fmt.Errorf("make a file for the texts: %w", err)
		}
		if err := os.Remove(s.file.Name()); err != nil {
			return fmt.Errorf("take the name off the file of the texts: %w", err)
		}
	}
	n, err := s.file.Write(s.last)
	s.before += int64(n)
	if err != nil {
		return fmt.Errorf("write the texts: %w", err)
	}
	s.last = s.last[:0]
	return nil
}

func (s *spill) read(at int64, size int) (string, error) {
	if at >= s.before {
		at -= s.before
		return string(s.last[at : at+int64(size)]), nil
	}
	text := make([]byte, size)
	if _, err := s.file.ReadAt(text, at); err != nil {
		return "", fmt.Errorf("read a text of the listing: %w", err)
	}
	return string(text), nil
}

func (s *spill) close() error {
	if s.file == nil {
		return nil
	}
	if err := s.file.Close(); err != nil {
		return fmt.Errorf("close the file of the texts: %w", err)
	}
	return nil
}
