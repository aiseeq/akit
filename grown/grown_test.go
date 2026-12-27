package grown

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func open(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheck(t *testing.T) {
	read := strings.Repeat("0123456789abcde\n", 40)
	changed := read[:len(read)-2] + "X\n" // the last line alone
	renamed := func(t *testing.T, path, text string) {
		// The old file stays, so that the new one cannot get its inode.
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		write(t, path, text)
	}
	for name, test := range map[string]struct {
		change func(t *testing.T, path, text string)
		text   string
		want   State
		noSum  State // of a mark without its sum
	}{
		"not changed":                       {write, read, Appended, Unknown},
		"appended":                          {write, read + "more\n", Appended, Unknown},
		"shorter":                           {write, read[:100], Rewritten, Rewritten},
		"emptied":                           {write, "", Rewritten, Rewritten},
		"shorter by a byte":                 {write, read[:len(read)-1], Rewritten, Rewritten},
		"other bytes, as long":              {write, changed, Rewritten, Unknown},
		"other bytes, longer":               {write, changed + "more\n", Rewritten, Unknown},
		"made anew with other bytes":        {renamed, changed + "more\n", Another, Another},
		"made anew, shorter":                {renamed, "new\n", Another, Another},
		"made anew with the same beginning": {renamed, read + "more\n", Another, Another},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "log")
			write(t, path, read)
			mark, err := Of(open(t, path), int64(len(read)))
			if err != nil {
				t.Fatal(err)
			}
			test.change(t, path, test.text)
			f := open(t, path)
			if got, err := mark.Check(f); got != test.want || err != nil {
				t.Errorf("%v, %v; want %v", got, err, test.want)
			}
			if got, err := (Mark{Inode: mark.Inode, End: mark.End}).Check(f); got != test.noSum || err != nil {
				t.Errorf("without a sum: %v, %v; want %v", got, err, test.noSum)
			}
			wantBytes := test.want // without an inode the bytes alone decide
			if test.want == Another {
				wantBytes = Rewritten
				if strings.HasPrefix(test.text, read) {
					wantBytes = Appended
				}
			}
			if got, err := (Mark{End: mark.End, Sum: mark.Sum}).Check(f); got != wantBytes || err != nil {
				t.Errorf("without an inode: %v, %v; want %v", got, err, wantBytes)
			}
		})
	}
}

func TestMarkOfPartOfAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	write(t, path, "one\ntwo\nthree\n")
	f := open(t, path)
	for _, end := range []int64{0, 4, 8} {
		mark, err := Of(f, end)
		if err != nil {
			t.Fatal(err)
		}
		if mark.End != end || mark.Inode == 0 || (mark.Sum == 0) != (end == 0) {
			t.Errorf("mark up to %d: %+v", end, mark)
		}
		if got, err := mark.Check(f); got != Appended || err != nil {
			t.Errorf("mark up to %d: %v, %v", end, got, err)
		}
	}
	if _, err := Of(f, 100); err == nil {
		t.Error("a mark past the end of the file")
	}
	// A new reader has read nothing: there is nothing to have changed.
	if got, err := (Mark{}).Check(f); got != Appended || err != nil {
		t.Errorf("the empty mark: %v, %v", got, err)
	}
}

func TestMarkIsKeptAsJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	write(t, path, "one\ntwo\n")
	mark, err := Of(open(t, path), 8)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(mark)
	if err != nil {
		t.Fatal(err)
	}
	var kept Mark
	if err := json.Unmarshal(data, &kept); err != nil || kept != mark {
		t.Errorf("%s gives %+v, %v; want %+v", data, kept, err, mark)
	}
	if err := json.Unmarshal([]byte(`{"end": 8}`), &kept); err != nil {
		t.Fatal(err)
	}
}

func TestCheckWithAPrintOfTheCaller(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	write(t, path, "one\ntwo\n")
	f := open(t, path)
	for _, holds := range []bool{true, false} {
		want := map[bool]State{true: Appended, false: Rewritten}[holds]
		if got, err := Check(f, 0, 4, func(io.ReaderAt) (bool, error) { return holds, nil }); got != want || err != nil {
			t.Errorf("print holds %v: %v, %v", holds, got, err)
		}
	}
	broken := errors.New("broken")
	if got, err := Check(f, 0, 4, func(io.ReaderAt) (bool, error) { return true, broken }); got != Unknown || !errors.Is(err, broken) {
		t.Errorf("print not read: %v, %v", got, err)
	}
	if got, err := Check(f, 0, 100, func(io.ReaderAt) (bool, error) { return true, nil }); got != Rewritten || err != nil {
		t.Errorf("shorter file: %v, %v", got, err)
	}
}

func TestTail(t *testing.T) {
	r := strings.NewReader("0123456789")
	for _, test := range []struct {
		end, n int64
		want   string
		ok     bool
	}{
		{10, 4, "6789", true}, {8, 4, "4567", true}, {3, 4, "012", true}, {0, 4, "", true}, {11, 4, "", false}, {20, 4, "", false},
	} {
		got, ok, err := Tail(r, test.end, test.n)
		if string(got) != test.want || ok != test.ok || err != nil {
			t.Errorf("Tail(%d, %d) = %q, %v, %v", test.end, test.n, got, ok, err)
		}
	}
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if _, _, err := Tail(dir, 4, 4); err == nil {
		t.Error("a directory was read")
	}
}

// Sums already kept by readers must go on being recognised.
func TestSumIsStable(t *testing.T) {
	if Sum(nil) != 0 || Sum([]byte("a")) != 0xca978112ca1bbdca {
		t.Errorf("Sum: %x, %x", Sum(nil), Sum([]byte("a")))
	}
}

// TestEndBelowZero: a broken record is a reason to read from the beginning and not a panic.
func TestEndBelowZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	write(t, path, "read before\n")
	f := open(t, path)
	if tail, ok, err := Tail(f, -1, SumBytes); tail != nil || ok || err != nil {
		t.Errorf("Tail: %q, %v, %v; want no tail and no error", tail, ok, err)
	}
	for _, sum := range []uint64{0, 7} {
		if state, err := (Mark{End: -1, Sum: sum}).Check(f); state != Rewritten || err != nil {
			t.Errorf("Mark.Check with the sum %d: %v, %v; want %v", sum, state, err, Rewritten)
		}
	}
	if state, err := Check(f, 0, -1, nil); state != Rewritten || err != nil {
		t.Errorf("Check: %v, %v; want %v", state, err, Rewritten)
	}
	if _, err := Of(f, -1); err == nil {
		t.Error("Of an end below zero: no error")
	}
}
