package daemon

import (
	"os"
	"path/filepath"
)

type unlockSettings struct {
	AllowUnlock bool `json:"allow_unlock"`
}

func (s unlockSettings) unlockAllowed() bool { return s.AllowUnlock }

// checkSystemsFile has nothing to check, because only the service can write to its directory.
func checkSystemsFile(string) error { return nil }

// createPrivate creates a file that no other user can read.
func createPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
}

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
