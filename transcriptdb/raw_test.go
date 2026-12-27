package transcriptdb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

// A line of a transcript reaches hundreds of megabytes: a reader that wants its start must not pay for all of it.
func TestOpenDoesNotHoldALine(t *testing.T) {
	const size = 100 << 20
	piece := bytes.Repeat([]byte("x"), 1<<16)
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(binary.AppendUvarint([]byte{1, 0, 0, 0}, size))
		for range size / len(piece) {
			_, _ = w.Write(piece)
		}
	})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r, err := c.Open(context.Background(), File{ID: 12, Path: "/p.jsonl", Size: size + 1, Ingested: size + 1, Lines: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	n, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, r, make([]byte, 1<<16))
	runtime.ReadMemStats(&after)
	if err != nil || n != size+1 {
		t.Fatalf("%d bytes, %v", n, err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 4<<20 {
		t.Errorf("a line of %d bytes allocated %d", size, got)
	}
}

// The bytes are the same whatever the reader and the connection give at once.
func TestRawReaderPieces(t *testing.T) {
	lines := []string{"", "{}", strings.Repeat("long ", 40000), "", "a\r", strings.Repeat("y", 1<<16), "last"}
	want := strings.Join(lines, "\n") + "\n"
	var answer bytes.Buffer
	for i, l := range lines {
		writeRow(&answer, uint32(i+1), l)
	}
	f := File{ID: 12, Path: "/p.jsonl", Size: uint64(len(want)), Ingested: uint64(len(want)), Lines: uint32(len(lines))}
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(answer.Bytes()) })
	for name, by := range map[string]func(io.Reader) io.Reader{
		"whole": func(r io.Reader) io.Reader { return r }, "byte": iotest.OneByteReader, "half": iotest.HalfReader,
	} {
		r, err := c.OpenRaw(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(by(r))
		if err != nil || string(got) != want {
			t.Errorf("read by %s: %d bytes of %d, %v", name, len(got), len(want), err)
		}
		if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Errorf("read by %s: past the end %d, %v", name, n, err)
		}
		r.Close()
	}
	// a source that gives its end together with the last bytes: they are the whole line, not a cut one
	line := strings.Repeat("z", 1<<18)
	answer.Reset()
	writeRow(&answer, 1, line)
	r := &rawReader{r: bufio.NewReaderSize(&endWithData{answer.Bytes()}, 1<<16), file: f, end: 1}
	got := make([]byte, len(line)+1)
	if n, err := io.ReadFull(r, got); err != nil || string(got) != line+"\n" {
		t.Errorf("an end with the last bytes: %d bytes of %d, %v", n, len(got), err)
	}
}

// endWithData gives as much as asked for, and io.EOF together with the last byte.
type endWithData struct{ left []byte }

func (e *endWithData) Read(p []byte) (int, error) {
	n := copy(p, e.left)
	e.left = e.left[n:]
	if len(e.left) == 0 {
		return n, io.EOF
	}
	return n, nil
}

// An answer cut inside a line gives what came and an error of the source; the line it names is the last whole one.
func TestOpenRawCutInsideLine(t *testing.T) {
	const line = `{"x":1}`
	for sent := range len(line) {
		c := rawServer(t, func(w io.Writer) {
			writeRow(w, 1, "{}")
			_, _ = w.Write(append([]byte{2, 0, 0, 0, byte(len(line))}, line[:sent]...))
		})
		r, err := c.OpenRaw(context.Background(), File{ID: 12, Path: "/x.jsonl", Size: 1, Ingested: 1, Lines: 2})
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if !IsSourceError(err) || !strings.Contains(err.Error(), "cut after line 1 of 2") || string(got) != "{}\n"+line[:sent] {
			t.Errorf("%d bytes of the line: %q, %v", sent, got, err)
		}
		if n, again := r.Read(make([]byte, 9)); n != 0 || again != err {
			t.Errorf("a read after the error: %d, %v", n, again)
		}
		r.Close()
	}
}
