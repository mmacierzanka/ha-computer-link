package daemon

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fakeSystem struct {
	mu           sync.Mutex
	at           time.Time
	kind         string // of what is scheduled, a power-off when empty
	blocked      bool
	allow        bool
	authorizeErr error
	asked        int
	scheduledErr error
	hang         bool // logind doesn't answer
	sleep        bool
	shutdown     string
	sleepLocks   int
	sessions     []screen
	lockCalls    []string
	unlockCalls  []string
}

func (f *fakeSystem) scheduled(ctx context.Context) (*shutdownStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.hang {
		f.mu.Unlock()
		time.Sleep(time.Millisecond)
		f.mu.Lock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if f.at.IsZero() {
		return nil, f.scheduledErr
	}
	return &shutdownStatus{f.at, cmp.Or(f.kind, typePowerOff)}, f.scheduledErr
}

func (f *fakeSystem) schedule(_ context.Context, next shutdownStatus) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocked {
		return errBlocked
	}
	f.at, f.kind = next.At, next.Type
	return nil
}

func (f *fakeSystem) cancel(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at = time.Time{}
	return nil
}

func (f *fakeSystem) screens(context.Context) ([]screen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sessions), nil
}

func (f *fakeSystem) lockScreen(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lockCalls = append(f.lockCalls, id)
	return nil
}

func (f *fakeSystem) unlockScreen(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unlockCalls = append(f.unlockCalls, id)
	return nil
}

func (f *fakeSystem) authorize(_ context.Context, uid uint32, pidfd int) (bool, error) {
	if uid != uint32(os.Getuid()) || pidfd < 0 {
		return false, errors.New("wrong peer")
	}
	f.asked++
	return f.allow, f.authorizeErr
}

func (f *fakeSystem) preparing(context.Context) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sleep, f.shutdown, nil
}

func (f *fakeSystem) delaySleep(context.Context) (io.Closer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sleepLocks++
	return f, nil
}

// Close releases the lock returned by delaySleep.
func (f *fakeSystem) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sleepLocks--
	return nil
}

// set changes the fields while the daemon is running.
func (f *fakeSystem) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeSystem) pending() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.at
}

type fixture struct {
	*daemon
	t      *testing.T
	system *fakeSystem
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	sys := &fakeSystem{allow: true}
	d, err := newDaemon(Options{Version: "test", StateDir: t.TempDir()}, sys)
	if err != nil {
		t.Fatal(err)
	}
	// Otherwise the test process would count as the daemon's own uid.
	d.ownUID++
	t.Cleanup(d.stop)
	return &fixture{daemon: d, t: t, system: sys}
}

func (f *fixture) localClient() *http.Client {
	f.t.Helper()
	return f.serveLocal(f.handler())
}

func (f *fixture) serveLocal(handler http.Handler) *http.Client {
	f.t.Helper()
	path := filepath.Join(f.t.TempDir(), "agent.sock")
	l, err := listenLocal(path)
	if err != nil {
		f.t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ConnContext: withConn}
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

func (f *fixture) do(client *http.Client, url, method, body string) (int, map[string]any) {
	f.t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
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

func errorCode(body map[string]any) any {
	e, _ := body["error"].(map[string]any)
	return e["code"]
}

func requireNonRoot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is always allowed")
	}
}

func TestEndpoints(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/v1/ping", "", 200},
		{"GET", "/v1/status", "", 200},
		{"DELETE", "/v1/shutdown", "", 204},
		{"GET", "/v1/settings", "", 200},
		{"PATCH", "/v1/settings", "{}", 200},
		{"DELETE", "/v1/pairing", "", 204},
		{"POST", "/v1/shutdown", "", 405},
		{"GET", "/v1/pairing", "", 405},
		{"POST", "/v1/token", "", 404},
	} {
		if code, body := f.local(tc.method, tc.path, tc.body); code != tc.status {
			t.Errorf("%s %s: %d %v, want %d", tc.method, tc.path, code, body, tc.status)
		}
	}
}

func TestAdministrator(t *testing.T) {
	requireNonRoot(t)
	for _, endpoint := range [][2]string{{"PATCH", "/v1/settings"}, {"DELETE", "/v1/pairing"}, {"POST", "/v1/pairing"}} {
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
		if f.config.ShutdownDelaySeconds != defaultDelay {
			t.Errorf("changed without authorization: %d", f.config.ShutdownDelaySeconds)
		}

		f.system.asked = 0
		f.ownUID = uint32(os.Getuid())
		if code, _ := f.local(endpoint[0], endpoint[1], `{}`); code == 403 || code >= 500 || f.system.asked != 0 {
			t.Errorf("own uid: %d, polkit asked %d times", code, f.system.asked)
		}
	}
}

func TestShutdownEarlierTimeWins(t *testing.T) {
	f := newFixture(t)
	ctx, fresh := context.Background(), func() error { return nil }

	before := time.Now()
	if err := f.scheduleShutdown(ctx, typePowerOff, fresh); err != nil {
		t.Fatal(err)
	}
	first := f.system.at
	if delay := first.Sub(before); delay < defaultDelay*time.Second || delay > (defaultDelay+2)*time.Second {
		t.Errorf("scheduled in %s", delay)
	}
	earlier := first.Add(-5 * time.Second)
	f.system.at = earlier
	if err := f.scheduleShutdown(ctx, typePowerOff, fresh); err != nil || !f.system.at.Equal(earlier) {
		t.Errorf("earlier one pending: %v, scheduled %s", err, f.system.at)
	}
	f.system.at = first.Add(time.Hour)
	if err := f.scheduleShutdown(ctx, typePowerOff, fresh); err != nil || !f.system.at.Before(first.Add(time.Minute)) {
		t.Errorf("later one pending: %v, scheduled %s", err, f.system.at)
	}
	f.system.at = time.Time{}
	if err := f.scheduleShutdown(ctx, typePowerOff, func() error { return errStale }); err != errStale || !f.system.at.IsZero() {
		t.Errorf("frozen while asking logind: %v, scheduled %s", err, f.system.at)
	}
}

func TestOtherTypeIsReplaced(t *testing.T) {
	for _, kinds := range [][2]string{{typePowerOff, typeReboot}, {typeReboot, typePowerOff}} {
		f := newFixture(t)
		ctx, fresh := context.Background(), func() error { return nil }
		earlier := time.Now().Add(3 * time.Second)
		f.system.at, f.system.kind = earlier, kinds[0]
		f.system.blocked = true
		if err := f.scheduleShutdown(ctx, kinds[1], fresh); err != errBlocked || f.system.kind != kinds[0] {
			t.Errorf("blocked: %v, %s is scheduled", err, f.system.kind)
		}
		f.system.blocked = false
		if err := f.scheduleShutdown(ctx, kinds[1], fresh); err != nil || f.system.kind != kinds[1] {
			t.Errorf("%v: %v, %s is scheduled", kinds, err, f.system.kind)
		}
		if delay := time.Until(f.system.at); delay < (defaultDelay-1)*time.Second {
			t.Errorf("%v: the countdown is only %s", kinds, delay)
		}
	}
}

func TestCancelShutdown(t *testing.T) {
	for _, kind := range []string{typePowerOff, typeReboot} {
		f := newFixture(t)
		f.system.at, f.system.kind = time.Now().Add(time.Minute), kind
		if code, _ := f.local("DELETE", "/v1/shutdown", ""); code != 204 || !f.system.at.IsZero() {
			t.Errorf("%d, %s still scheduled for %s", code, kind, f.system.at)
		}
	}
}

func TestPendingShutdown(t *testing.T) {
	at := time.Date(2026, 12, 22, 20, 15, 30, 0, time.UTC)
	for kind, want := range map[string]string{
		"poweroff": typePowerOff, "reboot": typeReboot, "kexec": typeReboot, "soft-reboot": typeReboot,
	} {
		if got := pendingShutdown(kind, uint64(at.UnixMicro())); got == nil || !got.At.Equal(at) || got.Type != want {
			t.Errorf("%s: %+v", kind, got)
		}
	}
	for _, kind := range []string{"", "halt", "suspend"} {
		if got := pendingShutdown(kind, uint64(at.UnixMicro())); got != nil {
			t.Errorf("%q: %+v", kind, got)
		}
	}
	for _, usec := range []uint64{5_000_000, math.MaxUint64} {
		if got := pendingShutdown("poweroff", usec); time.Since(got.At).Abs() > time.Minute {
			t.Errorf("powering off with time %d: %s", usec, got.At)
		}
	}
}

func TestByeReason(t *testing.T) {
	for kind, want := range map[any]string{
		"reboot": byeRestart, "kexec": byeRestart, "soft-reboot": byeRestart,
		"poweroff": byeShutdown, "halt": byeShutdown, "": byeShutdown, nil: byeShutdown,
	} {
		if got := byeReason(kind); got != want {
			t.Errorf("%v: %q", kind, got)
		}
	}
}

func TestIsScreen(t *testing.T) {
	for name, tc := range map[string]struct {
		change map[string]any
		want   bool
	}{
		"wayland":             {nil, true},
		"x11, in background":  {map[string]any{"Type": "x11", "State": "online"}, true},
		"text terminal":       {map[string]any{"Type": "tty"}, false},
		"login screen":        {map[string]any{"CanLock": false}, false},
		"remote":              {map[string]any{"Remote": true}, false},
		"after logging out":   {map[string]any{"State": "closing"}, false},
		"unexpected property": {map[string]any{"CanLock": "yes"}, false},
	} {
		session := map[string]dbus.Variant{
			"Type": dbus.MakeVariant("wayland"), "State": dbus.MakeVariant("active"),
			"CanLock": dbus.MakeVariant(true), "Remote": dbus.MakeVariant(false),
		}
		for property, value := range tc.change {
			session[property] = dbus.MakeVariant(value)
		}
		if got := isScreen(session); got != tc.want {
			t.Errorf("%s: %t", name, got)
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
		`{"home_assistant": {}}`:            "invalid_request",
		`{"allow_unlock": 1}`:               "invalid_request",
		`{"allow_unlock": null}`:            "invalid_request",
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
	if code, body := f.local("PATCH", "/v1/settings", `{"allow_unlock": true}`); code != 200 || body["allow_unlock"] != true || body["shutdown_delay_seconds"] != 600.0 {
		t.Errorf("allow_unlock: %d %v", code, body)
	}
	want := settings{600, true}
	saved, err := loadConfig(f.configPath)
	if err != nil || saved.settings != want || f.config.settings != want {
		t.Errorf("saved %+v (%v), in memory %+v, want %+v", saved, err, f.config, want)
	}
	if info, _ := os.Stat(f.configPath); info.Mode() != 0o600 {
		t.Errorf("mode %s", info.Mode())
	}

	os.RemoveAll(filepath.Dir(f.configPath))
	if code, _ := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 40}`); code != 500 || f.config.ShutdownDelaySeconds != 600 {
		t.Errorf("failed save: %d, delay %d", code, f.config.ShutdownDelaySeconds)
	}
}

func TestCorruptConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, content := range []string{
		``, `{`, `null`, `{"port": 8127}`, `{"shutdown_delay_seconds": 1}`,
		`{"home_assistant": {}}`,
		`{"home_assistant": {"url": "https://ha.example.com", "key": "short", "agent_id": "x"}}`,
		`{"home_assistant": {"url": "https://ha.example.com?", "key": "` + testKey + `", "agent_id": "x"}}`,
		`{"home_assistant": {"url": "https://ha.example.com", "key": "` + testKey[:42] + "\\n" + `", "agent_id": "x"}}`,
	} {
		os.WriteFile(path, []byte(content), 0o600)
		if _, err := newDaemon(Options{StateDir: filepath.Dir(path)}, nil); err == nil {
			t.Errorf("%q was accepted", content)
		}
		if data, _ := os.ReadFile(path); string(data) != content {
			t.Errorf("%q was overwritten with %q", content, data)
		}
	}
	os.WriteFile(path, []byte(`{}`), 0o600)
	if d, err := newDaemon(Options{StateDir: filepath.Dir(path)}, nil); err != nil || d.config.settings != (settings{ShutdownDelaySeconds: defaultDelay}) {
		t.Errorf("partial configuration: %v", err)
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

	if s := next(); s.Shutdown != nil || s.HomeAssistant.State != stateNotPaired {
		t.Errorf("first event: %+v", s)
	}
	f.notify() // nothing changed, so no event
	at := time.Date(2026, 12, 22, 20, 15, 30, 0, time.UTC)
	f.system.schedule(context.Background(), shutdownStatus{at, typeReboot})
	f.notify()
	if s := next(); s.Shutdown == nil || !s.Shutdown.At.Equal(at) || s.Shutdown.Type != typeReboot {
		t.Errorf("after scheduling: %+v", s)
	}
}

func TestInterfaceWithoutHardwareAddressIsSkipped(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if info := describeInterface(iface.Name); (info == nil) != (len(iface.HardwareAddr) != 6) {
			t.Errorf("%s with hardware address %q: got %+v", iface.Name, iface.HardwareAddr, info)
		}
	}
}
