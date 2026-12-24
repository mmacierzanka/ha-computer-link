package daemon

import (
	"net"

	"golang.org/x/sys/windows"
)

// interfaceDetails returns the type and the Wake-on-LAN setting of a network interface.
//
// shortcut: the setting is always unknown, which docs/api.md allows. Read it when there is a real
// computer with a network card to try it on.
func interfaceDetails(iface *net.Interface) (kind, wakeOnLAN string) {
	row := windows.MibIfRow2{InterfaceIndex: uint32(iface.Index)}
	if err := windows.GetIfEntry2Ex(windows.MibIfEntryNormalWithoutStatistics, &row); err != nil {
		return "other", "unknown"
	}
	return interfaceType(row.Type, row.InterfaceAndOperStatusFlags), "unknown"
}

func interfaceType(kind uint32, flags uint8) string {
	const hardwareInterface = 1 // the first bit, not set for a virtual one
	if flags&hardwareInterface == 0 {
		return "other"
	}
	switch kind {
	case windows.IF_TYPE_ETHERNET_CSMACD:
		return "ethernet"
	case windows.IF_TYPE_IEEE80211:
		return "wifi"
	}
	return "other"
}
