package transcript

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestReadReaderFixtures(t *testing.T) {
	fixtures := map[string]string{
		"claude": "{\"type\":\"user\",\"timestamp\":\"2026-10-25T10:00:00Z\",\"message\":{\"role\":\"user\",\"content\":\"" + strings.Repeat("x", 70<<10) + "\"}}\n\nnot-json\n{\"type\":\"assistant\",\"timestamp\":\"bad\",\"message\":{}}\n{\"type\":\"user\",\"timestamp\":\"2026-10-25T10:00:01Z\",\"message\":{\"role\":\"user\",\"content\":\"tail\"}}",
		"codex":  "{\"timestamp\":\"2026-10-25T10:00:00Z\",\"type\":\"session_meta\",\"payload\":{\"id\":\"c1\"}}\n{\"timestamp\":\"2026-10-25T10:00:01Z\",\"type\":\"event_msg\",\"payload\":{\"type\":\"user_message\",\"message\":\"hello\"}}\n\nnot-json\n{\"timestamp\":\"2026-10-25T10:00:02Z\",\"type\":\"event_msg\",\"payload\":{\"type\":\"agent_message\",\"message\":\"" + strings.Repeat("y", 70<<10) + "\"}}",
	}
	for name, input := range fixtures {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name+".jsonl")
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			variants := []struct {
				name   string
				file   func(func(Event), func(CodexCommandResult)) (Meta, error)
				reader func(io.Reader, func(Event), func(CodexCommandResult)) (Meta, error)
			}{
				{"Read", func(fn func(Event), _ func(CodexCommandResult)) (Meta, error) { return Read(path, nil, fn) }, func(r io.Reader, fn func(Event), _ func(CodexCommandResult)) (Meta, error) {
					return ReadReader(name, r, nil, fn)
				}},
				{"ReadWithTools", func(fn func(Event), _ func(CodexCommandResult)) (Meta, error) { return ReadWithTools(path, nil, fn) }, func(r io.Reader, fn func(Event), _ func(CodexCommandResult)) (Meta, error) {
					return ReadReaderWithTools(name, r, nil, fn)
				}},
			}
			if name == "codex" {
				variants = append(variants, struct {
					name   string
					file   func(func(Event), func(CodexCommandResult)) (Meta, error)
					reader func(io.Reader, func(Event), func(CodexCommandResult)) (Meta, error)
				}{"ReadWithCodexCommandsDiscardOutput", func(fn func(Event), commandFn func(CodexCommandResult)) (Meta, error) {
					return ReadWithCodexCommandsDiscardOutput(path, fn, commandFn)
				}, func(r io.Reader, fn func(Event), commandFn func(CodexCommandResult)) (Meta, error) {
					return ReadReaderWithCodexCommandsDiscardOutput(name, r, fn, commandFn)
				}})
			}
			for _, v := range variants {
				t.Run(v.name, func(t *testing.T) {
					var fileEvents, streamEvents []Event
					var fileCommands, streamCommands []CodexCommandResult
					fm, err := v.file(func(e Event) { fileEvents = append(fileEvents, e) }, func(c CodexCommandResult) { fileCommands = append(fileCommands, c) })
					if err != nil {
						t.Fatal(err)
					}
					rm, err := v.reader(onlyReader{strings.NewReader(input)}, func(e Event) { streamEvents = append(streamEvents, e) }, func(c CodexCommandResult) { streamCommands = append(streamCommands, c) })
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(fileEvents, streamEvents) || !reflect.DeepEqual(fm, rm) || !reflect.DeepEqual(fileCommands, streamCommands) {
						t.Fatalf("file/reader mismatch\nfile meta: %+v\nreader meta: %+v\nfile events: %d\nreader events: %d\nfile commands: %d\nreader commands: %d", fm, rm, len(fileEvents), len(streamEvents), len(fileCommands), len(streamCommands))
					}
				})
			}
		})
	}
	boom := errors.New("stream broke")
	brokenRecord := []byte(`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"` + strings.Repeat("z", 300) + `"}}` + "\n")
	seen := 0
	r, err := ReadReader("broken", &errorReader{data: brokenRecord, err: boom}, nil, func(Event) { seen++ })
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("stream error lost: meta=%+v err=%v", r, err)
	}
	if seen == 0 {
		t.Fatal("stream error happened before the buffered record was parsed")
	}
}

func TestReadReaderClaudeEarlyError(t *testing.T) {
	boom := errors.New("stream broke")
	for _, size := range []int{255, 256} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			prefix := `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"`
			suffix := `"}}` + "\n"
			line := prefix + strings.Repeat("x", size-len(prefix)-len(suffix)) + suffix
			var events []Event
			meta, err := ReadReader("broken", &errorReader{data: []byte(line), err: boom}, nil, func(e Event) { events = append(events, e) })
			if !errors.Is(err, boom) || len(events) != 1 || events[0].Line != 1 || meta.Bad != 0 {
				t.Fatalf("meta=%+v events=%+v err=%v", meta, events, err)
			}
		})
	}
}

// An error the source gives only once is not lost, at whatever byte and with or without the bytes before it.
func TestReadReaderKeepsErrorGivenOnce(t *testing.T) {
	boom := errors.New("stream broke")
	for _, line := range []string{
		`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"hello"}}` + "\n",
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1"}}` + "\n",
	} {
		for _, size := range []int{0, 10, 60, len(line)} {
			for _, with := range []bool{false, true} {
				parts := []func([]byte) (int, error){
					func(p []byte) (int, error) {
						if with {
							return copy(p, line[:size]), boom
						}
						return copy(p, line[:size]), nil
					},
				}
				if !with {
					parts = append(parts, func([]byte) (int, error) { return 0, boom })
				}
				if _, err := ReadReader("once", &partsReader{parts}, nil, func(Event) {}); !errors.Is(err, boom) {
					t.Errorf("%d bytes of %.20s, error with them %t: err=%v", size, line, with, err)
				}
			}
		}
	}
}

func TestReadReaderKeepsErrorGivenOnceByFile(t *testing.T) {
	boom := errors.New("bad sector")
	r := struct {
		io.Reader
		io.Seeker
	}{&partsReader{[]func([]byte) (int, error){func(p []byte) (int, error) { return copy(p, "{}\n"), boom }}}, strings.NewReader("")}
	if _, err := ReadReader("once", r, nil, func(Event) {}); !errors.Is(err, boom) {
		t.Errorf("err=%v", err)
	}
}

// partsReader gives its parts, one for each read, then the end.
type partsReader struct{ parts []func([]byte) (int, error) }

func (r *partsReader) Read(p []byte) (int, error) {
	if len(r.parts) == 0 {
		return 0, io.EOF
	}
	part := r.parts[0]
	r.parts = r.parts[1:]
	return part(p)
}

func TestReadReaderSpoolLimit(t *testing.T) {
	oldLimit := maxReaderSpool
	maxReaderSpool = 300
	t.Cleanup(func() { maxReaderSpool = oldLimit })
	t.Setenv("TMPDIR", t.TempDir())
	input := `{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1"}}` + "\n" + strings.Repeat("x", 3<<20)
	r := &countReader{r: strings.NewReader(input)}
	_, err := ReadReader("oversized", r, nil, func(Event) {})
	if err == nil || !strings.Contains(err.Error(), "spool limit") {
		t.Fatalf("err=%v, want spool limit", err)
	}
	if int64(r.n) > 1<<20+maxReaderSpool+1 {
		t.Fatalf("read %d bytes past the spool bound", r.n)
	}
}

func TestReadReaderCodexSeekFailureNamesSource(t *testing.T) {
	input := `{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}` + "\n"
	for fail := range 2 {
		r := &seekReader{Reader: strings.NewReader(input), left: fail}
		var events []Event
		_, err := ReadReader("source", r, nil, func(e Event) { events = append(events, e) })
		if err == nil || !strings.Contains(err.Error(), "source: rewind source: no absolute seek") || len(events) != 0 {
			t.Fatalf("seek %d: events=%d err=%v", fail, len(events), err)
		}
	}
}

type countReader struct {
	r io.Reader
	n int
}

func (r *countReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.n += n
	return n, err
}

// seekReader moves left times to an absolute position, then fails.
type seekReader struct {
	*strings.Reader
	left int
}

func (r *seekReader) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekStart {
		if r.left--; r.left < 0 {
			return 0, errors.New("no absolute seek")
		}
	}
	return r.Reader.Seek(offset, whence)
}

// ReadReaderCalls gives the calls and outputs of the two-pass reader from a stream, without a temporary file.
func TestReadReaderCalls(t *testing.T) {
	codex := strings.Join([]string{
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1","originator":"codex_exec"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		``,
		`not-json`,
		`{"timestamp":"2026-10-25T10:00:02Z","type":"response_item","payload":{"type":"function_call","call_id":"a","name":"exec_command","arguments":"{\"cmd\":\"go test\"}"}}`,
		`{"timestamp":"2026-10-25T10:00:03Z","type":"event_msg","payload":{"type":"item_completed","started_at_ms":1,"completed_at_ms":2,"item":{"type":"CommandExecution","command":["sh","-c","go test"],"exit_code":0,"aggregated_output":"ok"}}}`,
		`{"timestamp":"2026-10-25T10:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"ok"}}`,
		`{"timestamp":"2026-10-25T10:00:05Z","type":"event_msg","payload":{"type":"agent_message","message":"done"}}`,
	}, "\n")
	claude := strings.Join([]string{
		`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"hello"}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:01Z","message":{"id":"m","role":"assistant","content":[{"type":"text","text":"doing"},{"type":"tool_use","id":"a","name":"Bash","input":{"command":"go test"}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}}`,
	}, "\n") + "\n"
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	for name, tc := range map[string]struct {
		input    string
		commands int
	}{"codex": {codex, 1}, "claude": {claude, 0}} {
		var want, got []Event
		var wantCommands, gotCommands []CodexCommandResult
		wm, err := ReadReaderWithCodexCommandsDiscardOutput(name, strings.NewReader(tc.input), func(e Event) {
			if e.Role == Cmd || e.Role == Out {
				want = append(want, e)
			}
		}, func(c CodexCommandResult) { wantCommands = append(wantCommands, c) })
		if err != nil {
			t.Fatal(err)
		}
		gm, err := ReadReaderCalls(name, onlyReader{strings.NewReader(tc.input)}, func(e Event) { got = append(got, e) },
			func(c CodexCommandResult) { gotCommands = append(gotCommands, c) })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(got) != 2 || !reflect.DeepEqual(got, want) || len(gotCommands) != tc.commands || !reflect.DeepEqual(gotCommands, wantCommands) || !reflect.DeepEqual(gm, wm) {
			t.Errorf("%s: %+v %+v %+v\nwant %+v %+v %+v", name, got, gotCommands, gm, want, wantCommands, wm)
		}
		got = nil
		if _, err := ReadReaderCalls(name, onlyReader{strings.NewReader(tc.input)}, func(e Event) { got = append(got, e) }, nil); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s without completions: %+v, %v", name, got, err)
		}
		boom := errors.New("stream broke")
		if _, err := ReadReaderCalls(name, &errorReader{data: []byte(tc.input), err: boom}, func(Event) {}, nil); !errors.Is(err, boom) {
			t.Errorf("%s: stream error lost: %v", name, err)
		}
	}
	if _, err := ReadReaderCalls("none", nil, func(Event) {}, nil); err == nil {
		t.Error("nil reader is read")
	}
}

func TestReadReaderPipe(t *testing.T) {
	input := `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"pipe"}}` + "\n"
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	writeDone := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, input)
		writeDone <- errors.Join(err, writer.Close())
	}()
	var events []Event
	meta, readErr := ReadReader("pipe", reader, nil, func(e Event) { events = append(events, e) })
	_ = reader.Close()
	if writeErr := <-writeDone; writeErr != nil {
		t.Fatal(writeErr)
	}
	if readErr != nil || len(events) != 1 || meta.Bad != 0 {
		t.Fatalf("pipe read: events=%d meta=%+v err=%v", len(events), meta, readErr)
	}
}

// A Codex stream needs a preliminary pass; through a pipe, which reports Seek but cannot seek, it must be spooled.
func TestReadReaderPipeCodex(t *testing.T) {
	input := `{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"answer"}}` + "\n"
	path := filepath.Join(t.TempDir(), "codex.jsonl")
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	var want []Event
	if _, err := Read(path, nil, func(e Event) { want = append(want, e) }); err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	writeDone := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, input)
		writeDone <- errors.Join(err, writer.Close())
	}()
	var got []Event
	_, readErr := ReadReader("pipe", reader, nil, func(e Event) { got = append(got, e) })
	_ = reader.Close()
	if writeErr := <-writeDone; writeErr != nil {
		t.Fatal(writeErr)
	}
	if readErr != nil || len(want) == 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("codex pipe read: got %d events, want %d, err=%v", len(got), len(want), readErr)
	}
}

func TestReadReaderCodexStartingOffset(t *testing.T) {
	input := `{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"answer"}}` + "\n"
	const prefix = "ignored\n"
	path := filepath.Join(t.TempDir(), "codex.jsonl")
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	reader := strings.NewReader(prefix + input)
	if _, err := io.CopyN(io.Discard, reader, int64(len(prefix))); err != nil {
		t.Fatal(err)
	}
	var fileEvents, readerEvents []Event
	fileMeta, err := Read(path, nil, func(e Event) { fileEvents = append(fileEvents, e) })
	if err != nil {
		t.Fatal(err)
	}
	readerMeta, err := ReadReader("offset", reader, nil, func(e Event) { readerEvents = append(readerEvents, e) })
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fileEvents, readerEvents) || !reflect.DeepEqual(fileMeta, readerMeta) {
		t.Fatalf("offset read mismatch: meta %+v / %+v; events %d / %d", fileMeta, readerMeta, len(fileEvents), len(readerEvents))
	}
}

func TestReadReaderCodexSpoolUnlinked(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	input := []byte(`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"answer"}}` + "\n")
	boom := errors.New("stream broke")
	for _, tc := range []struct {
		name string
		r    io.Reader
		want error
	}{
		{name: "success", r: onlyReader{strings.NewReader(string(input))}},
		{name: "read error", r: &errorReader{data: input, err: boom}, want: boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadReader(tc.name, tc.r, nil, func(Event) {})
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("error=%v, want %v", err, tc.want)
			}
			if tc.want == nil && err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("temporary spool remains: entries=%v err=%v", entries, err)
			}
		})
	}
}

func BenchmarkReadLargeSynthetic(b *testing.B) {
	path := filepath.Join(b.TempDir(), "large.jsonl")
	line := `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"` + strings.Repeat("x", 4096) + `"}}` + "\n"
	data := strings.Repeat(line, 1024)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for range b.N {
		if _, err := Read(path, nil, func(Event) {}); err != nil {
			b.Fatal(err)
		}
	}
}

type errorReader struct {
	data []byte
	err  error
}

type onlyReader struct{ io.Reader }

func (r *errorReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestLiveReader: a transcript read from the database gives the events that its file gives. The transcripts are samples
// loaded by tlfeed; with TRANSCRIPT_READER_LIVE=1, the paths in the file named by TRANSCRIPT_READER_LIVE_FILES, which the
// database of TL_CLICKHOUSE_URL has.
func TestLiveReader(t *testing.T) {
	if os.Getenv("TRANSCRIPT_READER_LIVE") != "1" {
		streamed := liveReaderCompare(t, dbtest.LoadSamples(t, dbtest.Live(t), "testdata"))
		if want := []string{"claude", "codex"}; !slices.Equal(streamed, want) {
			t.Errorf("kinds of the transcripts read from the database, not from disk: %q, want %q", streamed, want)
		}
		return
	}
	list := os.Getenv("TRANSCRIPT_READER_LIVE_FILES")
	if list == "" {
		t.Fatal("TRANSCRIPT_READER_LIVE_FILES is required")
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	paths := strings.Fields(string(raw))
	if len(paths) == 0 {
		t.Fatal("TRANSCRIPT_READER_LIVE_FILES contains no paths")
	}
	liveReaderCompare(t, paths)
}

// liveReaderCompare returns the kinds of the transcripts whose events came from the database: one it holds in part is read
// from disk.
func liveReaderCompare(t *testing.T, paths []string) (streamed []string) {
	db, err := transcriptdb.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			sourcePath := path
			files, err := db.FilesByPath(context.Background(), sourcePath)
			if err != nil {
				t.Fatalf("database lookup: %v", err)
			}
			if len(files) != 1 {
				t.Fatalf("database row count=%d", len(files))
			}
			f := files[0]
			if !f.NeedsDiskRead() {
				streamed = append(streamed, f.Kind)
			}
			snapshot := filepath.Join(t.TempDir(), filepath.Base(sourcePath))
			source, err := os.Open(sourcePath)
			if err != nil {
				t.Fatalf("file unavailable: %v", err)
			}
			copy, err := os.Create(snapshot)
			if err != nil {
				_ = source.Close()
				t.Fatal(err)
			}
			_, copyErr := io.Copy(copy, source)
			closeErr := errors.Join(source.Close(), copy.Close())
			if err := errors.Join(copyErr, closeErr); err != nil {
				t.Fatalf("snapshot file: %v", err)
			}
			info, err := os.Stat(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			run := func(read func(func(Event)) (Meta, error)) ([]Event, Meta, error) {
				var ev []Event
				m, e := read(func(x Event) { ev = append(ev, x) })
				return ev, m, e
			}
			variants := []struct {
				name string
				read func(io.Reader, string, func(Event)) (Meta, error)
				file func(string, func(Event)) (Meta, error)
			}{
				{"Read", func(r io.Reader, n string, fn func(Event)) (Meta, error) { return ReadReader(n, r, nil, fn) }, func(p string, fn func(Event)) (Meta, error) { return Read(p, nil, fn) }},
				{"ReadWithTools", func(r io.Reader, n string, fn func(Event)) (Meta, error) { return ReadReaderWithTools(n, r, nil, fn) }, func(p string, fn func(Event)) (Meta, error) { return ReadWithTools(p, nil, fn) }},
			}
			if f.Kind == "codex" {
				variants = append(variants, struct {
					name string
					read func(io.Reader, string, func(Event)) (Meta, error)
					file func(string, func(Event)) (Meta, error)
				}{"ReadWithCodexCommandsDiscardOutput", func(r io.Reader, n string, fn func(Event)) (Meta, error) {
					return ReadReaderWithCodexCommandsDiscardOutput(n, r, fn, nil)
				}, func(p string, fn func(Event)) (Meta, error) { return ReadWithCodexCommandsDiscardOutput(p, fn, nil) }})
			}
			for _, v := range variants {
				t.Run(v.name, func(t *testing.T) {
					a, am, e := run(func(fn func(Event)) (Meta, error) { return v.file(snapshot, fn) })
					if e != nil {
						t.Fatalf("file read: %v", e)
					}
					file, e := os.Open(snapshot)
					if e != nil {
						t.Fatal(e)
					}
					b, bm, e := run(func(fn func(Event)) (Meta, error) { return v.read(file, sourcePath, fn) })
					_ = file.Close()
					if e != nil {
						t.Fatalf("reader read: %v", e)
					}
					if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(am, bm) {
						t.Fatalf("file/reader mismatch: meta %+v / %+v, events %d / %d", am, bm, len(a), len(b))
					}
					if f.Ingested > uint64(info.Size()) {
						t.Fatalf("database ingested %d bytes, disk has %d", f.Ingested, info.Size())
					}
					disk, e := os.Open(snapshot)
					if e != nil {
						t.Fatal(e)
					}
					trimmed := filepath.Join(t.TempDir(), "loaded.jsonl")
					out, e := os.Create(trimmed)
					if e != nil {
						t.Fatal(e)
					}
					copied, copyErr := io.CopyN(out, disk, int64(f.Ingested))
					_ = disk.Close()
					if copyErr != nil || uint64(copied) != f.Ingested {
						t.Fatalf("copy loaded file prefix: copied %d of %d bytes: %v", copied, f.Ingested, copyErr)
					}
					_ = out.Close()
					dbread, e := db.Open(context.Background(), f)
					if e != nil {
						t.Fatalf("database open: %v", e)
					}
					loaded := io.LimitReader(dbread, int64(f.Ingested))
					c, cm, e := run(func(fn func(Event)) (Meta, error) { return v.read(loaded, path, fn) })
					_ = dbread.Close()
					if e != nil {
						t.Fatalf("database stream read: %v", e)
					}
					d, dm, e := run(func(fn func(Event)) (Meta, error) { return v.file(trimmed, fn) })
					if e != nil {
						t.Fatalf("loaded prefix file read: %v", e)
					}
					if !reflect.DeepEqual(c, d) || !reflect.DeepEqual(cm, dm) {
						t.Fatalf("database/prefix mismatch: meta %+v / %+v, events %d / %d", cm, dm, len(c), len(d))
					}
				})
			}
		})
	}
	return streamed
}

var _ io.Reader = (*errorReader)(nil)
