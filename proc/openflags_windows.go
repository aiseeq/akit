//go:build windows

package proc

// openNoFollowFlags: Windows has no O_NOFOLLOW, and a symlink is followed by the open itself. The owner marker checks
// that matter are the ones around the open: Lstat says it is a regular file, and the second Stat of the open file says
// it still is. Nothing is added to the os flags.
const openNoFollowFlags = 0
