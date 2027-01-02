//go:build linux

package proc

import "syscall"

// openNoFollowFlags opens a file that must be the one at the path and not the target of a symlink placed there, without
// blocking on a fifo. Both are protections of the owner marker, which is read where another process may write it.
const openNoFollowFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
