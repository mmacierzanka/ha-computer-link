package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestAllowUnlock(t *testing.T) {
	f := newFixture(t)
	f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 600}`)
	if code, body := f.local("PATCH", "/v1/settings", `{"allow_unlock": true}`); code != 200 || body["allow_unlock"] != true || body["shutdown_delay_seconds"] != 600.0 {
		t.Errorf("%d %v", code, body)
	}
	want := settings{600, unlockSettings{true}}
	if saved, err := loadConfig(f.configPath); err != nil || saved.settings != want || f.config.settings != want {
		t.Errorf("saved %+v (%v), in memory %+v, want %+v", saved, err, f.config, want)
	}
}

func TestNewPairingTurnsUnlockingOff(t *testing.T) {
	first, second := newHomeAssistant(t), newHomeAssistant(t)
	f := newFixture(t)
	f.choices = choices{windowsID: entryID(t, 1)}
	allow := func() {
		t.Helper()
		if code, body := f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 60, "allow_unlock": true}`); code != 200 {
			t.Fatalf("%d %v", code, body)
		}
	}
	check := func(what string, want bool) {
		t.Helper()
		saved, err := loadConfig(f.configPath)
		_, body := f.local("GET", "/v1/settings", "")
		if err != nil || saved.settings != (settings{60, unlockSettings{want}}) || body["allow_unlock"] != want || len(f.choices) != 1 {
			t.Errorf("%s: saved %+v (%v), shown %v, choices %v, want %t", what, saved.settings, err, body["allow_unlock"], f.choices, want)
		}
	}
	pairWith := func(address string) {
		t.Helper()
		if status, code := f.pair(address, testCode); status != 204 {
			t.Fatalf("%d %v", status, code)
		}
	}

	allow() // while not paired
	pairWith(first.address())
	check("first pairing", false)
	allow()
	if status, _ := f.pair(second.address(), "87654321"); status != 422 {
		t.Errorf("wrong code: %d", status)
	}
	check("failed pairing", true)
	pairWith(first.address() + "/")
	check("same address", true)
	pairWith(second.address())
	check("another address", false)
	allow()
	f.local("DELETE", "/v1/pairing", "")
	check("disconnected", false)

	allow()
	pairWith(second.address())
	allow()
	f.config.HomeAssistant.AgentID = "another"
	f.config.save(f.configPath)
	d, err := newDaemon(Options{StateDir: filepath.Dir(f.configPath)}, &fakeSystem{})
	if err != nil || d.config.AllowUnlock || d.config.HomeAssistant != nil {
		t.Errorf("configuration of another computer: %+v, %v", d.config, err)
	}
}

const unlockCommand = `{"type": "command", "id": 1, "action": "unlock"}`

// connectForUnlock starts with the user 1 at the locked screen and the user 99 in the background.
func connectForUnlock(t *testing.T, ha *homeAssistant) (*fixture, *haConnection) {
	t.Helper()
	f := pairedFixture(t, ha)
	f.config.AllowUnlock = true
	f.users(screen{id: "1", user: "1", active: true, locked: true})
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
		f.users(screen{id: "1", user: "1", active: true, locked: true})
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
	first, second, other := f.program("1"), f.program("2"), f.program("99")
	told := func(p *program) {
		t.Helper()
		select {
		case got := <-p.events:
			if got != "unlocked " {
				t.Errorf("user %s got %q", p.stream.user, got)
			}
		case <-time.After(patience):
			t.Errorf("user %s wasn't told", p.stream.user)
		}
	}
	at := func(user string, locked bool) screen {
		return screen{id: user, user: user, active: true, locked: locked}
	}
	background := screen{id: "3", user: "99", locked: true}
	sessions := func(screens ...screen) {
		f.system.set(func() { f.system.sessions, f.system.unlockCalls = screens, nil })
		f.notify()
	}

	// Two seats, whose desktops confirm it one after the other, even with notifications disabled.
	f.local("PATCH", "/v1/settings", `{"allow_notifications": false}`)
	sessions(at("1", true), at("2", true), background)
	c.receive("status")
	c.send(unlockCommand)
	f.waitUnlockCalls("1", "2")
	f.system.set(func() { f.system.sessions = []screen{at("1", false), at("2", true), background} })
	f.notify()
	c.receive("status")
	told(first)
	second.expectNothing()
	f.system.set(func() { f.system.sessions = []screen{at("1", false), at("2", false), background} })
	f.notify()
	c.result(1, nil)
	told(second)

	// Nothing to do, although another session is locked.
	sessions(at("1", false), background)
	c.send(unlockCommand)
	c.result(1, nil)

	// The login screen is shown.
	sessions(background)
	c.receive("status")
	c.send(unlockCommand)
	c.result(1, "no_session")
	f.waitUnlockCalls()

	// The desktop doesn't react.
	f.timing.lock = 50 * time.Millisecond
	sessions(at("1", true), background)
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
	sessions(at("1", true), background)
	c.send(unlockCommand)
	c.result(1, nil)
	f.waitUnlockCalls()
	first.expectNothing()
	other.expectNothing()
}

func TestUserIsToldWithoutConnection(t *testing.T) {
	f, c := connectForUnlock(t, newSecureHomeAssistant(t))
	p := f.program("1")
	c.send(unlockCommand)
	f.waitUnlockCalls("1")
	f.prepareForShutdown("shutdown") // closes the connection and waits for the command to end
	f.users(user("1"))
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
	f.users(screen{id: "1", user: "1", active: true, locked: true})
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
