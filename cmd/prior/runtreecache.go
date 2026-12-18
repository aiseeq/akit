package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

const runTreeCacheVersion = 4

type runTreeCache struct {
	Version int          `json:"version"`
	Root    string       `json:"root"`
	Dirs    []runTreeDir `json:"dirs"`
	Files   []string     `json:"files"`
}

type runTreeDir struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	ModTime    int64  `json:"mtime"`
	ChangeTime int64  `json:"ctime"`
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	Mode       uint32 `json:"mode"`
}

func runTreeCachePath(root string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return cachePath("runs-tree-" + hex.EncodeToString(sum[:]) + ".gob")
}

func loadRunTree(root string) ([]string, bool, error) {
	info, statErr := os.Stat(root)
	if statErr != nil && (errors.Is(statErr, fs.ErrNotExist) || errors.Is(statErr, syscall.ENOTDIR)) {
		return nil, false, statErr
	}
	if statErr == nil && !info.IsDir() {
		return nil, false, nil
	}
	data, err := os.ReadFile(runTreeCachePath(root))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Debug("prior run tree cache unavailable", "error", err)
		}
		return nil, false, nil
	}
	var cache runTreeCache
	if len(data) < 4 || binary.LittleEndian.Uint32(data) != crc32.ChecksumIEEE(data[4:]) ||
		gob.NewDecoder(bytes.NewReader(data[4:])).Decode(&cache) != nil ||
		cache.Version != runTreeCacheVersion || cache.Root != filepath.Clean(root) || len(cache.Dirs) == 0 {
		slog.Debug("prior run tree cache invalid", "path", runTreeCachePath(root))
		return nil, false, nil
	}
	changed, err := changedRunTreeDirs(root, cache.Dirs)
	if err != nil {
		return nil, false, err
	}
	if len(changed) == 0 {
		return cache.Files, true, nil
	}
	if !refreshRunTree(&cache, changed) {
		return nil, false, nil
	}
	saveRunTreeSnapshot(root, cache.Files, cache.Dirs)
	return cache.Files, true, nil
}

// Only ENOENT means a deleted directory. Other stat errors are returned to the caller.
func changedRunTreeDirs(root string, directories []runTreeDir) ([]string, error) {
	root = filepath.Clean(root)
	var changed []string
	for _, want := range directories {
		var got syscall.Stat_t
		if err := syscall.Stat(want.Path, &got); err != nil {
			if errors.Is(err, syscall.ENOENT) {
				changed = append(changed, want.Path)
				continue
			}
			if errors.Is(err, syscall.ENOTDIR) {
				ancestor, ancestorErr := nearestRunTreeDirectory(filepath.Dir(want.Path), root)
				if ancestorErr != nil {
					return nil, ancestorErr
				}
				changed = append(changed, ancestor)
				continue
			}
			return nil, fmt.Errorf("stat run tree directory %q: %w", want.Path, err)
		}
		if got.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			ancestor, err := nearestRunTreeDirectory(filepath.Dir(want.Path), root)
			if err != nil {
				return nil, err
			}
			changed = append(changed, ancestor)
			continue
		}
		if !runTreeDirMatches(want, &got) {
			changed = append(changed, want.Path)
		}
	}
	return changed, nil
}

func nearestRunTreeDirectory(path, root string) (string, error) {
	path = filepath.Clean(path)
	for {
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("no accessible run tree ancestor for %q", path)
		}
		var info syscall.Stat_t
		err := syscall.Stat(path, &info)
		if err == nil && info.Mode&syscall.S_IFMT == syscall.S_IFDIR {
			return path, nil
		}
		if err != nil && !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ENOTDIR) {
			return "", fmt.Errorf("stat run tree ancestor %q: %w", path, err)
		}
		parent := filepath.Dir(path)
		if parent == path {
			if err != nil {
				return "", fmt.Errorf("stat run tree ancestor %q: %w", path, err)
			}
			return "", fmt.Errorf("no accessible run tree ancestor for %q", path)
		}
		if path == root {
			if err != nil {
				return "", fmt.Errorf("stat run tree ancestor %q: %w", path, err)
			}
			return "", fmt.Errorf("run tree root %q is not a directory", root)
		}
		path = parent
	}
}

func refreshRunTree(cache *runTreeCache, changed []string) bool {
	sort.Slice(changed, func(i, j int) bool { return len(changed[i]) < len(changed[j]) })
	var refreshRoots []string
	for _, path := range changed {
		covered := false
		for _, refreshRoot := range refreshRoots {
			if path == refreshRoot || strings.HasPrefix(path, refreshRoot+string(filepath.Separator)) {
				covered = true
				break
			}
		}
		if !covered {
			refreshRoots = append(refreshRoots, path)
		}
	}
	dirs := make(map[string]runTreeDir, len(cache.Dirs))
	for _, dir := range cache.Dirs {
		dirs[dir.Path] = dir
	}
	files := make(map[string]struct{}, len(cache.Files))
	for _, file := range cache.Files {
		files[file] = struct{}{}
	}
	for _, refreshRoot := range refreshRoots {
		for path := range dirs {
			if path == refreshRoot || strings.HasPrefix(path, refreshRoot+string(filepath.Separator)) {
				delete(dirs, path)
			}
		}
		for path := range files {
			if strings.HasPrefix(path, refreshRoot+string(filepath.Separator)) {
				delete(files, path)
			}
		}
		if _, err := os.Stat(refreshRoot); err == nil {
			if !scanRunTreeDir(refreshRoot, dirs, files) {
				return false
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	cache.Dirs = cache.Dirs[:0]
	for _, dir := range dirs {
		cache.Dirs = append(cache.Dirs, dir)
	}
	sort.Slice(cache.Dirs, func(i, j int) bool { return cache.Dirs[i].Path < cache.Dirs[j].Path })
	cache.Files = cache.Files[:0]
	for file := range files {
		cache.Files = append(cache.Files, file)
	}
	slices.Sort(cache.Files)
	return true
}

func scanRunTreeDir(path string, dirs map[string]runTreeDir, files map[string]struct{}) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	entries, errs := readDirEntries(path)
	if len(errs) != 0 {
		return false
	}
	for _, entry := range entries {
		child := filepath.Join(path, entry.name)
		if entry.dir {
			if !scanRunTreeDir(child, dirs, files) {
				return false
			}
		} else if strings.HasSuffix(entry.name, ".md") {
			files[child] = struct{}{}
		}
	}
	after, err := os.Stat(path)
	if err != nil || !sameDirectorySnapshot(info, after) {
		return false
	}
	dirs[path] = runTreeDirFromInfo(path, after)
	return true
}

func saveRunTree(root string, _ []string) {
	files, dirs, errs := scanRunTreeSnapshot(root)
	if len(errs) != 0 || len(dirs) == 0 {
		return
	}
	saveRunTreeSnapshot(root, files, dirs)
}

func saveRunTreeSnapshot(root string, files []string, dirs []runTreeDir) {
	// Every query decodes the entire tree before checking the directory stats.
	var buf bytes.Buffer
	buf.Write(make([]byte, 4))
	cache := runTreeCache{Version: runTreeCacheVersion, Root: filepath.Clean(root), Files: files, Dirs: dirs}
	if err := gob.NewEncoder(&buf).Encode(cache); err != nil {
		logCacheError(err)
		return
	}
	data := buf.Bytes()
	binary.LittleEndian.PutUint32(data, crc32.ChecksumIEEE(data[4:]))
	logCacheError(replaceCacheBytes(runTreeCachePath(root), data, false))
}

func runTreeDirFromInfo(path string, info os.FileInfo) runTreeDir {
	device, inode, _ := fileIdentity(info)
	stat, _ := info.Sys().(*syscall.Stat_t)
	changeTime := int64(0)
	mode := uint32(info.Mode())
	if stat != nil {
		changeTime = stat.Ctim.Sec*1e9 + stat.Ctim.Nsec
		mode = stat.Mode
	}
	return runTreeDir{Path: path, Size: info.Size(), ModTime: info.ModTime().UnixNano(), ChangeTime: changeTime, Device: device, Inode: inode, Mode: mode}
}

func sameDirectorySnapshot(before, after os.FileInfo) bool {
	bd, bi, bok := fileIdentity(before)
	ad, ai, aok := fileIdentity(after)
	bs, bsok := before.Sys().(*syscall.Stat_t)
	as, asok := after.Sys().(*syscall.Stat_t)
	return bok && aok && bsok && asok && bd == ad && bi == ai && before.Size() == after.Size() &&
		before.ModTime().Equal(after.ModTime()) && before.Mode() == after.Mode() && bs.Ctim == as.Ctim
}

func runTreeDirMatches(want runTreeDir, got *syscall.Stat_t) bool {
	return got.Mode&syscall.S_IFMT == syscall.S_IFDIR && got.Size == want.Size &&
		got.Mtim.Sec*1e9+got.Mtim.Nsec == want.ModTime && got.Ctim.Sec*1e9+got.Ctim.Nsec == want.ChangeTime &&
		uint64(got.Dev) == want.Device && got.Ino == want.Inode && uint32(got.Mode) == want.Mode
}

func scanRunTreeSnapshot(root string) ([]string, []runTreeDir, []error) {
	var files []string
	var dirs []runTreeDir
	var walkErrors []error
	info, err := os.Lstat(root)
	if err != nil {
		return nil, nil, []error{err}
	}
	if !info.IsDir() {
		if strings.HasSuffix(root, ".md") {
			files = append(files, root)
		}
		return files, nil, nil
	}
	var walk func(string)
	walk = func(dir string) {
		before, err := os.Stat(dir)
		if err != nil {
			walkErrors = append(walkErrors, err)
			return
		}
		entries, errs := readDirEntries(dir)
		walkErrors = append(walkErrors, errs...)
		slices.SortFunc(entries, func(a, b dirEntry) int { return strings.Compare(a.name, b.name) })
		for _, entry := range entries {
			path := filepath.Join(dir, entry.name)
			if entry.dir {
				walk(path)
			} else if strings.HasSuffix(entry.name, ".md") {
				files = append(files, path)
			}
		}
		after, err := os.Stat(dir)
		if err != nil {
			walkErrors = append(walkErrors, err)
			return
		}
		if !sameDirectorySnapshot(before, after) {
			walkErrors = append(walkErrors, fs.ErrInvalid)
			return
		}
		dirs = append(dirs, runTreeDirFromInfo(dir, after))
	}
	walk(root)
	return files, dirs, walkErrors
}
