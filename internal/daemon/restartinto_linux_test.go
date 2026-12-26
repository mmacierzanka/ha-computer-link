package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// fakeLogind has one countdown and never does anything to the computer.
type fakeLogind struct {
	mu        sync.Mutex
	kind      string // of what is scheduled, "" for nothing
	at        time.Time
	dry       bool
	preparing string // the type of a shutdown or a restart in progress
	asleep    bool   // while the computer is going to sleep
	slept     bool   // a program has asked for sleep, which logind shows for good
	down      bool   // doesn't answer
	blocked   bool
	refuse    error
	onReboot  func()
	onSleep   func()   // before the answer whether the computer is going to sleep, with mu held
	calls     []string // that change something, and what is written to BootNext
}

func (l *fakeLogind) set(change func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change()
}

func (l *fakeLogind) record(call string) { l.set(func() { l.calls = append(l.calls, call) }) }

func (l *fakeLogind) recorded() (calls []string) {
	l.set(func() { calls = slices.Clone(l.calls) })
	return calls
}

func (l *fakeLogind) call(_ context.Context, method string, _ dbus.Flags, args ...any) *dbus.Call {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		return &dbus.Call{Err: errors.New("no logind")}
	}
	if l.dry && !time.Now().Before(l.at) { // the end of a dry run
		l.kind, l.dry = "", false
	}
	switch method {
	case "org.freedesktop.DBus.Properties.Get":
		return &dbus.Call{Body: []any{l.property(args[1].(string))}}
	case logindManager + ".ScheduleShutdown":
		kind, usec := args[0].(string), args[1].(uint64)
		l.calls = append(l.calls, kind)
		if l.refuse != nil || l.blocked {
			return &dbus.Call{Err: errors.Join(l.refuse, errors.New("access denied"))}
		}
		l.kind, l.dry = strings.CutPrefix(kind, "dry-")
		l.at = time.UnixMicro(int64(usec))
	case logindManager + ".CancelScheduledShutdown":
		l.calls = append(l.calls, "cancel")
		l.kind, l.preparing = "", ""
	case logindManager + ".Reboot":
		l.calls = append(l.calls, fmt.Sprintf("Reboot(%t)", args[0]))
		if l.onReboot != nil {
			l.mu.Unlock()
			l.onReboot()
			l.mu.Lock()
		}
		if l.refuse != nil || l.blocked {
			return &dbus.Call{Err: errors.Join(l.refuse, errors.New("access denied"))}
		}
		l.kind, l.at, l.dry, l.preparing = "reboot", time.UnixMicro(0), false, "reboot"
	default:
		return &dbus.Call{Err: errors.New("unexpected " + method)}
	}
	return &dbus.Call{}
}

func (l *fakeLogind) property(name string) dbus.Variant {
	switch name {
	case "ScheduledShutdown":
		kind, usec := l.kind, uint64(l.at.UnixMicro())
		if l.asleep || l.slept {
			kind, usec = "suspend", 5_000_000
		}
		return dbus.MakeVariantWithSignature([]any{kind, usec}, dbus.ParseSignatureMust("(st)"))
	case "PreparingForSleep":
		if l.onSleep != nil {
			l.onSleep()
		}
		return dbus.MakeVariant(l.asleep)
	case "PreparingForShutdownWithMetadata":
		if l.preparing == "" {
			return dbus.MakeVariant(map[string]dbus.Variant{"preparing": dbus.MakeVariant(false)})
		}
		return dbus.MakeVariant(map[string]dbus.Variant{"preparing": dbus.MakeVariant(true), "type": dbus.MakeVariant(l.preparing)})
	case "BlockInhibited":
		if l.blocked {
			return dbus.MakeVariant("sleep:shutdown")
		}
	}
	return dbus.MakeVariant("")
}

// ending is the service near the end of a countdown to a restart into Windows.
type ending struct {
	*fixture
	bus    *systemBus
	logind *fakeLogind
	helper *helper
	next   shutdownStatus
}

func newEnding(t *testing.T, dryRun bool) *ending {
	t.Helper()
	l := &fakeLogind{}
	e := &ending{fixture: newFixture(t), bus: newSystemBus(l.call, dryRun), logind: l, helper: newHelper(t)}
	e.withBootEntries()
	e.choices = choices{windowsID: entryID(t, 1)}
	e.dryRun = dryRun
	e.daemon.system = e.bus
	e.helper.firmware.onWrite = func(name string, data []byte) error {
		l.record(fmt.Sprintf("%s=% x", name, data))
		e.helper.firmware.store(name, data)
		return nil
	}
	e.helper.restarting = func() (bool, error) {
		active, kind, err := e.bus.shutdownInProgress(context.Background())
		return active && kind == typeReboot, err
	}
	e.bus.bootNext = func(id string) (func(), error) {
		if dryRun {
			t.Error("a dry run called the helper")
		}
		return askHelper(e.helper.socket, id)
	}
	t.Cleanup(e.bus.end)
	return e
}

func (e *ending) start() {
	e.t.Helper()
	e.helper.start(e.t)
	go e.bus.restartAtEnd(e.daemon)
}

func (e *ending) schedule(left time.Duration) {
	e.t.Helper()
	name := "Windows"
	e.next = shutdownStatus{At: time.Now().Add(left).Round(time.Microsecond), Type: typeReboot, System: &name, agentID: windowsID}
	if err := e.bus.schedule(context.Background(), e.next); err != nil {
		e.t.Fatal(err)
	}
}

// change is something that logind announces.
func (e *ending) change(change func()) {
	e.logind.set(change)
	e.notify()
}

func (e *ending) waitCall(want string) {
	e.t.Helper()
	for start := time.Now(); !slices.Contains(e.logind.recorded(), want); time.Sleep(time.Millisecond) {
		if time.Since(start) > patience {
			e.t.Fatalf("no %s in %v", want, e.logind.recorded())
		}
	}
}

func (e *ending) failure() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.restartFailure == nil {
		return ""
	}
	return e.restartFailure.Code
}

const (
	bootNextSet  = "BootNext=01 00"
	bootNextBack = "BootNext=09 00"
)

func TestRestartAtEnd(t *testing.T) {
	const soon = 1300 * time.Millisecond // BootNext is written at once
	for name, tc := range map[string]struct {
		left    time.Duration
		prepare func(e *ending)
		during  func(e *ending) // once BootNext is written
		calls   []string        // after scheduling
		failure string
		stays   bool // there is something in logind afterwards
	}{
		"success": {left: soon, calls: []string{bootNextSet, "Reboot(false)"}, stays: true},
		"cancelled": {left: soon, during: func(e *ending) {
			e.change(func() { e.logind.kind = "" })
		}, calls: []string{bootNextSet, bootNextBack}},
		"cancelled by the service": {left: soon, during: func(e *ending) {
			e.cancelShutdown(context.Background(), "a test", func() error { return nil })
		}, calls: []string{bootNextSet, "cancel", bootNextBack}},
		"cancelled without a signal": {left: soon, during: func(e *ending) {
			e.logind.set(func() { e.logind.kind = "" })
		}, calls: []string{bootNextSet, bootNextBack}},
		"replaced by a plain restart": {left: soon, during: func(e *ending) {
			e.change(func() { e.logind.at, e.logind.dry = e.logind.at.Add(time.Hour), false })
		}, calls: []string{bootNextSet, bootNextBack}, stays: true},
		"replaced by a power-off": {left: soon, during: func(e *ending) {
			e.change(func() { e.logind.kind, e.logind.dry = "poweroff", false })
		}, calls: []string{bootNextSet, bootNextBack}, stays: true},
		"somebody else restarts": {left: soon, during: func(e *ending) {
			e.change(func() { e.logind.at, e.logind.dry, e.logind.preparing = time.UnixMicro(0), false, "reboot" })
		}, calls: []string{bootNextSet, bootNextBack}, stays: true},
		"blocked": {left: soon, prepare: func(e *ending) {
			e.logind.onReboot = func() { e.logind.set(func() { e.logind.blocked = true }) }
		}, calls: []string{bootNextSet, "Reboot(false)", bootNextBack, "cancel"}, failure: "blocked"},
		"refused": {left: soon, prepare: func(e *ending) {
			e.logind.onReboot = func() { e.logind.set(func() { e.logind.refuse = errors.New("refused") }) }
		}, calls: []string{bootNextSet, "Reboot(false)", bootNextBack, "cancel"}, failure: "internal"},
		"no entry": {left: soon, prepare: func(e *ending) {
			e.choices = choices{}
		}, calls: []string{"cancel"}, failure: "no_boot_entry"},
		"the firmware refuses": {left: soon, prepare: func(e *ending) {
			e.helper.firmware.onWrite = func(string, []byte) error { return fs.ErrPermission }
		}, calls: []string{"cancel"}, failure: "boot_next_failed"},
		"no helper": {left: soon, prepare: func(e *ending) {
			e.bus.bootNext = func(id string) (func(), error) { return askHelper(e.helper.socket+".missing", id) }
		}, calls: []string{"cancel"}, failure: "internal"},
		// logind has already dropped the countdown and shows the restart that hasn't begun.
		"fails in logind": {left: soon, prepare: func(e *ending) {
			e.logind.onReboot = func() {
				e.logind.set(func() {
					e.logind.refuse = errors.New("no reboot.target")
					e.logind.at, e.logind.dry = time.UnixMicro(0), false
				})
			}
		}, calls: []string{bootNextSet, "Reboot(false)", bootNextBack, "cancel"}, failure: "internal"},
		"somebody else restarts first": {left: soon, prepare: func(e *ending) {
			e.logind.onReboot = func() {
				e.logind.set(func() {
					e.logind.refuse = errors.New("already in progress")
					e.logind.at, e.logind.dry, e.logind.preparing = time.UnixMicro(0), false, "reboot"
				})
			}
		}, calls: []string{bootNextSet, "Reboot(false)", bootNextBack}, failure: "internal", stays: true},
		"slow firmware": {left: 700 * time.Millisecond, during: func(e *ending) {
			time.Sleep(time.Until(e.next.At))
		}, prepare: func(e *ending) {
			write := e.helper.firmware.onWrite
			e.helper.firmware.onWrite = func(name string, data []byte) error {
				defer time.Sleep(time.Until(e.next.At) + 20*time.Millisecond)
				return write(name, data)
			}
		}, calls: []string{bootNextSet, bootNextBack, "cancel"}, failure: "internal"},
		// logind may drop it a moment later, so it is still there.
		"asleep": {left: -time.Hour, prepare: func(e *ending) {
			e.logind.dry = false
		}, calls: []string{"cancel"}, failure: "internal"},
		"dropped before the service looks": {left: -time.Hour, calls: []string{"cancel"}, failure: "internal"},
		"logind is restarting": {left: soon, during: func(e *ending) {
			e.change(func() { e.logind.down = true })
			time.Sleep(50 * time.Millisecond)
			e.change(func() { e.logind.down = false })
		}, calls: []string{bootNextSet, "Reboot(false)"}, stays: true},
		"the lid was closed for a moment": {left: soon, during: func(e *ending) {
			e.change(func() { e.logind.asleep = true })
			time.Sleep(500 * time.Millisecond) // longer than until Reboot
			if e.logind.recorded()[len(e.logind.recorded())-1] != bootNextSet {
				e.t.Errorf("while going to sleep: %v", e.logind.recorded())
			}
			e.change(func() { e.logind.asleep = false })
		}, calls: []string{bootNextSet, "Reboot(false)"}, stays: true},
		"going to sleep before BootNext is written": {left: soon, prepare: func(e *ending) {
			e.logind.asleep = true
			time.AfterFunc(200*time.Millisecond, func() {
				if got := e.logind.recorded(); len(got) != 1 {
					e.t.Errorf("while going to sleep: %v", got)
				}
				e.change(func() { e.logind.asleep = false })
			})
		}, calls: []string{bootNextSet, "Reboot(false)"}, stays: true},
		"a program asked for sleep": {left: soon, during: func(e *ending) {
			e.change(func() { e.logind.asleep, e.logind.slept, e.logind.kind, e.logind.dry = true, true, "", false })
			time.Sleep(50 * time.Millisecond)
			e.change(func() { e.logind.asleep = false })
		}, calls: []string{bootNextSet, bootNextBack}},
		"cancelled after Reboot": {left: soon, during: func(e *ending) {
			e.waitCall("Reboot(false)")
			time.Sleep(20 * time.Millisecond)
			e.logind.set(func() { e.logind.kind, e.logind.preparing = "", "" })
			if pending, _ := e.bus.scheduled(context.Background()); pending != nil {
				e.t.Errorf("still scheduled: %+v", pending)
			}
			e.notify()
		}, calls: []string{bootNextSet, "Reboot(false)", bootNextBack}},
		// logind has already answered, and goes on showing the restart.
		"fails after Reboot": {left: soon, during: func(e *ending) {
			e.waitCall("Reboot(false)")
			time.Sleep(20 * time.Millisecond)
			e.change(func() { e.logind.preparing = "" })
		}, calls: []string{bootNextSet, "Reboot(false)", bootNextBack, "cancel"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnding(t, false)
			e.schedule(tc.left)
			if tc.prepare != nil {
				tc.prepare(e)
			}
			e.start()
			if tc.during != nil {
				e.waitCall(bootNextSet)
				tc.during(e)
			}
			want := append([]string{"dry-reboot"}, tc.calls...)
			e.waitCall(want[len(want)-1])
			for start := time.Now(); e.failure() != tc.failure && time.Since(start) < patience; time.Sleep(time.Millisecond) {
			}
			time.Sleep(50 * time.Millisecond) // for what mustn't come
			if got := e.logind.recorded(); !slices.Equal(got, want) || e.failure() != tc.failure {
				t.Errorf("%v with error %q, want %v with %q", got, e.failure(), want, tc.failure)
			}
			pending, err := e.bus.scheduled(context.Background())
			if err != nil || (pending != nil) != tc.stays {
				t.Errorf("%+v is scheduled, %v", pending, err)
			}
			begun := want[len(want)-1] == "Reboot(false)"
			if begun && *pending != e.next {
				t.Errorf("restarting %+v, want %+v", pending, e.next)
			}
			e.bus.finish(e.daemon)
			if got := e.logind.recorded(); !slices.Equal(got, want) {
				t.Errorf("stopping: %v", got)
			}
			if got := string(e.helper.bootNext()); got != map[bool]string{true: "\x01\x00", false: "\x09\x00"}[begun] {
				t.Errorf("left BootNext % x", got)
			}
		})
	}
}

func TestTimesBeforeEnd(t *testing.T) {
	e := newEnding(t, false)
	var written, restarted time.Duration
	left := func() time.Duration { return time.Until(e.next.At) }
	write := e.helper.firmware.onWrite
	e.helper.firmware.onWrite = func(name string, data []byte) error {
		written = left()
		return write(name, data)
	}
	e.logind.onReboot = func() { restarted = left() }
	e.schedule(3300 * time.Millisecond)
	e.start()
	e.waitCall("Reboot(false)")
	e.bus.finish(e.daemon)
	for _, tc := range []struct{ got, want time.Duration }{{written, 3 * time.Second}, {restarted, time.Second}} {
		if tc.got > tc.want || tc.got < tc.want-300*time.Millisecond {
			t.Errorf("%s before the end, want %s", tc.got, tc.want)
		}
	}
}

func TestCountdownDuringSleep(t *testing.T) {
	ctx := context.Background()
	e := newEnding(t, false)
	e.schedule(time.Minute)
	e.logind.asleep = true
	e.logind.onSleep = func() { e.logind.asleep = false } // wakes up between two questions
	if pending, err := e.bus.scheduled(ctx); err != nil || pending == nil || *pending != e.next {
		t.Errorf("waking up: %+v, %v", pending, err)
	}

	e = newEnding(t, true)
	plain := shutdownStatus{At: time.Now().Add(time.Minute).Truncate(time.Second), Type: typePowerOff}
	e.bus.schedule(ctx, plain)
	e.logind.asleep = true
	if pending, err := e.bus.scheduled(ctx); err != nil || pending != nil {
		t.Errorf("a power-off while going to sleep: %+v, %v", pending, err)
	}
	e.logind.asleep, e.logind.dry = false, false
	if e.bus.scheduleAgain(e.daemon); !e.logind.dry {
		t.Error("after a restart of logind the dry run would shut down")
	}
}

func TestStopNearEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		left  time.Duration
		after string // the call after which the service is stopped
		calls []string
	}{
		"long before":   {time.Minute, "dry-reboot", []string{"dry-reboot", "cancel"}},
		"with BootNext": {1500 * time.Millisecond, bootNextSet, []string{"dry-reboot", bootNextSet, bootNextBack, "cancel"}},
		"during Reboot": {1100 * time.Millisecond, "Reboot(false)", []string{"dry-reboot", bootNextSet, "Reboot(false)"}},
	} {
		e := newEnding(t, false)
		e.logind.onReboot = func() { time.Sleep(50 * time.Millisecond) }
		e.schedule(tc.left)
		e.start()
		e.waitCall(tc.after)
		e.bus.finish(e.daemon)
		if got := e.logind.recorded(); !slices.Equal(got, tc.calls) || e.failure() != "" {
			t.Errorf("%s: %v with error %q, want %v", name, got, e.failure(), tc.calls)
		}
		if err := e.bus.schedule(context.Background(), e.next); err != errStopping {
			t.Errorf("%s: scheduled while stopping: %v", name, err)
		}
	}

	e := newEnding(t, false)
	plain := shutdownStatus{At: time.Now().Add(time.Minute), Type: typeReboot}
	e.bus.schedule(context.Background(), plain)
	e.bus.finish(e.daemon)
	if got := e.logind.recorded(); !slices.Equal(got, []string{"reboot"}) {
		t.Errorf("a plain restart: %v", got)
	}
}

func TestDryRunAtEnd(t *testing.T) {
	e := newEnding(t, true)
	e.schedule(200 * time.Millisecond)
	e.start()
	e.waitCall("cancel") // a countdown that logind has already dropped
	for start := time.Now(); e.bus.target() != (shutdownStatus{}) && time.Since(start) < patience; time.Sleep(time.Millisecond) {
	}
	if pending, err := e.bus.scheduled(context.Background()); pending != nil || err != nil || e.failure() != "" {
		t.Errorf("%+v, %v, error %q", pending, err, e.failure())
	}
	if got := e.logind.recorded(); !slices.Equal(got, []string{"dry-reboot", "cancel"}) || time.Now().Before(e.next.At) {
		t.Error(got)
	}
}

// A restarted logind keeps the countdown, but it would really shut down.
func TestLogindRestarts(t *testing.T) {
	name := "Windows"
	at := time.Now().Add(time.Minute).Truncate(time.Second)
	target := shutdownStatus{At: at, Type: typeReboot, System: &name, agentID: windowsID}
	for name, tc := range map[string]struct {
		dryRun  bool
		next    shutdownStatus
		change  func(l *fakeLogind)
		calls   []string // after scheduling and the restart of logind
		failure string
	}{
		"into another system":    {false, target, nil, []string{"dry-reboot"}, ""},
		"plain restart":          {false, shutdownStatus{At: at, Type: typeReboot}, nil, nil, ""},
		"power-off in a dry run": {true, shutdownStatus{At: at, Type: typePowerOff}, nil, []string{"dry-poweroff"}, ""},
		"restart in a dry run":   {true, shutdownStatus{At: at, Type: typeReboot}, nil, []string{"dry-reboot"}, ""},
		"another countdown":      {true, target, func(l *fakeLogind) { l.at = at.Add(time.Second) }, nil, ""},
		"nothing left":           {true, target, func(l *fakeLogind) { l.kind = "" }, nil, ""},
		"refused":                {false, target, func(l *fakeLogind) { l.blocked = true }, []string{"dry-reboot", "cancel"}, "blocked"},
		"refused in a dry run":   {true, target, func(l *fakeLogind) { l.blocked = true }, []string{"dry-reboot", "cancel"}, "blocked"},
	} {
		e := newEnding(t, tc.dryRun)
		if err := e.bus.schedule(context.Background(), tc.next); err != nil {
			t.Fatal(err)
		}
		e.logind.set(func() {
			e.logind.dry, e.logind.calls = false, nil
			if tc.change != nil {
				tc.change(e.logind)
			}
		})
		signals := make(chan *dbus.Signal, 1)
		signals <- &dbus.Signal{Sender: "org.freedesktop.DBus", Name: "org.freedesktop.DBus.NameOwnerChanged", Body: []any{logindName, ":1.1", ":1.2"}}
		close(signals)
		e.bus.follow(e.daemon, ":1.1", signals)
		if got := e.logind.recorded(); !slices.Equal(got, tc.calls) || e.failure() != tc.failure {
			t.Errorf("%s: %v with error %q, want %v with %q", name, got, e.failure(), tc.calls, tc.failure)
		}
		if tc.calls != nil && e.logind.kind != "" && !e.logind.dry {
			t.Errorf("%s: the computer would shut down", name)
		}
	}
}

func TestCancelInLastSecondsConnectsAgain(t *testing.T) {
	e := newEnding(t, false)
	signals := make(chan *dbus.Signal)
	go e.bus.follow(e.daemon, ":1.1", signals)
	defer close(signals)
	changed := &dbus.Signal{Sender: ":1.1", Path: logindPath, Name: "org.freedesktop.DBus.Properties.PropertiesChanged",
		Body: []any{logindManager, map[string]dbus.Variant{}, []string{}}}
	forged := *changed
	forged.Sender = ":1.9"
	check := func(what string, want bool) {
		t.Helper()
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.shuttingDown != want {
			t.Errorf("%s: shutting down is %t", what, e.shuttingDown)
		}
	}
	e.logind.set(func() { e.logind.preparing = "poweroff" })
	signals <- &dbus.Signal{Sender: ":1.1", Path: logindPath, Name: logindManager + ".PrepareForShutdown", Body: []any{true}}
	signals <- &forged // both are handled when the next one is taken
	check("announced", true)
	e.logind.set(func() { e.logind.preparing = "" })
	signals <- &forged
	signals <- &forged
	check("a signal of another program", true)
	signals <- changed
	signals <- &forged
	check("cancelled", false)
}

func TestLocalRestartIntoDryRun(t *testing.T) {
	e := newEnding(t, true)
	e.ownUser = ownUser()
	e.daemon.systems = []otherSystem{{windowsID, "Windows", ""}}
	e.extra.RestartIntoDelaySeconds = 1
	e.start()

	if code, body := e.local("POST", "/v1/restart-into", fmt.Sprintf(`{"agent_id": %q}`, windowsID)); code != 204 {
		t.Fatalf("POST /v1/restart-into: %d %v", code, body)
	}
	for start := time.Now(); e.bus.target().agentID != ""; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > patience {
			t.Fatalf("dry run still pending: %+v", e.bus.target())
		}
	}
	if calls := e.logind.recorded(); !slices.Equal(calls, []string{"dry-reboot", "cancel"}) {
		t.Errorf("logind calls: %v", calls)
	}
	if e.failure() != "" {
		t.Errorf("dry run failed: %q", e.failure())
	}
}
