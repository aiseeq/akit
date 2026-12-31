//go:build linux

package sysread

import (
	"bytes"
	"os"
	"testing"
)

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
