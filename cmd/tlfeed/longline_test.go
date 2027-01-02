package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func messageLine(text, picture string) string {
	return recent(`{"type":"user","timestamp":"2026-10-25T10:00:00.000Z"`) + `,"message":{"role":"user","content":[{"type":"text","text":"` + text +
		`"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + picture + `"}}]}}` + "\n"
}

// A line longer than a transcript line may be does not stop the loading: it is stored cut, the rest of its file and
// the other files are loaded whole, db_through moves, and the log, the state file and the files row tell of the line.
func TestLongLine(t *testing.T) {
	keepPiece, keepMax := readPiece, maxLine
	readPiece, maxLine = 1000, 5000
	defer func() { readPiece, maxLine = keepPiece, keepMax }()
	picture := strings.Repeat("iVBOR+/0", 2000)
	for _, tc := range []struct{ name, long, stored string }{
		{"pictures", messageLine("look here", picture), messageLine("look here", "[cut 16000 bytes]")},
		{"text", messageLine(strings.Repeat("a word ", 1000), "x"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.stored == "" {
				tc.stored = `{"type":"cut-line","bytes":` + strconv.Itoa(len(tc.long)-1) + "}\n"
			}
			h := newHarness(t)
			path, other := claudePath(h.home), filepath.Join(filepath.Dir(claudePath(h.home)), "22222222-3333-4444-8555-666666666666.jsonl")
			before, after := messageLine("before", "x"), messageLine("after", "x")
			write(t, path, []byte(before+tc.long+after))
			write(t, other, []byte(before))
			holds := func(l *loader, data, stored string, lines int) {
				t.Helper()
				f := l.files[path]
				got, dup := h.fake.rebuilt(f.id)
				if got != stored || dup {
					t.Fatalf("raw holds (duplicates %t) %.600q\nwant %.600q", dup, got, stored)
				}
				if f.lines != lines || f.evLines != lines || f.ingested != int64(len(data)) {
					t.Fatalf("lines %d, with events %d, ingested %d; want %d and %d", f.lines, f.evLines, f.ingested, lines, len(data))
				}
				if f.tail != mustTail(t, path, f.ingested) {
					t.Fatal("the tail sum is not of the bytes of the file")
				}
				if off, want := h.fake.fileRaw(strconv.FormatUint(f.id, 10))[2][2], strconv.Itoa(len(before)+len(tc.long)); off != want {
					t.Fatalf("line 3 at byte %s, want %s", off, want)
				}
				if row := h.fileRow(f.id); row[fileCol["cut_lines"]] != "1" || row[fileCol["bad"]] != "0" {
					t.Fatalf("files row: cut_lines %s, bad %s; want 1 and 0", row[fileCol["cut_lines"]], row[fileCol["bad"]])
				}
			}
			state := func(l *loader) {
				t.Helper()
				l.st = newStatus(filepath.Join(t.TempDir(), "state.json"))
				h.pass(l)
				if err := l.st.write(time.Now()); err != nil {
					t.Fatal(err)
				}
				var got stateFile
				raw, err := os.ReadFile(l.st.path)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if got.LagBytes != 0 || got.DBThrough == "" || got.CutLines != 1 || got.Error != "" || got.Files != 2 {
					t.Fatalf("state %s", raw)
				}
			}

			l := h.loader(nil)
			state(l)
			holds(l, before+tc.long+after, before+tc.stored+after, 3)
			h.same(l, other)
			if n := strings.Count(h.log.String(), "line 2 has "+strconv.Itoa(len(tc.long))+" bytes"); n != 1 {
				t.Fatalf("the log tells of the line %d times: %s", n, h.log.String())
			}

			// a restart takes the count from the tables; the parser reads the file again for the new line
			l = h.loader(nil)
			state(l)
			appendTo(t, path, []byte(after))
			h.pass(l)
			state(l)
			holds(l, before+tc.long+after+after, before+tc.stored+after+after, 4)
			if n := strings.Count(h.log.String(), "line 2 has "); n != 1 {
				t.Fatalf("the log tells of the line %d times: %s", n, h.log.String())
			}

			// the file written anew without the line
			write(t, path, []byte(after+before))
			h.pass(l)
			if f := h.same(l, path); f.cut != 0 || h.fileRow(f.id)[fileCol["cut_lines"]] != "0" {
				t.Fatalf("%d cut lines after the file was written anew", f.cut)
			}
		})
	}
}

// A long line that has no end yet waits as any other.
func TestLongLineIncomplete(t *testing.T) {
	keepPiece, keepMax := readPiece, maxLine
	readPiece, maxLine = 1000, 5000
	defer func() { readPiece, maxLine = keepPiece, keepMax }()
	h := newHarness(t)
	path := claudePath(h.home)
	before, long := messageLine("before", "x"), messageLine("look here", strings.Repeat("iVBOR+/0", 2000))
	write(t, path, []byte(before+long[:len(long)-1]))
	l := h.loader(nil)
	if f := l.files[path]; f.lines != 1 || f.cut != 0 || f.ingested != int64(len(before)) {
		t.Fatalf("lines %d, cut %d, ingested %d of a line without its end", f.lines, f.cut, f.ingested)
	}
	if lag, _, _ := l.lag(); lag != 0 {
		t.Fatalf("lag %d for a line without its end", lag)
	}
	appendTo(t, path, []byte("\n"))
	h.pass(l)
	if f := l.files[path]; f.lines != 2 || f.cut != 1 || f.ingested != int64(len(before)+len(long)) {
		t.Fatalf("lines %d, cut %d, ingested %d once the line is there", f.lines, f.cut, f.ingested)
	}
}

// A loader stopped between the inserts of a batch with a cut line: the count of the next one is of the lines it finds
// in raw, whichever table the batch did not reach.
func TestLongLineStopped(t *testing.T) {
	keepPiece, keepMax := readPiece, maxLine
	readPiece, maxLine = 1000, 5000
	defer func() { readPiece, maxLine = keepPiece, keepMax }()
	short, long := messageLine("before", "x"), messageLine("look here", strings.Repeat("iVBOR+/0", 2000))
	for _, table := range []string{"files", "raw", "events", "event_lines"} {
		t.Run(table, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			write(t, path, []byte(short+long))
			h.loader(nil)
			appendTo(t, path, []byte(short+long+short))
			stop := make(chan struct{})
			l, paths := h.started(stop)
			h.stopAt(table, stop)
			if err := l.visitAll(paths); err == nil {
				t.Fatal("the loader was not stopped")
			}
			h.fake.set(func(f *fakeCH) { delete(f.fail, table) })
			f := h.loader(nil).files[path]
			got, dup := h.fake.rebuilt(f.id)
			if dup || strings.Count(got, "[cut 16000 bytes]") != 2 || f.lines != 5 || f.cut != 2 || h.fileRow(f.id)[fileCol["cut_lines"]] != "2" {
				t.Fatalf("%d lines, %d cut, files row %q, duplicates %t", f.lines, f.cut, h.fileRow(f.id), dup)
			}
		})
	}
}

// A line as long as the limit is whole, as transcript.Read has it; one a byte longer is cut.
func TestLongLineAtTheLimit(t *testing.T) {
	keepPiece, keepMax := readPiece, maxLine
	defer func() { readPiece, maxLine = keepPiece, keepMax }()
	short, long := messageLine("before", "x"), messageLine("look here", strings.Repeat("iVBOR+/0", 1000))
	for _, piece := range []int{700, 1000, 4096} {
		for over, want := range []int{0, 1} {
			readPiece, maxLine = piece, len(long)-1-over
			h := newHarness(t)
			path := claudePath(h.home)
			write(t, path, []byte(short+long+short))
			if f := h.loader(nil).files[path]; f.cut != want || f.lines != 3 {
				t.Errorf("pieces of %d, a line %d bytes over the limit: %d cut of %d lines, want %d of 3", piece, over, f.cut, f.lines, want)
			}
		}
	}
}

func mustTail(t *testing.T, path string, end int64) uint64 {
	t.Helper()
	sum, ok, err := tailAt(path, end)
	if err != nil || !ok {
		t.Fatalf("tail: %v", err)
	}
	return sum
}
