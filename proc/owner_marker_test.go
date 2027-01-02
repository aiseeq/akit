//go:build linux

package proc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func ownerStat(pid int, comm, state string, threads int, start uint64) string {
	fields := []string{"1", "1", "1", "0", "-1", "0", "0", "0", "0", "0", "0", "0", "0", "0", "0", "0", fmt.Sprint(threads), "0", fmt.Sprint(start), "0", "0"}
	return fmt.Sprintf("%d (%s) %s %s\n", pid, comm, state, strings.Join(fields, " "))
}

func putOwnerProc(t *testing.T, root string, pid int, comm, state string, threads int, start uint64) {
	t.Helper()
	write(t, filepath.Join(root, fmt.Sprint(pid), "stat"), ownerStat(pid, comm, state, threads, start))
}

func TestOwnerMarkerVerdict(t *testing.T) {
	cases := []struct {
		name        string
		legacy      bool
		procExists  bool
		comm        string
		state       string
		threads     int
		procStart   uint64
		markerStart uint64
		boot        bool
		markerAge   time.Duration
		want        bool
		wantErr     bool
	}{
		{name: "matching start", procExists: true, comm: "graft", state: "S", threads: 2, procStart: 500, markerStart: 500, want: true},
		{name: "reused pid with different start", procExists: true, comm: "graft", state: "S", threads: 2, procStart: 501, markerStart: 500},
		{name: "process gone", procExists: false},
		{name: "zombie ended", procExists: true, comm: "graft", state: "Z", threads: 1, procStart: 500, markerStart: 500},
		{name: "zombie with live thread", procExists: true, comm: "graft", state: "Z", threads: 2, procStart: 500, markerStart: 500, want: true},
		{name: "legacy graft within timestamp slack", legacy: true, procExists: true, comm: "graft", state: "S", threads: 2, procStart: 500, boot: true, markerAge: time.Second, want: true},
		{name: "legacy graft started too late", legacy: true, procExists: true, comm: "graft", state: "S", threads: 2, procStart: 500, boot: true, markerAge: -2 * time.Minute},
		{name: "legacy wrong command", legacy: true, procExists: true, comm: "other", state: "S", threads: 2, procStart: 500, boot: true, markerAge: time.Second},
		{name: "legacy missing boot time", legacy: true, procExists: true, comm: "graft", state: "S", threads: 2, procStart: 500, wantErr: true},
		{name: "non-gone proc read error", procExists: true, comm: "graft", state: "S", threads: 2, procStart: 500, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.boot {
				write(t, filepath.Join(root, "stat"), "cpu 1 2 3\nbtime 1000\n")
			} else if tc.legacy {
				write(t, filepath.Join(root, "stat"), "cpu 1 2 3\n")
			}
			if tc.procExists {
				if tc.wantErr && !tc.legacy {
					if err := os.MkdirAll(filepath.Join(root, "77"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(filepath.Join(root, "77", "stat"), 0o755); err != nil {
						t.Fatal(err)
					}
				} else {
					putOwnerProc(t, root, 77, tc.comm, tc.state, tc.threads, tc.procStart)
				}
			}
			marker := OwnerMarker{PID: 77, GitDir: "/repo dir", Start: tc.markerStart, legacy: tc.legacy, modTime: time.Unix(1000, 0).Add(tc.markerAge)}
			got, err := OwnerMarkerAlive(root, marker)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("OwnerMarkerAlive() = %v, %v; want %v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestOwnerMarkerReadErrors(t *testing.T) {
	cases := []struct {
		name        string
		make        func(*testing.T, string)
		wantMissing bool
	}{
		{name: "missing marker", make: func(*testing.T, string) {}, wantMissing: true},
		{name: "symlink", make: func(t *testing.T, dir string) {
			if err := os.Symlink("target", filepath.Join(dir, OwnerMarkerName)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "fifo", make: func(t *testing.T, dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, OwnerMarkerName), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing final newline", make: func(t *testing.T, dir string) { write(t, filepath.Join(dir, OwnerMarkerName), "77\n/repo") }},
		{name: "wrong line count", make: func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, OwnerMarkerName), "77\n/repo\n123\nextra\n")
		}},
		{name: "pid below one", make: func(t *testing.T, dir string) { write(t, filepath.Join(dir, OwnerMarkerName), "0\n/repo\n") }},
		{name: "nonnumeric pid", make: func(t *testing.T, dir string) { write(t, filepath.Join(dir, OwnerMarkerName), "pid\n/repo\n") }},
		{name: "invalid start", make: func(t *testing.T, dir string) { write(t, filepath.Join(dir, OwnerMarkerName), "77\n/repo\nnope\n") }},
		{name: "oversized", make: func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, OwnerMarkerName), "77\n"+string(make([]byte, maxOwnerMarkerSize))+"\n")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.make(t, dir)
			_, err := ReadOwnerMarker(dir)
			if tc.wantMissing {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("want fs.ErrNotExist, got %v", err)
				}
			} else if err == nil {
				t.Fatal("want marker read error")
			}
		})
	}
}

func TestOwnerMarkerRoundTrip(t *testing.T) {
	root := t.TempDir()
	procRoot := filepath.Join(root, "proc")
	dir := filepath.Join(root, "work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	putOwnerProc(t, procRoot, 77, "graft", "S", 2, 812)
	if err := WriteOwnerMarker(procRoot, dir, 77, "/repo with spaces"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, OwnerMarkerName))
	if err != nil {
		t.Fatal(err)
	}
	if want := "77\n/repo with spaces\n812\n"; string(data) != want {
		t.Fatalf("marker = %q, want %q", data, want)
	}
	for _, bad := range []struct {
		pid    int
		gitDir string
	}{{0, "/repo"}, {78, "/repo"}, {77, "/re\npo"}} { // no such process as 78
		if err := WriteOwnerMarker(procRoot, dir, bad.pid, bad.gitDir); err == nil {
			t.Errorf("a marker of pid %d and %q was written", bad.pid, bad.gitDir)
		}
	}
	marker, err := ReadOwnerMarker(dir)
	if err != nil {
		t.Fatal(err)
	}
	if marker.PID != 77 || marker.GitDir != "/repo with spaces" || marker.Start != 812 {
		t.Fatalf("marker = %+v", marker)
	}
	alive, err := OwnerMarkerAlive(procRoot, marker)
	if err != nil || !alive {
		t.Fatalf("verdict = %v, %v", alive, err)
	}
}

func TestOwnerMarkerLegacyRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, OwnerMarkerName)
	write(t, path, "77\n/repo path\n")
	stamp := time.Unix(2000, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	marker, err := ReadOwnerMarker(dir)
	if err != nil {
		t.Fatal(err)
	}
	if marker.PID != 77 || marker.GitDir != "/repo path" || !marker.legacy || !marker.modTime.Equal(stamp) {
		t.Fatalf("legacy marker = %+v", marker)
	}
}
