package transcript

import (
	"bufio"
	"bytes"
	"fmt"
)

// MaxLine is the longest line of a transcript that is read as it is. A longer one, a message with hundreds of
// pictures, is read cut (LineCutter).
const MaxLine = 256 << 20

var maxLine = MaxLine // tests set it

// cutRun — a run of base64 characters this long is a picture or a file inside the line, not text.
const cutRun = 4096

// LineCutter takes a line that is too long part by part and keeps it without the files inside it: a note with the
// length stands in place of each, and the line is still JSON. A line too long without them as well is dropped, and a
// record with its length, which has no events, stands in its place.
type LineCutter struct {
	limit int
	out   []byte
	run   int // base64 characters since the last other one; out has them while they are fewer than cutRun
	esc   int // bytes of a JSON escape to come: they stay with their backslash
	size  int64
	over  bool
}

// NewLineCutter — a cutter whose line is at most limit bytes long.
func NewLineCutter(limit int) *LineCutter { return &LineCutter{limit: limit} }

// Add takes the next part of the line, without the line end.
func (c *LineCutter) Add(part []byte) {
	c.size += int64(len(part))
	for len(part) > 0 && !c.over {
		if c.esc > 0 {
			if c.esc--; part[0] == 'u' {
				c.esc = 4 // the digits of the code
			}
			c.out = append(c.out, part[0])
			part = part[1:]
			continue
		}
		n := 0
		for n < len(part) && isBase64[part[n]] {
			n++
		}
		switch {
		case c.run >= cutRun: // the run is out already
		case c.run+n >= cutRun:
			c.out = c.out[:len(c.out)-c.run]
		default:
			c.out = append(c.out, part[:n]...)
		}
		c.run += n
		if part = part[n:]; len(part) > 0 {
			c.endRun()
			if part[0] == '\\' {
				c.esc = 1
			}
			c.out = append(c.out, part[0])
			part = part[1:]
			if len(c.out) > c.limit { // looked at only past a run: one not at its end may still be cut
				c.over, c.out = true, nil
			}
		}
	}
}

func (c *LineCutter) endRun() {
	if c.run >= cutRun {
		c.out = fmt.Appendf(c.out, "[cut %d bytes]", c.run)
	}
	c.run = 0
}

// Line is the line taken so far as it is kept.
func (c *LineCutter) Line() []byte {
	if c.endRun(); c.over || len(c.out) > c.limit {
		return fmt.Appendf(nil, `{"type":"cut-line","bytes":%d}`, c.size)
	}
	return c.out
}

// isBase64 has the characters of base64. A table: the bytes of a picture are random, and comparisons are mispredicted.
var isBase64 = func() (is [256]bool) {
	for _, b := range []byte("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/=") {
		is[b] = true
	}
	return is
}()

// readLineView reads a line into the buffer of the reader when it fits there, else as readLine. The slice is good till
// the next read.
func readLineView(r *bufio.Reader) ([]byte, error) {
	chunk, prefix, err := r.ReadLine()
	if !prefix || err != nil {
		return chunk, err
	}
	return readRest(r, bytes.Clone(chunk))
}

func readLine(r *bufio.Reader) ([]byte, error) { return readRest(r, nil) }

// readRest reads the line that begins with buf to its end; one longer than maxLine comes cut.
func readRest(r *bufio.Reader, buf []byte) ([]byte, error) {
	var long *LineCutter
	for {
		chunk, prefix, err := r.ReadLine()
		if long != nil {
			long.Add(chunk)
		} else if buf = append(buf, chunk...); len(buf) > maxLine {
			long = NewLineCutter(maxLine)
			long.Add(buf)
			buf = nil
		}
		if err != nil || !prefix {
			if long != nil {
				buf = long.Line()
			}
			return buf, err
		}
	}
}
