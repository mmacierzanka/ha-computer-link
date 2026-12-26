package daemon

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// earlierBootNext is what another program has prepared.
var earlierBootNext = []byte{9, 0}

// newDualBoot has UEFI, an earlier BootNext and a chosen entry for linuxID. Its watch doesn't run.
func newDualBoot(t *testing.T, answers ...error) (*clockwork, *pretender) {
	t.Helper()
	c, p := newRealClockwork(t, answers...)
	p.firmware = newFakeVariables()
	p.firmware.store("BootNext", earlierBootNext)
	var err error
	if c.daemon, err = newDaemon(Options{Version: "test", StateDir: t.TempDir()}, c.windowsSystem); err != nil {
		t.Fatal(err)
	}
	c.daemon.choices = choices{linuxID: entryID(t, 1)}
	p.steps = nil
	return c, p
}

func (c *clockwork) startInto(delay time.Duration) {
	c.t.Helper()
	name := "Linux"
	next := shutdownStatus{At: c.wall.Add(delay), Type: typeReboot, System: &name, agentID: linuxID}
	if err := c.schedule(context.Background(), next); err != nil {
		c.t.Fatal(err)
	}
}

// expectInto wants the countdown to the restart into the other system.
func (c *clockwork) expectInto(what string) {
	c.t.Helper()
	if got, err := c.scheduled(context.Background()); err != nil || got == nil || got.agentID != linuxID || *got.System != "Linux" {
		c.t.Fatalf("%s: %+v, %v", what, got, err)
	}
}

// expectFailure wants "" when nothing is reported.
func (c *clockwork) expectFailure(what, code string) {
	c.t.Helper()
	f := c.daemon.restartFailure
	if (f == nil) != (code == "") || f != nil && (f.Code != code || f.agentID != linuxID || *f.system != "Linux") {
		c.t.Errorf("%s: reported %+v, want %q", what, f, code)
	}
}

func (p *pretender) expectBootNext(t *testing.T, what string, want []byte) {
	t.Helper()
	if got := p.firmware.content["BootNext"]; !slices.Equal(got, want) {
		t.Errorf("%s: BootNext is % x, want % x", what, got, want)
	}
}

func TestRestartIntoAnotherSystem(t *testing.T) {
	c, p := newDualBoot(t)
	c.startInto(15 * time.Second)
	c.pass(14 * time.Second)
	c.advance()
	if len(p.steps) != 0 {
		t.Errorf("before the end: %q", p.steps)
	}
	c.pass(time.Second)
	c.advance()
	want := []string{
		"read BootOrder", "read Boot0000", "read Boot0001", // the choice still exists
		"read BootOrder", "read Boot0000", "read Boot0001", "read BootNext", "write BootNext 0100", "read BootNext",
		"shut down",
	}
	if !slices.Equal(p.steps, want) || !slices.Equal(p.shutdowns, []uint32{restartFlags}) {
		t.Errorf("steps %q with flags %#x, want %q", p.steps, p.shutdowns, want)
	}
	c.expectInto("begun")
	c.expectBye(byeRestart)
	if err := c.cancel(context.Background()); err != errGoingDown {
		t.Errorf("cancelling: %v", err)
	}
	c.pass(2*time.Minute - time.Millisecond)
	c.advance()
	c.expectInto("almost 2 minutes later")
	p.expectBootNext(t, "almost 2 minutes later", []byte{1, 0})
	c.expectFailure("almost 2 minutes later", "")

	c.pass(time.Millisecond)
	c.advance()
	c.expect("Windows has given up", "")
	c.expectBye("")
	p.expectBootNext(t, "Windows has given up", earlierBootNext)
	c.expectFailure("Windows has given up", "internal")
	if len(p.shutdowns) != 1 {
		t.Errorf("%d calls", len(p.shutdowns))
	}
}

func TestSlowFirmwareDoesNotShortenTheTwoMinutes(t *testing.T) {
	c, p := newDualBoot(t)
	c.startInto(0)
	p.firmware.onRead = func(name string) error {
		if name == "BootOrder" {
			c.pass(5 * time.Second)
		}
		return nil
	}
	c.advance()
	c.pass(2*time.Minute - time.Millisecond)
	c.advance()
	c.expectInto("almost 2 minutes later")
	p.expectBootNext(t, "almost 2 minutes later", []byte{1, 0})
}

func TestBootNextStaysWhenTheServiceIsStopped(t *testing.T) {
	c, p := newDualBoot(t)
	c.startInto(0)
	c.advance()
	c.stop()
	c.pass(3 * time.Minute)
	c.advance()
	c.expectBye(byeRestart)
	p.expectBootNext(t, "restarting", []byte{1, 0})
	c.expectFailure("restarting", "")
}

func TestRestartIntoFails(t *testing.T) {
	broken := errors.New("broken")
	for name, tc := range map[string]struct {
		answer error // of InitiateShutdown
		change func(c *clockwork, v *fakeVariables)
		code   string
		calls  int
	}{
		"refused":     {windows.ERROR_ACCESS_DENIED, nil, "internal", 1},
		"never ready": {windows.ERROR_NOT_READY, nil, "internal", 16},
		"entry gone":  {nil, func(_ *clockwork, v *fakeVariables) { v.store("Boot0001", nil) }, "no_boot_entry", 0},
		"choice gone": {nil, func(c *clockwork, _ *fakeVariables) { c.daemon.choices = choices{} }, "no_boot_entry", 0},
		"read-only": {nil, func(_ *clockwork, v *fakeVariables) {
			v.onWrite = func(string, []byte) error { return windows.ERROR_WRITE_PROTECT }
		}, "boot_next_failed", 0},
		// Only the code of InitiateShutdown means that another call can help.
		"variables not ready": {nil, func(_ *clockwork, v *fakeVariables) {
			v.onWrite = func(string, []byte) error { return windows.ERROR_NOT_READY }
		}, "boot_next_failed", 0},
		"ignored": {nil, func(_ *clockwork, v *fakeVariables) {
			v.onWrite = func(string, []byte) error { return nil }
		}, "boot_next_failed", 0},
		"unreadable": {nil, func(_ *clockwork, v *fakeVariables) {
			v.onRead = func(string) error { return broken }
		}, "no_boot_entry", 0},
	} {
		c, p := newDualBoot(t, tc.answer)
		c.startInto(0)
		if tc.change != nil {
			tc.change(c, p.firmware)
		}
		for range 40 {
			c.advance()
			p.expectBootNext(t, name, earlierBootNext)
			c.pass(time.Second)
		}
		c.expect(name, "")
		c.expectBye("")
		c.expectFailure(name, tc.code)
		if len(p.shutdowns) != tc.calls {
			t.Errorf("%s: %d calls, want %d", name, len(p.shutdowns), tc.calls)
		}
	}
}

func TestBootNextIsDeletedWhenThereWasNone(t *testing.T) {
	c, p := newDualBoot(t, windows.ERROR_ACCESS_DENIED)
	p.firmware.store("BootNext", nil)
	c.startInto(0)
	c.advance()
	if i := slices.Index(p.steps, "shut down"); i < 0 || !slices.Contains(p.steps[i:], "write BootNext ") {
		t.Errorf("steps %q", p.steps)
	}
	p.expectBootNext(t, "refused", nil)
}

func TestRestartIntoIsRetried(t *testing.T) {
	c, p := newDualBoot(t, windows.ERROR_NOT_READY, windows.ERROR_NOT_READY, nil)
	c.startInto(0)
	c.advance()
	p.expectBootNext(t, "after the first call", earlierBootNext)
	c.expectInto("after the first call")
	// The present choice and the present BootNext count each time.
	c.daemon.choices = choices{linuxID: entryID(t, 0)}
	p.firmware.store("BootNext", []byte{7, 0})
	c.pass(notReadyRetry)
	c.advance()
	p.expectBootNext(t, "after the second call", []byte{7, 0})
	c.pass(notReadyRetry)
	c.advance()
	p.expectBootNext(t, "begun", []byte{0, 0})
	c.expectBye(byeRestart)
	c.expectFailure("begun", "")
	var writes []string
	for _, step := range p.steps {
		if !strings.HasPrefix(step, "read ") {
			writes = append(writes, step)
		}
	}
	want := []string{
		"write BootNext 0100", "shut down", "write BootNext 0900",
		"write BootNext 0000", "shut down", "write BootNext 0700",
		"write BootNext 0000", "shut down",
	}
	if !slices.Equal(writes, want) {
		t.Errorf("%q, want %q", writes, want)
	}

	c, p = newDualBoot(t, windows.ERROR_NOT_READY)
	c.startInto(0)
	c.advance()
	c.daemon.choices = choices{}
	c.pass(notReadyRetry)
	c.advance()
	c.expect("the choice is gone meanwhile", "")
	c.expectFailure("the choice is gone meanwhile", "no_boot_entry")
	if len(p.shutdowns) != 1 {
		t.Errorf("%d calls", len(p.shutdowns))
	}
}

func TestNothingIsLeftBetweenTheRetries(t *testing.T) {
	for name, act := range map[string]func(c *clockwork){
		"cancelled": func(c *clockwork) { c.cancel(context.Background()) },
		"replaced":  func(c *clockwork) { c.start(typePowerOff, time.Hour) },
		"stopping":  func(c *clockwork) { c.stop() },
	} {
		c, p := newDualBoot(t, windows.ERROR_NOT_READY)
		c.startInto(0)
		c.advance()
		act(c)
		c.pass(time.Minute)
		c.advance()
		if len(p.shutdowns) != 1 {
			t.Errorf("%s: %d calls", name, len(p.shutdowns))
		}
		p.expectBootNext(t, name, earlierBootNext)
		c.expectFailure(name, "")
	}
}

func TestAnotherShutdownIsInProgress(t *testing.T) {
	c, p := newDualBoot(t, windows.ERROR_SHUTDOWN_IN_PROGRESS)
	c.startInto(0)
	<-c.changed
	c.advance()
	p.expectBootNext(t, "in progress", earlierBootNext)
	select {
	case <-c.changed:
	default:
		t.Error("nobody is told that the system is forgotten")
	}
	got, err := c.scheduled(context.Background())
	if err != nil || got == nil || got.Type != typeReboot || got.System != nil || got.agentID != "" {
		t.Errorf("%+v, %v", got, err)
	}
	c.expectBye("")
	c.pass(2 * time.Minute)
	c.advance()
	c.expect("given up", "")
	c.expectFailure("given up", "")
	p.expectBootNext(t, "given up", earlierBootNext)
	if len(p.shutdowns) != 1 {
		t.Errorf("%d calls", len(p.shutdowns))
	}
}

func TestSleepBeforeRestartIntoAnotherSystem(t *testing.T) {
	done, cancel := context.WithCancel(context.Background())
	cancel() // nobody listens to the signal here
	for name, sleep := range map[string]func(c *clockwork){
		"with a signal":     func(c *clockwork) { c.signalSleep(done, true) },
		"noticed by itself": func(c *clockwork) { c.boot += time.Hour; c.advance() },
		"noticed when asked": func(c *clockwork) {
			c.boot += time.Hour
			c.scheduled(done)
		},
	} {
		for _, dryRun := range []bool{false, true} {
			c, p := newDualBoot(t)
			if dryRun {
				c.calls = nil
			}
			c.startInto(time.Minute)
			sleep(c)
			c.expectFailure(name, "internal")
			c.expect(name, "")
			if len(p.steps) != 0 {
				t.Errorf("%s: %q", name, p.steps)
			}

			c.daemon.restartFailure = nil
			c.suspending = false
			c.start(typeReboot, time.Minute)
			sleep(c)
			c.expect("a plain restart", "")
			c.expectFailure("a plain restart", "")
		}
	}
}

func TestDryRunEndsWithoutAnError(t *testing.T) {
	c, p := newDualBoot(t)
	c.calls = nil
	c.startInto(0)
	c.advance()
	c.expect("over", "")
	c.expectFailure("over", "")
	if len(p.steps) != 0 {
		t.Errorf("%q", p.steps)
	}
}

func TestPlainShutdownLeavesTheVariablesAlone(t *testing.T) {
	for _, kind := range []string{typePowerOff, typeReboot} {
		c, p := newDualBoot(t)
		c.start(kind, 0)
		c.pass(time.Second)
		c.advance()
		c.pass(2 * time.Minute)
		c.advance()
		if !slices.Equal(p.steps, []string{"shut down"}) {
			t.Errorf("%s: %q", kind, p.steps)
		}
		c.expectFailure(kind, "")
	}
}

func TestReadVariables(t *testing.T) {
	p := &pretender{firmware: newFakeVariables()}
	v := p.calls()
	p.firmware.store("Boot0000", make([]byte, maxBootEntrySize+1))
	p.firmware.store("Boot0002", append(loadOption("Largest"), make([]byte, maxBootEntrySize-len(loadOption("Largest")))...))
	p.firmware.store("BootOrder", []byte{0, 0, 1, 0, 2, 0})
	entries, err := readBootEntries(v)
	if err != nil || len(entries) != 2 || entries[0].Name != "Made-up Linux" || entries[1].Name != "Largest" {
		t.Errorf("%+v, %v", entries, err)
	}
	if _, err := v.read("BootNext"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing variable: %v", err)
	}
	p.firmware.onRead = func(string) error { return windows.ERROR_PRIVILEGE_NOT_HELD }
	if _, err := v.read("BootNext"); err != windows.ERROR_PRIVILEGE_NOT_HELD {
		t.Errorf("without the privilege: %v", err)
	}
	if err := v.write("BootNext", []byte{1, 0}); err != nil || !slices.Equal(p.firmware.content["BootNext"], []byte{1, 0}) {
		t.Errorf("writing: %v", err)
	}
	if err := v.write("BootNext", nil); err != nil || p.firmware.content["BootNext"] != nil {
		t.Errorf("deleting: %v", err)
	}
}

func TestComputerInBIOSMode(t *testing.T) {
	c, p := newRealClockwork(t)
	d, err := newDaemon(Options{Version: "test", StateDir: t.TempDir()}, c.windowsSystem)
	if err != nil {
		t.Fatal(err)
	}
	c.daemon = d
	d.choices = choices{linuxID: entryID(t, 1)}
	if d.bootEntries != nil || d.bootEntry != nil || len(d.restartTargets()) != 0 {
		t.Errorf("%+v, %v, %v", d.bootEntries, d.bootEntry, d.restartTargets())
	}
	c.startInto(0)
	c.advance()
	c.expect("over", "")
	c.expectFailure("over", "no_boot_entry")
	c.start(typeReboot, 0)
	c.pass(time.Second)
	c.advance()
	c.expectBye(byeRestart)
	if len(p.shutdowns) != 1 || slices.ContainsFunc(p.steps, func(step string) bool { return strings.HasPrefix(step, "write ") }) {
		t.Errorf("steps %q", p.steps)
	}
}

func TestServiceRestartsIntoAnotherSystem(t *testing.T) {
	ha := newHomeAssistant(t)
	schedule := func(c *haConnection) {
		t.Helper()
		c.send(helloWith("[" + systemJSON(linuxID, "Linux", "null") + "]"))
		c.send(restartInto(linuxID))
		if s := c.receive("status"); s["shutdown"] == nil || s["restart_into_error"] != nil {
			t.Errorf("scheduled: %v", s)
		}
		c.result(1, nil)
	}
	s, p, c := startService(t, ha)
	schedule(c)
	for start := time.Now(); len(p.shutdownCalls()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > patience {
			t.Fatal("the countdown doesn't end")
		}
	}
	c.send(restartInto(linuxID))
	c.result(1, nil)
	c.send(`{"type": "command", "id": 2, "action": "restart"}`)
	c.result(2, "internal")
	s.signal(t, windows.SERVICE_CONTROL_PRESHUTDOWN, 0)
	c.expectBye(byeRestart)
	p.expectBootNext(t, "restarting", []byte{1, 0})

	s, p, c = startService(t, ha)
	p.set(func() { p.answers = []error{windows.ERROR_ACCESS_DENIED} })
	schedule(c)
	status := c.receive("status")
	failure, _ := status["restart_into_error"].(map[string]any)
	want := map[string]any{"agent_id": linuxID, "code": "internal", "message": windows.ERROR_ACCESS_DENIED.Error()}
	if status["shutdown"] != nil || !maps.Equal(failure, want) {
		t.Errorf("%v, want %v", status, want)
	}
	s.signal(t, windows.SERVICE_CONTROL_STOP, 0)
	c.waitClosed(1001)
	p.expectBootNext(t, "refused", nil)
}
