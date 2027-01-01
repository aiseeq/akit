//go:build linux

// Package sysread reads a file descriptor by plain system calls, past package os.
package sysread

import (
	"errors"
	"syscall"
)

// Read reads fd to EOF, starting with initial bytes of capacity. With an error it gives the bytes read before it.
func Read(fd, initial int) ([]byte, error) {
	data := make([]byte, 0, max(initial, 0))
	for {
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
		n, err := syscall.Read(fd, data[len(data):cap(data)])
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return data, err
		}
		if n == 0 {
			return data, nil
		}
		data = data[:len(data)+n]
	}
}
