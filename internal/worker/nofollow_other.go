//go:build !unix

package worker

import "os"

// createNew creates path exclusively (mode 0600).
func createNew(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// openNoFollow opens path read-only.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }

// openNoFollowAppend opens an existing path for appending.
func openNoFollowAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
}
