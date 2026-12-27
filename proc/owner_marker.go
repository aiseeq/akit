package proc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// OwnerMarkerName is the name of the file in the directory it marks.
const OwnerMarkerName = ".graft-merge-owner"

const (
	maxOwnerMarkerSize    = 64 << 10
	ownerMarkerClockSlack = time.Minute
)

// OwnerMarker identifies the process that owns a directory: a merge of graft leaves it in the worktree it works in. The
// file has a line for the pid, one for the git directory and one for the start of the process in ticks since boot, each
// with a newline at its end. The marker of an older graft has no third line, and its Start is 0.
type OwnerMarker struct {
	PID    int
	GitDir string
	Start  uint64

	modTime time.Time
	legacy  bool
}

// WriteOwnerMarker marks dir as owned by the running process pid.
func WriteOwnerMarker(procRoot, dir string, pid int, gitDir string) error {
	if pid < 1 {
		return fmt.Errorf("owner marker: invalid pid %d", pid)
	}
	if strings.Contains(gitDir, "\n") {
		return fmt.Errorf("owner marker: a newline in the git directory %q", gitDir)
	}
	st, err := ReadStat(procRoot, pid)
	if err != nil {
		return fmt.Errorf("owner marker: reading process: %w", err)
	}
	start, err := strconv.ParseUint(st.Start, 10, 64)
	if err != nil {
		return fmt.Errorf("owner marker: parsing process start time: %w", err)
	}
	data := fmt.Sprintf("%d\n%s\n%d\n", pid, gitDir, start)
	if err := os.WriteFile(filepath.Join(dir, OwnerMarkerName), []byte(data), 0o600); err != nil {
		return fmt.Errorf("owner marker: writing: %w", err)
	}
	return nil
}

// ReadOwnerMarker reads and validates the marker in dir. A missing marker wraps fs.ErrNotExist.
func ReadOwnerMarker(dir string) (OwnerMarker, error) {
	path := filepath.Join(dir, OwnerMarkerName)
	info, err := os.Lstat(path)
	if err != nil {
		return OwnerMarker{}, fmt.Errorf("owner marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return OwnerMarker{}, fmt.Errorf("owner marker: %s is not a regular file", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return OwnerMarker{}, fmt.Errorf("owner marker: opening: %w", err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return OwnerMarker{}, fmt.Errorf("owner marker: stat: %w", err)
	}
	if !opened.Mode().IsRegular() {
		return OwnerMarker{}, fmt.Errorf("owner marker: %s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxOwnerMarkerSize+1))
	if err != nil {
		return OwnerMarker{}, fmt.Errorf("owner marker: reading: %w", err)
	}
	if len(data) > maxOwnerMarkerSize {
		return OwnerMarker{}, errors.New("owner marker: too large")
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return OwnerMarker{}, errors.New("owner marker: missing final newline")
	}
	parts := strings.Split(string(data[:len(data)-1]), "\n")
	if len(parts) != 2 && len(parts) != 3 {
		return OwnerMarker{}, errors.New("owner marker: malformed line count")
	}
	pid, err := strconv.Atoi(parts[0])
	if err != nil || pid < 1 {
		return OwnerMarker{}, errors.New("owner marker: invalid pid")
	}
	marker := OwnerMarker{PID: pid, GitDir: parts[1], modTime: opened.ModTime(), legacy: len(parts) == 2}
	if len(parts) == 3 {
		marker.Start, err = strconv.ParseUint(parts[2], 10, 64)
		if err != nil {
			return OwnerMarker{}, fmt.Errorf("owner marker: invalid start time: %w", err)
		}
	}
	return marker, nil
}

// OwnerMarkerAlive reports whether the process recorded by marker still runs. An error does not mean that it is gone: a
// caller that removes the directories of dead owners keeps this one. A marker without the start of the process is taken
// for that of a graft that started before the marker was written.
func OwnerMarkerAlive(procRoot string, marker OwnerMarker) (bool, error) {
	var boot time.Time
	var err error
	if marker.legacy {
		if boot, err = BootTime(procRoot); err != nil {
			return false, fmt.Errorf("owner marker: reading boot time: %w", err)
		}
	}
	st, err := ReadStat(procRoot, marker.PID)
	if Gone(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("owner marker: reading process: %w", err)
	}
	start, err := strconv.ParseUint(st.Start, 10, 64)
	if err != nil {
		return false, fmt.Errorf("owner marker: parsing process start time: %w", err)
	}
	if !marker.legacy {
		return start == marker.Start && !st.Ended(), nil
	}
	startedAt := boot.Add(time.Duration(start) * time.Second / clockTicks)
	return st.Comm == "graft" && !startedAt.After(marker.modTime.Add(ownerMarkerClockSlack)), nil
}
