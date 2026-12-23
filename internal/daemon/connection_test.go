package daemon

import (
	"bytes"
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
	"fmt"
	"io"
	"log"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const (
	testKey      = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	otherKey     = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBA"
	testCode     = "12345678"
	helloMessage = `{"type": "hello", "version": "0.2.0", "device_path": "/config/devices/device/0123"}`
	patience     = 10 * time.Second
)

// systemCA signs what the tests need. TestMain makes it the CA list of the system.
var systemCA authority

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority() authority {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return authority{cert, key}
}

func (a authority) issue(name string, notAfter time.Time) tls.Certificate {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: notAfter,
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "daemon-test")
	if err != nil {
		panic(err)
	}
	machineIDPath = filepath.Join(dir, "machine-id")
	os.WriteFile(machineIDPath, []byte("000102030405060708090a0b0c0d0e0f\n"), 0o600)
	systemCA = newAuthority()
	bundle := filepath.Join(dir, "ca.pem")
	os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: systemCA.cert.Raw}), 0o600)
	os.Setenv("SSL_CERT_FILE", bundle)
	os.Setenv("SSL_CERT_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// homeAssistant stands in for the integration.
type homeAssistant struct {
	*httptest.Server
	t        *testing.T
	accepted chan *haConnection
	attempts atomic.Int32

	mu   sync.Mutex
	key  string
	pair http.HandlerFunc // instead of a success
}

type haConnection struct {
	t        *testing.T
	key      string
	ws       *websocket.Conn
	messages chan map[string]any
	closed   chan struct{}
	code     websocket.StatusCode // after closed
}

func newHomeAssistant(t *testing.T) *homeAssistant {
	ha := &homeAssistant{t: t, key: testKey, accepted: make(chan *haConnection, 100)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /prefix/api/ha_computer_link/pair", func(w http.ResponseWriter, r *http.Request) {
		ha.mu.Lock()
		pair, key := ha.pair, ha.key
		ha.mu.Unlock()
		if pair != nil {
			pair(w, r)
			return
		}
		var request struct {
			Code      string   `json:"code"`
			AgentID   string   `json:"agent_id"`
			Hostname  string   `json:"hostname"`
			Protocols []string `json:"protocols"`
		}
		err := json.NewDecoder(r.Body).Decode(&request)
		if err != nil || r.Header.Get("Content-Type") != "application/json" || request.Hostname == "" ||
			len(request.AgentID) != 64 || len(request.Protocols) != 1 || request.Protocols[0] != "ha-computer-link.v1" {
			refuse(w, 400, "invalid_request", "")
		} else if request.Code != testCode {
			refuse(w, 403, "invalid_code", "Wrong code "+request.Code)
		} else {
			json.NewEncoder(w).Encode(map[string]string{"key": key})
		}
	})
	mux.HandleFunc("GET /prefix/api/ha_computer_link/connect", func(w http.ResponseWriter, r *http.Request) {
		ha.attempts.Add(1)
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"ha-computer-link.v1"}})
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		c := &haConnection{
			t: t, ws: ws, key: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
			messages: make(chan map[string]any, 100), closed: make(chan struct{}),
		}
		ha.accepted <- c
		for {
			_, data, err := ws.Read(context.Background())
			if err != nil {
				c.code = websocket.CloseStatus(err)
				close(c.closed)
				return
			}
			var message map[string]any
			if err := json.Unmarshal(data, &message); err != nil {
				t.Errorf("the agent sent %q", data)
			}
			c.messages <- message
		}
	})
	ha.Server = httptest.NewServer(mux)
	t.Cleanup(ha.Close)
	return ha
}

// newSecureHomeAssistant is the same over https.
func newSecureHomeAssistant(t *testing.T) *homeAssistant {
	ha := newHomeAssistant(t)
	secure := httptest.NewUnstartedServer(ha.Config.Handler)
	secure.TLS = &tls.Config{Certificates: []tls.Certificate{systemCA.issue("localhost", time.Now().Add(time.Hour))}}
	secure.StartTLS()
	t.Cleanup(secure.Close)
	secure.URL = strings.Replace(secure.URL, "127.0.0.1", "localhost", 1)
	ha.Server = secure
	return ha
}

func refuse(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]problem{"error": {code, message}})
}

func (ha *homeAssistant) address() string { return ha.URL + "/prefix" }

func (ha *homeAssistant) onPair(handler http.HandlerFunc) {
	ha.mu.Lock()
	defer ha.mu.Unlock()
	ha.pair = handler
}

// connection waits for the agent to connect.
func (ha *homeAssistant) connection() *haConnection {
	ha.t.Helper()
	select {
	case c := <-ha.accepted:
		return c
	case <-time.After(patience):
		ha.t.Fatal("the agent didn't connect")
		return nil
	}
}

func (c *haConnection) send(text string) {
	c.ws.Write(context.Background(), websocket.MessageText, []byte(text))
}

func (c *haConnection) receive(kind string) map[string]any {
	c.t.Helper()
	select {
	case message := <-c.messages:
		if message["type"] != kind {
			c.t.Fatalf("got %v, want %q", message, kind)
		}
		return message
	case <-time.After(patience):
		c.t.Fatalf("no %q", kind)
		return nil
	}
}

func (c *haConnection) waitClosed(code websocket.StatusCode) {
	c.t.Helper()
	select {
	case <-c.closed:
	case <-time.After(patience):
		c.t.Fatal("the connection is still open")
	}
	if c.code != code {
		c.t.Errorf("close code %d, want %d", c.code, code)
	}
	if len(c.messages) > 0 {
		c.t.Errorf("unexpected message %v", <-c.messages)
	}
}

// pairedFixture is paired with ha and has fast retries, but doesn't connect before start.
func pairedFixture(t *testing.T, ha *homeAssistant) *fixture {
	t.Helper()
	f := newFixture(t)
	f.config.HomeAssistant = &pairing{ha.address(), testKey, f.agentID}
	if err := f.config.save(f.configPath); err != nil {
		t.Fatal(err)
	}
	f.timing.retry, f.timing.retryMax = time.Millisecond, 10*time.Millisecond
	f.timing.closing = 300 * time.Millisecond
	return f
}

func (f *fixture) start() { f.relink("", 0, func() error { return nil }) }

// connect starts the agent and exchanges the first messages.
func connect(t *testing.T, ha *homeAssistant) (*fixture, *haConnection) {
	t.Helper()
	f := pairedFixture(t, ha)
	f.start()
	return f, f.greet(ha)
}

func (f *fixture) greet(ha *homeAssistant) *haConnection {
	f.t.Helper()
	c := ha.connection()
	c.receive("status")
	c.send(helloMessage)
	f.waitState(stateConnected, "")
	return c
}

func (f *fixture) currentLink() linkStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.link
}

func (f *fixture) waitState(state, code string) linkStatus {
	f.t.Helper()
	timeout := time.After(patience)
	for {
		changed := f.changes()
		link := f.currentLink()
		got := ""
		if link.Error != nil {
			got = link.Error.Code
		}
		if link.State == state && got == code {
			return link
		}
		select {
		case <-changed:
		case <-timeout:
			f.t.Fatalf("state %q with error %v, want %q with %q", link.State, link.Error, state, code)
		}
	}
}

func TestAgentID(t *testing.T) {
	// python3 -c 'import hmac; print(hmac.digest(bytes(range(16)), b"ha-computer-link", "sha256").hex())'
	const want = "69cfcd5e8af3bb7019b92ad611efdf7a333efc09023e18b8e505fb121a5f12a0"
	if got, err := agentID(); err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestParseAddress(t *testing.T) {
	for text, want := range map[string]string{
		"https://ha.example.com":                "https://ha.example.com",
		" http://homeassistant.local:8123// \n": "http://homeassistant.local:8123",
		"HTTP://ha.example.com/path/":           "http://ha.example.com/path",
		"http://[2001:db8::1]:8123":             "http://[2001:db8::1]:8123",
		"http://zażółć.local/a b/ /":            "http://zażółć.local/a b",
		"http://ha.example.com/ 00%2F":          "http://ha.example.com/ 00%2F",
		"":                                      "",
		"ha.example.com":                        "",
		"ha.example.com:8123":                   "",
		"ftp://ha.example.com":                  "",
		"https://":                              "",
		"https:ha.example.com":                  "",
		"https://user@ha.example.com":           "",
		"https://ha.example.com?":               "",
		"https://ha.example.com/?a=b":           "",
		"https://ha.example.com/#":              "",
		"https://ha.example.com:0":              "",
		"https://ha.example.com:65536":          "",
		"https://ha.example.com\r\nX: y":        "",
	} {
		if got, ok := parseAddress(text); got != want || ok != (want != "") {
			t.Errorf("%q: got %q, %t", text, got, ok)
		} else if again, _ := parseAddress(got); again != got {
			t.Errorf("%q changed to %q", got, again)
		}
	}
}

func TestRefusals(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	redirect := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, status) }
	}
	plain := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"301":              {redirect(301), "redirected"},
		"302":              {redirect(302), "redirected"},
		"307":              {redirect(307), "redirected"},
		"308":              {redirect(308), "redirected"},
		"404":              {plain(404), "integration_not_found"},
		"403":              {plain(403), "address_blocked"},
		"502":              {plain(502), "cannot_connect"},
		"503":              {plain(503), "cannot_connect"},
		"504":              {plain(504), "cannot_connect"},
		"400":              {plain(400), "unexpected_response"},
		"401":              {plain(401), "unexpected_response"},
		"500":              {plain(500), "unexpected_response"},
		"200 without JSON": {func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>") }, "unexpected_response"},
		"200 with a wrong key": {func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"key": "`+testKey[1:]+`\n"}`)
		}, "unexpected_response"},
		"code wins over the status": {func(w http.ResponseWriter, _ *http.Request) { refuse(w, 503, "not_ready", "") }, "not_ready"},
		"unknown code":              {func(w http.ResponseWriter, _ *http.Request) { refuse(w, 418, "brand_new", "Text") }, "brand_new"},
		"broken code":               {func(w http.ResponseWriter, _ *http.Request) { refuse(w, 404, "a b\n", "Text") }, "integration_not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			d := newFixture(t).daemon
			if _, err := d.requestKey(context.Background(), server.URL, testCode); explain(err, testCode).Code != tc.want {
				t.Errorf("pairing: %v", err)
			}
			if _, err := d.dial(context.Background(), pairing{URL: server.URL, Key: testKey}); explain(err, testKey).Code != tc.want {
				t.Errorf("connecting: %v", err)
			}
		})
	}
	if elsewhere.Load() != 0 {
		t.Error("a redirect was followed")
	}
}

func TestPairingAnsweredWithOpenConnection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			defer conn.Close()
			io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
			io.Copy(io.Discard, conn)
		}
	}))
	defer server.Close()
	_, err := newFixture(t).requestKey(context.Background(), server.URL, testCode)
	if explain(err, testCode).Code != "unexpected_response" {
		t.Error(err)
	}
}

func TestForeignText(t *testing.T) {
	got := foreignText("Bearer "+testKey+" is\r\nwrong\u2028\u202e "+strings.Repeat("ż", 300), testKey)
	if !strings.HasPrefix(got, "Bearer [secret] is wrong żż") || len([]rune(got)) != 200 {
		t.Errorf("%q", got)
	}
}

func TestNetworkProblems(t *testing.T) {
	secure := func(cert tls.Certificate) *httptest.Server {
		server := httptest.NewUnstartedServer(http.NotFoundHandler())
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server
	}
	raw := func(serve func(net.Conn)) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				go serve(conn)
			}
		}()
		return l.Addr().String()
	}
	port := func(s *httptest.Server) string {
		_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
		return port
	}
	hour := time.Now().Add(time.Hour)
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	// Bound but not listening, so that no other program gets the port.
	bound, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(bound)
	if err := syscall.Bind(bound, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	name, _ := syscall.Getsockname(bound)
	unused := fmt.Sprintf("http://127.0.0.1:%d", name.(*syscall.SockaddrInet4).Port)
	silent := raw(func(conn net.Conn) { io.Copy(io.Discard, conn) })
	garbage := raw(func(conn net.Conn) {
		conn.Read(make([]byte, 1))
		io.WriteString(conn, "SSH-2.0-"+testKey+testCode+"\r\n\r\n")
		conn.Close()
	})
	hangUp := raw(func(conn net.Conn) {
		conn.Read(make([]byte, 4096))
		conn.Close()
	})

	for name, tc := range map[string]struct{ address, want string }{
		"trusted certificate": {"https://localhost:" + port(secure(systemCA.issue("localhost", hour))), "integration_not_found"},
		"unknown CA":          {"https://localhost:" + port(secure(newAuthority().issue("localhost", hour))), "certificate_untrusted"},
		"expired certificate": {"https://localhost:" + port(secure(systemCA.issue("localhost", hour.Add(-2*time.Hour)))), "certificate_expired"},
		"other name":          {"https://localhost:" + port(secure(systemCA.issue("other.example.com", hour))), "certificate_name"},
		"no TLS":              {"https" + strings.TrimPrefix(plain.URL, "http"), "not_https"},
		"nobody listens":      {unused, "cannot_connect"},
		"silent":              {"http://" + silent, "cannot_connect"},
		"silent with TLS":     {"https://" + silent, "cannot_connect"},
		"hangs up":            {"http://" + hangUp, "cannot_connect"},
		"not HTTP":            {"http://" + garbage, "unexpected_response"},
		"unknown host":        {"http://nothing.invalid", "cannot_resolve"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newFixture(t).daemon
			if strings.HasPrefix(name, "silent") {
				d.timing.request = 200 * time.Millisecond
			}
			_, err := d.requestKey(context.Background(), tc.address, testCode)
			if got := explain(err, testCode); got.Code != tc.want || strings.Contains(got.Message, testCode) {
				t.Errorf("pairing: %v", got)
			}
			_, err = d.dial(context.Background(), pairing{URL: tc.address, Key: testKey})
			if got := explain(err, testKey); got.Code != tc.want || strings.Contains(got.Message, testKey) {
				t.Errorf("connecting: %v", got)
			}
		})
	}
}

func TestRetryDelay(t *testing.T) {
	for failures, whole := range map[int]time.Duration{1: 1, 2: 2, 3: 4, 4: 8, 5: 16, 6: 30, 7: 30, 1000: 30} {
		for range 100 {
			got := defaultTiming.retryDelay(failures, false)
			if got < time.Second || got < whole*time.Second/2 || got > whole*time.Second {
				t.Errorf("after %d failures: %s", failures, got)
			}
			got = defaultTiming.retryDelay(failures, true)
			if got < 4*time.Minute || got > 6*time.Minute {
				t.Errorf("slow: %s", got)
			}
		}
	}
}

func TestEvery401IsSlow(t *testing.T) {
	for want, handler := range map[string]http.HandlerFunc{
		"unexpected_response": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) },
		"brand_new":           func(w http.ResponseWriter, _ *http.Request) { refuse(w, 401, "brand_new", "") },
	} {
		t.Run(want, func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				handler(w, r)
			}))
			defer server.Close()
			f := pairedFixture(t, newHomeAssistant(t))
			f.config.HomeAssistant.URL = server.URL
			f.start()
			f.waitState(stateConnecting, want)
			time.Sleep(50 * time.Millisecond)
			if attempts.Load() != 1 {
				t.Error("retried at once")
			}
		})
	}
}

func TestCommands(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	f.start()
	c := ha.connection()
	first := c.receive("status")
	sent, err := time.Parse(time.RFC3339, first["time"].(string))
	if err != nil || time.Since(sent).Abs() > time.Minute || first["version"] != "test" || first["hostname"] == "" || first["os"] != f.os || first["shutdown"] != nil {
		t.Errorf("first status %v", first)
	}
	if locked, ok := first["locked"]; !ok || locked != nil {
		t.Errorf("nobody is logged in: %v", first)
	}
	if _, ok := first["mac"]; !ok {
		t.Error("no mac")
	}
	if link := f.currentLink(); link.State != stateConnecting || *link.PageURL != ha.address() {
		t.Errorf("before hello: %+v", link)
	}
	c.send(`{"type": "news", "id": "x"}`)
	c.send(helloMessage)
	if link := f.waitState(stateConnected, ""); *link.PageURL != ha.address()+"/config/devices/device/0123" || *link.URL != ha.address() {
		t.Errorf("after hello: %s", *link.PageURL)
	}

	result := func(id float64, code any) {
		t.Helper()
		got := c.receive("result")
		if got["id"] != id || got["ok"] != (code == nil) || errorCode(got) != code {
			t.Errorf("got %v, want %v with %v", got, id, code)
		}
	}
	c.send(`{"type": "command", "id": 7, "action": "shutdown"}`)
	scheduled := func(kind string) {
		t.Helper()
		s := c.receive("status")
		want := map[string]any{"at": f.system.pending().Format(time.RFC3339), "type": kind}
		if !maps.Equal(s["shutdown"].(map[string]any), want) {
			t.Errorf("status %v, scheduled %v", s, want)
		}
	}
	scheduled("poweroff")
	result(7, nil)
	c.send(`{"type": "command", "id": 8, "action": "shutdown"}`)
	result(8, nil)
	c.send(`{"type": "command", "id": 9, "action": "cancel_shutdown"}`)
	if s := c.receive("status"); s["shutdown"] != nil {
		t.Errorf("after cancelling: %v", s)
	}
	result(9, nil)
	c.send(`{"type": "command", "id": 20, "action": "shutdown"}`)
	scheduled("poweroff")
	result(20, nil)
	c.send(`{"type": "command", "id": 21, "action": "restart"}`)
	scheduled("reboot")
	result(21, nil)
	c.send(`{"type": "command", "id": 22, "action": "cancel_shutdown"}`)
	c.receive("status")
	result(22, nil)
	c.send(`{"type": "command", "id": 10, "action": "cancel_shutdown"}`)
	result(10, nil)
	c.send(`{"type": "command", "id": 11, "action": "reboot"}`)
	result(11, "unknown_action")
	f.system.set(func() { f.system.blocked = true })
	c.send(`{"type": "command", "id": 12, "action": "shutdown"}`)
	result(12, "blocked")

	f.system.set(func() { f.system.at = time.Now().Add(time.Minute) })
	f.notify()
	if s := c.receive("status"); s["shutdown"] == nil {
		t.Errorf("scheduled by someone else: %v", s)
	}
}

func TestLock(t *testing.T) {
	ha := newHomeAssistant(t)
	f, c := connect(t, ha)
	sessions := func(screens ...screen) {
		f.system.set(func() { f.system.sessions, f.system.lockCalls = screens, nil })
		f.notify()
	}
	status := func(locked any) {
		t.Helper()
		if s := c.receive("status"); s["locked"] != locked {
			t.Errorf("status %v, want locked %v", s, locked)
		}
	}
	result := func(code any) {
		t.Helper()
		if got := c.receive("result"); got["ok"] != (code == nil) || errorCode(got) != code {
			t.Errorf("got %v, want %v", got, code)
		}
	}
	waitCalls := func(want ...string) {
		t.Helper()
		var calls []string
		for start := time.Now(); time.Since(start) < patience; time.Sleep(time.Millisecond) {
			f.system.set(func() { calls = slices.Clone(f.system.lockCalls) })
			if len(calls) >= len(want) {
				break
			}
		}
		if !slices.Equal(calls, want) {
			t.Errorf("locked sessions %v, want %v", calls, want)
		}
	}
	const command = `{"type": "command", "id": 1, "action": "lock"}`

	c.send(command)
	result("no_session")

	sessions(screen{id: "1", locked: true}, screen{id: "2", locked: false}, screen{id: "3", locked: false})
	status(false)
	c.send(command)
	waitCalls("2", "3")
	f.system.set(func() {
		f.system.sessions = []screen{{id: "1", locked: true}, {id: "2", locked: true}, {id: "3", locked: false}}
	})
	f.notify() // one of them isn't locked yet
	f.system.set(func() {
		f.system.sessions = []screen{{id: "1", locked: true}, {id: "2", locked: true}, {id: "3", locked: true}}
	})
	f.notify()
	status(true)
	result(nil)

	sessions(screen{id: "1", locked: true})
	c.send(command)
	result(nil)
	waitCalls()

	sessions(screen{id: "1", locked: false})
	status(false)
	c.send(command)
	waitCalls("1")
	sessions()
	status(nil)
	result("no_session")

	f.timing.lock = 50 * time.Millisecond
	sessions(screen{id: "1", locked: false})
	status(false)
	c.send(command)
	result("lock_unconfirmed")
	waitCalls("1")

	f.dryRun = true
	sessions(screen{id: "1", locked: false})
	c.send(command)
	result(nil)
	waitCalls()
}

const unlockCommand = `{"type": "command", "id": 1, "action": "unlock"}`

// connectForUnlock starts with the user 1 at the locked screen and the user 99 in the background.
func connectForUnlock(t *testing.T, ha *homeAssistant) (*fixture, *haConnection) {
	t.Helper()
	f := pairedFixture(t, ha)
	f.config.AllowUnlock = true
	f.users(screen{id: "1", uid: 1, active: true, locked: true})
	f.start()
	return f, f.greet(ha)
}

func (f *fixture) unlockCalls() (calls []string) {
	f.system.set(func() { calls = slices.Clone(f.system.unlockCalls) })
	return calls
}

func (f *fixture) waitUnlockCalls(want ...string) {
	f.t.Helper()
	for start := time.Now(); len(f.unlockCalls()) < len(want) && time.Since(start) < patience; time.Sleep(time.Millisecond) {
	}
	if calls := f.unlockCalls(); !slices.Equal(calls, want) {
		f.t.Errorf("unlocked sessions %v, want %v", calls, want)
	}
}

func TestCanUnlock(t *testing.T) {
	for _, tc := range []struct {
		ha   *homeAssistant
		want bool
	}{{newHomeAssistant(t), false}, {newSecureHomeAssistant(t), true}} {
		f := pairedFixture(t, tc.ha)
		f.users(screen{id: "1", uid: 1, active: true, locked: true})
		f.start()
		c := tc.ha.connection()
		if s := c.receive("status"); s["can_unlock"] != false {
			t.Errorf("by default: %v", s)
		}
		c.send(helloMessage)
		c.send(unlockCommand)
		c.result(1, "unlock_not_allowed")

		f.local("PATCH", "/v1/settings", `{"allow_unlock": true}`)
		if tc.want {
			if s := c.receive("status"); s["can_unlock"] != true {
				t.Errorf("turned on: %v", s)
			}
			f.local("PATCH", "/v1/settings", `{"allow_unlock": false}`)
			if s := c.receive("status"); s["can_unlock"] != false {
				t.Errorf("turned off: %v", s)
			}
		}
		c.send(unlockCommand)
		c.result(1, "unlock_not_allowed")
		f.waitUnlockCalls()
	}
}

func TestUnlock(t *testing.T) {
	f, c := connectForUnlock(t, newSecureHomeAssistant(t))
	f.timing.lock = 100 * time.Millisecond
	first, second, other := f.program(1), f.program(2), f.program(99)
	told := func(p *program) {
		t.Helper()
		select {
		case got := <-p.events:
			if got != "unlocked " {
				t.Errorf("user %d got %q", p.stream.uid, got)
			}
		case <-time.After(patience):
			t.Errorf("user %d wasn't told", p.stream.uid)
		}
	}
	at := func(uid uint32, locked bool) screen {
		return screen{id: fmt.Sprint(uid), uid: uid, active: true, locked: locked}
	}
	background := screen{id: "3", uid: 99, locked: true}
	sessions := func(screens ...screen) {
		f.system.set(func() { f.system.sessions, f.system.unlockCalls = screens, nil })
		f.notify()
	}

	// Two seats, whose desktops confirm it one after the other.
	sessions(at(1, true), at(2, true), background)
	c.receive("status")
	c.send(unlockCommand)
	f.waitUnlockCalls("1", "2")
	f.system.set(func() { f.system.sessions = []screen{at(1, false), at(2, true), background} })
	f.notify()
	c.receive("status")
	told(first)
	second.expectNothing()
	f.system.set(func() { f.system.sessions = []screen{at(1, false), at(2, false), background} })
	f.notify()
	c.result(1, nil)
	told(second)

	// Nothing to do, although another session is locked.
	sessions(at(1, false), background)
	c.send(unlockCommand)
	c.result(1, nil)

	// The login screen is shown.
	sessions(background)
	c.receive("status")
	c.send(unlockCommand)
	c.result(1, "no_session")
	f.waitUnlockCalls()

	// The desktop doesn't react.
	sessions(at(1, true), background)
	c.send(unlockCommand)
	c.result(1, "unlock_unconfirmed")
	f.waitUnlockCalls("1")

	// The user logs out.
	f.system.set(func() { f.system.unlockCalls = nil })
	f.timing.lock = patience
	c.send(unlockCommand)
	f.waitUnlockCalls("1")
	sessions(background)
	c.result(1, "no_session")

	f.dryRun = true
	sessions(at(1, true), background)
	c.send(unlockCommand)
	c.result(1, nil)
	f.waitUnlockCalls()
	first.expectNothing()
	other.expectNothing()
}

func TestUserIsToldWithoutConnection(t *testing.T) {
	f, c := connectForUnlock(t, newSecureHomeAssistant(t))
	p := f.program(1)
	c.send(unlockCommand)
	f.waitUnlockCalls("1")
	f.prepareForShutdown("shutdown") // closes the connection and waits for the command to end
	f.users(user(1))
	f.notify()
	select {
	case <-p.events:
	case <-time.After(patience):
		t.Error("the user wasn't told")
	}
}

func TestNoLateUnlock(t *testing.T) {
	ha := newSecureHomeAssistant(t)
	f := pairedFixture(t, ha)
	f.config.AllowUnlock = true
	f.users(screen{id: "1", uid: 1, active: true, locked: true})
	var asleep atomic.Int64
	f.clocks = func() (time.Duration, time.Duration) {
		boot, monotonic := clocks()
		return boot + time.Duration(asleep.Load()), monotonic
	}
	f.start()
	c := f.greet(ha)
	f.mu.Lock()
	s := f.run.session
	f.mu.Unlock()
	if err := s.checkUnlock(); err != nil {
		t.Errorf("fresh: %v", err)
	}
	asleep.Store(int64(2 * time.Second))
	if err := f.unlockScreens(context.Background(), s.checkUnlock); err != errStale {
		t.Errorf("after sleep: %v", err)
	}
	c.send(unlockCommand)
	c.waitClosed(-1)
	f.greet(ha)
	if err := f.unlockScreens(context.Background(), s.checkUnlock); err != context.Canceled {
		t.Errorf("over the old connection: %v", err)
	}
	f.waitUnlockCalls()
}

func TestUnresponsiveLogind(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	f.timing.command, f.timing.report = 200*time.Millisecond, 300*time.Millisecond
	f.start()
	c := f.greet(ha)
	f.system.set(func() { f.system.hang = true })
	f.notify()
	start := time.Now()
	c.send(`{"type": "command", "id": 1, "action": "shutdown"}`)
	c.send(`{"type": "command", "id": 2, "action": "shutdown"}`)
	if err := c.ws.Ping(context.Background()); err != nil || time.Since(start) > 200*time.Millisecond {
		t.Errorf("ping during a command: %v after %s", err, time.Since(start))
	}
	for _, id := range []float64{1, 2} {
		if got := c.receive("result"); got["id"] != id || errorCode(got) != "internal" {
			t.Errorf("got %v", got)
		}
		// The second command could be carried out now, but it has waited for too long.
		f.system.set(func() { f.system.hang = false })
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("answered after %s", took)
	}
	if !f.system.pending().IsZero() {
		t.Error("a late command was carried out")
	}
}

func TestInvalidMessages(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	f.start()
	padded := func(size int) string {
		start := `{"type": "news", "text": "`
		return start + strings.Repeat("x", size-len(start)-2) + `"}`
	}
	for _, text := range []string{
		`{`, `null`, `[]`, `{}`, `{"type": 1}`, `{"TYPE": "news"}`, `{"type": "news"} {}`, "{\"type\": \"\xff\"}",
		`{"type": "hello", "version": "1"}`,
		`{"type": "hello", "version": null, "device_path": null}`,
		`{"type": "hello", "version": "1", "device_path": 1}`,
		`{"type": "command", "action": "shutdown"}`,
		`{"type": "command", "id": 0, "action": "shutdown"}`,
		`{"type": "command", "id": -1, "action": "shutdown"}`,
		`{"type": "command", "id": 1.5, "action": "shutdown"}`,
		`{"type": "command", "id": "1", "action": "shutdown"}`,
		`{"type": "command", "id": 1}`,
		`{"type": "command", "id": 1, "action": "clear_notification"}`,
		`{"type": "command", "id": 1, "action": "clear_notification", "tag": null}`,
		`{"type": "command", "id": 1, "action": "notify"}`,
		`{"type": "command", "id": 1, "action": "notify", "notification": null}`,
		notify(1, `"id": "x"`), notify(1, `"title": 1`), notify(1, `"message": null`), notify(1, `"title": null, "message": ""`), notify(1, `"title": "", "message": ""`),
		notify(1, `"tag": 1`), notify(1, `"link": {}`), notify(1, `"buttons": null`), notify(1, `"buttons": [null]`),
		notify(1, `"buttons": [{"action": "A", "title": "A"}]`),
		notify(1, `"buttons": [{"action": null, "title": "A", "link": null}]`),
		notify(1, `"buttons": [`+strings.Repeat(testButton+",", 3)+testButton+`]`),
		padded(32<<10 + 1), padded(100 << 10),
	} {
		c := f.greet(ha)
		c.send(text)
		c.waitClosed(closeProtocolError)
		if !f.system.pending().IsZero() {
			t.Errorf("%s was carried out", text)
		}
	}
	c := f.greet(ha)
	c.ws.Write(context.Background(), websocket.MessageBinary, []byte(helloMessage))
	c.waitClosed(closeProtocolError)

	c = f.greet(ha)
	c.send(padded(32 << 10))
	c.send(`{"type": "command", "id": 1, "action": "cancel_shutdown"}`)
	c.receive("result")
}

func TestDevicePath(t *testing.T) {
	ha := newHomeAssistant(t)
	f, c := connect(t, ha)
	for _, path := range []string{
		`null`, `""`, `"/"`, `"config"`, `"//evil.example.com"`, `"/a/../b"`, `"/a%2fb"`, `"/a?b"`, `"/a#b"`, `"/a\\b"`,
		`"@evil.example.com"`, `"/a\n"`, `"` + strings.Repeat("/abc", 65) + `"`,
	} {
		c.send(`{"type": "hello", "version": "1", "device_path": "/known"}`)
		f.waitPage(ha.address() + "/known")
		c.send(`{"type": "hello", "version": "1", "device_path": ` + path + `}`)
		f.waitPage(ha.address())
	}
}

func (f *fixture) waitPage(want string) {
	f.t.Helper()
	for start := time.Now(); *f.currentLink().PageURL != want; time.Sleep(time.Millisecond) {
		if time.Since(start) > patience {
			f.t.Fatalf("page %s, want %s", *f.currentLink().PageURL, want)
		}
	}
}

func TestNoHello(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	f.timing.hello = 50 * time.Millisecond
	f.timing.retry, f.timing.retryMax = time.Hour, time.Hour
	f.start()
	c := ha.connection()
	c.receive("status")
	c.waitClosed(closeProtocolError)
	f.waitState(stateConnecting, "protocol_error")
}

func TestCloseCodes(t *testing.T) {
	for code, want := range map[websocket.StatusCode]string{
		1001: "connection_lost", 1000: "connection_lost", 4000: "replaced", 4001: "protocol_error", 4999: "connection_lost",
	} {
		ha := newHomeAssistant(t)
		f, c := connect(t, ha)
		page := *f.currentLink().PageURL
		attempts := ha.attempts.Load()
		c.ws.Close(code, "echo "+testKey)
		if want == "replaced" {
			link := f.waitState(stateConnecting, want)
			if strings.Contains(link.Error.Message, testKey) || *link.PageURL != page {
				t.Errorf("%+v", link)
			}
			time.Sleep(50 * time.Millisecond)
			if ha.attempts.Load() != attempts {
				t.Error("retried at once after replaced")
			}
		} else {
			f.greet(ha)
		}
	}
}

func TestMissingPong(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	f.timing.ping, f.timing.pong = 20*time.Millisecond, 100*time.Millisecond
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var frozen atomic.Bool
	go func() { // a network between both sides
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", ha.Listener.Addr().String())
			if err != nil {
				return
			}
			relay := func(to, from net.Conn) {
				buffer := make([]byte, 4096)
				for {
					n, err := from.Read(buffer)
					if err != nil {
						to.Close()
						return
					}
					if !frozen.Load() {
						to.Write(buffer[:n])
					}
				}
			}
			go relay(up, conn)
			go relay(conn, up)
		}
	}()
	f.config.HomeAssistant.URL = "http://" + l.Addr().String() + "/prefix"
	f.start()
	f.greet(ha)
	time.Sleep(300 * time.Millisecond) // answered pings keep it open
	if link := f.currentLink(); link.State != stateConnected {
		t.Fatalf("%+v", link)
	}
	frozen.Store(true)
	f.waitState(stateConnecting, "connection_lost")
	frozen.Store(false)
	f.greet(ha)
}

func TestNoLateCommands(t *testing.T) {
	for name, jump := range map[string]func(boot, monotonic *time.Duration){
		"asleep": func(boot, _ *time.Duration) { *boot += 2 * time.Second },
		"frozen": func(boot, monotonic *time.Duration) { *boot += 26 * time.Second; *monotonic += 26 * time.Second },
	} {
		for _, trigger := range []string{"command", "ping"} {
			t.Run(name+" before a "+trigger, func(t *testing.T) {
				ha := newHomeAssistant(t)
				f := pairedFixture(t, ha)
				f.timing.retry, f.timing.retryMax = time.Hour, time.Hour // the new connection doesn't wait
				if trigger == "ping" {
					f.timing.ping = 200 * time.Millisecond
				}
				var mu sync.Mutex
				var boot, monotonic time.Duration
				f.clocks = func() (time.Duration, time.Duration) {
					mu.Lock()
					defer mu.Unlock()
					realBoot, realMonotonic := clocks()
					return realBoot + boot, realMonotonic + monotonic
				}
				f.start()
				c := f.greet(ha)
				mu.Lock()
				jump(&boot, &monotonic)
				mu.Unlock()
				if trigger == "command" {
					c.send(`{"type": "command", "id": 1, "action": "shutdown"}`)
				}
				c.waitClosed(-1)
				if !f.system.pending().IsZero() {
					t.Error("a late command was carried out")
				}
				c = f.greet(ha)
				c.send(`{"type": "command", "id": 1, "action": "shutdown"}`)
				c.receive("status")
				c.receive("result")
			})
		}
	}
}

func TestSleep(t *testing.T) {
	ha := newHomeAssistant(t)
	f, c := connect(t, ha)
	f.syncLogind()
	if f.system.sleepLocks != 1 {
		t.Fatalf("%d locks", f.system.sleepLocks)
	}
	f.prepareForSleep(true)
	if f.system.sleepLocks != 0 {
		t.Error("the computer can't sleep")
	}
	if bye := c.receive("bye"); bye["reason"] != "sleep" {
		t.Errorf("%v", bye)
	}
	c.waitClosed(websocket.StatusNormalClosure)
	f.waitState(stateConnecting, "")
	attempts := ha.attempts.Load()
	time.Sleep(50 * time.Millisecond)
	if ha.attempts.Load() != attempts {
		t.Error("connected during sleep")
	}
	f.prepareForSleep(false)
	f.greet(ha)
	if f.system.sleepLocks != 1 {
		t.Errorf("%d locks after waking up", f.system.sleepLocks)
	}
}

func TestSleepWithUnresponsiveHomeAssistant(t *testing.T) {
	stuck := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocolVersion}})
		if err != nil {
			return
		}
		ws.Write(context.Background(), websocket.MessageText, []byte(helloMessage))
		<-stuck // never reads, so never answers the close
		ws.CloseNow()
	}))
	defer server.Close()
	defer close(stuck)
	f := newFixture(t)
	f.config.HomeAssistant = &pairing{server.URL, testKey, f.agentID}
	f.start()
	f.waitState(stateConnected, "")
	f.syncLogind()
	start := time.Now()
	f.prepareForSleep(true)
	if took := time.Since(start); took > 2*time.Second || f.system.sleepLocks != 0 {
		t.Errorf("released %d locks after %s", 1-f.system.sleepLocks, took)
	}
}

func TestShutdownAndStop(t *testing.T) {
	ha := newHomeAssistant(t)
	f, c := connect(t, ha)
	for _, reason := range []string{"shutdown", "restart"} {
		f.prepareForShutdown(reason)
		if bye := c.receive("bye"); bye["reason"] != reason {
			t.Errorf("%v, want %s", bye, reason)
		}
		c.waitClosed(websocket.StatusNormalClosure)
		f.prepareForShutdown("")
		c = f.greet(ha)
	}
	f.stop()
	c.waitClosed(websocket.StatusGoingAway)

	for _, reason := range []string{"shutdown", "restart"} {
		f, c = connect(t, ha)
		f.system.set(func() { f.system.shutdown = reason })
		f.stop()
		if bye := c.receive("bye"); bye["reason"] != reason {
			t.Errorf("%v, want %s", bye, reason)
		}
		c.waitClosed(websocket.StatusNormalClosure)
	}
}

func (f *fixture) pair(address, code string) (int, any) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]string{"url": address, "code": code})
	status, answer := f.local("POST", "/v1/pairing", string(body))
	return status, errorCode(answer)
}

func TestPairing(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	ha := newHomeAssistant(t)
	f := newFixture(t)
	for _, tc := range []struct {
		url, code string
		status    int
		want      string
	}{
		{"homeassistant.local", testCode, 422, "invalid_url"},
		{ha.address(), "1234567", 422, "invalid_code"},
		{ha.address(), "1234567a", 422, "invalid_code"},
		{ha.address(), "87654321", 422, "invalid_code"},
		{ha.URL, testCode, 502, "integration_not_found"},
	} {
		if status, code := f.pair(tc.url, tc.code); status != tc.status || code != tc.want {
			t.Errorf("%s with %s: %d %v", tc.url, tc.code, status, code)
		}
	}
	for _, body := range []string{``, `{"url": null}`, `{"url": "x", "code": 1}`, `{"url": "x", "code": "1", "x": 1}`} {
		if status, answer := f.local("POST", "/v1/pairing", body); status != 400 || errorCode(answer) != "invalid_request" {
			t.Errorf("%q: %d %v", body, status, answer)
		}
	}
	if _, err := os.Stat(f.configPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("saved without a key: %v", err)
	}

	if status, code := f.pair(" "+ha.address()+"/", " 1234-56 78 "); status != 204 {
		t.Fatalf("%d %v", status, code)
	}
	c := f.greet(ha)
	if c.key != testKey {
		t.Errorf("connected with %q", c.key)
	}
	saved, err := loadConfig(f.configPath)
	if err != nil || *saved.HomeAssistant != (pairing{ha.address(), testKey, f.agentID}) {
		t.Errorf("saved %v, %v", saved.HomeAssistant, err)
	}
	if info, _ := os.Stat(f.configPath); info.Mode() != 0o600 {
		t.Errorf("mode %s", info.Mode())
	}
	_, answer := f.local("GET", "/v1/status", "")
	text, _ := json.Marshal(answer)
	if answer["home_assistant"].(map[string]any)["state"] != "connected" || bytes.Contains(text, []byte(testKey)) {
		t.Errorf("status %s", text)
	}

	if status, _ := f.local("DELETE", "/v1/pairing", ""); status != 204 {
		t.Errorf("disconnecting: %d", status)
	}
	if bye := c.receive("bye"); bye["reason"] != "unpaired" {
		t.Errorf("%v", bye)
	}
	c.waitClosed(websocket.StatusNormalClosure)
	if data, _ := os.ReadFile(f.configPath); bytes.Contains(data, []byte("home_assistant")) {
		t.Errorf("still saved: %s", data)
	}
	if link := f.currentLink(); link != (linkStatus{State: stateNotPaired}) {
		t.Errorf("%+v", link)
	}
	f.stop()
	for _, secret := range []string{testKey, testCode, "87654321"} {
		if strings.Contains(logged.String(), secret) {
			t.Errorf("logged %s in:\n%s", secret, logged.String())
		}
	}
}

func TestPairingAgainWhileConnected(t *testing.T) {
	old, ha := newHomeAssistant(t), newHomeAssistant(t)
	f, c := connect(t, old)

	// A failure leaves the connection alone.
	ha.onPair(func(w http.ResponseWriter, _ *http.Request) { refuse(w, 409, "already_paired", "") })
	if status, code := f.pair(ha.address(), testCode); status != 502 || code != "already_paired" {
		t.Errorf("%d %v", status, code)
	}
	ha.onPair(nil)
	c.send(`{"type": "command", "id": 1, "action": "cancel_shutdown"}`)
	c.receive("result")

	ha.key = otherKey
	if status, code := f.pair(ha.address(), testCode); status != 204 {
		t.Fatalf("%d %v", status, code)
	}
	if bye := c.receive("bye"); bye["reason"] != "unpaired" {
		t.Errorf("%v", bye)
	}
	c.waitClosed(websocket.StatusNormalClosure)
	if link := f.currentLink(); *link.URL != ha.address() || strings.Contains(*link.PageURL, "/config/") {
		t.Errorf("the old page is still known: %s", *link.PageURL)
	}
	if c := f.greet(ha); c.key != otherKey {
		t.Errorf("connected with %q", c.key)
	}
}

func TestNoNewConnectionDuringPairing(t *testing.T) {
	ha := newHomeAssistant(t)
	f, c := connect(t, ha)
	ha.onPair(func(w http.ResponseWriter, _ *http.Request) {
		attempts := ha.attempts.Load()
		c.ws.Close(websocket.StatusGoingAway, "new key")
		time.Sleep(100 * time.Millisecond)
		if ha.attempts.Load() != attempts {
			t.Error("connected with the replaced key")
		}
		json.NewEncoder(w).Encode(map[string]string{"key": otherKey})
	})
	if status, code := f.pair(ha.address(), testCode); status != 204 {
		t.Fatalf("%d %v", status, code)
	}
	if c := f.greet(ha); c.key != otherKey {
		t.Errorf("connected with %q", c.key)
	}
}

func TestPairingInterruptsAttempt(t *testing.T) {
	f := newFixture(t)
	var attempts atomic.Int32
	started := make(chan struct{}, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pair") {
			time.Sleep(50 * time.Millisecond)
			refuse(w, 403, "invalid_code", "")
			return
		}
		attempts.Add(1)
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	f.config.HomeAssistant = &pairing{server.URL, testKey, f.agentID}
	f.start()
	<-started
	if status, code := f.pair(server.URL, testCode); status != 422 || code != "invalid_code" {
		t.Errorf("%d %v", status, code)
	}
	select {
	case <-started: // the old key is used again at once
	case <-time.After(patience):
		t.Error("no attempt after pairing failed")
	}
	if link := f.currentLink(); link.Error != nil {
		t.Errorf("the interruption is shown as %v", link.Error)
	}
	f.stop() // the server waits for its handlers
}

func TestSimultaneousPairing(t *testing.T) {
	ha := newHomeAssistant(t)
	f := newFixture(t)
	f.timing.request = 800 * time.Millisecond // shorter than the wait of the last one
	var running, most atomic.Int32
	ha.onPair(func(w http.ResponseWriter, _ *http.Request) {
		most.Store(max(most.Load(), running.Add(1)))
		time.Sleep(300 * time.Millisecond)
		running.Add(-1)
		refuse(w, 403, "invalid_code", "")
	})
	var requests sync.WaitGroup
	for range 4 {
		requests.Add(1)
		go func() {
			defer requests.Done()
			var failure *problem
			if err := f.daemon.pair(context.Background(), ha.address(), testCode); !errors.As(err, &failure) || failure.Code != "invalid_code" {
				t.Error(err)
			}
		}()
	}
	requests.Wait()
	if most.Load() != 1 {
		t.Errorf("%d requests at a time", most.Load())
	}
}

func TestPairingAfterClientLeft(t *testing.T) {
	ha := newHomeAssistant(t)
	f := newFixture(t)
	received, answer := make(chan struct{}, 2), make(chan struct{})
	ha.onPair(func(w http.ResponseWriter, _ *http.Request) {
		received <- struct{}{}
		<-answer
		io.WriteString(w, `{"key": "`+testKey+`"}`)
	})
	api := f.handler()
	entered, left := make(chan struct{}, 2), make(chan struct{}, 2)
	client := f.serveLocal(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		api.ServeHTTP(w, r)
		left <- struct{}{}
	}))
	wait := func(event chan struct{}, name string) {
		t.Helper()
		select {
		case <-event:
		case <-time.After(patience):
			t.Fatal("timeout: ", name)
		}
	}
	defer close(answer)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	request := func() {
		body := `{"url": "` + ha.address() + `", "code": "` + testCode + `"}`
		req, _ := http.NewRequestWithContext(ctx, "POST", "http://localhost/v1/pairing", strings.NewReader(body))
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	go request()
	wait(received, "the first request to Home Assistant")
	wait(entered, "the first request")
	go request()
	wait(entered, "the second request")
	time.Sleep(50 * time.Millisecond) // until it waits for its turn
	leave()
	wait(left, "the end of the waiting request")
	answer <- struct{}{}
	wait(left, "the end of the sent request")
	if len(received) != 0 {
		t.Error("the request of a client that left was sent")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.config.HomeAssistant == nil {
		t.Error("the new key was lost")
	}
}

func TestOtherAgentID(t *testing.T) {
	f := newFixture(t)
	f.config.ShutdownDelaySeconds = 60
	f.config.HomeAssistant = &pairing{"https://ha.example.com", testKey, "other"}
	if err := f.config.save(f.configPath); err != nil {
		t.Fatal(err)
	}
	d, err := newDaemon(Options{StateDir: filepath.Dir(f.configPath)}, f.system)
	if err != nil || d.config.HomeAssistant != nil || d.link.State != stateNotPaired {
		t.Fatalf("%v, state %q", err, d.link.State)
	}
	saved, err := loadConfig(f.configPath)
	if err != nil || saved.HomeAssistant != nil || saved.ShutdownDelaySeconds != 60 {
		t.Errorf("saved %+v, %v", saved.settings, err)
	}
}

func TestInterruptedSave(t *testing.T) {
	ha := newHomeAssistant(t)
	f, c := connect(t, ha)
	before, _ := os.ReadFile(f.configPath)

	// Power loss in the middle of writing leaves a part of the temporary file.
	os.WriteFile(f.configPath+".tmp", before[:len(before)/2], 0o600)
	if cfg, err := loadConfig(f.configPath); err != nil || cfg.HomeAssistant == nil {
		t.Fatalf("the configuration is lost: %v", err)
	}
	if code, _ := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 60}`); code != 200 {
		t.Fatalf("save over the leftover: %d", code)
	}
	if cfg, err := loadConfig(f.configPath); err != nil || cfg.ShutdownDelaySeconds != 60 {
		t.Fatalf("saved over the leftover: %v", err)
	}

	// A key that can't be saved replaces nothing.
	before, _ = os.ReadFile(f.configPath)
	os.Mkdir(f.configPath+".tmp", 0o700)
	ha.key = otherKey
	if status, code := f.pair(ha.address(), testCode); status != 500 || code != "internal" {
		t.Errorf("%d %v", status, code)
	}
	if status, _ := f.local("DELETE", "/v1/pairing", ""); status != 500 {
		t.Errorf("disconnecting: %d", status)
	}
	if after, _ := os.ReadFile(f.configPath); !bytes.Equal(before, after) {
		t.Errorf("the file changed to %s", after)
	}
	c.send(`{"type": "command", "id": 1, "action": "cancel_shutdown"}`)
	c.receive("result")
}
