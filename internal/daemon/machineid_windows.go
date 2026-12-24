package daemon

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// A variable, because the tests replace it.
var machineGUID = func() (string, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return "", err
	}
	defer key.Close()
	guid, _, err := key.GetStringValue("MachineGuid")
	return guid, err
}

// machineID returns the 16 bytes that identify this installation of the system.
func machineID() ([]byte, error) {
	guid, err := machineGUID()
	if err != nil {
		return nil, fmt.Errorf("read MachineGuid: %w", err)
	}
	id, err := hex.DecodeString(strings.ReplaceAll(guid, "-", ""))
	if err != nil || len(id) != 16 {
		return nil, errors.New("MachineGuid isn't a machine ID")
	}
	return id, nil
}
