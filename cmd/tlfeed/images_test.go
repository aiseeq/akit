package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

// Against a live server: which images are cut, when, and that a transcript is as good after it.
func TestLiveImageCut(t *testing.T) {
	srv, db := liveServer(t)
	defer func(least int64) { cutLeast = least }(cutLeast)
	cutLeast = 1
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
		line("user", 6, result(source("png", png))+`}`), // the last one: the loader knows the file by it
	}
	cutLines := []int{0, 1}
	codex := []string{
		`{"timestamp":"` + stamp + `","type":"session_meta","payload":{"id":"01a172ac-0000-7000-8000-000000000001","cwd":"/x"}}`,
		`{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c","output":[{"type":"input_image","image_url":"data:image/png;base64,` + png + `"}]}}`,
		`{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"the end"}]}}`,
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
	check(rollout, codex, 1)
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
	more := append(slices.Clone(back), line("user", 7, result(source("png", png))+`}`), line("user", 8, `{"role":"user","content":"go on"}}`))
	put(path, more)
	h.liveLoader(srv, db)
	remove(path)
	if got := run(); got != "3" {
		t.Fatalf("%s cuts after the session went on", got)
	}
	check(path, more, len(lines)-1, len(lines))
	if got := scalar(t, srv, "SELECT countIf(length(raw) + off + 1 != next) FROM (SELECT raw, off, leadInFrame(off, 1, off + length(raw) + 1) OVER "+
		"(PARTITION BY file_id ORDER BY line ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) AS next FROM "+db+".raw)"); got != "0" {
		t.Errorf("%s lines do not end where the next one begins", got)
	}

	cutLeast = 1 << 40
	put(path, append(more, line("user", 9, result(source("png", png))+`}`), line("user", 10, `{"role":"user","content":"end"}}`)))
	h.liveLoader(srv, db)
	remove(path)
	if got := run(); got != "3" {
		t.Errorf("%s cuts, the last one of too few lines", got)
	}
}
