package worker

import (
	"io/fs"
	"os"
	"path/filepath"
)

// removeTree removes dir even when it holds read-only directories (the Go
// module cache is 0555/0444). It makes every real directory writable first;
// symlinks are never followed or chmodded.
func removeTree(dir string) error {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink == 0 && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}
