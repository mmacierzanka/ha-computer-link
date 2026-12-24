package daemon

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// setUp stands in for what the daemon can't do on Windows yet.
func setUp(string) {
	machineGUID = func() (string, error) { return "00010203-0405-0607-0809-0a0b0c0d0e0f", nil }
	ownUser = func() string { return "S-1-5-21-1" }
	peerUser = func(net.Conn) (string, error) { return ownUser(), nil }

	// Go ignores SSL_CERT_FILE on Windows.
	os.Setenv("GODEBUG", "x509usefallbackroots=1")
	roots := x509.NewCertPool()
	roots.AddCert(systemCA.cert)
	x509.SetFallbackRoots(roots)
}

func listenTest(t *testing.T) (l net.Listener, dial func() (net.Conn, error)) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l, func() (net.Conn, error) { return net.Dial("tcp", l.Addr().String()) }
}

func checkPeer(net.Conn) error { return nil }

// checkPrivate has nothing to check, because Windows has no file modes.
func checkPrivate(*testing.T, string) {}

func unusedAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestRunRefusesToStart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if err := Run(context.Background(), Options{StateDir: state}); err != errUnsupported {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state directory: %v", err)
	}
}

func TestMachineGUID(t *testing.T) {
	defer func(old func() (string, error)) { machineGUID = old }(machineGUID)
	for _, guid := range []string{"", "0001", "00010203-0405-0607-0809-0a0b0c0d0e0g"} {
		machineGUID = func() (string, error) { return guid, nil }
		if id, err := machineID(); err == nil {
			t.Errorf("%q: %x", guid, id)
		}
	}
}

func TestClocks(t *testing.T) {
	boot, monotonic := clocks()
	if boot < time.Second || monotonic < time.Second || boot < monotonic-time.Second {
		t.Fatalf("%s and %s", boot, monotonic)
	}
	time.Sleep(200 * time.Millisecond)
	laterBoot, laterMonotonic := clocks()
	for _, passed := range []time.Duration{laterBoot - boot, laterMonotonic - monotonic} {
		if passed < 150*time.Millisecond || passed > 5*time.Second {
			t.Errorf("%s passed", passed)
		}
	}
}

func TestInterfaceType(t *testing.T) {
	for _, tc := range []struct {
		kind  uint32
		flags uint8
		want  string
	}{
		{windows.IF_TYPE_ETHERNET_CSMACD, 1, "ethernet"},
		{windows.IF_TYPE_ETHERNET_CSMACD, 5, "ethernet"},
		{windows.IF_TYPE_ETHERNET_CSMACD, 4, "other"}, // virtual
		{windows.IF_TYPE_IEEE80211, 1, "wifi"},
		{windows.IF_TYPE_TUNNEL, 1, "other"},
	} {
		if got := interfaceType(tc.kind, tc.flags); got != tc.want {
			t.Errorf("%d with flags %d: %s", tc.kind, tc.flags, got)
		}
	}
}

func TestUnlockSettingIsMissing(t *testing.T) {
	f := newFixture(t)
	if code, body := f.local("GET", "/v1/settings", ""); code != 200 || len(body) != 1 {
		t.Errorf("%d %v", code, body)
	}
	if code, body := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 60, "allow_unlock": true}`); errorCode(body) != "invalid_request" || f.config.ShutdownDelaySeconds != defaultDelay {
		t.Errorf("%d %v, delay %d", code, body, f.config.ShutdownDelaySeconds)
	}
}
