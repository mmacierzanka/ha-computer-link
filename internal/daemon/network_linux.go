package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strings"
)

// interfaceDetails returns the type and the Wake-on-LAN setting of a network interface.
func interfaceDetails(iface *net.Interface) (kind, wakeOnLAN string) {
	kind, wakeOnLAN = "other", "unknown"
	sys := filepath.Join("/sys/class/net", iface.Name)
	hardwareType, _ := os.ReadFile(filepath.Join(sys, "type"))
	if exists(filepath.Join(sys, "phy80211")) || exists(filepath.Join(sys, "wireless")) {
		kind = "wifi"
	} else if strings.TrimSpace(string(hardwareType)) == "1" && exists(filepath.Join(sys, "device")) {
		kind = "ethernet" // ARPHRD_ETHER backed by a device, so not a bridge or a tunnel
	}
	wakeup, _ := os.ReadFile(filepath.Join(sys, "device/power/wakeup"))
	if state := strings.TrimSpace(string(wakeup)); state == "enabled" || state == "disabled" {
		wakeOnLAN = state
	}
	return kind, wakeOnLAN
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
