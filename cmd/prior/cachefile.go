package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// mapFile maps the first size bytes of a file for reading; syscall.Munmap ends it.
func mapFile(f *os.File, size int64) ([]byte, error) {
	if size > int64(int(^uint(0)>>1)) {
		return nil, fmt.Errorf("map %s: the file is too large", f.Name())
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(size), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("map %s: %w", f.Name(), err)
	}
	return data, nil
}

func mapCacheFile(name string) ([]byte, error) {
	f, err := os.Open(cachePath(name))
	if err != nil {
		return nil, fmt.Errorf("open prior cache: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat prior cache: %w", err)
	}
	return mapFile(f, info.Size())
}

// lockCache waits for the exclusive lock of a cache; unlock ends it.
func lockCache(name string) (unlock func(), err error) {
	path := cachePath(name)
	if path == "" {
		return nil, errors.New("the path of the prior cache is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), cacheDirMode); err != nil {
		return nil, fmt.Errorf("create the directory of the prior cache: %w", err)
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the prior cache: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, errors.Join(fmt.Errorf("lock %s: %w", path, err), lock.Close())
	}
	return func() { logCacheError(lock.Close()) }, nil // closing drops the lock: no other process has the descriptor
}

// fileStamp tells a regular file changed since it was cached.
type fileStamp struct {
	Size       int64  `json:"size"`
	ModTime    int64  `json:"mtime"`
	ChangeTime int64  `json:"ctime"`
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
}

// stampOf is false for what has no stamp to compare: not a regular file.
func stampOf(info os.FileInfo) (fileStamp, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return fileStamp{}, false
	}
	return fileStamp{Size: stat.Size, ModTime: stat.Mtim.Nano(), ChangeTime: stat.Ctim.Nano(), Device: uint64(stat.Dev), Inode: stat.Ino}, true
}

const fileStampBytes = 40

func appendStamp(out []byte, stamp fileStamp) []byte {
	for _, value := range []uint64{uint64(stamp.Size), uint64(stamp.ModTime), uint64(stamp.ChangeTime), stamp.Device, stamp.Inode} {
		out = binary.LittleEndian.AppendUint64(out, value)
	}
	return out
}

func readStamp(data []byte) fileStamp {
	field := func(i int) uint64 { return binary.LittleEndian.Uint64(data[i*8:]) }
	return fileStamp{Size: int64(field(0)), ModTime: int64(field(1)), ChangeTime: int64(field(2)), Device: field(3), Inode: field(4)}
}
