package daemon

import (
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

var machineIDPath = "/etc/machine-id"

// machineID returns the 16 bytes that identify this installation of the system.
func machineID() ([]byte, error) {
	data, err := os.ReadFile(machineIDPath)
	if err != nil {
		return nil, err
	}
	id, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(id) != 16 {
		return nil, fmt.Errorf("%s doesn't contain a machine ID", machineIDPath)
	}
	return id, nil
}
