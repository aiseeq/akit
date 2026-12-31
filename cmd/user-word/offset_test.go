package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// An assistant record carries its timestamp after a long content: the first 4 KiB of such a line hold no stamp.
// The search of the start offset must not skip such records as if they were before the target.
func TestTranscriptOffsetKeepsRecordsWithLateStamp(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	var b strings.Builder
	offsets := map[int]int64{}
	stamp := func(i int) string { return base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano) }
	for i := range 400 {
		offsets[i] = int64(b.Len())
		if i%10 == 0 {
			fmt.Fprintf(&b, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"word %d"}}`+"\n", stamp(i), i)
			continue
		}
		fmt.Fprintf(&b, `{"message":{"role":"assistant","content":[{"type":"text","text":%q}]},"type":"assistant","timestamp":%q}`+"\n",
			strings.Repeat("x", 6000), stamp(i))
	}
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	size := int64(b.Len())
	ordered, samples, err := transcriptChronological(f, size)
	if err != nil || !ordered {
		t.Fatalf("chronological: %v %v", ordered, err)
	}
	for _, target := range []int{10, 40, 150, 390} {
		got, err := transcriptOffset(f, size, base.Add(time.Duration(target)*time.Minute), samples)
		if err != nil {
			t.Fatal(err)
		}
		if got > offsets[max(0, target-15)] {
			t.Errorf("target record %d: start %d is past the records stamped within the slack before it", target, got)
		}
		if got < offsets[max(0, target-25)] {
			t.Errorf("target record %d: start %d is more than 25 records before it", target, got)
		}
	}
}

// Long user records stamp after their content too; when no record up to the upper bound has a stamp in its first
// bytes, the search keeps them: one of them may be the quote.
func TestTranscriptOffsetKeepsUnstampedRunUpToBound(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	stamp := func(i int) string { return base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano) }
	var b strings.Builder
	offsets := map[int]int64{}
	fmt.Fprintf(&b, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"start"}}`+"\n", stamp(0))
	for i := 1; i <= 30; i++ {
		offsets[i] = int64(b.Len())
		fmt.Fprintf(&b, `{"type":"user","message":{"role":"user","content":%q},"timestamp":%q}`+"\n", strings.Repeat("y", 6000), stamp(i))
	}
	bound := int64(b.Len())
	fmt.Fprintf(&b, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"end"}}`+"\n", stamp(31))
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	samples := []transcriptSample{{offset: 0, stamp: base}, {offset: bound, stamp: base.Add(31 * time.Minute)}}
	got, err := transcriptOffset(f, int64(b.Len()), base.Add(25*time.Minute), samples)
	if err != nil {
		t.Fatal(err)
	}
	if got > offsets[10] {
		t.Fatalf("start %d is past record 10 at %d, the first one within the slack before the target", got, offsets[10])
	}
}

// A short record without a stamp has no stamp of its own, even when the next record's stamp is in the same read.
func TestTranscriptRecordFromStampsOnlyItsRecord(t *testing.T) {
	t.Parallel()
	data := `{"type":"mode","mode":"normal"}` + "\n" + `{"type":"user","timestamp":"2026-03-01T00:00:00Z"}` + "\n"
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	first := int64(strings.IndexByte(data, '\n') + 1)
	stamp, end, err := transcriptRecordFrom(f, 0, int64(len(data)))
	if err != nil || !stamp.IsZero() || end != first {
		t.Fatalf("first record: %v %d %v", stamp, end, err)
	}
	stamp, end, err = transcriptRecordFrom(f, first, int64(len(data)))
	if err != nil || !stamp.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) || end != int64(len(data)) {
		t.Fatalf("second record: %v %d %v", stamp, end, err)
	}
}

// Records with pictures stamp after their content, and several may stand in a row, service records without any stamp
// among them. A probe that lands in such a run takes the stamp of the first record after it: a transcript held to be
// out of order is read whole.
func TestTranscriptChronologicalSkipsUnstampedRun(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	stamp := func(i int) string { return base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano) }
	stamped := func(i int) string { return human(stamp(i), fmt.Sprintf("word %d", i)) + "\n" }
	build := func(after int) string {
		var b strings.Builder
		for i := range 100 {
			b.WriteString(stamped(i))
		}
		for i := range 30 {
			fmt.Fprintf(&b, `{"type":"user","message":{"role":"user","content":%q},"timestamp":%q}`+"\n", strings.Repeat("y", 6000), stamp(100+i))
			b.WriteString(`{"type":"summary","summary":"no stamp"}` + "\n")
		}
		for i := range 2000 {
			b.WriteString(stamped(after + i))
		}
		return b.String()
	}
	for _, tc := range []struct {
		name  string
		after int
		want  bool
	}{{"in order", 130, true}, {"out of order after the run", -5000, false}} {
		data := build(tc.after)
		ordered, samples, err := transcriptChronological(strings.NewReader(data), int64(len(data)))
		if err != nil || ordered != tc.want {
			t.Errorf("%s: ordered %v, %v; want %v", tc.name, ordered, err, tc.want)
		}
		for _, s := range samples {
			if got, _, err := transcriptRecordFrom(strings.NewReader(data), s.offset, int64(len(data))); err != nil || !got.Equal(s.stamp) {
				t.Errorf("%s: the record at %d is stamped %s, the sample says %s (%v)", tc.name, s.offset, got, s.stamp, err)
			}
		}
	}
}

// What the probes cannot tell is read whole: a run without stamps longer than a probe looks at, with a quote out of
// order behind it, and a stamp that does not parse.
func TestBriefUnknownOrderReadsWhole(t *testing.T) {
	quote := human("2026-10-30T10:00:00Z", "Склад считаем по четвергам")
	first := human("2026-10-28T10:00:00Z", "начало")
	late := human("2026-10-31T10:00:00Z", "позже")
	unstamped := fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":%q}]},"timestamp":"2026-10-28T11:00:00Z"}`, strings.Repeat("x", 6000))
	repeat := func(s string, n int) []string { return strings.Split(strings.Repeat(s+"\n", n-1)+s, "\n") }
	for name, lines := range map[string][]string{
		"a long run without stamps": slices.Concat([]string{first}, repeat(`{"type":"summary","summary":"no stamp"}`, 20000), []string{late, quote}),
		"a stamp that does not parse": slices.Concat([]string{first}, repeat(unstamped, 60),
			[]string{`{"type":"progress","timestamp":"bad"}`}, []string{quote}, repeat(unstamped, 60)),
	} {
		t.Run(name, func(t *testing.T) {
			e := testEnv(t)
			writeTranscript(t, e.home, "-home-order", "0de40000-0000", lines...)
			brief := writeBrief(t, t.TempDir(), "Пользователь 30.10: «Склад считаем по четвергам»\n")
			code, out := briefRun(t, e, brief, "--until", "2026-10-30 17:00")
			if code != 0 {
				t.Errorf("code %d", code)
			}
			mustHave(t, name, out, "1 found")
		})
	}
}

// The two readers of a record tell the same of it, wherever in it the search lands.
func TestTranscriptRecordAtStampsOnlyItsRecord(t *testing.T) {
	t.Parallel()
	stamped := `{"type":"user","timestamp":"2026-03-01T00:00:00Z"}` + "\n"
	for name, data := range map[string]string{
		"short":                `{"type":"mode","mode":"normal"}` + "\n" + stamped,
		"stamp past the head":  `{"text":"` + strings.Repeat("a", 5000) + `","timestamp":"2026-03-02T00:00:00Z"}` + "\n" + stamped,
		"longer than one read": `{"text":"` + strings.Repeat("a", 200_000) + `"}` + "\n" + stamped,
		"no line end":          stamped + `{"type":"mode"}`,
	} {
		f := strings.NewReader(data)
		size := int64(len(data))
		first := int64(strings.IndexByte(data, '\n') + 1)
		for start, end := range map[int64]int64{0: first, first: size} {
			wantStamp, wantEnd, err := transcriptRecordFrom(f, start, size)
			if err != nil || wantEnd != end {
				t.Fatalf("%s: record at %d ends at %d, %v; want %d", name, start, wantEnd, err, end)
			}
			for _, offset := range []int64{start, start + 1, (start + end) / 2, end - 1} {
				pos, stamp, got, err := transcriptRecordAt(f, offset, size)
				if err != nil || pos != start || got != end || !stamp.Equal(wantStamp) {
					t.Errorf("%s: at %d: record %d..%d of %v, %v; want %d..%d of %v", name, offset, pos, got, stamp, err, start, end, wantStamp)
				}
			}
		}
	}
}

// A file grows while it is read. Every reader of a record answers for the size it was given, whatever is written since:
// else the search by the stamps would see one record as two.
func TestTranscriptReadersStopAtTheSize(t *testing.T) {
	t.Parallel()
	record := `{"type":"user","timestamp":"2026-03-01T00:00:00Z"}` + "\n"
	f := strings.NewReader(strings.Repeat(record, 2))
	whole := int64(len(record))
	for _, size := range []int64{1, 14, whole - 1, whole, whole + 1, whole + 14, 2 * whole} {
		for start := int64(0); start < size; start += whole {
			fromStamp, fromEnd, err := transcriptRecordFrom(f, start, size)
			if err != nil {
				t.Fatal(err)
			}
			pos, stamp, end, err := transcriptRecordAt(f, start, size)
			if err != nil || pos != start || end != fromEnd || !stamp.Equal(fromStamp) {
				t.Errorf("size %d: at %d..%d %v, from %d..%d %v, %v", size, pos, end, stamp, start, fromEnd, fromStamp, err)
			}
			if want := min(start+whole, size); end != want || stamp.IsZero() != (want < start+whole-3) {
				t.Errorf("size %d: record at %d ends at %d with %v, want %d", size, start, end, stamp, want)
			}
		}
	}
}

// placesRead keeps where each read began.
type placesRead struct {
	*strings.Reader
	at []int64
}

func (r *placesRead) ReadAt(p []byte, at int64) (int, error) {
	r.at = append(r.at, at)
	return r.Reader.ReadAt(p, at)
}

// The search probes large files, so the end of a long record is looked for where the first read stopped.
func TestTranscriptRecordAtReadsNothingTwice(t *testing.T) {
	t.Parallel()
	data := `{"text":"` + strings.Repeat("a", 200_000) + `"}` + "\n"
	f := &placesRead{Reader: strings.NewReader(data)}
	if _, _, end, err := transcriptRecordAt(f, 0, int64(len(data))); err != nil || end != int64(len(data)) {
		t.Fatalf("end %d, %v; want %d", end, err, len(data))
	}
	if len(f.at) < 2 || f.at[1] != transcriptRecordReadBuffer || len(f.at) > 5 {
		t.Errorf("reads began at %v", f.at)
	}
}
