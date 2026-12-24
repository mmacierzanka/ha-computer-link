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
)

// setUp stands in for what the daemon can't do on Windows yet.
func setUp(string) {
	machineID = func() ([]byte, error) { return []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, nil }
	start := time.Now()
	clocks = func() (boot, monotonic time.Duration) {
		now := time.Since(start)
		return now, now
	}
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

func TestUnlockSettingIsMissing(t *testing.T) {
	f := newFixture(t)
	if code, body := f.local("GET", "/v1/settings", ""); code != 200 || len(body) != 1 {
		t.Errorf("%d %v", code, body)
	}
	if code, body := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 60, "allow_unlock": true}`); errorCode(body) != "invalid_request" || f.config.ShutdownDelaySeconds != defaultDelay {
		t.Errorf("%d %v, delay %d", code, body, f.config.ShutdownDelaySeconds)
	}
}
