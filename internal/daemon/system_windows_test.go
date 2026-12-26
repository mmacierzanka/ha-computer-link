package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// clockwork is a windowsSystem whose clocks only move when told.
type clockwork struct {
	*windowsSystem
	t               *testing.T
	boot, monotonic time.Duration
	wall            time.Time
}

func newClockwork(t *testing.T) *clockwork {
	c := &clockwork{newWindowsSystem(), t, 50 * time.Hour, 40 * time.Hour, time.Date(2026, 12, 22, 20, 15, 0, 300e6, time.UTC)}
	c.clocks = func() (time.Duration, time.Duration) { return c.boot, c.monotonic }
	c.now = func() time.Time { return c.wall }
	return c
}

func (c *clockwork) pass(d time.Duration) {
	c.boot, c.monotonic, c.wall = c.boot+d, c.monotonic+d, c.wall.Add(d)
}

func (c *clockwork) start(kind string, delay time.Duration) {
	c.schedule(context.Background(), shutdownStatus{At: timestamp(c.wall.Add(delay + time.Second - 1)), Type: kind})
}

// expect wants "" when nothing is pending.
func (c *clockwork) expect(what, kind string) time.Time {
	c.t.Helper()
	got, err := c.scheduled(context.Background())
	if err != nil || (got == nil) != (kind == "") || got != nil && got.Type != kind {
		c.t.Fatalf("%s: %+v, %v, want %q", what, got, err, kind)
	}
	if got == nil {
		return time.Time{}
	}
	return got.At
}

func TestCountdown(t *testing.T) {
	c := newClockwork(t)
	c.expect("at first", "")
	c.start(typePowerOff, 15*time.Second)
	at := c.expect("scheduled", typePowerOff)
	if want := time.Date(2026, 12, 22, 20, 15, 16, 0, time.UTC); !at.Equal(want) {
		t.Errorf("at %s, want %s", at, want)
	}
	c.pass(15 * time.Second)
	if left := c.advance(); left != 700*time.Millisecond || !c.expect("almost over", typePowerOff).Equal(at) {
		t.Errorf("%s left", left)
	}
	c.pass(700 * time.Millisecond)
	c.advance()
	c.expect("over", "")

	c.start(typePowerOff, 15*time.Second)
	c.start(typeReboot, time.Minute)
	c.pass(20 * time.Second)
	c.advance()
	c.expect("replaced", typeReboot)
	c.cancel(context.Background())
	c.expect("cancelled", "")
}

func TestCountdownKeepsItsSystem(t *testing.T) {
	c := newClockwork(t)
	name := "Linux"
	c.schedule(context.Background(), shutdownStatus{At: c.wall.Add(15 * time.Second), Type: typeReboot, System: &name, agentID: linuxID})
	c.wall = c.wall.Add(time.Hour) // the reported time follows
	if got, err := c.scheduled(context.Background()); err != nil || got.System != &name || got.agentID != linuxID {
		t.Errorf("%+v, %v", got, err)
	}
	c.pass(15 * time.Second)
	c.advance()
	c.expect("over in a dry run", "")
}

func TestCountdownIgnoresTheTimeOfTheComputer(t *testing.T) {
	for _, change := range []time.Duration{time.Hour, -time.Hour} {
		c := newClockwork(t)
		c.start(typeReboot, 15*time.Second)
		before := c.expect("scheduled", typeReboot)
		c.wall = c.wall.Add(change)
		c.advance()
		if at := c.expect("changed", typeReboot); !at.Equal(before.Add(change)) {
			t.Errorf("%s: at %s, want %s", change, at, before.Add(change))
		}
		c.pass(14 * time.Second)
		c.advance()
		c.expect("not over", typeReboot)
		c.pass(2 * time.Second)
		c.advance()
		c.expect("over", "")
	}
}

func TestCountdownIsDroppedAfterSleep(t *testing.T) {
	for name, look := range map[string]func(c *clockwork){
		"by itself": func(c *clockwork) { c.advance() },
		"asked":     func(*clockwork) {},
	} {
		c := newClockwork(t)
		c.start(typePowerOff, time.Minute)
		c.boot += 900 * time.Millisecond
		c.expect("the clocks aren't exact", typePowerOff)
		c.boot += time.Second
		look(c)
		c.expect(name, "")
		c.start(typePowerOff, time.Minute)
		c.expect("a new one after waking up", typePowerOff)
	}
}

func TestStopDropsTheCountdown(t *testing.T) {
	ha := newHomeAssistant(t)
	w := newWindowsSystem()
	d, err := newDaemon(Options{Version: "test", StateDir: t.TempDir(), DryRun: true}, w)
	if err != nil {
		t.Fatal(err)
	}
	d.config.HomeAssistant = &pairing{ha.address(), testKey, d.agentID}
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		w.watch(ctx, d)
		w.finish(d)
		d.stop()
		close(stopped)
	}()
	d.relink("", 0, func() error { return nil })
	c := ha.connection()
	c.receive("status")
	c.send(helloMessage)
	c.send(`{"type": "command", "id": 1, "action": "restart"}`)
	if s := c.receive("status"); s["shutdown"] == nil {
		t.Errorf("scheduled: %v", s)
	}
	c.result(1, nil)
	c.send(`{"type": "command", "id": 2, "action": "lock"}`)
	c.result(2, nil)
	c.send(`{"type": "command", "id": 3, "action": "unlock"}`)
	c.result(3, "unlock_not_allowed")
	stop()
	if s := c.receive("status"); s["shutdown"] != nil {
		t.Errorf("stopped: %v", s)
	}
	c.waitClosed(1001)
	<-stopped
}

func TestNoCountdownWhileStopping(t *testing.T) {
	ha := newHomeAssistant(t)
	w := newWindowsSystem()
	d, err := newDaemon(Options{Version: "test", StateDir: t.TempDir(), DryRun: true}, w)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.stop)
	d.config.HomeAssistant = &pairing{ha.address(), testKey, d.agentID}
	d.relink("", 0, func() error { return nil })
	c := ha.connection()
	c.receive("status")
	c.send(helloMessage)
	w.stop() // the connection stays open until the status has been sent
	for i, action := range []string{"shutdown", "restart"} {
		c.send(fmt.Sprintf(`{"type": "command", "id": %d, "action": %q}`, i+1, action))
		c.result(i+1, "internal") // no status with a countdown comes before it
	}
	if pending, err := w.scheduled(context.Background()); pending != nil || err != nil {
		t.Errorf("pending: %+v, %v", pending, err)
	}
}

func TestRunRefusesToStart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if err := Run(context.Background(), Options{StateDir: state, Socket: testPipeName()}); err != errOnlyDryRun {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state directory: %v", err)
	}
}

func TestDryRun(t *testing.T) {
	name := testPipeName()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	opts := Options{Version: "test", StateDir: filepath.Join(t.TempDir(), "state"), Socket: name, DryRun: true}
	go func() { ended <- Run(ctx, opts) }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
			if conn, err := dialPipe(ctx, name, ownUser()); err == nil || time.Since(start) > patience {
				return conn, err
			}
		}
	}}}
	f := &fixture{t: t}
	if code, body := f.do(client, "http://localhost/v1/status", "GET", ""); code != 200 || body["version"] != "test" || body["os"] != "Windows" || body["shutdown"] != nil {
		t.Errorf("%d %v", code, body)
	} else {
		network, _ := body["network"].(map[string]any)
		t.Logf("network type %v, wake %v", network["type"], network["wake_on_lan"])
	}
	if code, body := f.do(client, "http://localhost/v1/settings", "PATCH", `{"shutdown_delay_seconds": 60}`); code != 200 {
		t.Errorf("%d %v", code, body)
	}
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(patience):
		t.Fatal("still running")
	}
}

func TestAuthorizeRestartWindows(t *testing.T) {
	for name, tc := range map[string]struct {
		info     callerInfo
		infoErr  error
		console  uint32
		sessions []windowsSession
		sessErr  error
		wantOK   bool
		wantErr  bool
	}{
		"elevated admin even with other sessions and no console": {
			info:     callerInfo{elevated: true, sessionID: 2},
			console:  noConsoleSession,
			sessions: []windowsSession{{id: 1, loggedIn: true}, {id: 2, loggedIn: true}},
			wantOK:   true,
		},
		"console user with shutdown privilege and single session": {
			info:     callerInfo{shutdown: true, sessionID: 1},
			console:  1,
			sessions: []windowsSession{{id: 1, console: true, loggedIn: true}, {id: 0, loggedIn: false}},
			wantOK:   true,
		},
		"missing shutdown privilege": {
			info:     callerInfo{shutdown: false, sessionID: 1},
			console:  1,
			sessions: []windowsSession{{id: 1, console: true, loggedIn: true}},
			wantOK:   false,
		},
		"session 0 service": {
			info:     callerInfo{shutdown: true, sessionID: 0},
			console:  1,
			sessions: []windowsSession{{id: 1, console: true, loggedIn: true}},
			wantOK:   false,
		},
		"rdp or background session": {
			info:     callerInfo{shutdown: true, sessionID: 2},
			console:  1,
			sessions: []windowsSession{{id: 2, loggedIn: true}},
			wantOK:   false,
		},
		"no active console session": {
			info:     callerInfo{shutdown: true, sessionID: 1},
			console:  noConsoleSession,
			sessions: []windowsSession{{id: 1, loggedIn: true}},
			wantOK:   false,
		},
		"another user logged in": {
			info:     callerInfo{shutdown: true, sessionID: 1},
			console:  1,
			sessions: []windowsSession{{id: 1, console: true, loggedIn: true}, {id: 2, loggedIn: true}},
			wantOK:   false,
		},
		"token error": {
			infoErr: errors.New("token failed"),
			wantErr: true,
		},
		"sessions error": {
			info:    callerInfo{shutdown: true, sessionID: 1},
			console: 1,
			sessErr: errors.New("wts failed"),
			wantErr: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWindowsSystem()
			w.caller = func(net.Conn) (callerInfo, error) { return tc.info, tc.infoErr }
			w.consoleSession = func() uint32 { return tc.console }
			w.calls = &windowsCalls{sessions: func() ([]windowsSession, error) { return tc.sessions, tc.sessErr }}
			ok, err := w.authorize(context.Background(), nil, localRestart)
			if (err != nil) != tc.wantErr || ok != tc.wantOK {
				t.Errorf("got (%t, %v), want (%t, err=%t)", ok, err, tc.wantOK, tc.wantErr)
			}
		})
	}
}

func TestAuthorizeCancelWindows(t *testing.T) {
	sessions := []windowsSession{
		{id: 0, state: windows.WTSActive, loggedIn: true}, // Windows doesn't show it like this, but it must not count anyway
		{id: 1, console: true, state: windows.WTSActive, loggedIn: true},
		{id: 2, state: windows.WTSActive, loggedIn: true},
		{id: 3, state: windows.WTSDisconnected, loggedIn: true},
		{id: 4, state: windows.WTSActive},
	}
	for name, tc := range map[string]struct {
		info    callerInfo
		infoErr error
		sessErr error
		want    bool
	}{
		"console":                       {info: callerInfo{sessionID: 1}, want: true},
		"remote desktop":                {info: callerInfo{sessionID: 2}, want: true},
		"disconnected":                  {info: callerInfo{sessionID: 3}},
		"login screen":                  {info: callerInfo{sessionID: 4}},
		"ended session":                 {info: callerInfo{sessionID: 5}},
		"service":                       {info: callerInfo{sessionID: 0, shutdown: true}},
		"administrator, disconnected":   {info: callerInfo{sessionID: 3, elevated: true}, want: true},
		"administrator, not in session": {info: callerInfo{sessionID: 0, elevated: true}, want: true},
		"token error":                   {infoErr: errors.New("token failed")},
		"sessions error":                {info: callerInfo{sessionID: 1}, sessErr: errors.New("wts failed")},
	} {
		w := newWindowsSystem()
		w.caller = func(net.Conn) (callerInfo, error) { return tc.info, tc.infoErr }
		w.calls = &windowsCalls{sessions: func() ([]windowsSession, error) { return sessions, tc.sessErr }}
		ok, err := w.authorize(context.Background(), nil, localCancel)
		if ok != tc.want || (err != nil) != (tc.infoErr != nil || tc.sessErr != nil) {
			t.Errorf("%s: %t, %v", name, ok, err)
		}
	}
}
