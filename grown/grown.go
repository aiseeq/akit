// Package grown tells whether a file that was read in part has only grown since, so that the reader may go on from the
// place where it stopped.
//
// A reader keeps a Mark of what it has read and asks it before the next read:
//
//	state, err := mark.Check(f)
//	switch state {
//	case grown.Appended:              // go on from mark.End
//	case grown.Unknown:               // a mark kept before sums were: the reader decides
//	case grown.Rewritten, grown.Another: // read from the beginning
//	}
//	… read up to end …
//	mark, err = grown.Of(f, end)
//
// The mark sees the last bytes before its end and not the whole of what was read: it is for files that are appended
// to. An edit in place farther from the end is not noticed.
package grown

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// State is what has become of the part of a file that was read.
type State int

const (
	// Unknown: the file is no shorter and is not known to be another one, but no sum was kept to compare.
	Unknown State = iota
	// Appended: the part read is in place; the file may have grown.
	Appended
	// Rewritten: the same file is shorter than the part read or holds other bytes there.
	Rewritten
	// Another file is at the path, even if it begins with the same bytes.
	Another
)

func (s State) String() string {
	switch s {
	case Unknown:
		return "unknown"
	case Appended:
		return "appended"
	case Rewritten:
		return "rewritten"
	case Another:
		return "another file"
	}
	return fmt.Sprintf("State(%d)", int(s))
}

// SumBytes is how many of the last bytes read Sum covers.
const SumBytes = 256

// Mark is what a reader keeps of a file. It has no number of the device: some file systems give another one after a
// restart of the machine.
type Mark struct {
	Inode uint64 `json:"inode,omitempty"` // 0: not known
	End   int64  `json:"end"`             // the part read is the bytes before End
	Sum   uint64 `json:"sum,omitempty"`   // Sum of the last SumBytes of them; 0: not known, or nothing read
}

// Of is the mark of f read up to end. A file shorter than that is an error: it was cut while it was read.
func Of(f *os.File, end int64) (Mark, error) {
	st, err := f.Stat()
	if err != nil {
		return Mark{}, fmt.Errorf("mark: %w", err)
	}
	tail, ok, err := Tail(f, end, SumBytes)
	if err != nil {
		return Mark{}, err
	}
	if end < 0 {
		return Mark{}, fmt.Errorf("mark %s: the end %d is below zero", f.Name(), end)
	}
	if !ok {
		return Mark{}, fmt.Errorf("mark %s: shorter than the %d bytes read of it", f.Name(), end)
	}
	return Mark{Inode: Inode(st), End: end, Sum: Sum(tail)}, nil
}

// Check tells what has become of the part of f that m marks.
func (m Mark) Check(f *os.File) (State, error) {
	if m.Sum == 0 && m.End > 0 {
		return Check(f, m.Inode, m.End, nil)
	}
	return Check(f, m.Inode, m.End, func(r io.ReaderAt) (bool, error) {
		tail, ok, err := Tail(r, m.End, SumBytes)
		return ok && Sum(tail) == m.Sum, err
	})
}

// Check is the rule of Mark.Check for a reader that keeps a print of its own: holds tells whether the part of the file
// before end still has it, nil when none was kept. An inode of 0 is not compared. An end below zero comes from a broken
// record: the answer is Rewritten.
func Check(f *os.File, inode uint64, end int64, holds func(io.ReaderAt) (bool, error)) (State, error) {
	st, err := f.Stat()
	if err != nil {
		return Unknown, fmt.Errorf("check of the part read: %w", err)
	}
	switch {
	case inode != 0 && Inode(st) != inode:
		return Another, nil
	case end < 0, st.Size() < end:
		return Rewritten, nil
	case holds == nil:
		return Unknown, nil
	}
	ok, err := holds(f)
	switch {
	case err != nil:
		return Unknown, err
	case !ok:
		return Rewritten, nil
	}
	return Appended, nil
}

// Inode is the inode of a stat: a file written anew at the same path has another one. 0 where the system has none.
func Inode(st os.FileInfo) uint64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return s.Ino
	}
	return 0
}

// Tail is the last n bytes before end, or all of them when there are fewer; ok is false when r is shorter than end or
// end is below zero.
func Tail(r io.ReaderAt, end, n int64) (tail []byte, ok bool, err error) {
	if end < 0 {
		return nil, false, nil
	}
	tail = make([]byte, min(n, end))
	if len(tail) == 0 {
		return nil, true, nil
	}
	got, err := r.ReadAt(tail, end-int64(len(tail)))
	if got == len(tail) {
		return tail, true, nil
	}
	if errors.Is(err, io.EOF) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("the end of the part read: %w", err)
}

// Sum is the sum of Mark for the bytes tail: the first eight bytes of their sha256, 0 for none.
func Sum(tail []byte) uint64 {
	if len(tail) == 0 {
		return 0
	}
	sum := sha256.Sum256(tail)
	return binary.BigEndian.Uint64(sum[:8])
}
