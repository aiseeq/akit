package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/aiseeq/akit/v2/taskstate"
	"github.com/aiseeq/akit/v2/ticketref"
)

// archiveAge is how long done and reject leave a closed ticket in its folder: readers of the history of a month find it
// there whole.
const archiveAge = 35 * 24 * time.Hour

// archiveOld is the archiving every closing does for its own folder, so none needs a timer or a walk over the projects.
// The ticket is closed already: a failure is told and changes nothing.
func archiveOld(dir string, out, errout io.Writer) {
	moved, err := archiveFolder(dir, time.Now().Add(-archiveAge))
	if len(moved) > 0 {
		fmt.Fprintf(out, "в архив: %d, закрыты больше 35 дней назад\n", len(moved))
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: archive of old closed tickets: %v\n", err)
	}
}

// archiveFolder moves the closed tickets of a folder older than cut and returns their new paths. One that cannot be
// moved is in the error, the others go on. The lock is taken only when there is something to move, and the folder is
// read again under it: a note racing the move finds the ticket gone instead of writing it back at the old path.
func archiveFolder(dir string, cut time.Time) ([]string, error) {
	old, err := closedBefore(dir, cut)
	if err != nil || len(old) == 0 {
		return nil, err
	}
	archive, err := ticketref.ArchiveDir(dirProject(dir))
	if err != nil {
		return nil, err
	}
	release, err := lockForCommand(dir, "archive")
	if err != nil {
		return nil, err
	}
	defer release()
	if old, err = closedBefore(dir, cut); err != nil || len(old) == 0 {
		return nil, err
	}
	if err := os.MkdirAll(archive, dirMode); err != nil {
		return nil, fmt.Errorf("create archive folder: %w", err)
	}
	var moved []string
	var failed error
	for _, path := range old {
		dst := filepath.Join(archive, filepath.Base(path))
		if _, err := os.Lstat(dst); err == nil {
			failed = errors.Join(failed, fmt.Errorf("%s stays: the archive has a ticket of this name, %s", path, dst))
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			failed = errors.Join(failed, err)
			continue
		}
		if err := os.Rename(path, dst); err != nil {
			failed = errors.Join(failed, fmt.Errorf("archive: %w", err))
			continue
		}
		moved = append(moved, dst)
	}
	return moved, failed
}

func closedBefore(dir string, cut time.Time) ([]string, error) {
	tickets, err := load(dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for i := range tickets {
		if t := &tickets[i]; taskstate.ClosedStatus(t.status) && !t.changed.After(cut) {
			paths = append(paths, t.path)
		}
	}
	return paths, nil
}
