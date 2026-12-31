package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

var (
	fillRe       = regexp.MustCompile(`^INSERT INTO \w+\.event_lines \(ts, file_id, line, role, raw\) SELECT if\(e\.at = 0, toDateTime64\((\d+), 3, 'UTC'\), e\.at\), .* FROM \w+\.raw `)
	leastLineRe  = regexp.MustCompile(`^SELECT file_id, min\(line\) FROM \w+\.event_lines GROUP BY file_id$`)
	staleLinesRe = regexp.MustCompile(`^DELETE FROM \w+\.event_lines WHERE \((file_id IN \([\d,]+\) AND .*)\) AND file_id IN \(SELECT file_id FROM \w+\.files FINAL WHERE ver = (\d+)\)$`)
	linedRe      = regexp.MustCompile(`^SELECT file_id, uniqExactIf\(line, made\)`)
	rangeRe      = regexp.MustCompile(`\(file_id = (\d+) AND line > (\d+) AND line <= (\d+)\)`)
)

// inRanges reads the condition of fillLines: whether it takes a line of a file.
func inRanges(q string) func(id, line string) bool {
	ranges := map[string][2]int{}
	for _, m := range rangeRe.FindAllStringSubmatch(q, -1) {
		ranges[m[1]] = [2]int{atoi(m[2]), atoi(m[3])}
	}
	return func(id, line string) bool {
		r, ok := ranges[id]
		return ok && atoi(line) > r[0] && atoi(line) <= r[1]
	}
}

// fillRows — the rows the insert of a portion makes of raw and events.
func (f *fakeCH) fillRows(q, now string) [][]string {
	in, allowed := inRanges(q), f.allowed(fenceRe.FindStringSubmatch(q)[1])
	raw := map[[2]string]string{}
	for _, row := range f.rows["raw"] {
		raw[[2]string{row[0], row[1]}] = row[3]
	}
	var out [][]string
	seen := map[[2]string]bool{}
	for _, e := range f.rows["events"] {
		k := [2]string{e[1], e[5]}
		line, ok := raw[k]
		at, err := time.Parse("2006-01-02 15:04:05.000", e[0])
		if err != nil {
			panic(err)
		}
		if at.Unix() == 0 {
			at = time.Unix(int64(atoi(now)), 0)
		}
		if kept, err := retainedByRetentionSQL(q, at, "", ""); err != nil || !kept || !ok || seen[k] || !in(k[0], k[1]) || !allowed[k[0]] {
			continue
		}
		seen[k] = true
		out = append(out, []string{msTime(at), k[0], k[1], e[7], line})
	}
	return out
}

// lined — the lines a file has in event_lines and in events, nil events when it is not filled.
func (f *fakeCH) lined(file []string) (got, want []string) {
	if file[fileCol["el_from"]] != "0" {
		return nil, nil
	}
	want = []string{}
	for table, lines := range map[string]*[]string{"event_lines": &got, "events": &want} {
		line := map[string]int{"event_lines": 2, "events": 5}[table]
		for _, row := range f.rows[table] {
			at, _ := time.Parse("2006-01-02 15:04:05.000", row[0])
			if row[1] == file[0] && (at.Unix() == 0 || at.After(time.Now().Add(-transcript.EventRetention))) {
				*lines = append(*lines, row[line])
			}
		}
		slices.Sort(*lines)
		*lines = slices.Compact(*lines)
	}
	return got, want
}

// linesOf — the event_lines rows of a file as "line role raw", in line order.
func (f *fakeCH) linesOf(id uint64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, row := range f.rows["event_lines"] {
		if row[1] == strconv.FormatUint(id, 10) {
			out = append(out, fmt.Sprintf("%03d %s %s", atoi(row[2]), row[3], row[4]))
		}
	}
	slices.Sort(out)
	return out
}

func (f *fakeCH) elFrom(id uint64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.latestFiles() {
		if row[0] == strconv.FormatUint(id, 10) {
			return row[fileCol["el_from"]]
		}
	}
	return ""
}

// says is a transcript line of a user at an hour before now.
func says(ago time.Duration, text string) string {
	return fmt.Sprintf(`{"type":"user","origin":{"kind":"human"},"timestamp":%q,"message":{"role":"user","content":%q}}`+"\n",
		time.Now().Add(-ago).UTC().Format("2006-01-02T15:04:05.000Z"), text)
}

const lineOfNoEvent = `{"type":"file-history-snapshot","messageId":"m"}` + "\n"

// wantLines fails unless event_lines has just the lines (numbers) of the file, each as the file has it.
func (h *harness) wantLines(id uint64, text string, numbers ...int) {
	h.t.Helper()
	lines := strings.Split(text, "\n")
	var want []string
	for _, n := range numbers {
		want = append(want, fmt.Sprintf("%03d user %s", n, lines[n-1]))
	}
	if got := h.fake.linesOf(id); !slices.Equal(got, want) {
		h.t.Fatalf("event_lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestEventLinesHoldLinesOfEvents(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	text := says(100*24*time.Hour, "expired") + says(3*time.Hour, "one") + lineOfNoEvent + says(time.Hour, "two")
	write(t, path, []byte(text))
	l := h.loader(h.stopOnUnknown())
	id := l.files[path].id
	h.wantLines(id, text, 2, 4)
	if got := h.fake.elFrom(id); got != "0" {
		t.Fatalf("el_from %s of a file loaded whole, want 0", got)
	}
	more := says(time.Minute, "three")
	appendTo(t, path, []byte(more))
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text+more, 2, 4, 5)

	// written anew: the old lines go
	text = says(time.Minute, "other")
	write(t, path, []byte(text))
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text, 1)
}

// keptLines are lines and what event_lines keeps of each.
var keptLines = func() []struct{ line, want string } {
	b64, short := strings.Repeat("Qk9Y+/", 60)+"==", strings.Repeat("Qk9Y", 10)
	path, number := strings.Repeat("/srv/data", 40), strings.Repeat("0123456789", 40)
	cut := func(line string) struct{ line, want string } {
		return struct{ line, want string }{line, strings.ReplaceAll(line, b64, "\x02")}
	}
	kept := func(line string) struct{ line, want string } { return struct{ line, want string }{line, line} }
	return []struct{ line, want string }{
		cut(`{"source":{"type":"base64","data":"` + b64 + `","media_type":"image/png"}}`),
		cut(`{"source":{"type":"base64","media_type":"application/pdf","data":"` + b64 + `"}},{"source":{"type":"base64","media_type":"image/svg+xml","data":"` + b64 + `"}}`),
		cut(`{"file":{"base64":"` + b64 + `","type":"image/png","originalSize":1}}`),
		cut(`{"image_url":"data:image/png;base64,` + b64 + `","detail":"high"}`),
		cut(`{"type":"thinking","thinking":"say \"no\" \\","signature":"` + b64 + `"},{"type":"thinking","thinking":"","signature":"` + b64 + `"}`),
		cut(`{"type":"redacted_thinking","data":"` + b64 + `"}`),
		cut(`{"type":"reasoning","encrypted_content":"` + b64 + `"}`),
		cut(`{"text":"{\"source\": {\"type\": \"base64\", \"media_type\": \"image/png\", \"data\": \"` + b64 + `\"}}"}`),
		cut(`{"text":"{\"thinking\":\"\",\"signature\":\"` + b64 + `\"} {\"encrypted_content\":\"` + b64 + `\"}"}`),

		kept(`{"data":"` + path + `"}`),
		kept(`{"data":"` + number + `","base64":"` + number + `","signature":"` + number + `"}`),
		kept(`{"data":"` + number + `","type":"transfer"}`),
		kept(`{"text":"{\"data\": \"` + number + `\", \"accounts\": []}"}`),
		kept(`{"text":"it says ;base64,` + path + `"}`),
		kept(`{"type":"thinking","thinking":"` + path + `"},{"signature":"` + path + `"}`),
		kept(`{"type":"text","media_type":"image/png","path":"` + path + `"}`),
		kept(`{"text":"data:image/png;base64,` + short + `"}`),
	}
}()

// Of a line only what its fields tell to be base64 goes.
func TestBase64Re(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(base64Re)
	for _, test := range keptLines {
		if got := re.ReplaceAllString(test.line, "${1}${2}\x02${3}"); got != test.want {
			t.Errorf("%s\nkept as %s", test.line, got)
		}
	}
}

// Against a live server: the server cuts out the same.
func TestLiveLineKept(t *testing.T) {
	t.Parallel()
	srv, _ := liveServer(t)
	for _, test := range keptLines {
		got, err := srv.query(context.Background(), "SELECT "+lineKept("'"+strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(test.line)+"'")+" FORMAT RawBLOB", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != test.want {
			t.Errorf("%s\nkept as %s", test.line, got)
		}
	}
}

// unfilled makes the database of h one that a loader without event_lines has written.
func (h *harness) unfilled() {
	h.fake.set(func(f *fakeCH) {
		f.rows["event_lines"], f.tokens["event_lines"] = nil, nil
		for _, row := range f.rows["files"] {
			row[fileCol["el_from"]] = "4294967295"
		}
	})
}

func TestFillEventLinesOfOldLoader(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	text := says(100*24*time.Hour, "expired") + says(3*time.Hour, "one") + lineOfNoEvent + says(time.Hour, "two")
	write(t, path, []byte(text))
	empty := filepath.Join(filepath.Dir(path), "aaaaaaaa-2222-4333-8444-555555555555.jsonl")
	write(t, empty, []byte(lineOfNoEvent))
	expired := filepath.Join(filepath.Dir(path), "bbbbbbbb-2222-4333-8444-555555555555.jsonl")
	write(t, expired, []byte(says(100*24*time.Hour, "expired")))
	files := h.loader(h.stopOnUnknown()).files
	id := files[path].id
	h.unfilled()

	l := h.loader(h.stopOnUnknown())
	if got := h.fake.elFrom(files[expired].id); got != "0" {
		t.Errorf("el_from %s of a file past the retention, want 0 from the start", got)
	}
	more := says(time.Minute, "three")
	appendTo(t, path, []byte(more))
	l.fillAfter = time.Now().Add(time.Hour)
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text+more, 5)
	if got := h.fake.elFrom(id); got != "4" {
		t.Fatalf("el_from %s before the fill, want 4: tl must search raw", got)
	}
	l.fillAfter = time.Time{}
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text+more, 2, 4, 5)
	for _, id := range []uint64{id, files[empty].id} {
		if got := h.fake.elFrom(id); got != "0" {
			t.Fatalf("el_from %s after the fill, want 0", got)
		}
	}
}

// A file loaded again has all its rows from the load: there is nothing left to fill.
func TestLoadedAgainNeedsNoFill(t *testing.T) {
	t.Parallel()
	one, two := says(3*time.Hour, "one"), says(time.Hour, "two")
	for name, again := range map[string]func(l *loader, path string) error{
		"written anew":    func(l *loader, path string) error { write(t, path, []byte(two+one)); return nil },
		"events reloaded": func(l *loader, path string) error { return l.reloadEvents(l.files[path], "test") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			write(t, path, []byte(one+two))
			id := h.loader(h.stopOnUnknown()).files[path].id
			h.unfilled()
			l := h.loader(h.stopOnUnknown())
			l.fillAfter = time.Now().Add(time.Hour)
			if err := again(l, path); err != nil {
				t.Fatal(err)
			}
			if err := l.pass(true); err != nil {
				t.Fatal(err)
			}
			if got, lines := h.fake.elFrom(id), h.fake.linesOf(id); got != "0" || len(lines) != 2 {
				t.Fatalf("el_from %s, want 0; rows %q, want 2", got, lines)
			}
		})
	}
}

// A file of several portions is searched in raw until the last of them.
func TestFillOfBigFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	text := says(3*time.Hour, "one") + says(2*time.Hour, "two") + says(time.Hour, "three")
	write(t, path, []byte(text))
	id := h.loader(h.stopOnUnknown()).files[path].id
	h.unfilled()
	l := h.loader(h.stopOnUnknown())
	l.files[path].ingested *= fillBytes // a line is more than a portion
	for i, lines := range [][]int{{3}, {2, 3}, {1, 2, 3}} {
		if err := l.fillEventLines(time.Nanosecond); err != nil {
			t.Fatal(err)
		}
		h.wantLines(id, text, lines...)
		if got, want := h.fake.elFrom(id), strconv.Itoa(2-i); got != want {
			t.Fatalf("el_from %s after portion %d, want %s", got, i+1, want)
		}
	}
}

// A loader stopped between the rows of a portion and their files rows makes the portion again, without the first rows.
func TestFillStoppedBeforeFilesRows(t *testing.T) {
	h := newHarness(t)
	path := claudePath(h.home)
	text := says(3*time.Hour, "one") + says(time.Hour, "two")
	write(t, path, []byte(text))
	id := h.loader(h.stopOnUnknown()).files[path].id
	h.unfilled()

	stop := make(chan struct{})
	l := h.loader(stop)
	h.fake.set(func(f *fakeCH) { f.fail["files"] = 1 << 20 })
	l.backoff = time.Millisecond
	done := make(chan error)
	go func() { done <- l.fillEventLines(fillBudget) }()
	for h.fake.triedFailing("files") == 0 {
		time.Sleep(time.Millisecond)
	}
	close(stop)
	if err := <-done; err == nil {
		t.Fatal("the fill went on after the stop")
	}
	h.wantLines(id, text, 1, 2)
	if got := h.fake.elFrom(id); got == "0" {
		t.Fatal("the file counts as filled without its files row")
	}
	h.fake.set(func(f *fakeCH) { f.fail["files"] = 0 })

	h.loader(h.stopOnUnknown())
	h.wantLines(id, text)
	late := h.fake.overdueDelete
	if late == "" {
		t.Fatal("no delete of the rows of the first portion")
	}
	if err := h.loader(h.stopOnUnknown()).pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text, 1, 2)

	// the server runs the delete of the loader before this one again, late
	if _, err := h.srv.query(context.Background(), late, time.Minute); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text, 1, 2)
}

// passWithin fails when a pass of l takes longer: one held by the server never ends.
func passWithin(t *testing.T, l *loader, want error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- l.pass(true) }()
	select {
	case err := <-done:
		if !errors.Is(err, want) {
			t.Fatalf("pass: %v, want %v", err, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pass waits for the portion")
	}
}

// A stop does not wait for the portion the server works at. What the server makes of it afterwards goes at the start.
func TestStopInPortion(t *testing.T) {
	h := newHarness(t)
	path := claudePath(h.home)
	text := says(3*time.Hour, "one") + says(time.Hour, "two")
	write(t, path, []byte(text))
	id := h.loader(h.stopOnUnknown()).files[path].id
	h.unfilled()

	stop := make(chan struct{})
	l := h.loader(stop)
	p := h.fake.pauseNext("event_lines")
	go func() {
		select {
		case <-p.arrived:
			close(stop)
		case <-t.Context().Done():
		}
	}()
	passWithin(t, l, errStopped)
	close(p.release)
	for len(h.fake.linesOf(id)) == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := h.loader(h.stopOnUnknown()).pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text, 1, 2)
}

// The new lines do not wait for a portion the server is slow with, nor does it leave rows when it is made again.
func TestSlowPortion(t *testing.T) {
	limit := fillLimit
	fillLimit = 100 * time.Millisecond
	defer func() { fillLimit = limit }()
	for name, late := range map[string]bool{"never made": false, "made with the answer lost": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			text := says(3*time.Hour, "one") + says(time.Hour, "two")
			write(t, path, []byte(text))
			id := h.loader(h.stopOnUnknown()).files[path].id
			h.unfilled()
			l := h.loader(h.stopOnUnknown())
			if late {
				h.fake.set(func(f *fakeCH) { f.lose["event_lines"] = 1 })
				passWithin(t, l, nil)
			} else {
				p := h.fake.pauseNext("event_lines")
				passWithin(t, l, nil)
				close(p.release) // the server goes on with an insert whose client is gone, unless it is killed
				for start, cancelled := time.Now(), 0; cancelled == 0; time.Sleep(time.Millisecond) {
					if time.Since(start) > 5*time.Second {
						t.Fatal("the server makes the portion after the loader has given it up")
					}
					h.fake.set(func(f *fakeCH) { cancelled = f.cancelled })
				}
			}
			h.wantLines(id, text)
			more := says(time.Minute, "three")
			appendTo(t, path, []byte(more))
			passWithin(t, l, nil)
			h.wantLines(id, text+more, 3)
			l.now = func() time.Time { return time.Now().Add(2 * fillPause) }
			passWithin(t, l, nil)
			h.wantLines(id, text+more, 1, 2, 3)
			if got := h.fake.elFrom(id); got != "0" {
				t.Fatalf("el_from %s, want 0", got)
			}
		})
	}
}

// A file with a line that takes longer than a portion of many files may is made at the first try.
func TestSlowFile(t *testing.T) {
	limit := fillLimit
	fillLimit = 100 * time.Millisecond
	defer func() { fillLimit = limit }()
	h := newHarness(t)
	path := claudePath(h.home)
	text := says(2*time.Hour, "one") + says(time.Hour, "two")
	write(t, path, []byte(text))
	id := h.loader(h.stopOnUnknown()).files[path].id
	h.unfilled()
	l := h.loader(h.stopOnUnknown())
	p := h.fake.pauseNext("event_lines")
	time.AfterFunc(3*fillLimit, func() { close(p.release) })
	passWithin(t, l, nil)
	h.wantLines(id, text, 1, 2)
	if got := h.fake.elFrom(id); got != "0" {
		t.Fatalf("el_from %s, want 0", got)
	}
}

// A line the server never gets past keeps no other file from being filled, and of its own file only the lines before.
func TestBadLineFillsAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	texts := map[string]string{}
	for i := range 9 {
		path := filepath.Join(filepath.Dir(claudePath(h.home)), fmt.Sprintf("aaaaaaa%d-2222-4333-8444-555555555555.jsonl", i))
		texts[path] = says(time.Duration(9-i)*time.Hour, "one") + says(time.Minute, "two")
		if i == 4 {
			texts[path] = says(3*time.Hour, "one") + says(2*time.Hour, "poison") + says(time.Hour, "three")
		}
		write(t, path, []byte(texts[path]))
	}
	files := h.loader(h.stopOnUnknown()).files
	h.unfilled()
	h.fake.set(func(f *fakeCH) { f.badLine = "poison" })
	l := h.loader(h.stopOnUnknown())
	start := time.Now()
	tried := func(until time.Duration) int {
		for at := time.Duration(0); at < until; at += fillPause {
			l.now = func() time.Time { return start.Add(at) }
			was := h.fake.triedFailing("event_lines")
			for range 2 {
				if err := l.pass(true); err != nil {
					t.Fatal(err)
				}
			}
			if n := h.fake.triedFailing("event_lines") - was; n > 1 {
				t.Fatalf("%d portions failed without a pause between them", n)
			}
		}
		start = start.Add(until)
		return h.fake.triedFailing("event_lines")
	}
	n := tried(10 * fillPause)
	for path, text := range texts {
		id := files[path].id
		if bad := strings.Contains(text, "poison"); bad != (h.fake.elFrom(id) != "0") {
			t.Fatalf("el_from %s of a file, a bad line in it: %t", h.fake.elFrom(id), bad)
		} else if !bad {
			h.wantLines(id, text, 1, 2)
		}
	}
	if n = tried(10*time.Hour) - n; n < 10 || n > 40 {
		t.Errorf("the bad file was tried %d times in 10 hours, want about one an hour", n)
	}
	h.fake.set(func(f *fakeCH) { f.badLine = "" })
	tried(2 * time.Hour)
	for path, text := range texts {
		if bad := strings.Contains(text, "poison"); bad {
			h.wantLines(files[path].id, text, 1, 2, 3)
			if f := l.files[path]; f.fillFails != 0 {
				t.Errorf("%d failures of the file remembered after its portion is made", f.fillFails)
			}
		}
	}
}

// A bad file of several portions leaves the queue too, though a part of it was still to be taken from there.
func TestBadBigFileFillsAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bad := claudePath(h.home)
	write(t, bad, []byte(says(3*time.Hour, "one")+says(time.Hour, "poison")))
	good := filepath.Join(filepath.Dir(bad), "aaaaaaa1-2222-4333-8444-555555555555.jsonl")
	text := says(2*time.Hour, "two")
	write(t, good, []byte(text))
	files := h.loader(h.stopOnUnknown()).files
	h.unfilled()
	h.fake.set(func(f *fakeCH) { f.badLine = "poison" })
	l := h.loader(h.stopOnUnknown())
	l.files[bad].ingested *= fillBytes // a line is more than a portion
	l.fill = []*file{l.files[bad], l.files[good]}
	start := time.Now()
	for i := range 600 {
		l.now = func() time.Time { return start.Add(time.Duration(i) * fillPause) }
		if err := l.fillEventLines(time.Nanosecond); err != nil {
			t.Fatal(err)
		}
	}
	h.wantLines(files[good].id, text, 1)
	if n := h.fake.triedFailing("event_lines"); n < 10 || n > 20 {
		t.Errorf("the bad file was tried %d times in 10 hours, want about one an hour", n)
	}
}

// Each failure of a file on its own halves what is taken of it, down to a line.
func TestPortionOfFailedFile(t *testing.T) {
	t.Parallel()
	for fails, want := range []uint32{9, 5, 3, 2, 1, 1} {
		f := &file{id: 1, lines: 16, evLines: 16, elFrom: 16, ingested: 2*fillBytes - 16, fillFails: fails}
		if _, from := takePortion(&[]*file{f}); f.elFrom-from[0] != want {
			t.Errorf("%d lines after %d failures, want %d", f.elFrom-from[0], fails, want)
		}
	}
}

// The new lines come in while the server refuses the fill, and the fill waits before it asks again.
func TestFillRefusedDoesNotHoldLoad(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	text := says(3*time.Hour, "one")
	write(t, path, []byte(text))
	id := h.loader(h.stopOnUnknown()).files[path].id
	h.unfilled()

	l := h.loader(h.stopOnUnknown())
	h.fake.set(func(f *fakeCH) { f.refuse["event_lines"] = 1 })
	for i := range 2 {
		if err := l.pass(true); err != nil {
			t.Fatal(err)
		}
		if n := h.fake.triedFailing("event_lines"); n != 1 {
			t.Fatalf("pass %d: %d portions sent, want one", i+1, n)
		}
	}
	more := says(time.Minute, "two")
	appendTo(t, path, []byte(more))
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text+more, 2)
	l.now = func() time.Time { return time.Now().Add(2 * fillPause) }
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	h.wantLines(id, text+more, 1, 2)
}

// A big file is filled from its end, a portion at a time, and counts as filled after the last one.
func TestPortions(t *testing.T) {
	t.Parallel()
	big := &file{id: 1, lines: 100, evLines: 100, elFrom: 90, ingested: fillBytes * 2}
	small := &file{id: 2, lines: 10, evLines: 10, elFrom: 10, ingested: 1000}
	anew := &file{id: 3}
	half := &file{id: 4, lines: 100, evLines: 100, elFrom: 100, ingested: fillBytes * 7 / 10}
	other := &file{id: 5, lines: 100, evLines: 100, elFrom: 100, ingested: fillBytes * 7 / 10}
	l := &loader{fill: []*file{anew, small, big, small, half, other}}
	covered := map[uint64]uint32{1: 90, 2: 10, 4: 100, 5: 100}
	for i := 0; len(l.fill) > 0; i++ {
		files, from := l.portion()
		if len(files) == 0 || i > 10 {
			t.Fatalf("portion %d: %d files", i+1, len(files))
		}
		size := int64(0)
		for j, f := range files {
			if f.elFrom != covered[f.id] {
				t.Fatalf("portion %d takes file %d from line %d, want %d", i+1, f.id, f.elFrom, covered[f.id])
			}
			size += int64(f.elFrom-from[j]) * f.ingested / int64(f.lines)
			covered[f.id], f.elFrom = from[j], from[j]
		}
		if size > fillBytes+fillBytes/40 {
			t.Fatalf("portion %d of %d bytes, want up to %d", i+1, size, fillBytes)
		}
	}
	if covered[1]+covered[2]+covered[4]+covered[5] != 0 {
		t.Fatalf("lines not filled: %v", covered)
	}
}
