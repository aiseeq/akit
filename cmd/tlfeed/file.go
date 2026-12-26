package main

import (
	"bytes"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// tailBytes — how many of the last ingested bytes identify a file: a file cut back and grown past its old size
// keeps its size larger than what is loaded, but not these bytes.
const tailBytes = transcriptdb.TailBytes

// file is what the loader knows about one transcript: its identity, how far it is in the tables, and, while it is
// active, the parser that keeps the state between lines.
type file struct {
	id            uint64
	src           transcript.Source
	kind, project string
	cwd           string
	inode         uint64
	size          int64
	mtime         time.Time
	ingested      int64 // bytes of complete lines in raw

	complete    int64  // end of the last complete line seen in the file
	lines       int    // lines in raw
	evLines     int    // lines whose events are in events (below lines only after a crash between the inserts)
	elFrom      uint32 // lines up to this one have no rows in event_lines yet (lines.go)
	fillFails   int    // portions of this file alone that failed since the last one made
	fillAfter   time.Time
	ulLines     int  // lines whose usage keys usage_log has taken (usagelog.go)
	ulSweep     bool // loaded anew: usage_log takes every key it has for the file again
	account     string
	tail        uint64
	gen         uint64
	name        string
	bad         int
	metadataErr error
	first, last time.Time
	start       startScan
	follow      *transcript.Follow
	done        []waitrec.Record // command results of the piece being parsed
	waitFull    bool             // this generation's wait_calls were parsed from line 1
	parsed      int64            // bytes the parser has read
	badBase     int              // bad lines among those the parser skipped (transcript.Follow.SkipThrough)
	grown       time.Time
	gone        bool
	stale       bool   // the last look could not read the file: the next pass looks again
	ack         stored // as the files table has it: the server confirmed this much
	metaSeen    bool
	metaExists  bool
	metaSize    int64
	metaMTime   time.Time
	metaInode   uint64
}

// stored — the state of a file as the files table has it, for the dirty row of a batch that sends more.
type stored struct {
	lines, evLines, ulLines int
	elFrom                  uint32
	ulSweep                 bool
	ingested                int64
	tail                    uint64
	start                   startScan
}

// commit records the present state as the one in the files table.
func (f *file) commit() {
	f.ack = stored{lines: f.lines, evLines: f.evLines, elFrom: f.elFrom, ulLines: f.ulLines, ulSweep: f.ulSweep, ingested: f.ingested, tail: f.tail, start: f.start}
}

// committed — the file as the files table has it.
func (f *file) committed() *file {
	c := *f
	c.lines, c.evLines, c.ingested, c.tail, c.start = f.ack.lines, f.ack.evLines, f.ack.ingested, f.ack.tail, f.ack.start
	c.elFrom, c.ulLines, c.ulSweep = f.ack.elFrom, f.ack.ulLines, f.ack.ulSweep
	return &c
}

// takeMeta takes what the parser has learnt of the file so far: its name, bad lines and the Codex account (kept when
// the parser has not seen it, as after a restart).
func (f *file) takeMeta(m transcript.Meta) {
	f.name, f.bad = m.Name, f.badBase+m.Bad
	if m.Account != "" {
		f.account = m.Account
	}
}

// reloaded — the file's rows past evLines are going to be deleted and loaded again: usage_log has to take the keys
// of the lines from evLines on again, and the keys it has for the file that are no longer in usage.
func (f *file) reloaded() {
	f.ulLines, f.ulSweep = min(f.ulLines, f.evLines), true
}

// startScan is the start of a transcript as transcript.LineStart gives it over its first lines, which tl reads instead
// of those lines: at is the first time found, lines the first lines looked at. A row loaded before these columns has
// lines 0, as one of an empty file: tl tells them apart by the lines of the file.
type startScan struct {
	at    time.Time
	found bool
	lines int
}

// add looks at line n of the file: it counts only when every line before it was looked at.
func (s *startScan) add(n int, raw []byte) {
	if s.found || n != s.lines+1 || n > transcript.SourceStartLines {
		return
	}
	s.lines = n
	s.at, s.found = transcript.LineStart(raw)
}

// describe sets the source fields that come from the path.
func (f *file) describe(home string, src transcript.Source) error {
	kind, _ := kindOf(home, src)
	var cwd string
	var err error
	if transcriptdb.IsCodexKind(kind) {
		cwd, err = transcript.CodexProjectCWD(src.Path)
	}
	return f.describeWithCWD(home, src, cwd, err)
}

func (f *file) describeWithCWD(home string, src transcript.Source, cwd string, cwdErr error) error {
	f.src = src
	f.kind, f.project = kindOf(home, src)
	if transcriptdb.IsCodexKind(f.kind) {
		if cwdErr != nil {
			return fmt.Errorf("codex cwd %s: %w", src.Path, cwdErr)
		}
		f.cwd = cwd
		f.setCodexExtProject()
	}
	return nil
}

// setCodexExtProject names the project of a rollout outside worker tasks after its cwd, the way Claude Code names
// a project folder: the session folders (a benchmark run, the Codex CLI home) say nothing of the work, and a path
// taken from them would put a machine's folder names into the column.
func (f *file) setCodexExtProject() {
	if f.kind == transcriptdb.KindCodexExt {
		f.project = projectOfCWD(f.cwd)
	}
}

// projectOfCWD — the folder name Claude Code gives a project in ~/.claude/projects: every character other than a
// Latin letter or digit becomes '-'.
func projectOfCWD(cwd string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, cwd)
}

// kindOf — claude, sub, codex or codex-ext, and the project: the Claude project folder or worker:<task>; the
// project of codex-ext comes from its cwd (setCodexExtProject). A rollout outside the worker tree is codex-ext
// whichever folder it is in, so a row keeps its kind after its folder leaves the list of transcript.CodexRoots.
func kindOf(home string, src transcript.Source) (kind, project string) {
	sep := string(filepath.Separator)
	if rel, ok := strings.CutPrefix(src.Path, filepath.Join(home, ".local", "state", "worker")+sep); ok {
		task, _, _ := strings.Cut(rel, sep)
		return "codex", "worker:" + task
	}
	if waitrec.IsRollout(src.Path) {
		return transcriptdb.KindCodexExt, ""
	}
	if strings.Contains(src.Path, sep+"codex"+sep+"sessions"+sep) {
		return "codex", ""
	}
	kind = "claude"
	if src.ParentID != "" {
		kind = "sub"
	}
	rel := strings.TrimPrefix(src.Path, filepath.Join(home, ".claude", "projects")+sep)
	project, _, _ = strings.Cut(rel, sep)
	return kind, project
}

// newID — the file id: the second of its first event in the high bits, so files of one time window sit next to
// each other inside every role of the events table; the low 22 bits of a path hash keep ids apart within a second.
func newID(path string, at time.Time, taken func(uint64) bool) uint64 {
	h := fnv.New64a()
	h.Write([]byte(path))
	id := uint64(max(at.Unix(), 0))<<22 | h.Sum64()&(1<<22-1)
	for id == 0 || taken(id) {
		id++
	}
	return id
}

// tailAt sums the tailBytes bytes before end of the file; ok false — the file is shorter.
func tailAt(path string, end int64) (uint64, bool, error) {
	b, ok, err := bytesBefore(path, end)
	return transcriptdb.TailSum(b), ok, err
}

func bytesBefore(path string, end int64) ([]byte, bool, error) {
	if end == 0 {
		return nil, true, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("tail sum: %w", err)
	}
	defer f.Close()
	from := max(end-tailBytes, 0)
	b := make([]byte, end-from)
	if _, err := f.ReadAt(b, from); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("tail sum: %w", err)
	}
	return b, true, nil
}

// tailWith — the tail sum with data, read at byte at, loaded. The file may have been written anew since checkTail: its
// rest would follow the lines of the old content, and a sum taken from the file would agree with it for good. So the
// loaded bytes are compared once more, and the sum is of the bytes compared and of data.
func (f *file) tailWith(data []byte, at int64) (uint64, error) {
	before, ok, err := bytesBefore(f.src.Path, at)
	sum := func(end int64) uint64 {
		b := data[:end-at]
		if len(b) < tailBytes {
			b = slices.Concat(before, b)
		}
		return transcriptdb.TailSum(b[max(len(b)-tailBytes, 0):])
	}
	if err == nil && (!ok || sum(f.ingested) != f.tail) {
		err = errors.New("written anew while it was read: the next pass loads it again")
	}
	if err != nil {
		return 0, err
	}
	return sum(at + int64(len(data))), nil
}

// pieces reads the file from off up to size in pieces of about n bytes, each ending at a line end, and gives
// each to fn with its offset. A line longer than n makes its piece longer. Returns the end of the last complete
// line; the incomplete rest is left for the next pass.
func pieces(path string, off, size int64, n int, buf *[]byte, fn func(data []byte, at int64) error) (int64, error) {
	if size <= off {
		return off, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return off, fmt.Errorf("read transcript: %w", err)
	}
	defer f.Close()
	for off < size {
		want := min(int64(n), size-off)
		var data []byte
		for {
			if int64(cap(*buf)) < want {
				*buf = make([]byte, want)
			}
			b := (*buf)[:want]
			got, err := f.ReadAt(b, off)
			if err != nil && !errors.Is(err, io.EOF) {
				return off, fmt.Errorf("read %s: %w", path, err)
			}
			b = b[:got]
			if nl := bytes.LastIndexByte(b, '\n'); nl >= 0 {
				data = b[:nl+1]
				break
			}
			if int64(got) < want || off+want >= size {
				return off, nil // only an incomplete line is left
			}
			want = min(want*2, size-off)
		}
		if err := fn(data, off); err != nil {
			return off, err
		}
		off += int64(len(data))
	}
	return off, nil
}
