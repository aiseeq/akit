//go:build linux

package main

import (
	"os"
	"syscall"
)

// pathError is the error of a raw system call on path, worded as the os package words it.
func pathError(op, path string, err error) error {
	return &os.PathError{Op: op, Path: path, Err: err}
}

// openRaw opens path read-only with a raw descriptor, retrying an interrupted call. The error is the bare errno.
func openRaw(path string, flags int) (int, error) {
	for {
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|flags, 0)
		if err != syscall.EINTR {
			return fd, err
		}
	}
}

// readFileRaw is os.ReadFile without the runtime poller. An open or read failure reads as in
// os.ReadFile; a failed fstat of the open file is returned too, where os.ReadFile would read without a size hint.
func readFileRaw(path string) ([]byte, error) {
	fd, err := openRaw(path, 0)
	if err != nil {
		return nil, pathError("open", path, err)
	}
	defer syscall.Close(fd)
	var stat syscall.Stat_t
	for err = syscall.EINTR; err == syscall.EINTR; {
		err = syscall.Fstat(fd, &stat)
	}
	if err != nil {
		return nil, pathError("stat", path, err)
	}
	data := make([]byte, 0, max(stat.Size, 0)+512)
	for {
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
		n, err := syscall.Read(fd, data[len(data):cap(data)])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, pathError("read", path, err)
		}
		if n == 0 {
			return data, nil
		}
		data = data[:len(data)+n]
	}
}
