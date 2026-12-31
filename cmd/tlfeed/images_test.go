package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

// picture is the base64 of n bytes that begin like an image of the format.
func picture(format string, n int) string {
	data := make([]byte, n)
	src := rand.NewChaCha8([32]byte{byte(n)})
	_, _ = src.Read(data)
	copy(data, map[string]string{"png": "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR", "jpeg": "\xff\xd8\xff"}[format])
	return base64.StdEncoding.EncodeToString(data)
}

func TestImageNotes(t *testing.T) {
	t.Parallel()
	for format, c := range map[string]struct{ note, re string }{"png": {notePNG, pngImage}, "jpeg": {noteJPEG, jpegImage}} {
		data, err := base64.StdEncoding.DecodeString(c.note)
		if err != nil {
			t.Fatal(err)
		}
		if im, got, err := image.Decode(bytes.NewReader(data)); err != nil || got != format || im.Bounds().Dx() != 208 {
			t.Errorf("%s: %s %v", format, got, err)
		}
		re := regexp.MustCompile(c.re)
		for text, want := range map[string]bool{
			`"` + picture(format, 3000) + `"`:                                  true,
			`"data:image/` + format + `;base64,` + picture(format, 3001) + `"`: true,
			`"` + c.note + `"`: false,
			`"data:image/` + format + `;base64,` + c.note + `"`:                       false,
			`"the start of it: ` + picture(format, 3000) + `"`:                        false,
			`"` + base64.StdEncoding.EncodeToString(make([]byte, 3000)) + `"`:         false,
			`"` + strings.Replace(picture(format, 3000), "A", " ", 1)[:900] + ` ..."`: false,
		} {
			if re.MatchString(text) != want {
				t.Errorf("%s: %.60s… of %d bytes: match %t", format, text, len(text), !want)
			}
		}
	}
}

// Rows of raw are deleted only after a mutation that cuts images: they would wait for it.
func TestPurgeEndsImageCut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	data := sample(t, "claude.jsonl")
	write(t, path, data)
	l := h.loader(nil)
	h.pass(l)
	write(t, path, data[:len(data)/2])
	h.pass(l)
	stop := slices.Index(h.fake.statements, stopImageCut(l.cfg.db))
	del := slices.IndexFunc(h.fake.statements, func(q string) bool {
		return strings.Contains(q, ".raw WHERE file_id") && strings.HasPrefix(q, "DELETE")
	})
	if stop < 0 || del < stop {
		t.Errorf("the cut is ended by statement %d, rows go by %d", stop, del)
	}
}

// cutServer answers an imageCutter: two transcripts, too big for one look, and a line to cut in the second.
type cutServer struct {
	mu   sync.Mutex
	asks []string
	fail func(q string) bool
	hang string // no answer to a statement with it
}

func (c *cutServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q := r.URL.Query().Get("query")
	if q == "" {
		q = string(body)
	} else {
		q += "\n" + string(body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks = append(c.asks, q)
	if c.hang != "" && strings.Contains(q, c.hang) {
		c.mu.Unlock()
		<-r.Context().Done()
		c.mu.Lock()
		return
	}
	switch {
	case c.fail != nil && c.fail(q):
		http.Error(w, "Code: 241. DB::Exception: memory limit exceeded", http.StatusInternalServerError)
	case strings.HasPrefix(q, "SELECT file_id, path"):
		fmt.Fprintf(w, "1\t/gone/1\t%d\n2\t/gone/2\t%[1]d\n", cutLookBytes)
	case strings.HasPrefix(q, "SELECT file_id, line") && strings.Contains(q, "IN (2)"):
		fmt.Fprint(w, "2\t7\t9000\t100\n")
	case strings.HasPrefix(q, "SELECT f.file_id"):
		fmt.Fprintf(w, "2\t/gone/2\t%d\t%d\n", cutLookBytes, cutLeast)
	}
}

// count tells how many statements began with start since the last call.
func (c *cutServer) count(starts ...string) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]int, len(starts))
	for _, q := range c.asks {
		for i, start := range starts {
			if strings.HasPrefix(q, start) {
				out[i]++
			}
		}
	}
	c.asks = nil
	return out
}

func newCutter(t *testing.T) (*cutServer, *imageCutter, *strings.Builder) {
	t.Helper()
	f := &cutServer{}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	srv, err := newServer(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	log := &strings.Builder{}
	return f, &imageCutter{srv: srv, db: "tq", home: t.TempDir(), after: time.Hour, logf: func(format string, args ...any) { fmt.Fprintf(log, format+"\n", args...) }}, log
}

// One run a night, from two to six; one that failed is tried again in an hour.
func TestImageCutNights(t *testing.T) {
	t.Parallel()
	f, c, log := newCutter(t)
	night := time.Date(2026, 12, 30, 0, 0, 0, 0, time.Local)
	for _, step := range []struct {
		at    time.Duration
		fails time.Duration // after so long
		runs  int
	}{
		{at: 1*time.Hour + 59*time.Minute},
		{at: 2 * time.Hour, runs: 1},
		{at: 2*time.Hour + 10*time.Minute},
		{at: 5*time.Hour + 59*time.Minute},
		{at: 26 * time.Hour, runs: 1, fails: time.Hour},
		{at: 27*time.Hour + 50*time.Minute},
		{at: 28 * time.Hour, runs: 1},
		{at: 29 * time.Hour},
		{at: 54 * time.Hour},
		{at: 77 * time.Hour, runs: 1},
	} {
		now := night.Add(step.at)
		c.now = func() time.Time { return now }
		f.fail = func(string) bool {
			now = night.Add(step.at + step.fails)
			return step.fails > 0
		}
		c.tick(t.Context())
		if got := f.count("SELECT f.file_id")[0]; got != step.runs {
			t.Errorf("at %s: %d runs, want %d", step.at, got, step.runs)
		}
	}
	if got := log.String(); strings.Count(got, "memory limit exceeded") != 2 || strings.Count(got, "cut images: 1 transcripts") != 3 {
		t.Errorf("the log:\n%s", got)
	}
}

// A look the server has no memory for does not keep the others, nor the cut, for another night; and a mutation it cannot
// do is ended.
func TestImageCutFailures(t *testing.T) {
	t.Parallel()
	starts := []string{"SELECT file_id, line", "INSERT INTO tq.image_cuts (", "ALTER TABLE tq.raw UPDATE", "INSERT INTO tq.image_cuts SELECT", "KILL MUTATION"}
	for name, test := range map[string]struct {
		fail string
		want []int
		says string
	}{
		"none":     {"nothing", []int{2, 2, 1, 1, 0}, ""},
		"a look":   {"raw WHERE file_id IN (1)", []int{2, 1, 1, 1, 0}, "look for them: 1 of 2 failed, the first: "},
		"the cut":  {"ALTER TABLE", []int{2, 2, 1, 0, 1}, "memory limit exceeded"},
		"the list": {"SELECT file_id, path", []int{0, 0, 1, 1, 0}, "look for them: "},
	} {
		f, c, _ := newCutter(t)
		c.now = time.Now
		f.fail = func(q string) bool { return strings.Contains(q, test.fail) }
		err := c.run(t.Context())
		if (err == nil) != (test.says == "") || err != nil && !strings.Contains(err.Error(), test.says) {
			t.Errorf("%s: error %v, want %q", name, err, test.says)
		}
		if got := f.count(starts...); !slices.Equal(got, test.want) {
			t.Errorf("%s: %v statements, want %v of %q", name, got, test.want, starts)
		}
	}
}

// A look that got no answer in its time is the last one of the night; what earlier nights found is still cut.
func TestImageCutHungServer(t *testing.T) {
	t.Parallel()
	f, c, _ := newCutter(t)
	c.now, c.wait, f.hang = time.Now, time.Second, "raw WHERE file_id IN (1)"
	if err := c.run(t.Context()); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "look for them: 1 of 1 failed") {
		t.Errorf("error %v, want the time over at the first look", err)
	}
	if got := f.count("SELECT file_id, line", "ALTER TABLE tq.raw UPDATE"); !slices.Equal(got, []int{1, 1}) {
		t.Errorf("%v looks and cuts, want one of each", got)
	}
}

// The loader starts it beside its passes and ends it when it stops.
func TestFollowCutsImages(t *testing.T) {
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, sample(t, "claude.jsonl"))
	f := &cutServer{}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("query"), "image_cuts") {
			f.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "image_cuts") {
			r.Body = io.NopCloser(bytes.NewReader(body))
			f.ServeHTTP(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.fake.ServeHTTP(w, r)
	}))
	defer front.Close()
	srv, err := newServer(front.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, after := range []time.Duration{0, time.Hour} {
		h.fake.set(func(f *fakeCH) { f.allowUnknown = true }) // the look into raw
		stop := make(chan struct{})
		l := newLoader(config{home: h.home, db: "tq", tick: time.Millisecond, idle: time.Hour, sweep: time.Hour, rescan: time.Hour, batch: 32 << 20, cutImages: after},
			srv, stop, &lockedLog{}, newStatus(""))
		l.dirs.w = noWatch{}
		l.now = func() time.Time { return time.Date(2026, 12, 30, 3, 0, 0, 0, time.Local) }
		done := make(chan error, 1)
		go func() { done <- l.follow() }()
		if after > 0 {
			waitFor(t, "a cut", func() bool { return f.count("SELECT f.file_id")[0] > 0 })
		} else {
			for range 2 { // passes, begun after it would have
				before := len(h.fake.sentTo("raw"))
				appendTo(t, path, sample(t, "claude.jsonl"))
				waitFor(t, "a pass", func() bool { return len(h.fake.sentTo("raw")) > before })
			}
		}
		close(stop)
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, errStopped) {
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("the loader does not stop")
		}
		if got := f.count("SELECT")[0]; after == 0 && got > 0 {
			t.Errorf("%d statements without --cut-images", got)
		}
	}
}

// Against a live server: which images are cut, when, and that a transcript is as good after it.
func TestLiveImageCut(t *testing.T) {
	t.Parallel()
	srv, db := liveServer(t)
	defer func(least int64, files int) { cutLeast, cutLookFiles = least, files }(cutLeast, cutLookFiles)
	cutLeast, cutLookFiles = 1, 1
	h := &harness{t: t, home: t.TempDir()}
	now := time.Now().UTC().Truncate(time.Second)
	stamp := now.Add(-20 * 24 * time.Hour).Format(time.RFC3339)
	png, jpeg := picture("png", 6000), picture("jpeg", 5001)
	source := func(kind, data string) string {
		return `{"type":"image","source":{"type":"base64","media_type":"image/` + kind + `","data":"` + data + `"}}`
	}
	head := `{"type":"%s","timestamp":"` + stamp + `","sessionId":"` + testSession + `","uuid":"u%d","message":`
	line := func(kind string, n int, rest string) string { return fmt.Sprintf(head, kind, n) + rest }
	result := func(images string) string {
		return `{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"kept word \"` + "é" + `\""},` + images + `]}]}`
	}
	lines := []string{
		line("user", 1, result(source("png", png)+`,`+source("jpeg", jpeg))+`,"toolUseResult":{"type":"image","file":{"base64":"`+png+`","type":"image/png"}}}`),
		line("api-request-blob", 2, result(source("jpeg", jpeg))+`}`),
		line("user", 3, `{"role":"user","content":[{"type":"text","text":"look"},`+source("png", png)+`]}}`),
		line("user", 4, `{"role":"user","content":[`+source("png", png)+`,{"type":"tool_result","tool_use_id":"t2","content":[`+source("png", png)+`]}]}}`),
		line("assistant", 5, `{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"`+strings.Repeat("iVBORw0KGgo", 200)+`"}]}}`),
		line("user", 6, `{"role":"user","content":"look"},"file":{"base64":"`+png+`"}}`),
		line("user", 7, result(source("png", png))+`}`),
		line("user", 8, `{"role":"user","content":"ok"}}`), // so short that the loader knows the file by the line before too
	}
	cutLines := []int{0, 1}
	codex := []string{
		`{"timestamp":"` + stamp + `","type":"session_meta","payload":{"id":"01a172ac-0000-7000-8000-000000000001","cwd":"/x"}}`,
		`{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c","output":[{"type":"input_image","image_url":"data:image/png;base64,` + png + `"}]}}`,
		`{"timestamp":"` + stamp + `","ordinal":9,"type":"compacted","payload":{"replacement_history":[{"type":"input_image","image_url":"data:image/jpeg;base64,` + jpeg + `"}]}}`,
		`{"timestamp":"` + stamp + `","type":"other","kept":["` + png + `"]}`,
		`{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"the end` + strings.Repeat(".", transcriptdb.TailBytes) + `"}]}}`,
	}
	path := claudePath(h.home)
	name := filepath.Join("sessions", "2026", "10", "25", "rollout-2026-10-25T10-47-55-01a172ac-0000-7000-8000-00000000000")
	rollout := filepath.Join(h.home, ".local", "state", "worker", "job1", "codex", name+"1.jsonl")
	external := filepath.Join(h.home, ".codex", name+"2.jsonl")
	old := now.Add(-10 * 24 * time.Hour)
	put := func(path string, lines []string) {
		t.Helper()
		write(t, path, []byte(strings.Join(lines, "\n")+"\n"))
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	put(path, lines)
	put(rollout, codex)
	put(external, codex)
	h.liveLoader(srv, db)
	client, err := transcriptdb.New(srv.base, db)
	if err != nil {
		t.Fatal(err)
	}
	stored := func(path string) []string {
		t.Helper()
		files, err := client.FilesByPath(t.Context(), path)
		if err != nil || len(files) != 1 {
			t.Fatalf("%s: %d files, %v", path, len(files), err)
		}
		r, err := client.OpenRaw(t.Context(), files[0])
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	c := imageCutter{srv: srv, db: db, home: h.home, after: 7 * 24 * time.Hour, held: filepath.Join(h.home, "held"), now: func() time.Time { return now },
		logf: func(format string, args ...any) { fmt.Fprintf(&h.log, format+"\n", args...) }}
	run := func() (mutations string) {
		t.Helper()
		now = now.Add(time.Minute)
		if err := c.run(t.Context()); err != nil {
			t.Fatal(err)
		}
		return scalar(t, srv, "SELECT count() FROM system.mutations WHERE database = '"+db+"' AND command LIKE '%image_cuts%'")
	}
	remove := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	}

	if got := run(); got != "0" {
		t.Fatalf("%s cuts with the files on the disk", got)
	}
	inTrash := filepath.Join(c.held, "20261225", strings.TrimPrefix(path, h.home))
	put(inTrash, lines)
	remove(path, rollout, external)
	c.after = 11 * 24 * time.Hour
	if got := run(); got != "0" {
		t.Fatalf("%s cuts of transcripts written to 10 days ago", got)
	}
	c.after = 7 * 24 * time.Hour
	if got := run(); got != "1" || !slices.Equal(stored(path), lines) {
		t.Fatalf("%s cuts, and a held transcript stays as it was: %t", got, slices.Equal(stored(path), lines))
	}
	remove(inTrash)
	if got := run(); got != "2" {
		t.Fatalf("%s cuts", got)
	}
	check := func(path string, was []string, cut ...int) {
		t.Helper()
		got := stored(path)
		if len(got) != len(was) {
			t.Fatalf("%s: %d lines, want %d", path, len(got), len(was))
		}
		for i := range was {
			want := was[i]
			if slices.Contains(cut, i) {
				want = strings.NewReplacer(png, notePNG, jpeg, noteJPEG).Replace(want)
				want += strings.Repeat(" ", len(was[i])-len(want))
			}
			if got[i] != want || !json.Valid([]byte(got[i])) {
				t.Errorf("%s: line %d\n%.300s\nwant\n%.300s", path, i+1, got[i], want)
			}
		}
	}
	check(path, lines, cutLines...)
	check(rollout, codex, 1, 2)
	check(external, codex)
	if got := run(); got != "2" {
		t.Fatalf("%s cuts after a run with nothing new", got)
	}

	// Back on the disk as the database holds it, the loader knows it and goes on with it.
	counts := func() string {
		return scalar(t, srv, "SELECT (SELECT count() FROM "+db+".files FINAL), count(), uniqExact(file_id, line) FROM "+db+".raw") + " " +
			scalar(t, srv, "SELECT count(), uniqExact(file_id, line, seq) FROM "+db+".events")
	}
	before, back := counts(), stored(path)
	for _, p := range []string{path, rollout, external} {
		write(t, p, []byte(strings.Join(stored(p), "\n")+"\n"))
	}
	h.liveLoader(srv, db)
	if after := counts(); after != before {
		t.Fatalf("files, lines and events %s, then %s", before, after)
	}
	verifyAll(t, srv, db, h.home)
	last := line("user", 10, `{"role":"user","content":"go on`+strings.Repeat(".", transcriptdb.TailBytes)+`"}}`)
	more := append(slices.Clone(back), line("user", 9, result(source("png", png))+`}`), last)
	put(path, more)
	h.liveLoader(srv, db)
	remove(path)
	if got := run(); got != "3" {
		t.Fatalf("%s cuts after the session went on", got)
	}
	check(path, more, len(lines)-2, len(lines))
	if got := scalar(t, srv, "SELECT countIf(length(raw) + off + 1 != next) FROM (SELECT raw, off, leadInFrame(off, 1, off + length(raw) + 1) OVER "+
		"(PARTITION BY file_id ORDER BY line ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) AS next FROM "+db+".raw)"); got != "0" {
		t.Errorf("%s lines do not end where the next one begins", got)
	}

	cutLeast = 1 << 40
	more = append(stored(path), line("user", 11, result(source("png", png))+`}`), last)
	put(path, more)
	h.liveLoader(srv, db)
	remove(path)
	if got := run(); got != "3" {
		t.Errorf("%s cuts, the last one of too few lines", got)
	}
	cutLeast = 1
	more = append(more, last)
	put(path, more)
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	h.liveLoader(srv, db)
	remove(path)
	if got := run(); got != "3" {
		t.Errorf("%s cuts, the last one of a transcript that has grown since the look at it", got)
	}
	check(path, more)

	exec := func(q string, args ...any) {
		t.Helper()
		if err := srv.post(t.Context(), fmt.Sprintf(q, args...), nil, url.Values{"async_insert": {"0"}}, nil, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	// A line that is not to be cut stays, whatever the table says: the mutation looks again.
	exec("INSERT INTO %s.image_cuts SELECT file_id, ingested, [3, 6], 9999, 0, %d FROM %[1]s.files FINAL WHERE path = %[3]s", db, now.Add(time.Hour).UnixMilli(), transcriptdb.Quote(path))
	if got := run(); got != "4" {
		t.Errorf("%s cuts, the last one of lines the table names", got)
	}
	check(path, more)
	// A transcript being loaded is not looked at.
	exec("INSERT INTO %s.files SELECT * REPLACE (1 AS dirty, ver + 1 AS ver) FROM %[1]s.files FINAL WHERE path = %s", db, transcriptdb.Quote(path))
	exec("TRUNCATE TABLE %s.image_cuts", db)
	remove(rollout)
	c.after = -time.Hour
	if got := run(); got != "4" || scalar(t, srv, "SELECT groupArray(path) FROM "+db+".files FINAL WHERE file_id IN (SELECT file_id FROM "+db+".image_cuts)") != "['"+rollout+"']" {
		t.Errorf("%s cuts; a transcript being loaded was looked at, or the other one was not", got)
	}

	exec("ALTER TABLE %s.raw UPDATE raw = toString(throwIf(length(raw) > 0)) WHERE 1", db)
	exec("ALTER TABLE %s.raw UPDATE raw = toString(throwIf(length(raw) > 0)) WHERE file_id IN (SELECT file_id FROM %[1]s.image_cuts)", db)
	exec("%s", stopImageCut(db))
	if got := scalar(t, srv, "SELECT count(), countIf(command LIKE '%image_cuts%') FROM system.mutations WHERE NOT is_done AND database = '"+db+"'"); got != "1\t0" {
		t.Errorf("mutations left, and those of images: %s", got)
	}
	exec("KILL MUTATION WHERE database = '%s' SYNC", db)
}
