package taskstate

import (
	"os"
	"sync"
	"time"
)

// A process waiting its turn asks for the same ticket every second; it need not list the task folders each time.
// The path found is good while no folder has changed: a file made, renamed or moved changes the time of its folder.
// The ticket itself is read on every call.

// folderClock is not less than the step of file times on any file system in use, two seconds on FAT: a folder changed
// later than that before a listing may change again without a new time, and its listing is not remembered.
const folderClock = 2 * time.Second

type stampKey struct{ project, stamp, slug string }

type stampPlace struct {
	path string
	dirs []os.FileInfo
}

var (
	stampPlacesMu sync.Mutex
	stampPlaces   = map[stampKey]stampPlace{}
)

// statDirs returns nil for a folder that cannot be read: it equals only another nil.
func statDirs(dirs []string) []os.FileInfo {
	infos := make([]os.FileInfo, len(dirs))
	for i, dir := range dirs {
		if info, err := os.Stat(dir); err == nil {
			infos[i] = info
		}
	}
	return infos
}

func rememberedStamp(key stampKey, dirs []os.FileInfo) (string, bool) {
	stampPlacesMu.Lock()
	defer stampPlacesMu.Unlock()
	place, ok := stampPlaces[key]
	if !ok || len(place.dirs) != len(dirs) {
		return "", false
	}
	for i, was := range place.dirs {
		now := dirs[i]
		if (was == nil) != (now == nil) || was != nil && (!os.SameFile(was, now) || !was.ModTime().Equal(now.ModTime())) {
			delete(stampPlaces, key)
			return "", false
		}
	}
	return place.path, true
}

// rememberStamp takes the folders as they were before the listing.
func rememberStamp(key stampKey, path string, dirs []os.FileInfo) {
	for _, info := range dirs {
		if info != nil && time.Since(info.ModTime()) < folderClock {
			return
		}
	}
	stampPlacesMu.Lock()
	defer stampPlacesMu.Unlock()
	stampPlaces[key] = stampPlace{path: path, dirs: dirs}
}
