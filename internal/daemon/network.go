package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strings"
)

type networkInfo struct {
	Interface string `json:"interface"`
	MAC       string `json:"mac"`
	Type      string `json:"type"`
	WakeOnLAN string `json:"wake_on_lan"`
}

// describeInterface returns nil when the interface doesn't exist or has no
// 6-byte hardware address, like a VPN tunnel: it can't be woken up.
func describeInterface(name string) *networkInfo {
	iface, err := net.InterfaceByName(name)
	if err != nil || len(iface.HardwareAddr) != 6 {
		return nil
	}
	info := &networkInfo{Interface: name, MAC: iface.HardwareAddr.String(), Type: "other", WakeOnLAN: "unknown"}
	sys := filepath.Join("/sys/class/net", name)
	hardwareType, _ := os.ReadFile(filepath.Join(sys, "type"))
	if exists(filepath.Join(sys, "phy80211")) || exists(filepath.Join(sys, "wireless")) {
		info.Type = "wifi"
	} else if strings.TrimSpace(string(hardwareType)) == "1" && exists(filepath.Join(sys, "device")) {
		info.Type = "ethernet" // ARPHRD_ETHER backed by a device, so not a bridge or a tunnel
	}
	wakeup, _ := os.ReadFile(filepath.Join(sys, "device/power/wakeup"))
	if state := strings.TrimSpace(string(wakeup)); state == "enabled" || state == "disabled" {
		info.WakeOnLAN = state
	}
	return info
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// interfaceOf returns the name of the interface that owns a local address, or "".
func interfaceOf(ip net.IP, zone string) string {
	if zone != "" {
		return zone
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP.Equal(ip) {
				return iface.Name
			}
		}
	}
	return ""
}

func defaultRouteInterface() string {
	// Connecting a UDP socket only does a route lookup, nothing is sent.
	for _, target := range []string{"192.0.2.1:9", "[2001:db8::1]:9"} {
		conn, err := net.Dial("udp", target)
		if err != nil {
			continue
		}
		local := conn.LocalAddr().(*net.UDPAddr)
		conn.Close()
		if name := interfaceOf(local.IP, local.Zone); name != "" {
			return name
		}
	}
	return ""
}
