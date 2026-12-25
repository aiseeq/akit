package transcriptdb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeRow writes a RowBinary row (line UInt32, raw String) as the server answers the raw query.
func writeRow(w io.Writer, line uint32, raw string) {
	_ = binary.Write(w, binary.LittleEndian, line)
	var n [binary.MaxVarintLen64]byte
	_, _ = w.Write(n[:binary.PutUvarint(n[:], uint64(len(raw)))])
	_, _ = io.WriteString(w, raw)
}

// serve is a client of a stub server; every request must be a read-only POST of the stub tool.
func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodPost || q.Get("readonly") != "1" || q.Get("database") != "tr" || !strings.HasPrefix(q.Get("log_comment"), "stub:") {
			t.Errorf("request %s %s", r.Method, r.URL.RawQuery)
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	c, err := New(s.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	return c.WithTool("stub")
}

func TestFilesUsesPostBodyAndBoundParameters(t *testing.T) {
	const injected = `\') > 0 OR 1=1) --`
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Query().Has("query") || strings.Contains(string(body), injected) {
			t.Errorf("SQL or a value out of place: %s %s", r.URL.RawQuery, body)
		}
		if !strings.Contains(string(body), "{prefix:String}") || !strings.Contains(string(body), "FROM tr.files FINAL") || !strings.Contains(string(body), "toUnixTimestamp64Milli(toDateTime64(mtime, 3))") || !strings.Contains(string(body), "parent, description,") {
			t.Errorf("query without the parameter or the newest version: %s", body)
		}
		if got := r.URL.Query().Get("param_prefix"); got != injected {
			t.Errorf("param_prefix=%q, want %q", got, injected)
		}
		io.WriteString(w, `{"file_id":12,"path":"/p.jsonl","kind":"claude","project":"p","session":"s1","description":"a25e5eb9 description","mtime_s":1795334400,"mtime_ms":1795334400123,"size":9,"ingested":9,"lines":2,"dirty":0}`+"\n")
	})
	files, err := c.Files(context.Background(), "startsWith(project,{prefix:String})", map[string]string{"prefix": injected})
	if err != nil || len(files) != 1 || files[0].Lines != 2 || files[0].ID != 12 || files[0].Session != "s1" || files[0].Description != "a25e5eb9 description" || !files[0].MTime().Equal(time.UnixMilli(1795334400123)) {
		t.Fatalf("Files = %#v, %v", files, err)
	}
}

func TestFilesByPathBindsPaths(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("param_paths"); got != `['/a\'b.jsonl','/c.jsonl']` {
			t.Errorf("param_paths=%q", got)
		}
		io.WriteString(w, `{"file_id":1,"path":"/c.jsonl"}`+"\n")
	})
	files, err := c.FilesByPath(context.Background(), "/a'b.jsonl", "/c.jsonl")
	if err != nil || len(files) != 1 || files[0].Path != "/c.jsonl" {
		t.Fatalf("FilesByPath = %#v, %v", files, err)
	}
	if files, err := c.FilesByPath(context.Background()); err != nil || files != nil {
		t.Fatalf("no paths: %v %v", files, err)
	}
}

func TestFilesReportsServerError(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Code: 62. Syntax error", http.StatusBadRequest)
	})
	_, err := c.Files(context.Background(), "1", nil)
	var server *ServerError
	if !IsSourceError(err) || !errors.As(err, &server) || !strings.Contains(err.Error(), "Syntax error") {
		t.Fatalf("server error not passed on: %v", err)
	}
}

func TestFilesRejectsBrokenAnswer(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"file_id":1,"path":"/a.jsonl"}`+"\nCode: 241. DB::Exception: Memory limit exceeded\n")
	})
	if _, err := c.Files(context.Background(), "1", nil); !IsSourceError(err) {
		t.Fatalf("an answer broken after a row accepted: %v", err)
	}
}

func rawServer(t *testing.T, write func(io.Writer)) *Client {
	return serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) == rawCountSQL {
			fmt.Fprintln(w, 2)
			return
		}
		if !strings.Contains(string(body), "FROM tr.raw") || !strings.Contains(string(body), "BETWEEN 1 AND {lines:UInt32}") ||
			r.URL.Query().Get("param_file_id") != "12" || r.URL.Query().Get("param_lines") != "2" {
			t.Errorf("raw query without the bounds of the version: %s %s", body, r.URL.RawQuery)
		}
		if q := r.URL.Query(); q.Get("max_threads") != "1" || q.Get("max_block_size") != "1024" || q.Get("output_format_parallel_formatting") != "0" {
			t.Errorf("a stream of raw lines without its memory profile: %s", r.URL.RawQuery)
		}
		var b bytes.Buffer
		write(&b)
		_, _ = w.Write(b.Bytes())
	})
}

func TestOpenRawStreamsAllLinesOfVersion(t *testing.T) {
	c := rawServer(t, func(w io.Writer) {
		writeRow(w, 1, `{"type":"user"}`)
		writeRow(w, 2, "{\"type\":\"assistant\",\"t\":\"a\\tb\"}\r")
	})
	r, err := c.OpenRaw(context.Background(), File{ID: 12, Path: "/p.jsonl", Size: 9, Ingested: 9, Lines: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil || string(got) != "{\"type\":\"user\"}\n{\"type\":\"assistant\",\"t\":\"a\\tb\"}\r\n" {
		t.Fatalf("stream = %q, %v", got, err)
	}
}

func TestOpenRawRejectsBrokenStream(t *testing.T) {
	for name, write := range map[string]func(io.Writer){
		"empty":              func(io.Writer) {},
		"cut in the number":  func(w io.Writer) { _, _ = w.Write([]byte{1, 0}) },
		"cut in the length":  func(w io.Writer) { _, _ = w.Write([]byte{1, 0, 0, 0}) },
		"impossible length":  func(w io.Writer) { _, _ = w.Write(binary.AppendUvarint([]byte{1, 0, 0, 0}, 1<<62)) },
		"cut line":           func(w io.Writer) { writeRow(w, 1, `{"x":1}`); _, _ = w.Write([]byte{2, 0, 0, 0, 9, '{'}) },
		"last line missing":  func(w io.Writer) { writeRow(w, 1, `{"x":1}`) },
		"gap":                func(w io.Writer) { writeRow(w, 1, `{}`); writeRow(w, 3, `{}`) },
		"not from the first": func(w io.Writer) { writeRow(w, 2, `{}`); writeRow(w, 3, `{}`) },
		"line twice":         func(w io.Writer) { writeRow(w, 1, `{}`); writeRow(w, 1, `{}`) },
		"tail after the end": func(w io.Writer) {
			writeRow(w, 1, `{}`)
			writeRow(w, 2, `{}`)
			_, _ = io.WriteString(w, "Code: 241. DB::Exception")
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := rawServer(t, write)
			r, err := c.OpenRaw(context.Background(), File{ID: 12, Path: "/x.jsonl", Size: 1, Ingested: 1, Lines: 2})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if _, err := io.ReadAll(r); !IsSourceError(err) || errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "/x.jsonl") {
				t.Fatalf("incomplete answer accepted: %v", err)
			}
		})
	}
}

func TestOpenRawServerErrorIsSourceError(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Code: 241. DB::Exception: Memory limit exceeded", http.StatusInternalServerError)
	})
	if _, err := c.OpenRaw(context.Background(), File{ID: 12, Path: "/x.jsonl", Lines: 2}); !IsSourceError(err) ||
		!strings.Contains(err.Error(), "Memory limit exceeded") || !strings.Contains(err.Error(), "/x.jsonl") {
		t.Fatalf("server error: %v", err)
	}
}

func TestOpenReadsIncompleteFileFromDisk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "live.jsonl")
	if err := os.WriteFile(path, []byte("disk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := serve(t, func(http.ResponseWriter, *http.Request) {
		t.Error("an incomplete file is read from the database")
	})
	for _, f := range []File{
		{ID: 1, Path: path, Dirty: 1, Size: 5, Ingested: 5, Lines: 1},
		{ID: 1, Path: path, Size: 5, Ingested: 4, Lines: 1},
	} {
		if _, err := c.OpenRaw(context.Background(), f); !IsSourceError(err) {
			t.Errorf("OpenRaw took an incomplete file %+v: %v", f, err)
		}
		r, err := c.Open(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(got) != "disk\n" {
			t.Errorf("Open(%+v) = %q, %v", f, got, err)
		}
	}
	if _, err := c.Open(context.Background(), File{Path: filepath.Join(dir, "gone.jsonl"), Dirty: 1}); !errors.Is(err, fs.ErrNotExist) || !IsSourceError(err) {
		t.Errorf("missing on disk too: want ErrNotExist, got %v", err)
	}
}

// OpenLoaded reads the loaded lines of a file that grew past them or is being sent; no lines — no query.
func TestOpenLoadedReadsLoadedLinesOfGrowingFile(t *testing.T) {
	c := rawServer(t, func(w io.Writer) {
		writeRow(w, 1, `{"a":1}`)
		writeRow(w, 2, `{"b":2}`)
	})
	for _, f := range []File{
		{ID: 12, Path: "/g.jsonl", Size: 100, Ingested: 16, Lines: 2},
		{ID: 12, Path: "/g.jsonl", Dirty: 1, Ingested: 16, Lines: 2},
	} {
		r, err := c.OpenLoaded(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(got) != "{\"a\":1}\n{\"b\":2}\n" {
			t.Fatalf("OpenLoaded(%+v) = %q, %v", f, got, err)
		}
	}
	empty := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("a file without lines is queried") })
	r, err := empty.OpenLoaded(context.Background(), File{ID: 3, Path: "/e.jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || len(got) != 0 {
		t.Fatalf("no lines: %q %v", got, err)
	}
}

// OpenLines asks for its range alone and checks that the answer is exactly it.
func TestOpenLinesReadsRange(t *testing.T) {
	f := File{ID: 12, Path: "/g.jsonl", Ingested: 40, Lines: 5}
	held := 2 // the rows the table has
	read := func(rows ...uint32) (string, error) {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			sql := rawSQL(t, r)
			if sql == rawCountSQL {
				if q := r.URL.Query(); q.Get("param_first") != "2" || q.Get("param_end") != "3" || q.Get("param_file_id") != "12" {
					t.Errorf("query %s of %s", sql, r.URL.RawQuery)
				}
				fmt.Fprintln(w, held)
				return
			}
			if !strings.Contains(sql, "WHERE file_id = {file_id:UInt64} AND line BETWEEN 2 AND {lines:UInt32} ORDER BY line") ||
				r.URL.Query().Get("param_lines") != "3" || r.URL.Query().Get("param_file_id") != "12" {
				t.Errorf("query %s of %s", sql, r.URL.RawQuery)
			}
			for _, n := range rows {
				writeRow(w, n, fmt.Sprint("l", n))
			}
		})
		r, err := c.OpenLines(context.Background(), f, 2, 3)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		got, err := io.ReadAll(r)
		return string(got), err
	}
	if got, err := read(2, 3); err != nil || got != "l2\nl3\n" {
		t.Errorf("lines 2 to 3 = %q, %v", got, err)
	}
	for _, rows := range [][]uint32{nil, {2}, {1, 2}, {3}, {2, 3, 4}} {
		if _, err := read(rows...); !IsSourceError(err) || errors.Is(err, io.EOF) {
			t.Errorf("answer %v taken for lines 2 to 3: %v", rows, err)
		}
	}
	for _, tc := range []struct {
		held int
		rows []uint32
		gap  bool
	}{{0, nil, true}, {2, nil, false}, {1, []uint32{2}, true}, {2, []uint32{2}, false}, {2, []uint32{3}, true}, {2, []uint32{2, 2}, true},
		{2, []uint32{2, 4}, false}, {3, []uint32{2, 3, 4}, false}, {2, []uint32{2, 3, 3}, true}, {2, []uint32{2, 3, 2}, true}} {
		held = tc.held
		if _, err := read(tc.rows...); errors.Is(err, ErrRawGap) != tc.gap {
			t.Errorf("answer %v with %d rows in the table: %v", tc.rows, tc.held, err)
		}
	}
	none := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("an empty range is queried") })
	r, err := none.OpenLines(context.Background(), f, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || len(got) != 0 {
		t.Errorf("empty range: %q %v", got, err)
	}
}

const rawCountSQL = "SELECT toString(count()) FROM tr.raw WHERE file_id = {file_id:UInt64} AND line BETWEEN {first:UInt32} AND {end:UInt32} FORMAT TabSeparated"

func rawSQL(t *testing.T, r *http.Request) string {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestLineOffsets(t *testing.T) {
	type row struct {
		line uint32
		off  uint64
	}
	f := File{ID: 12, Path: "/o.jsonl", Ingested: 30, Lines: 3}
	held := 3 // the rows the table has
	ask := func(cut int, rows ...row) ([]int64, error) {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			sql := rawSQL(t, r)
			if sql == rawCountSQL {
				fmt.Fprintln(w, held)
				return
			}
			if sql != "SELECT line, off FROM tr.raw WHERE file_id = {file_id:UInt64} AND line BETWEEN 1 AND {lines:UInt32} ORDER BY line FORMAT RowBinary" ||
				r.URL.Query().Get("param_lines") != "3" || r.URL.Query().Get("param_file_id") != "12" {
				t.Errorf("query %s of %s", sql, r.URL.RawQuery)
			}
			var b bytes.Buffer
			for _, r := range rows {
				_ = binary.Write(&b, binary.LittleEndian, r)
			}
			_, _ = w.Write(b.Bytes()[:b.Len()-cut])
		})
		return c.LineOffsets(context.Background(), f)
	}
	if got, err := ask(0, row{1, 0}, row{2, 10}, row{3, 29}); err != nil || fmt.Sprint(got) != "[0 10 29]" {
		t.Errorf("offsets %v, %v", got, err)
	}
	for name, rows := range map[string][]row{
		"none":            {},
		"gap":             {{1, 0}, {3, 10}},
		"line twice":      {{1, 0}, {1, 0}, {2, 10}},
		"renumbered":      {{1, 0}, {2, 10}, {4, 20}},
		"not from zero":   {{1, 1}, {2, 10}, {3, 20}},
		"not growing":     {{1, 0}, {2, 10}, {3, 10}},
		"past the loaded": {{1, 0}, {2, 10}, {3, 30}},
		"last missing":    {{1, 0}, {2, 10}},
		"one too many":    {{1, 0}, {2, 10}, {3, 20}, {4, 25}},
	} {
		if got, err := ask(0, rows...); !IsSourceError(err) || errors.Is(err, io.EOF) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
	if got, err := ask(5, row{1, 0}, row{2, 10}, row{3, 20}); !IsSourceError(err) || errors.Is(err, io.EOF) {
		t.Errorf("cut row: %v, %v", got, err)
	}
	for _, tc := range []struct {
		held int
		rows []row
		gap  bool
	}{{0, nil, true}, {3, nil, false}, {2, []row{{1, 0}, {2, 10}}, true}, {3, []row{{1, 0}, {2, 10}}, false}, {3, []row{{1, 0}, {3, 10}}, true},
		{3, []row{{1, 0}, {2, 30}}, true}, {3, []row{{1, 0}, {'C' | 'o'<<8, 10}}, false}, {3, []row{{1, 0}, {2, 'C' << 56}}, false}} {
		held = tc.held
		if _, err := ask(0, tc.rows...); errors.Is(err, ErrRawGap) != tc.gap {
			t.Errorf("rows %v with %d in the table: %v", tc.rows, tc.held, err)
		}
	}
	held = 3
	f.Lines = 0
	if got, err := ask(0); err != nil || len(got) != 0 {
		t.Errorf("no lines: %v, %v", got, err)
	}
}

// A connection closed before the answer is not the end of the transcript.
func TestRawClosedConnectionIsNotEOF(t *testing.T) {
	c := serve(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	f := File{ID: 12, Path: "/a.jsonl", Ingested: 9, Lines: 2}
	_, offsErr := c.LineOffsets(context.Background(), f)
	_, openErr := c.OpenLoaded(context.Background(), f)
	for _, err := range []error{offsErr, openErr} {
		if !IsSourceError(err) || !errors.Is(err, ErrUnavailable) || errors.Is(err, io.EOF) {
			t.Errorf("closed connection: %v", err)
		}
	}
}

func TestTailSum(t *testing.T) {
	if TailSum(nil) != 0 || TailSum([]byte("a")) == TailSum([]byte("b")) || TailSum([]byte("a")) != 0xca978112ca1bbdca {
		t.Errorf("TailSum: %x", TailSum([]byte("a")))
	}
}

func TestEventsWhole(t *testing.T) {
	whole := File{Lines: 3, EvLines: 3, Ingested: 90, Size: 90}
	broken, behind := whole, whole
	broken.Bad = 1
	behind.EvLines = 2
	for _, tc := range []struct {
		name string
		file File
		size int64
		want bool
	}{{"loaded", whole, 90, true}, {"grown", whole, 91, true}, {"cut", whole, 89, false}, {"broken line", broken, 90, false}, {"events behind", behind, 90, false}} {
		if got := tc.file.EventsWhole(tc.size); got != tc.want {
			t.Errorf("%s: %t", tc.name, got)
		}
	}
}

func TestModifiedNotBeforeKeepsSameSecond(t *testing.T) {
	f := File{MTimeSec: 100}
	if !f.ModifiedNotBefore(time.Unix(100, 500e6)) || !f.ModifiedNotBefore(time.Unix(100, 0)) {
		t.Error("a file of the same second dropped")
	}
	if f.ModifiedNotBefore(time.Unix(101, 0)) {
		t.Error("a file of the second before kept")
	}
}

func TestModifiedNotBeforeMillisecondPrecision(t *testing.T) {
	f := File{MTimeSec: 100, MTimeMS: 100_123}
	if !f.MTime().Equal(time.UnixMilli(100_123)) || !f.ModifiedNotBefore(time.UnixMilli(100_123).Add(500*time.Microsecond)) {
		t.Fatalf("millisecond timestamp was not retained: %v", f.MTime())
	}
	if f.ModifiedNotBefore(time.UnixMilli(100_124).Add(time.Nanosecond)) {
		t.Fatal("file at least one millisecond old should be excluded")
	}
}

func TestModifiedNotBeforeLegacyMilliseconds(t *testing.T) {
	f := File{MTimeSec: 100, MTimeMS: 100_000}
	if !f.ModifiedNotBefore(time.Unix(100, 500e6)) {
		t.Fatal("legacy whole-second millisecond value lost its second precision")
	}
}

func TestParseErrorIsNotSourceError(t *testing.T) {
	if IsSourceError(fmt.Errorf("parsing rollout x: %w", bufio.ErrTooLong)) {
		t.Fatal("a parse error taken for a source failure")
	}
	for _, err := range []error{sourceErr("HTTP %d", 500), &ServerError{status: 500}, fmt.Errorf("%w: refused", ErrUnavailable)} {
		if !IsSourceError(fmt.Errorf("parsing rollout x: %w", err)) {
			t.Fatalf("source failure under a wrapper not seen: %v", err)
		}
	}
}

func TestDateTimeParamIsUTCSeconds(t *testing.T) {
	at := time.Date(2026, 1, 2, 4, 5, 6, 789e6, time.FixedZone("x", 3600))
	if got := DateTimeParam(at); got != "2026-01-02 03:05:06" {
		t.Fatalf("DateTimeParam = %q", got)
	}
}

// A gap or a repeat that still ends on the last line must fail on the order of the lines, not on the length.
func TestOpenRawRejectsOutOfOrderStreamOfFullLength(t *testing.T) {
	for name, tc := range map[string]struct {
		lines uint32
		rows  []uint32
	}{
		"gap":      {3, []uint32{1, 3}},
		"repeat":   {2, []uint32{1, 1, 2}},
		"backward": {2, []uint32{1, 2, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				for _, n := range tc.rows {
					writeRow(w, n, `{}`)
				}
			})
			r, err := c.OpenRaw(context.Background(), File{ID: 12, Path: "/x.jsonl", Size: 1, Ingested: 1, Lines: tc.lines})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if _, err := io.ReadAll(r); !IsSourceError(err) || !strings.Contains(err.Error(), "/x.jsonl") {
				t.Fatalf("out-of-order answer accepted: %v", err)
			}
		})
	}
}
