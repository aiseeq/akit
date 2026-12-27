package main

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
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
	defer func(part, batch int) { spillPart, listBatch = part, batch }(spillPart, listBatch)
	listBatch = 2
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

// The list puts and prints the events as sortHits and report do with those held whole.
func TestStoredListPrintsAsHits(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	list := storedList{byName: map[string]uint32{}}
	res := result{files: 3, linkIDs: map[string]string{}}
	for _, path := range []string{"/b.jsonl", "/c.jsonl", "/a.jsonl"} { // not in the order of the paths
		list.sources = append(list.sources, source{Path: path, ID: path})
		res.linkIDs[path] = strings.Trim(path, "/")
	}
	var hits []sortedHit
	for i := range 3000 {
		row := storedRow{ms: int64(rnd.IntN(4)) * 1000, seq: uint64(rnd.IntN(3)), off: uint64(rnd.IntN(3)), line: uint32(rnd.IntN(3)), source: uint32(rnd.IntN(3)),
			role: list.name(string(transcript.Roles[rnd.IntN(len(transcript.Roles))])), who: list.name("who"), subtype: list.name(strconv.Itoa(rnd.IntN(2))),
			part: list.name(strconv.Itoa(rnd.IntN(3)))}
		list.add(row)
		text := strconv.Itoa(i)
		if err := list.setText(i, text); err != nil {
			t.Fatal(err)
		}
		h := sortedHit{hit: list.hit(&row), seq: row.seq, off: row.off, part: list.names[row.part], rank: list.rank(&row)}
		h.ev.Text, h.ev.Subtype = text, list.names[row.subtype]
		hits = append(hits, h)
	}
	list.sort()
	sortHits(hits)
	held := res
	for _, h := range hits {
		held.hits = append(held.hits, h.hit)
	}
	res.list = &list
	for _, limit := range []int{0, 1, 2999, 5000} {
		var got, want strings.Builder
		opts := options{max: limit, width: 100}
		if code, err := report(res, opts, env{}, &got); code != 0 || err != nil {
			t.Fatal(code, err)
		}
		if code, err := report(held, opts, env{}, &want); code != 0 || err != nil {
			t.Fatal(code, err)
		}
		if got.String() != want.String() {
			t.Errorf("--max %d: the listings differ", limit)
		}
		if !slices.EqualFunc(slices.Collect(res.shownHits(opts)), slices.Collect(held.shownHits(opts)), func(a, b *hit) bool { return a.src == b.src && a.ev.Line == b.ev.Line }) {
			t.Errorf("--max %d: the shown events differ", limit)
		}
	}
}

// A dump goes out in parts, not held whole a second time.
func TestDumpGoesOutInParts(t *testing.T) {
	defer func(part int) { heldPart = part }(heldPart)
	heldPart = 1
	list := storedList{byName: map[string]uint32{}, sources: []source{{Path: "/a.jsonl", ID: "a"}}}
	for i := range 5 {
		list.add(storedRow{ms: int64(i), role: list.name("user"), who: list.name(""), subtype: list.name("")})
		if err := list.setText(i, "word"); err != nil {
			t.Fatal(err)
		}
	}
	list.sort()
	var out bytes.Buffer
	held := heldOutput{w: &out}
	if code, err := report(result{list: &list}, options{width: 100}, env{}, &held); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	if held.Len() > 0 || strings.Count(out.String(), " word\n") != 5 {
		t.Errorf("%d bytes held, written %q", held.Len(), out.String())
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

// A listing of many events reads the last of them alone and counts the rest; one of few takes them with their texts.
func TestLongWindowReadsTheLastEvents(t *testing.T) {
	defer func(many uint64, common int) { manyLines, commonFound = many, common }(manyLines, commonFound)
	commonFound = 1 // a search would leave the events before the last days uncounted
	e := fakeHome(t)
	var rows []string
	for i := range 6 {
		at := e.now.Add(time.Duration(i-10) * time.Hour)
		if i < 3 {
			at = at.AddDate(0, 0, -40)
		}
		rows = append(rows, workRecord(t, "user", at, fmt.Sprintf("word %d", i), "human"))
	}
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000971", rows...)
	ch := newFakeCH(t, []string{path}, map[string]int{})
	e.serve(t, ch)
	for _, minimum := range []uint64{1, 1000} {
		manyLines = minimum
		ch.eventSQL = nil
		_, whole, _ := runTL(t, e, "--all", "--since", "60d", "--max", "0")
		code, out, stderr := runTL(t, e, "--all", "--since", "60d", "--max", "2")
		all := listed(whole)
		if code != 0 || len(all) != 6 || !slices.Equal(listed(out), all[4:]) || !strings.Contains(out, "; 4 earlier not shown (") {
			t.Errorf("%d %q %q of %q", code, out, stderr, whole)
		}
		if got := strings.Contains(ch.eventSQL[1], "LIMIT {last:UInt32}"); got != (minimum == 1) {
			t.Errorf("many lines are %d: the last events alone: %t", minimum, got)
		}
	}
}

// The texts are cut while the answer is read, so a listing without a limit may take longer than another query.
func TestDumpOutlastsAQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slotEnv(t, 1)
		serveInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(dbQueryTimeout * 3 / 2)
			fmt.Fprintln(w, "7\t1\t0\t1000\tuser\t\t\tword\t0\tall\t0")
		}))
		file := &dbFile{id: 7, path: "/a.jsonl", lines: 1, evLines: 1}
		d := dbPath{c: slotClient(t), ctx: withDBTimeout(t.Context(), dbQueryTimeout), opts: options{width: 100},
			files: map[string]*dbFile{file.path: file}, filesByID: map[uint64]*dbFile{7: file}}
		var list storedList
		err := d.listRows(&list, []uint64{7}, []string{"claude"}, map[uint64]stored{7: {src: source{Path: file.path}, file: file}})
		if err != nil || list.total != 1 {
			t.Fatalf("%d events, %v", list.total, err)
		}
	})
}
