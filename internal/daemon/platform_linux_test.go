package daemon

import (
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// setUp replaces what the daemon reads from the system.
func setUp(dir string) (cleanUp func()) {
	machineIDPath = filepath.Join(dir, "machine-id")
	os.WriteFile(machineIDPath, []byte("000102030405060708090a0b0c0d0e0f\n"), 0o600)
	bundle := filepath.Join(dir, "ca.pem")
	os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: systemCA.cert.Raw}), 0o600)
	os.Setenv("SSL_CERT_FILE", bundle)
	os.Setenv("SSL_CERT_DIR", dir)
	return func() {}
}

func listenTest(t *testing.T) (l net.Listener, dial func() (net.Conn, error)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.sock")
	l, err := listenLocal(path)
	if err != nil {
		t.Fatal(err)
	}
	return l, func() (net.Conn, error) { return net.Dial("unix", path) }
}

// checkPeer returns an error unless conn leads to this process.
func checkPeer(conn net.Conn) error {
	uid, pidfd, err := peerProcess(conn)
	if err != nil {
		return err
	}
	defer syscall.Close(pidfd)
	if uid != uint32(os.Getuid()) || pidfd < 0 {
		return errors.New("wrong peer")
	}
	return nil
}

func checkPrivate(t *testing.T, path string) {
	t.Helper()
	if info, _ := os.Stat(path); info.Mode() != 0o600 {
		t.Errorf("mode %s", info.Mode())
	}
}

// unusedAddress is bound but not listening, so that no other program gets the port.
func unusedAddress(t *testing.T) string {
	t.Helper()
	bound, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(bound) })
	if err := syscall.Bind(bound, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	name, _ := syscall.Getsockname(bound)
	return fmt.Sprintf("127.0.0.1:%d", name.(*syscall.SockaddrInet4).Port)
}
