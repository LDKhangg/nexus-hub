//go:build unix

package worker

import (
	"os"
	"syscall"
)

// createNew creates path exclusively (mode 0600) and never follows a symlink.
func createNew(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}

// openNoFollow opens path read-only and never follows a symlink.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// openNoFollowAppend opens an existing path for appending, never follows a
// symlink and never blocks on a FIFO.
func openNoFollowAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
