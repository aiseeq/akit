package transcriptdb

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
)

// ErrRawGap marks a transcript whose lines raw does not hold as loaded: a lack, a repeat, another place. The server
// answers as it should; every other error of a raw stream is a failed answer.
var ErrRawGap = errors.New("raw lacks lines")

// maxRawLine bounds the length the stream may announce for one line, so the rest of a damaged answer is not taken for it.
const maxRawLine = 1 << 30

// Open gives the lines of the transcript: from raw, and for a file the database holds only in part
// (NeedsDiskRead) from disk, as without the database. A file that is neither complete in the database nor on disk
// is a SourceError wrapping the error of the disk.
func (c *Client) Open(ctx context.Context, f File) (io.ReadCloser, error) {
	if f.NeedsDiskRead() {
		src, err := os.Open(f.Path)
		if err != nil {
			return nil, sourceErr("transcript %s is loaded in part and does not open on disk: %w", f.Path, err)
		}
		return src, nil
	}
	return c.OpenRaw(ctx, f)
}

// OpenRaw is the stream of all lines of a file loaded to its end, from raw: lines 1 to f.Lines, each with its '\n',
// byte for byte as on disk. A file the database holds in part is a SourceError at once; the stream checks
// completeness (see OpenLoaded).
func (c *Client) OpenRaw(ctx context.Context, f File) (io.ReadCloser, error) {
	if f.NeedsDiskRead() {
		return nil, sourceErr("transcript %s is loaded in part (dirty=%d, ingested=%d, size=%d)", f.Path, f.Dirty, f.Ingested, f.Size)
	}
	return c.OpenLoaded(ctx, f)
}

// OpenLoaded is the stream of the lines the database has loaded, 1 to f.Lines, also when the file has grown past
// them or a send is in progress: the first f.Ingested bytes of the file. The stream checks completeness: the lines
// come in a row from 1 and end exactly at f.Lines, nothing follows the last one; otherwise Read returns a
// SourceError, not EOF. The start of a cut line may come before the error, so a reader checks the error before it takes
// the last line without '\n' for a whole one.
func (c *Client) OpenLoaded(ctx context.Context, f File) (io.ReadCloser, error) {
	return c.OpenLines(ctx, f, 1, f.Lines)
}

// OpenLines is the stream of the lines first to last of a file, with the checks of OpenLoaded: in a row from first,
// exactly to last. An empty range is an empty stream.
func (c *Client) OpenLines(ctx context.Context, f File, first, last uint32) (io.ReadCloser, error) {
	if first > last {
		return io.NopCloser(strings.NewReader("")), nil
	}
	body, err := c.postRaw(ctx, f, "raw", "raw", first, last, rawStream)
	if err != nil {
		return nil, err
	}
	closeBody := sync.OnceValue(body.Close)
	short := func(got uint32) error {
		// raw_count needs its own slot, even in a one-slot pool.
		if err := closeBody(); err != nil {
			return cutErr(f, got, last, err)
		}
		return c.shortErr(ctx, f, first, got, last)
	}
	return &rawReader{closeBody: closeBody, r: bufio.NewReaderSize(body, 1<<16), file: f, last: first - 1, end: last, short: short}, nil
}

// rawStream is the profile of a stream of raw lines. A line reaches megabytes: with the default blocks and parallel
// formatting the server holds hundreds of megabytes for one large file, and a program reads several files at once.
var rawStream = url.Values{"max_threads": {"1"}, "output_format_parallel_formatting": {"0"}, "max_block_size": {"1024"}}

// postRaw asks for a column of the lines first to last of a file, in order.
func (c *Client) postRaw(ctx context.Context, f File, name, column string, first, last uint32, settings url.Values) (io.ReadCloser, error) {
	q := Query{Name: name, SQL: "SELECT line, " + column + " FROM " + c.db + ".raw WHERE file_id = {file_id:UInt64} AND line BETWEEN " +
		strconv.FormatUint(uint64(first), 10) + " AND {lines:UInt32} ORDER BY line FORMAT RowBinary",
		Params: map[string]string{"file_id": strconv.FormatUint(f.ID, 10), "lines": strconv.FormatUint(uint64(last), 10)}, Settings: settings}
	resp, err := c.post(ctx, q)
	if errors.Is(err, io.EOF) { // the connection was closed: not the end of the transcript
		return nil, sourceErr("transcript %s: %s: %w: %s", f.Path, name, ErrUnavailable, err)
	}
	if err != nil {
		return nil, sourceErr("transcript %s: %s: %w", f.Path, name, err)
	}
	return resp.Body, nil
}

// notOffset and more is text of an error where an offset was due: no file is that long.
const notOffset = 1 << 56

// LineOffsets gives the offset in the file of each line the database has loaded, the first line first. A gap, a
// repeat or an offset past the loaded bytes is a SourceError.
func (c *Client) LineOffsets(ctx context.Context, f File) ([]int64, error) {
	if f.Lines == 0 {
		return nil, nil
	}
	body, err := c.postRaw(ctx, f, "raw_offsets", "off", 1, f.Lines, nil)
	if err != nil {
		return nil, err
	}
	closeBody := sync.OnceValue(body.Close)
	defer closeBody()
	r := bufio.NewReaderSize(body, 1<<16)
	offs := make([]int64, 0, f.Lines)
	var row [12]byte // line UInt32, off UInt64
	next := uint64(0)
	for {
		last := uint32(len(offs))
		if _, err := io.ReadFull(r, row[:]); errors.Is(err, io.EOF) && last == f.Lines {
			return offs, nil
		} else if errors.Is(err, io.EOF) {
			if err := closeBody(); err != nil {
				return nil, cutErr(f, last, f.Lines, err)
			}
			return nil, c.shortErr(ctx, f, 1, last, f.Lines)
		} else if err != nil {
			return nil, cutErr(f, last, f.Lines, err)
		}
		line, off := binary.LittleEndian.Uint32(row[:4]), binary.LittleEndian.Uint64(row[4:])
		if off >= notOffset {
			return nil, noRowErr(f, last, f.Lines)
		}
		if line != last+1 {
			return nil, orderErr(f, line, last, f.Lines)
		}
		if off < next || off >= f.Ingested || line == 1 && off != 0 {
			return nil, sourceErr("transcript %s: %w: line %d at %d", f.Path, ErrRawGap, line, off)
		}
		offs = append(offs, int64(off))
		next = off + 1
	}
}

// rawReader turns the RowBinary answer (line UInt32, raw String) into the bytes of the file. A line reaches hundreds
// of megabytes and is given as it comes, never held whole; an answer cut inside a line gives the part that came, then
// the error.
type rawReader struct {
	closeBody func() error
	r         *bufio.Reader
	file      File
	last      uint32 // the number of the last line given
	end       uint32 // the number of the last line asked for
	open      bool   // a line is being given: left bytes of it and its '\n'
	left      uint64
	err       error // the error, or io.EOF once the end is checked

	short func(last uint32) error // the error of an answer that ended after line last
}

func (r *rawReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.err != nil {
		return 0, r.err
	}
	if !r.open {
		left, err := r.next()
		if err != nil {
			return 0, r.fail(err)
		}
		r.left, r.open = left, true
	}
	n := 0
	if r.left > 0 {
		var err error
		n, err = r.r.Read(p[:min(uint64(len(p)), r.left)])
		r.left -= uint64(n)
		if err != nil && r.left > 0 { // the end may come with the last bytes of the line
			return n, r.fail(r.truncated(err))
		}
	}
	if r.left == 0 && n < len(p) {
		p[n] = '\n'
		n++
		r.open = false
		r.last++
	}
	return n, nil
}

// fail makes err the answer of every later Read.
func (r *rawReader) fail(err error) error {
	r.err = err
	return err
}

// next reads the head of the next line and returns the length of its text.
func (r *rawReader) next() (uint64, error) {
	var head [4]byte
	if _, err := io.ReadFull(r.r, head[:]); errors.Is(err, io.EOF) && r.last == r.end {
		return 0, io.EOF
	} else if errors.Is(err, io.EOF) {
		return 0, r.short(r.last)
	} else if err != nil {
		return 0, r.truncated(err)
	}
	line := binary.LittleEndian.Uint32(head[:])
	if line != r.last+1 || r.last == r.end {
		return 0, orderErr(r.file, line, r.last, r.end)
	}
	n, err := binary.ReadUvarint(r.r)
	if err != nil {
		return 0, r.truncated(err)
	}
	if n > maxRawLine {
		return 0, sourceErr("transcript %s: line %d of %d bytes", r.file.Path, line, n)
	}
	return n, nil
}

func (r *rawReader) truncated(err error) error { return cutErr(r.file, r.last, r.end, err) }

// cutErr never wraps io.EOF: a reader would take it for the end of the transcript.
func cutErr(f File, last, end uint32, err error) error {
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return sourceErr("transcript %s: the raw answer is cut after line %d of %d: %w", f.Path, last, end, err)
}

// noRowErr: the bytes after line last are not a row; the server writes the text of its error into the answer.
func noRowErr(f File, last, end uint32) error {
	return sourceErr("transcript %s: no row in the raw answer after line %d of %d", f.Path, last, end)
}

// orderErr is the error of a row with a line other than the next one; a line not asked for is no row.
func orderErr(f File, line, last, end uint32) error {
	if line > end {
		return noRowErr(f, last, end)
	}
	return sourceErr("transcript %s: %w: line %d after line %d", f.Path, ErrRawGap, line, last)
}

// shortErr is the error of an answer to lines first to end that ended after a whole row, line last: the table holds no
// more of them (ErrRawGap), or the answer is cut.
func (c *Client) shortErr(ctx context.Context, f File, first, last, end uint32) error {
	num := func(n uint32) string { return strconv.FormatUint(uint64(n), 10) }
	rows, err := c.Select(ctx, "raw_count", "SELECT toString(count()) FROM "+c.db+".raw WHERE file_id = {file_id:UInt64} AND line BETWEEN {first:UInt32} AND {end:UInt32}",
		map[string]string{"file_id": strconv.FormatUint(f.ID, 10), "first": num(first), "end": num(end)})
	if err == nil && len(rows) == 1 && len(rows[0]) == 1 && rows[0][0] == num(last+1-first) {
		return sourceErr("transcript %s: %w: no line after %d of %d", f.Path, ErrRawGap, last, end)
	}
	return cutErr(f, last, end, errors.Join(io.ErrUnexpectedEOF, err))
}

func (r *rawReader) Close() error { return r.closeBody() }
