package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSystem struct {
	mu                  sync.Mutex
	at                  time.Time
	kind                string         // of what is scheduled, a power-off when empty
	into                shutdownStatus // the rest of what is scheduled
	variables           bootVariables
	blocked             bool
	allow               bool
	authorizeErr        error
	asked               int
	askedFor            access // the last time
	allowRestart        bool
	authorizeRestartErr error
	askedRestart        int
	refuseCancel        bool
	prompt              time.Duration // how long the user types the password
	scheduledErr        error
	hang                bool // logind doesn't answer
	sleep               bool
	shutdown            string
	sleepLocks          int
	sessions            []screen
	lockCalls           []string
	unlockCalls         []string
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
	pending := f.into
	pending.At, pending.Type = f.at, cmp.Or(f.kind, typePowerOff)
	return &pending, f.scheduledErr
}

func (f *fakeSystem) schedule(_ context.Context, next shutdownStatus) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocked {
		return errBlocked
	}
	f.at, f.kind, f.into = next.At, next.Type, next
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

func (f *fakeSystem) authorize(ctx context.Context, conn net.Conn, to access) (bool, error) {
	if err := checkPeer(conn); err != nil {
		return false, err
	}
	switch to {
	case localCancel:
		return !f.refuseCancel, nil
	case localRestart:
		f.askedRestart++
		return f.allowRestart, f.authorizeRestartErr
	}
	f.asked++
	f.askedFor = to
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-time.After(f.prompt):
	}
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

func (f *fakeSystem) bootVariables() bootVariables { return f.variables }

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
	sys := &fakeSystem{allow: true, allowRestart: true}
	d, err := newDaemon(Options{Version: "test", StateDir: t.TempDir()}, sys)
	if err != nil {
		t.Fatal(err)
	}
	// Otherwise the test process would count as the daemon's own user.
	d.ownUser = "another"
	t.Cleanup(d.stop)
	return &fixture{daemon: d, t: t, system: sys}
}

func (f *fixture) localClient() *http.Client {
	f.t.Helper()
	return f.serveLocal(f.handler())
}

func (f *fixture) serveLocal(handler http.Handler) *http.Client {
	f.t.Helper()
	l, dial := listenTest(f.t)
	server := &http.Server{Handler: handler, ConnContext: withConn}
	go server.Serve(l)
	f.t.Cleanup(func() { server.Close() })
	return &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return dial() }}}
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
		{"GET", "/v1/restart-into", "", 405},
		{"POST", "/v1/restart-into", "{}", 400},
		{"GET", "/v1/systems", "", 200},
		{"POST", "/v1/systems", "", 405},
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
	if code, body := f.local("GET", "/v1/status", ""); code != 200 || body["os"] != f.os {
		t.Errorf("GET /v1/status os: %d %v, want %q", code, body["os"], f.os)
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
		if pairs := endpoint[0] == "POST"; (f.system.askedFor == pairingAdministrator) != pairs {
			t.Errorf("%s: asked for %d", endpoint, f.system.askedFor)
		}
		f.system.authorizeErr = errors.New("polkit is down")
		if code, _ := f.local(endpoint[0], endpoint[1], `{}`); code != http.StatusInternalServerError {
			t.Errorf("polkit error: %d", code)
		}
		if f.config.ShutdownDelaySeconds != defaultDelay {
			t.Errorf("changed without authorization: %d", f.config.ShutdownDelaySeconds)
		}

		f.system.asked = 0
		f.ownUser = ownUser()
		if code, _ := f.local(endpoint[0], endpoint[1], `{}`); code == 403 || code >= 500 || f.system.asked != 0 {
			t.Errorf("own user: %d, polkit asked %d times", code, f.system.asked)
		}
	}
}

func TestShutdownEarlierTimeWins(t *testing.T) {
	f := newFixture(t)
	ctx, fresh := context.Background(), func() error { return nil }

	before := time.Now()
	if err := f.scheduleShutdown(ctx, shutdownStatus{Type: typePowerOff}, "Home Assistant", fresh); err != nil {
		t.Fatal(err)
	}
	first := f.system.at
	if delay := first.Sub(before); delay < defaultDelay*time.Second || delay > (defaultDelay+2)*time.Second {
		t.Errorf("scheduled in %s", delay)
	}
	earlier := first.Add(-5 * time.Second)
	f.system.at = earlier
	if err := f.scheduleShutdown(ctx, shutdownStatus{Type: typePowerOff}, "Home Assistant", fresh); err != nil || !f.system.at.Equal(earlier) {
		t.Errorf("earlier one pending: %v, scheduled %s", err, f.system.at)
	}
	f.system.at = first.Add(time.Hour)
	if err := f.scheduleShutdown(ctx, shutdownStatus{Type: typePowerOff}, "Home Assistant", fresh); err != nil || !f.system.at.Before(first.Add(time.Minute)) {
		t.Errorf("later one pending: %v, scheduled %s", err, f.system.at)
	}
	f.system.at = time.Time{}
	if err := f.scheduleShutdown(ctx, shutdownStatus{Type: typePowerOff}, "Home Assistant", func() error { return errStale }); err != errStale || !f.system.at.IsZero() {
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
		if err := f.scheduleShutdown(ctx, shutdownStatus{Type: kinds[1]}, "Home Assistant", fresh); err != errBlocked || f.system.kind != kinds[0] {
			t.Errorf("blocked: %v, %s is scheduled", err, f.system.kind)
		}
		f.system.blocked = false
		if err := f.scheduleShutdown(ctx, shutdownStatus{Type: kinds[1]}, "Home Assistant", fresh); err != nil || f.system.kind != kinds[1] {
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

func TestCancelIsAuthorizedAndLogged(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	f := newFixture(t)
	at := time.Now().Add(time.Minute)
	f.system.at, f.system.refuseCancel = at, true
	if ownUser() != superuser {
		if code, body := f.local("DELETE", "/v1/shutdown", ""); code != 403 || errorCode(body) != "forbidden" || f.system.at != at {
			t.Errorf("refused: %d %v, scheduled for %s", code, body, f.system.at)
		}
	}
	f.ownUser = ownUser()
	if code, _ := f.local("DELETE", "/v1/shutdown", ""); code != 204 || !f.system.at.IsZero() {
		t.Errorf("own user: %d, scheduled for %s", code, f.system.at)
	}
	if want := "poweroff cancelled by user " + ownUser() + "\n"; !strings.Contains(logged.String(), want) {
		t.Errorf("logged %q, want %q", logged.String(), want)
	}
}

func TestSettings(t *testing.T) {
	f := newFixture(t)
	for body, want := range map[string]string{
		`{"shutdown_delay_seconds": 4}`:       "invalid_delay",
		`{"shutdown_delay_seconds": 601}`:     "invalid_delay",
		`{"restart_delay_seconds": 4}`:        "invalid_delay",
		`{"restart_delay_seconds": 601}`:      "invalid_delay",
		`{"restart_into_delay_seconds": 4}`:   "invalid_delay",
		`{"restart_into_delay_seconds": 601}`: "invalid_delay",
		`{"shutdown_delay_seconds": "60"}`:    "invalid_request",
		`{"shutdown_delay_seconds": 6.5}`:     "invalid_request",
		`{"shutdown_delay_seconds": null}`:    "invalid_request",
		`{"restart_delay_seconds": null}`:     "invalid_request",
		`{"restart_into_delay_seconds": "6"}`: "invalid_request",
		`{"allow_notifications": 1}`:          "invalid_request",
		`{"allow_notifications": null}`:       "invalid_request",
		`{"delay": 60}`:                       "invalid_request",
		`{"port": 80}`:                        "invalid_request",
		`{"shutdown_delay_seconds": 60} {}`:   "invalid_request",
		`{"shutdown_delay_seconds": 60`:       "invalid_request",
		``:                                    "invalid_request",
		`{"home_assistant": {}}`:              "invalid_request",
		`{"allow_unlock": 1}`:                 "invalid_request",
		`{"allow_unlock": null}`:              "invalid_request",
	} {
		code, result := f.local("PATCH", "/v1/settings", body)
		if errorCode(result) != want || (code != 400 && code != 422) || (code == 400) != (want == "invalid_request") {
			t.Errorf("%s: got %d %v, want %s", body, code, result, want)
		}
	}
	if _, err := os.Stat(f.configPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a rejected change was saved: %v", err)
	}
	if _, err := os.Stat(f.settingsPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a rejected change created settings.json: %v", err)
	}

	for _, delay := range []string{"5", "600"} {
		if code, _ := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": `+delay+`}`); code != 200 {
			t.Errorf("delay %s: %d", delay, code)
		}
	}
	if code, body := f.local("PATCH", "/v1/settings", `{"restart_delay_seconds": 45, "restart_into_delay_seconds": 90, "allow_notifications": false}`); code != 200 ||
		body["shutdown_delay_seconds"] != 600.0 || body["restart_delay_seconds"] != 45.0 ||
		body["restart_into_delay_seconds"] != 90.0 || body["allow_notifications"] != false {
		t.Errorf("patch extra settings: %d %v", code, body)
	}
	want := settings{ShutdownDelaySeconds: 600}
	saved, err := loadConfig(f.configPath)
	if err != nil || saved.settings != want || f.config.settings != want {
		t.Errorf("saved %+v (%v), in memory %+v, want %+v", saved, err, f.config, want)
	}
	checkPrivate(t, f.configPath)
	checkPrivate(t, f.settingsPath)
	wantExtra := extraSettings{RestartDelaySeconds: 45, RestartIntoDelaySeconds: 90, AllowNotifications: false}
	if savedExtra, exists, err := readExtraSettings(f.settingsPath, 600); err != nil || !exists || savedExtra != wantExtra || f.extra != wantExtra {
		t.Errorf("saved extra %+v (exists=%t, %v), in memory %+v, want %+v", savedExtra, exists, err, f.extra, wantExtra)
	}

	os.RemoveAll(filepath.Dir(f.configPath))
	if code, _ := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 40}`); code != 500 || f.config.ShutdownDelaySeconds != 600 {
		t.Errorf("failed save: %d, delay %d", code, f.config.ShutdownDelaySeconds)
	}
	if code, _ := f.local("PATCH", "/v1/settings", `{"allow_notifications": true}`); code != 500 || f.extra.AllowNotifications != false {
		t.Errorf("failed extra save: %d, allow_notifications %t", code, f.extra.AllowNotifications)
	}
}

func TestExtraSettingsUpgradeAndDowngrade(t *testing.T) {
	dir := t.TempDir()
	// Upgrade from 0.6.0: config.json has shutdown_delay_seconds, no settings.json yet.
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"shutdown_delay_seconds": 60}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := newDaemon(Options{StateDir: dir}, &fakeSystem{})
	if err != nil {
		t.Fatal(err)
	}
	want := extraSettings{RestartDelaySeconds: 60, RestartIntoDelaySeconds: 60, AllowNotifications: true}
	if d.extra != want || d.settingsSaved {
		t.Fatalf("upgrade from 0.6.0: got %+v (saved=%t), want %+v", d.extra, d.settingsSaved, want)
	}
	// Changing only shutdown_delay_seconds persists settings.json so the inherited values survive a restart.
	if _, err := d.updateSettings(context.Background(), []byte(`{"shutdown_delay_seconds": 30}`)); err != nil {
		t.Fatal(err)
	}
	d2, err := newDaemon(Options{StateDir: dir}, &fakeSystem{})
	if err != nil {
		t.Fatal(err)
	}
	if d2.config.ShutdownDelaySeconds != 30 || d2.extra != want {
		t.Errorf("after restart: shutdown=%d extra=%+v, want 30 and %+v", d2.config.ShutdownDelaySeconds, d2.extra, want)
	}
	// config.json remains strictly valid for 0.6.0 (no extra fields).
	if cfg, err := loadConfig(filepath.Join(dir, "config.json")); err != nil || cfg.ShutdownDelaySeconds != 30 {
		t.Errorf("config.json: %+v (%v)", cfg, err)
	}

	// Downgrade from a future version: unknown fields in settings.json are ignored.
	settingsPath := filepath.Join(dir, settingsFileName)
	os.WriteFile(settingsPath, []byte(`{"restart_delay_seconds": 25, "allow_notifications": false, "future_setting": {"a": 1}}`), 0o600)
	got, exists := loadExtraSettings(settingsPath, 30)
	if !exists || got != (extraSettings{RestartDelaySeconds: 25, RestartIntoDelaySeconds: 30, AllowNotifications: false}) {
		t.Errorf("future settings.json: %+v (exists=%t)", got, exists)
	}

	// Corrupt settings.json falls back to defaults without preventing startup.
	for _, content := range []string{
		``, `{`, `null`, `[]`, `{} {}`, `{}]`,
		`{"restart_delay_seconds": 4}`,
		`{"restart_delay_seconds": null}`,
		`{"restart_into_delay_seconds": 601}`,
		`{"allow_notifications": "no"}`,
		`{"allow_notifications": null}`,
	} {
		os.WriteFile(settingsPath, []byte(content), 0o600)
		got, exists := loadExtraSettings(settingsPath, 42)
		if exists || got != defaultExtraSettings(42) {
			t.Errorf("%q: got %+v (exists=%t), want defaults for 42", content, got, exists)
		}
	}
}

func TestSeparateCountdowns(t *testing.T) {
	f, c, _ := chosenFixture(t)

	if code, _ := f.local("PATCH", "/v1/settings",
		`{"shutdown_delay_seconds": 10, "restart_delay_seconds": 60, "restart_into_delay_seconds": 180}`); code != 200 {
		t.Fatalf("patch settings: %d", code)
	}

	expectDelay := func(id int, cmd string, wantSeconds int) {
		t.Helper()
		before := time.Now()
		c.send(cmd)
		s := c.receive("status")
		c.result(id, nil)
		at, err := time.Parse(time.RFC3339, s["shutdown"].(map[string]any)["at"].(string))
		if err != nil {
			t.Fatal(err)
		}
		got := at.Sub(before)
		want := time.Duration(wantSeconds) * time.Second
		if got < want-time.Second || got > want+3*time.Second {
			t.Errorf("command %d: scheduled in %v, want ~%v", id, got, want)
		}
	}

	expectDelay(1, `{"type": "command", "id": 1, "action": "shutdown"}`, 10)
	expectDelay(2, `{"type": "command", "id": 2, "action": "restart"}`, 60)
	expectDelay(3, `{"type": "command", "id": 3, "action": "restart_into", "agent_id": "`+windowsID+`"}`, 180)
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
	if d, err := newDaemon(Options{StateDir: filepath.Dir(path)}, &fakeSystem{}); err != nil || d.config.settings != (settings{ShutdownDelaySeconds: defaultDelay}) {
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
	f.system.schedule(context.Background(), shutdownStatus{At: at, Type: typeReboot})
	f.notify()
	if s := next(); s.Shutdown == nil || !s.Shutdown.At.Equal(at) || s.Shutdown.Type != typeReboot {
		t.Errorf("after scheduling: %+v", s)
	}
}

func TestEventStreamLimit(t *testing.T) {
	f := newFixture(t)
	client := f.localClient()
	var last *http.Response
	for range maxStreams {
		var err error
		if last, err = client.Get("http://localhost/v1/events"); err != nil || last.StatusCode != 200 {
			t.Fatal(last, err)
		}
		defer last.Body.Close()
	}
	if code, body := f.do(client, "http://localhost/v1/events", "GET", ""); code != 500 || errorCode(body) != "internal" {
		t.Errorf("too many: %d %v", code, body)
	}
	if code, _ := f.do(client, "http://localhost/v1/status", "GET", ""); code != 200 {
		t.Errorf("another endpoint: %d", code)
	}
	if err := f.openEvents("another"); err != nil {
		t.Errorf("another user: %v", err)
	}
	last.Body.Close()
	for start := time.Now(); ; time.Sleep(time.Millisecond) { // until the service notices
		resp, err := client.Get("http://localhost/v1/events")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			break
		}
		if time.Since(start) > patience {
			t.Fatal("no stream after closing one")
		}
	}
}

func TestSlowBody(t *testing.T) {
	f := newFixture(t)
	f.timing.body = 100 * time.Millisecond
	dial := f.localClient().Transport.(*http.Transport).DialContext
	for request, want := range map[string]int{
		"PATCH /v1/settings":  400,
		"DELETE /v1/shutdown": 400,
		"POST /v1/unknown":    404,
		"POST /v1/shutdown":   405,
	} {
		conn, err := dial(context.Background(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(patience))
		io.WriteString(conn, request+" HTTP/1.1\r\nHost: localhost\r\nContent-Length: 100\r\n\r\n{")
		answer, err := io.ReadAll(conn) // until the service closes it
		if err != nil || !strings.HasPrefix(string(answer), fmt.Sprintf("HTTP/1.1 %d ", want)) {
			t.Errorf("%s: %q, %v, want %d", request, answer, err, want)
		}
	}
	if f.system.asked != 0 {
		t.Error("asked for the password without the whole request")
	}
}

// Neither the password prompt nor a stream counts for the time that a body has.
func TestBodyDeadlineEndsBeforeTheHandler(t *testing.T) {
	f := newFixture(t)
	f.timing.body = 100 * time.Millisecond
	f.system.prompt = 3 * f.timing.body
	client := f.localClient()
	resp, err := client.Get("http://localhost/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	for _, delay := range []string{"60", "70"} { // the second one over the same connection
		if code, body := f.do(client, "http://localhost/v1/settings", "PATCH", `{"shutdown_delay_seconds": `+delay+`}`); code != 200 {
			t.Errorf("after the prompt: %d %v", code, body)
		}
	}
	f.system.schedule(context.Background(), shutdownStatus{At: time.Now(), Type: typeReboot})
	f.notify()
	for lines := bufio.NewScanner(resp.Body); !strings.Contains(lines.Text(), typeReboot); {
		if !lines.Scan() {
			t.Fatalf("the stream ended: %v", lines.Err())
		}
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
