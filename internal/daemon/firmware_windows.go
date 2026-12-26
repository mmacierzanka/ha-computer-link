package daemon

import (
	"fmt"
	"io/fs"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	globalVariables = "{8be4df61-93ca-11d2-aa0d-00e098032b8c}"
	// Kept without power, and usable by boot loaders and the running system.
	bootNextAttributes = 0x7
)

var (
	getFirmwareVariableW = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetFirmwareEnvironmentVariableExW")
	setFirmwareVariableW = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetFirmwareEnvironmentVariableExW")
)

func (c *windowsCalls) read(name string) ([]byte, error) {
	buffer := make([]byte, maxBootEntrySize)
	size, err := c.getVariable(name, buffer)
	switch err {
	case nil:
		return buffer[:size], nil
	case windows.ERROR_ENVVAR_NOT_FOUND:
		return nil, fs.ErrNotExist
	case windows.ERROR_INVALID_FUNCTION:
		return nil, fmt.Errorf("the computer wasn't started with UEFI: %w", err)
	}
	return nil, err
}

func (c *windowsCalls) write(name string, content []byte) error { return c.setVariable(name, content) }

// getVariable must only be called through windowsCalls. It needs SeSystemEnvironmentPrivilege.
func getVariable(name string, buffer []byte) (size int, err error) {
	variable, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	n, _, err := getFirmwareVariableW.Call(uintptr(unsafe.Pointer(variable)),
		uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(globalVariables))),
		uintptr(unsafe.Pointer(unsafe.SliceData(buffer))), uintptr(len(buffer)), 0)
	if n == 0 {
		return 0, err
	}
	return int(n), nil
}

// setVariable must only be called through windowsCalls. It needs SeSystemEnvironmentPrivilege.
func setVariable(name string, content []byte) error {
	variable, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	ok, _, err := setFirmwareVariableW.Call(uintptr(unsafe.Pointer(variable)),
		uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(globalVariables))),
		uintptr(unsafe.Pointer(unsafe.SliceData(content))), uintptr(len(content)), bootNextAttributes)
	if ok == 0 {
		return err
	}
	return nil
}
