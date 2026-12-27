package main

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

// An answer of the database that breaks off must not pass for a listing: nothing on stdout, a nonzero code.
func TestDumpOfABrokenOffAnswer(t *testing.T) {
	for _, args := range [][]string{{"--all", "--max", "0"}, {"--all", "--grep", "а", "--max", "100001"}} {
		e, paths, unloaded := dbCorpus(t)
		ch := newFakeCH(t, paths, unloaded)
		e.serve(t, ch)
		if code, out, stderr := runTL(t, e, args...); code != 0 || strings.Count(out, "\n") < 4 {
			t.Fatalf("%q before the break: %d %q %q", args, code, out, stderr)
		}
		ch.breakOff = "events"
		if code, out, stderr := runTL(t, e, args...); code == 0 || out != "" || !strings.Contains(stderr, "refused: database") {
			t.Errorf("%q: %d %q %q", args, code, out, stderr)
		}
	}
}

// The texts of a dump that do not fit in memory go to a file: the listing is the same, and so is one whose limit is
// larger than the events found.
func TestDumpFromTheFile(t *testing.T) {
	defer func(part int) { spillPart = part }(spillPart)
	e, paths, unloaded := dbCorpus(t)
	e.serve(t, newFakeCH(t, paths, unloaded))
	form := []string{"--all", "--role", "all", "--max"}
	_, want, _ := runTL(t, e, append(slices.Clone(form), "99999")...) // held in memory as events
	if strings.Count(want, "\n") < 6 {
		t.Fatalf("a short listing: %q", want)
	}
	for _, spillPart = range []int{1, 100, 4 << 20} {
		for _, limit := range []string{"0", "100001"} {
			if code, out, stderr := runTL(t, e, append(slices.Clone(form), limit)...); code != 0 || out != want {
				t.Errorf("part %d, --max %s: %d %q %q, want %q", spillPart, limit, code, out, stderr, want)
			}
		}
	}
}

func TestListsAll(t *testing.T) {
	for _, tc := range []struct {
		opts options
		want bool
	}{
		{options{max: 0}, true}, {options{max: maxLast + 1}, true}, {options{max: 0, grep: "x"}, true}, {options{max: maxLast}, false},
		{options{usage: true}, false}, {options{context: 1}, false}, {options{around: 1}, false},
	} {
		if got := (&dbPath{opts: tc.opts}).listsAll(); got != tc.want {
			t.Errorf("%+v: %v", tc.opts, got)
		}
	}
}

func TestSpill(t *testing.T) {
	defer func(part int) { spillPart = part }(spillPart)
	spillPart = 10
	var s spill
	var at []int64
	texts := []string{"four", "", "longer than a part", "x", "ten bytes!", "last"}
	for _, text := range texts {
		pos, err := s.add(text)
		if err != nil {
			t.Fatal(err)
		}
		at = append(at, pos)
	}
	if s.file == nil {
		t.Fatal("nothing went to the file")
	}
	for i, text := range texts {
		if got, err := s.read(at[i], len(text)); err != nil || got != text {
			t.Errorf("%q: %q, %v", text, got, err)
		}
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.read(at[0], 4); err == nil {
		t.Error("a text of a closed file was read")
	}
}

// A whole answer is written as it comes, masked like one written at the end, wherever the writes part its lines.
func TestHeldOutput(t *testing.T) {
	defer func(part int) { heldPart = part }(heldPart)
	heldPart = 200
	var lines strings.Builder
	for i := range 60 {
		fmt.Fprintf(&lines, "line %d password=hunter%d tail\n", i, i)
	}
	text := lines.String() + "the last one"
	var want, got bytes.Buffer
	if err := writeMasked(&want, text); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(want.String(), "hunter") {
		t.Fatal("the mask does not know the sample")
	}
	held := heldOutput{w: &got}
	for i, piece := range slices.Collect(slices.Chunk([]byte(text), 7)) {
		if _, err := held.Write(piece); err != nil {
			t.Fatal(err)
		}
		if held.whole = i >= 100; !held.whole && got.Len() > 0 {
			t.Fatal("written before the answer is whole")
		}
	}
	if held.Len() > heldPart {
		t.Errorf("%d bytes held", held.Len())
	}
	if err := writeMasked(&got, held.String()); err != nil || got.String() != want.String() {
		t.Errorf("%q, %v", got.String(), err)
	}
	pr, pw := io.Pipe()
	_ = pr.Close()
	broken := heldOutput{w: pw, whole: true}
	if _, err := broken.Write([]byte(text)); err == nil || broken.err == nil {
		t.Error("a failed write is not told")
	}
}
