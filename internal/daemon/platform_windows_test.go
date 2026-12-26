package daemon

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tests with it change the computer or need the usual name of the pipe, so only CI sets it.
const systemTests = "HA_COMPUTER_LINK_SYSTEM_TESTS"

// localSystemTest names a directory for the output of TestAsLocalSystem.
const localSystemTest = "HA_COMPUTER_LINK_LOCAL_SYSTEM_TEST"

// setUp replaces what the daemon reads from the system. The returned function undoes what outlives the tests.
func setUp(string) (cleanUp func()) {
	machineGUID = func() (string, error) { return "00010203-0405-0607-0809-0a0b0c0d0e0f", nil }
	if dir := os.Getenv(localSystemTest); dir != "" { // a service has no output of its own
		output, err := os.Create(filepath.Join(dir, "local-system.txt"))
		if err != nil {
			panic(err)
		}
		os.Stdout, os.Stderr = output, output
	}
	if os.Getenv(systemTests) != "" {
		if os.Getenv("GITHUB_ACTIONS") != "true" {
			panic(systemTests + " changes the computer, so it is only for CI")
		}
		return trustOnThisComputer(systemCA.cert)
	}
	// Go ignores SSL_CERT_FILE on Windows.
	os.Setenv("GODEBUG", "x509usefallbackroots=1")
	roots := x509.NewCertPool()
	roots.AddCert(systemCA.cert)
	x509.SetFallbackRoots(roots)
	return func() {}
}

func trustOnThisComputer(cert *x509.Certificate) (distrust func()) {
	check := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	name, err := windows.UTF16PtrFromString("ROOT")
	check(err)
	store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_SYSTEM_W, 0, 0, windows.CERT_SYSTEM_STORE_LOCAL_MACHINE, uintptr(unsafe.Pointer(name)))
	check(err)
	certificate, err := windows.CertCreateCertificateContext(windows.X509_ASN_ENCODING, &cert.Raw[0], uint32(len(cert.Raw)))
	check(err)
	defer windows.CertFreeCertificateContext(certificate)
	var stored *windows.CertContext
	check(windows.CertAddCertificateContextToStore(store, certificate, windows.CERT_STORE_ADD_ALWAYS, &stored))
	return func() {
		check(windows.CertDeleteCertificateFromStore(stored))
		check(windows.CertCloseStore(store, 0))
	}
}

func testPipeName() string {
	id := make([]byte, 16)
	rand.Read(id)
	return `\\.\pipe\ha-computer-link-test-` + hex.EncodeToString(id)
}

func listenTest(t *testing.T) (l net.Listener, dial func() (net.Conn, error)) {
	t.Helper()
	name := testPipeName()
	l, err := listenLocal(name)
	if err != nil {
		t.Fatal(err)
	}
	return l, func() (net.Conn, error) { return dialPipe(context.Background(), name, ownUser()) }
}

// checkPeer returns an error unless conn leads to this process.
func checkPeer(conn net.Conn) error {
	if user, err := peerUser(conn); err != nil || user != ownUser() {
		return errors.Join(errors.New("wrong peer "+user), err)
	}
	return nil
}

// accessTo returns the permissions of a file.
func accessTo(t *testing.T, path string) string {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor.String()
}

func checkPrivate(t *testing.T, path string) {
	t.Helper()
	descriptor, _ := windows.SecurityDescriptorFromString(stateFileAccess + "(A;;FA;;;" + ownUser() + ")")
	if got := accessTo(t, path); got != descriptor.String() {
		t.Errorf("permissions %s, want %s", got, descriptor)
	}
}

func unusedAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// asRestricted runs f in a thread that has lost the group disabled, and gets only what the group
// restricted would get too. Either may be empty.
func asRestricted(t *testing.T, disabled, restricted string, f func()) {
	t.Helper()
	list := func(sid string) (count uintptr, first uintptr, keep *windows.SIDAndAttributes) {
		if sid == "" {
			return 0, 0, nil
		}
		parsed, err := windows.StringToSid(sid)
		if err != nil {
			t.Fatal(err)
		}
		keep = &windows.SIDAndAttributes{Sid: parsed}
		return 1, uintptr(unsafe.Pointer(keep)), keep
	}
	disabledCount, disabledFirst, keepDisabled := list(disabled)
	restrictedCount, restrictedFirst, keepRestricted := list(restricted)
	var process, primary, token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &process); err != nil {
		t.Fatal(err)
	}
	defer process.Close()
	create := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	ok, _, err := create.Call(uintptr(process), 0, disabledCount, disabledFirst, 0, 0, restrictedCount, restrictedFirst, uintptr(unsafe.Pointer(&primary)))
	runtime.KeepAlive(keepDisabled)
	runtime.KeepAlive(keepRestricted)
	if ok == 0 {
		t.Fatal(err)
	}
	defer primary.Close()
	err = windows.DuplicateTokenEx(primary, windows.TOKEN_IMPERSONATE|windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &token)
	if err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.SetThreadToken(nil, token); err != nil {
		t.Fatal(err)
	}
	defer windows.RevertToSelf()
	f()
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
	if code, body := f.local("GET", "/v1/settings", ""); code != 200 || len(body) != 5 || body["allow_unlock"] != nil {
		t.Errorf("%d %v", code, body)
	}
	if code, body := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 60, "allow_unlock": true}`); errorCode(body) != "invalid_request" || f.config.ShutdownDelaySeconds != defaultDelay {
		t.Errorf("%d %v, delay %d", code, body, f.config.ShutdownDelaySeconds)
	}
}
