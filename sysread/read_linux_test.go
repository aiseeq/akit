//go:build linux

package sysread

import (
	"bytes"
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestReadGivesBytesBeforeError(t *testing.T) {
	var pipe [2]int
	if err := syscall.Pipe2(pipe[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = errors.Join(syscall.Close(pipe[0]), syscall.Close(pipe[1])) }()
	if _, err := syscall.Write(pipe[1], []byte("first")); err != nil {
		t.Fatal(err)
	}
	// the other end is open, so the second read has no bytes and no EOF
	if got, err := Read(pipe[0], 16); string(got) != "first" || !errors.Is(err, syscall.EAGAIN) {
		t.Fatalf("Read = %q, %v, want the bytes of the first read and EAGAIN", got, err)
	}
}

func TestRead(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte("x"), 4097)
	if _, err := f.Write(want); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	got, err := Read(int(f.Fd()), 17)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("Read = %d bytes, %v", len(got), err)
	}
	allocs := testing.AllocsPerRun(50, func() {
		if _, err := f.Seek(0, 0); err != nil {
			panic(err)
		}
		if _, err := Read(int(f.Fd()), len(want)); err != nil {
			panic(err)
		}
	})
	if allocs != 2 {
		t.Fatalf("Read allocations = %v, want 2", allocs)
	}
}
