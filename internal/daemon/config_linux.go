package daemon

import (
	"os"
	"path/filepath"
)

// replaceFile moves tmp to path. After it returns, a power loss doesn't undo that.
func replaceFile(tmp, path string) error {
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	// Without this a power loss could bring a replaced key back.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
