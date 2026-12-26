package proc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ReadCgroupProcs returns PIDs in a cgroup v2 directory and all descendants.
// cgroupPath is the absolute path reported by /proc/<pid>/cgroup.
func ReadCgroupProcs(cgroupRoot, cgroupPath string) ([]int, error) {
	if !filepath.IsAbs(cgroupPath) {
		return nil, fmt.Errorf("cgroup path must be absolute: %q", cgroupPath)
	}
	root := filepath.Join(cgroupRoot, strings.TrimPrefix(filepath.Clean(cgroupPath), string(filepath.Separator)))
	return readCgroupProcsWith(root, os.ReadDir, os.ReadFile)
}

func readCgroupProcsWith(root string, readDir func(string) ([]os.DirEntry, error), readFile func(string) ([]byte, error)) ([]int, error) {
	var pids []int
	var walk func(string, bool) error
	walk = func(path string, requested bool) error {
		count := len(pids)
		data, err := readFile(filepath.Join(path, "cgroup.procs"))
		if err != nil {
			if !requested && vanishedCgroup(err) {
				return nil
			}
			return fmt.Errorf("read %s/cgroup.procs: %w", path, cgroupReadError(err))
		}
		for field := range strings.FieldsSeq(string(data)) {
			pid, err := strconv.Atoi(field)
			if err != nil || pid < 1 {
				return fmt.Errorf("invalid PID %q in %s/cgroup.procs", field, path)
			}
			pids = append(pids, pid)
		}
		entries, err := readDir(path)
		if err != nil {
			if !requested && vanishedCgroup(err) {
				pids = pids[:count]
				return nil
			}
			return fmt.Errorf("read cgroup directory %s: %w", path, cgroupReadError(err))
		}
		for _, entry := range entries {
			if entry.IsDir() {
				if err := walk(filepath.Join(path, entry.Name()), false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, true); err != nil {
		return nil, err
	}
	return pids, nil
}

func vanishedCgroup(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENODEV)
}

// cgroupReadError makes a vanished cgroup root match fs.ErrNotExist, including ENODEV.
func cgroupReadError(err error) error {
	if errors.Is(err, syscall.ENODEV) {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return err
}
