package daemon

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type fakeSystem struct {
	mu           sync.Mutex
	at           time.Time
	blocked      bool
	allow        bool
	authorizeErr error
	asked        int
	scheduledErr error
}

func (f *fakeSystem) scheduled(context.Context) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.at, f.scheduledErr
}

func (f *fakeSystem) schedule(_ context.Context, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocked {
		return errBlocked
	}
	f.at = at
	return nil
}

func (f *fakeSystem) cancel(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at = time.Time{}
	return nil
}

func (f *fakeSystem) authorize(_ context.Context, uid uint32, pidfd int) (bool, error) {
	if uid != uint32(os.Getuid()) || pidfd < 0 {
		return false, errors.New("wrong peer")
	}
	f.asked++
	return f.allow, f.authorizeErr
}

type fixture struct {
	*daemon
	t      *testing.T
	system *fakeSystem
	token  string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	sys := &fakeSystem{allow: true}
	d, err := newDaemon(Options{Version: "test", StateDir: t.TempDir(), Port: freePort(t)}, sys)
	if err != nil {
		t.Fatal(err)
	}
	// Otherwise the test process would count as the daemon's own uid.
	d.ownUID++
	t.Cleanup(d.stopListener)
	return &fixture{daemon: d, t: t, system: sys}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func (f *fixture) localClient() *http.Client {
	f.t.Helper()
	path := filepath.Join(f.t.TempDir(), "agent.sock")
	l, err := listenLocal(path)
	if err != nil {
		f.t.Fatal(err)
	}
	server := &http.Server{Handler: f.handler(false), ConnContext: withConn}
	go server.Serve(l)
	f.t.Cleanup(func() { server.Close() })
	return &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return net.Dial("unix", path)
	}}}
}

func (f *fixture) local(method, path, body string) (int, map[string]any) {
	f.t.Helper()
	return f.do(f.localClient(), "http://localhost"+path, method, body)
}

func (f *fixture) network(method, path string) (int, map[string]any) {
	f.t.Helper()
	server := httptest.NewServer(f.handler(true))
	defer server.Close()
	return f.do(server.Client(), server.URL+path, method, "")
}

func (f *fixture) do(client *http.Client, url, method, body string) (int, map[string]any) {
	f.t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if f.token != "" {
		req.Header.Set("Authorization", "Bearer "+f.token)
	}
	resp, err := client.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var result map[string]any
	if data, _ := io.ReadAll(resp.Body); len(data) > 0 {
		if err := json.Unmarshal(data, &result); err != nil {
			f.t.Fatalf("%s %s: %v in %q", method, url, err, data)
		}
	}
	return resp.StatusCode, result
}

func (f *fixture) createToken() {
	f.t.Helper()
	code, body := f.local("POST", "/v1/token", "")
	if code != http.StatusCreated {
		f.t.Fatalf("create token: %d %v", code, body)
	}
	f.token = body["token"].(string)
}

func errorCode(body map[string]any) any {
	e, _ := body["error"].(map[string]any)
	return e["code"]
}

func requireNonRoot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is always allowed")
	}
}

func TestAccess(t *testing.T) {
	const missing, denied, wrongMethod = 404, 401, 405
	for _, tc := range []struct {
		method, path               string
		noToken, withToken, socket int
	}{
		{"GET", "/v1/ping", 200, 200, 200},
		{"GET", "/v1/status", denied, 200, 200},
		{"POST", "/v1/shutdown", denied, 202, missing},
		{"DELETE", "/v1/shutdown", denied, 204, 204},
		{"GET", "/v1/events", missing, missing, 0},
		{"GET", "/v1/settings", missing, missing, 200},
		{"PATCH", "/v1/settings", missing, missing, 200},
		{"POST", "/v1/token", missing, missing, 201},
		{"PUT", "/v1/shutdown", wrongMethod, wrongMethod, wrongMethod},
		{"PUT", "/v1/token", missing, missing, wrongMethod},
		{"GET", "/v1/nothing", missing, missing, missing},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			f := newFixture(t)
			if code, _ := f.network(tc.method, tc.path); code != tc.noToken {
				t.Errorf("no token created: got %d, want %d", code, tc.noToken)
			}
			f.createToken()
			right := f.token
			f.token = right[1:]
			if code, _ := f.network(tc.method, tc.path); code != tc.noToken {
				t.Errorf("wrong token: got %d, want %d", code, tc.noToken)
			}
			f.token = right
			if code, _ := f.network(tc.method, tc.path); code != tc.withToken {
				t.Errorf("token: got %d, want %d", code, tc.withToken)
			}
			if tc.socket != 0 {
				if code, _ := f.local(tc.method, tc.path, "{}"); code != tc.socket {
					t.Errorf("socket: got %d, want %d", code, tc.socket)
				}
			}
		})
	}
}

func TestAdministrator(t *testing.T) {
	requireNonRoot(t)
	for _, endpoint := range [][2]string{{"PATCH", "/v1/settings"}, {"POST", "/v1/token"}} {
		f := newFixture(t)
		f.system.allow = false
		code, body := f.local(endpoint[0], endpoint[1], `{"shutdown_delay_seconds": 60}`)
		if code != http.StatusForbidden || errorCode(body) != "forbidden" {
			t.Errorf("refused: %d %v", code, body)
		}
		f.system.authorizeErr = errors.New("polkit is down")
		if code, _ := f.local(endpoint[0], endpoint[1], `{}`); code != http.StatusInternalServerError {
			t.Errorf("polkit error: %d", code)
		}
		if f.config.ShutdownDelaySeconds != defaultDelay || f.config.Token != nil {
			t.Errorf("changed without authorization: %+v", f.config)
		}

		f.system.asked = 0
		f.ownUID = uint32(os.Getuid())
		if code, _ := f.local(endpoint[0], endpoint[1], `{}`); code >= 300 || f.system.asked != 0 {
			t.Errorf("own uid: %d, polkit asked %d times", code, f.system.asked)
		}
	}
}

func TestShutdownEarlierTimeWins(t *testing.T) {
	f := newFixture(t)
	f.createToken()

	before := time.Now()
	code, body := f.network("POST", "/v1/shutdown")
	first := f.system.at
	if code != 202 || body["at"] != first.Format(time.RFC3339) {
		t.Fatalf("first request: %d %v, scheduled %s", code, body, first)
	}
	if delay := first.Sub(before); delay < defaultDelay*time.Second || delay > (defaultDelay+2)*time.Second {
		t.Errorf("scheduled in %s", delay)
	}

	f.system.at = first.Add(-5 * time.Second)
	earlier := f.system.at
	if code, body := f.network("POST", "/v1/shutdown"); code != 200 || !f.system.at.Equal(earlier) || body["at"] != earlier.Format(time.RFC3339) {
		t.Errorf("earlier one pending: %d %v, scheduled %s", code, body, f.system.at)
	}

	f.system.at = first.Add(time.Hour)
	if code, _ := f.network("POST", "/v1/shutdown"); code != 202 || !f.system.at.Before(first.Add(time.Minute)) {
		t.Errorf("later one pending: %d, scheduled %s", code, f.system.at)
	}

	f.system.at, f.system.blocked = time.Time{}, true
	if code, body := f.network("POST", "/v1/shutdown"); code != 409 || errorCode(body) != "blocked" {
		t.Errorf("inhibited: %d %v", code, body)
	}

	f.system.scheduledErr = errors.New("logind is down")
	if code, body := f.network("POST", "/v1/shutdown"); code != 500 || errorCode(body) != "internal" {
		t.Errorf("logind down: %d %v", code, body)
	}
}

func TestCancelShutdown(t *testing.T) {
	f := newFixture(t)
	f.createToken()
	for name, request := range map[string]func() (int, map[string]any){
		"network": func() (int, map[string]any) { return f.network("DELETE", "/v1/shutdown") },
		"local":   func() (int, map[string]any) { return f.local("DELETE", "/v1/shutdown", "") },
	} {
		f.system.at = time.Now().Add(time.Minute)
		if code, _ := request(); code != 204 || !f.system.at.IsZero() {
			t.Errorf("%s: %d, still scheduled for %s", name, code, f.system.at)
		}
	}
}

func TestPowerOffTime(t *testing.T) {
	at := time.Date(2026, 12, 22, 20, 15, 30, 0, time.UTC)
	if got := powerOffTime("poweroff", uint64(at.UnixMicro())); !got.Equal(at) {
		t.Errorf("power-off: %s", got)
	}
	for _, kind := range []string{"", "reboot", "suspend"} {
		if got := powerOffTime(kind, uint64(at.UnixMicro())); !got.IsZero() {
			t.Errorf("%q: %s", kind, got)
		}
	}
	for _, usec := range []uint64{5_000_000, math.MaxUint64} {
		if got := powerOffTime("poweroff", usec); time.Since(got).Abs() > time.Minute {
			t.Errorf("powering off with time %d: %s", usec, got)
		}
	}
}

func TestSettings(t *testing.T) {
	f := newFixture(t)
	for body, want := range map[string]string{
		`{"shutdown_delay_seconds": 4}`:     "invalid_delay",
		`{"shutdown_delay_seconds": 601}`:   "invalid_delay",
		`{"shutdown_delay_seconds": "60"}`:  "invalid_request",
		`{"shutdown_delay_seconds": 6.5}`:   "invalid_request",
		`{"shutdown_delay_seconds": null}`:  "invalid_request",
		`{"delay": 60}`:                     "invalid_request",
		`{"port": 80}`:                      "invalid_request",
		`{"shutdown_delay_seconds": 60} {}`: "invalid_request",
		`{"shutdown_delay_seconds": 60`:     "invalid_request",
		``:                                  "invalid_request",
		`{"shutdown_delay_seconds": 60, "https": {"enabled": true}}`:                 "certificate_missing",
		`{"shutdown_delay_seconds": 60, "https": {"cert_file": "cert.pem"}}`:         "certificate_missing",
		`{"shutdown_delay_seconds": 60, "https": {"cert_file": "/a", "x": 1}}`:       "invalid_request",
		`{"https": {"enabled": true, "cert_file": "/missing", "key_file": "/none"}}`: "certificate_unreadable",
	} {
		code, result := f.local("PATCH", "/v1/settings", body)
		if errorCode(result) != want || (code != 400 && code != 422) || (code == 400) != (want == "invalid_request") {
			t.Errorf("%s: got %d %v, want %s", body, code, result, want)
		}
	}
	if _, err := os.Stat(f.configPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a rejected change was saved: %v", err)
	}

	for _, delay := range []string{"5", "600"} {
		if code, _ := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": `+delay+`}`); code != 200 {
			t.Errorf("delay %s: %d", delay, code)
		}
	}
	f.local("PATCH", "/v1/settings", `{"https": {"cert_file": "/c"}}`)
	f.local("PATCH", "/v1/settings", `{"https": {"key_file": "/k"}}`)
	want := settings{600, httpsSettings{false, "/c", "/k"}}
	saved, err := loadConfig(f.configPath)
	if err != nil || saved.settings != want || f.config.settings != want {
		t.Errorf("saved %+v (%v), in memory %+v, want %+v", saved, err, f.config, want)
	}
	if info, _ := os.Stat(f.configPath); info.Mode() != 0o600 {
		t.Errorf("mode %s", info.Mode())
	}

	// The certificate stays unchecked when only the delay changes.
	f.config.HTTPS.Enabled = true
	if code, _ := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 30}`); code != 200 {
		t.Errorf("delay with a broken certificate: %d", code)
	}

	os.RemoveAll(filepath.Dir(f.configPath))
	if code, _ := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 40}`); code != 500 || f.config.ShutdownDelaySeconds != 30 {
		t.Errorf("failed save: %d, delay %d", code, f.config.ShutdownDelaySeconds)
	}
}

func TestTokenReplacement(t *testing.T) {
	f := newFixture(t)
	f.createToken()
	first := f.token
	if len(first) != 43 {
		t.Errorf("token %q", first)
	}
	if data, _ := os.ReadFile(f.configPath); strings.Contains(string(data), first) || !strings.Contains(string(data), hashToken(first)) {
		t.Errorf("stored: %s", data)
	}
	f.createToken()
	second := f.token
	f.token = first
	if code, _ := f.network("GET", "/v1/status"); code != 401 {
		t.Errorf("old token: %d", code)
	}
	if f.lastContact != nil {
		t.Error("a rejected request counts as contact")
	}
	recorder := httptest.NewRecorder()
	f.handler(true).ServeHTTP(recorder, httptest.NewRequest("GET", "/v1/status", nil))
	if got := recorder.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate: %q", got)
	}
	f.token = second
	if code, body := f.network("GET", "/v1/status"); code != 200 || body["last_contact"] == nil {
		t.Errorf("new token: %d %v", code, body)
	}
}

func TestCorruptConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, content := range []string{
		``, `{`, `null`, `{"port": 0}`, `{"port": 8127, "x": 1}`, `{"shutdown_delay_seconds": 1}`,
		`{"token": {"sha256": "", "created_at": "2026-01-01T00:00:00Z"}}`,
	} {
		os.WriteFile(path, []byte(content), 0o600)
		if _, err := newDaemon(Options{StateDir: filepath.Dir(path)}, nil); err == nil {
			t.Errorf("%q was accepted", content)
		}
		if data, _ := os.ReadFile(path); string(data) != content {
			t.Errorf("%q was overwritten with %q", content, data)
		}
	}
	os.WriteFile(path, []byte(`{"port": 18127}`), 0o600)
	if d, err := newDaemon(Options{StateDir: filepath.Dir(path)}, nil); err != nil || d.port != 18127 || d.config.ShutdownDelaySeconds != defaultDelay {
		t.Errorf("partial configuration: %v", err)
	}
}

// writeCertificate creates name.crt and name.key and returns their settings.
func writeCertificate(t *testing.T, dir, name string, notBefore, notAfter time.Time) httpsSettings {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	https := httpsSettings{true, filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")}
	os.WriteFile(https.CertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0o600)
	os.WriteFile(https.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)
	return https
}

func TestCertificateChecks(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	good := writeCertificate(t, dir, "good", now.Add(-time.Hour), now.Add(time.Hour))
	other := writeCertificate(t, dir, "other", now.Add(-time.Hour), now.Add(time.Hour))
	expired := writeCertificate(t, dir, "expired", now.Add(-2*time.Hour), now.Add(-time.Hour))
	future := writeCertificate(t, dir, "future", now.Add(time.Hour), now.Add(2*time.Hour))
	garbage := filepath.Join(dir, "garbage")
	os.WriteFile(garbage, []byte("not a certificate"), 0o600)
	fifo := filepath.Join(dir, "fifo")
	syscall.Mkfifo(fifo, 0o600)

	for name, tc := range map[string]struct {
		cert, key, want string
	}{
		"good":            {good.CertFile, good.KeyFile, ""},
		"no key path":     {good.CertFile, "", "certificate_missing"},
		"relative path":   {"good.crt", good.KeyFile, "certificate_missing"},
		"no certificate":  {dir + "/missing", good.KeyFile, "certificate_unreadable"},
		"pipe":            {fifo, good.KeyFile, "certificate_unreadable"},
		"no key":          {good.CertFile, dir + "/missing", "key_unreadable"},
		"bad certificate": {garbage, good.KeyFile, "certificate_invalid"},
		"bad key":         {good.CertFile, garbage, "certificate_invalid"},
		"other key":       {good.CertFile, other.KeyFile, "key_mismatch"},
		"expired":         {expired.CertFile, expired.KeyFile, "certificate_expired"},
		"not valid yet":   {future.CertFile, future.KeyFile, "certificate_expired"},
	} {
		_, failure := loadCertificate(httpsSettings{true, tc.cert, tc.key}, now)
		got := ""
		if failure != nil {
			got = failure.Code
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestListenerFollowsCertificate(t *testing.T) {
	f := newFixture(t)
	dir, now := t.TempDir(), time.Now()
	good := writeCertificate(t, dir, "good", now.Add(-time.Hour), now.Add(time.Hour))
	address := net.JoinHostPort("localhost", strconv.Itoa(f.port))
	servedName := func() string {
		conn, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			return err.Error()
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
	}
	plainWorks := func() bool {
		client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + address + "/v1/ping")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	}

	f.syncListener()
	if !plainWorks() {
		t.Fatal("HTTP doesn't work")
	}
	patch, _ := json.Marshal(map[string]any{"https": good})
	if code, body := f.local("PATCH", "/v1/settings", string(patch)); code != 200 {
		t.Fatalf("enable HTTPS: %d %v", code, body)
	}
	if name := servedName(); name != "good" || plainWorks() {
		t.Errorf("after enabling HTTPS: certificate %q, HTTP works: %t", name, plainWorks())
	}

	renewed := writeCertificate(t, dir, "renewed", now.Add(-time.Hour), now.Add(time.Hour))
	os.Rename(renewed.CertFile, good.CertFile)
	f.syncListener()
	if _, err := net.Dial("tcp", address); err == nil || f.listenerError == nil || f.listenerError.Code != "key_mismatch" {
		t.Errorf("half renewed: port open: %t, error %v", err == nil, f.listenerError)
	}
	if code, _ := f.local("GET", "/v1/status", ""); code != 200 {
		t.Errorf("local status with the port closed: %d", code)
	}
	os.Rename(renewed.KeyFile, good.KeyFile)
	f.syncListener()
	if name := servedName(); name != "renewed" || f.listenerError != nil {
		t.Errorf("renewed: certificate %q, error %v", name, f.listenerError)
	}
}

func TestListenFailed(t *testing.T) {
	f := newFixture(t)
	l, err := net.Listen("tcp", ":"+strconv.Itoa(f.port))
	if err != nil {
		t.Skip("the port was taken in the meantime")
	}
	f.syncListener()
	if f.listenerError == nil || f.listenerError.Code != "listen_failed" {
		t.Errorf("busy port: %v", f.listenerError)
	}
	l.Close()
	f.syncListener()
	if f.listenerError != nil {
		t.Errorf("free port: %v", f.listenerError)
	}
}

func TestEvents(t *testing.T) {
	f := newFixture(t)
	resp, err := f.localClient().Get("http://localhost/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("headers: %v", resp.Header)
	}
	lines := bufio.NewScanner(resp.Body)
	next := func() (s status) {
		t.Helper()
		var event [3]string
		for i := range event {
			if !lines.Scan() {
				t.Fatal("the stream ended")
			}
			event[i] = lines.Text()
		}
		data, ok := strings.CutPrefix(event[1], "data: ")
		if event[0] != "event: status" || !ok || event[2] != "" {
			t.Fatalf("event %q", event)
		}
		if err := json.Unmarshal([]byte(data), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	if s := next(); s.Shutdown != nil || s.Token.Configured {
		t.Errorf("first event: %+v", s)
	}
	f.notify() // nothing changed, so no event
	f.createToken()
	if s := next(); !s.Token.Configured {
		t.Errorf("after creating a token: %+v", s)
	}
	at := time.Date(2026, 12, 22, 20, 15, 30, 0, time.UTC)
	f.system.schedule(context.Background(), at)
	f.notify()
	if s := next(); s.Shutdown == nil || !s.Shutdown.At.Equal(at) {
		t.Errorf("after scheduling: %+v", s)
	}
}

func TestInterfaceWithoutHardwareAddressIsSkipped(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if info := describeInterface(iface.Name); (info == nil) != (len(iface.HardwareAddr) == 0) {
			t.Errorf("%s with hardware address %q: got %+v", iface.Name, iface.HardwareAddr, info)
		}
	}
}
