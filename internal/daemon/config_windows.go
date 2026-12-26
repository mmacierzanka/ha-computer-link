package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/windows"
)

const (
	administratorsSID = "S-1-5-32-544"

	// Only for SYSTEM and Administrators, and nothing is inherited from %ProgramData%.
	stateDirAccess  = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	stateFileAccess = "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
)

// unlockSettings is empty, because the service can't unlock the screen.
type unlockSettings struct{}

func (unlockSettings) unlockAllowed() bool { return false }

// DefaultStateDir returns "" when Windows doesn't tell where %ProgramData% is.
func DefaultStateDir() string {
	data, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return ""
	}
	return filepath.Join(data, "ha-computer-link")
}

// prepareStateDir creates the directory if necessary, and returns an error when it or the
// configuration belongs to someone who isn't trusted. A custom directory may also belong to the
// user that runs the service and keeps its permissions.
func prepareStateDir(dir string, custom bool) error {
	if dir == "" {
		return errors.New("there is no directory for the configuration")
	}
	trusted := trustedOwners(custom)
	if custom {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := checkOwner(dir, trusted, ""); err != nil {
			return err
		}
	} else {
		attributes, err := securityAttributes("O:BA" + stateDirAccess)
		if err != nil {
			return err
		}
		path, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
		if err := windows.CreateDirectory(path, attributes); err != nil && err != windows.ERROR_ALREADY_EXISTS {
			return &fs.PathError{Op: "create", Path: dir, Err: err}
		}
		if err := checkOwner(dir, trusted, stateDirAccess); err != nil {
			return err
		}
	}
	err := checkStateFile(filepath.Join(dir, "config.json"), custom)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func trustedOwners(custom bool) []string {
	trusted := []string{superuser, administratorsSID}
	if custom {
		trusted = append(trusted, ownUser())
	}
	return trusted
}

func checkStateFile(path string, custom bool) error {
	access := stateFileAccess
	if custom {
		access = ""
	}
	return checkOwner(path, trustedOwners(custom), access)
}

// checkExtraFile applies the rules for config.json to settings.json and systems.json.
func checkExtraFile(path string) error {
	return checkStateFile(path, filepath.Dir(path) != DefaultStateDir())
}

// checkOwner returns an error when path doesn't belong to one of trusted, otherwise it sets the
// permissions to access, unless that is empty.
func checkOwner(path string, trusted []string, access string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	rights := uint32(windows.READ_CONTROL)
	if access != "" {
		rights |= windows.WRITE_DAC
	}
	// A link itself, not what it leads to: anyone may have created it.
	file, err := windows.CreateFile(name, rights, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(file)
	owner, err := ownerOf(file, windows.SE_FILE_OBJECT)
	if err != nil {
		return &fs.PathError{Op: "read the owner of", Path: path, Err: err}
	}
	if !slices.Contains(trusted, owner) {
		return fmt.Errorf("%s belongs to %s, so it may have been planted: check it and delete it", path, owner)
	}
	if access == "" {
		return nil
	}
	descriptor, err := windows.SecurityDescriptorFromString(access)
	if err != nil {
		return err
	}
	list, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	err = windows.SetSecurityInfo(file, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, list, nil)
	if err != nil {
		return &fs.PathError{Op: "protect", Path: path, Err: err}
	}
	return nil
}

// createPrivate creates a file that no other user can read. An existing one could belong to someone
// else or be open, so it is replaced.
func createPrivate(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	if err := windows.DeleteFile(name); err != nil && err != windows.ERROR_FILE_NOT_FOUND {
		return nil, &fs.PathError{Op: "delete", Path: path, Err: err}
	}
	attributes, err := securityAttributes(fmt.Sprintf("%s(A;;FA;;;%s)", stateFileAccess, ownUser()))
	if err != nil {
		return nil, err
	}
	file, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, attributes, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "create", Path: path, Err: err}
	}
	return os.NewFile(uintptr(file), path), nil
}

// replaceFile moves tmp to path. After it returns, a power loss doesn't undo that.
func replaceFile(tmp, path string) error {
	from, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "rename", Old: tmp, New: path, Err: err}
	}
	return nil
}
