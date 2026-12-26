package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	powerOffFlags = 0x1 | 0x2 | 0x8 | 0x20
	restartFlags  = 0x1 | 0x2 | 0x4 | 0x20
)

// pretender stands in for Windows. Nothing it does reaches the computer.
type pretender struct {
	mu        sync.Mutex
	shutdowns []uint32 // the flags of each call
	answers   []error  // to them, the last one is repeated
	locks     []uint32
	sessions  []windowsSession
	firmware  *fakeVariables // nil for a computer without UEFI
	steps     []string       // each call but those for the locking and the sessions
}

func (p *pretender) calls() *windowsCalls {
	return &windowsCalls{
		initiateShutdown: func(flags uint32) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.shutdowns = append(p.shutdowns, flags)
			p.steps = append(p.steps, "shut down")
			if len(p.answers) == 0 {
				return nil
			}
			return p.answers[min(len(p.shutdowns), len(p.answers))-1]
		},
		lockSession: func(id uint32) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.locks = append(p.locks, id)
			return nil
		},
		sessions: func() ([]windowsSession, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			return slices.Clone(p.sessions), nil
		},
		getVariable: func(name string, buffer []byte) (int, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.steps = append(p.steps, "read "+name)
			if p.firmware == nil {
				return 0, windows.ERROR_INVALID_FUNCTION
			}
			content, err := p.firmware.read(name)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return 0, windows.ERROR_ENVVAR_NOT_FOUND
			case err != nil:
				return 0, err
			case len(content) > len(buffer):
				return 0, windows.ERROR_INSUFFICIENT_BUFFER
			}
			return copy(buffer, content), nil
		},
		setVariable: func(name string, content []byte) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.steps = append(p.steps, fmt.Sprintf("write %s %x", name, content))
			if p.firmware == nil {
				return windows.ERROR_INVALID_FUNCTION
			}
			return p.firmware.write(name, content)
		},
	}
}

func (p *pretender) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *pretender) shutdownCalls() []uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.shutdowns)
}

func newRealClockwork(t *testing.T, answers ...error) (*clockwork, *pretender) {
	c, p := newClockwork(t), &pretender{answers: answers}
	c.calls = p.calls()
	return c, p
}

func (c *clockwork) expectBye(want string) {
	c.t.Helper()
	if sleep, reason, err := c.preparing(context.Background()); sleep || err != nil || reason != want {
		c.t.Errorf("bye with %q, %v, want %q", reason, err, want)
	}
}

func TestShutdownBegins(t *testing.T) {
	for _, tc := range []struct {
		kind, other string
		flags       uint32
		answer      error
		bye         string
	}{
		{typePowerOff, typeReboot, powerOffFlags, nil, byeShutdown},
		{typeReboot, typePowerOff, restartFlags, nil, byeRestart},
		// Someone else's, so its type isn't known.
		{typeReboot, typePowerOff, restartFlags, windows.ERROR_SHUTDOWN_IN_PROGRESS, ""},
	} {
		c, p := newRealClockwork(t, tc.answer)
		c.start(tc.kind, 15*time.Second)
		at := c.expect("scheduled", tc.kind)
		c.pass(10 * time.Second)
		c.advance()
		c.expectBye("")
		if calls := p.shutdownCalls(); len(calls) != 0 {
			t.Fatalf("too early: %#x", calls)
		}
		c.pass(6 * time.Second)
		for range 3 {
			c.advance()
			c.pass(30 * time.Second)
			if got := c.expect("begun", tc.kind); !got.Equal(at) {
				t.Errorf("at %s, want %s", got, at)
			}
		}
		if calls := p.shutdownCalls(); !slices.Equal(calls, []uint32{tc.flags}) {
			t.Errorf("calls %#x, want %#x", calls, tc.flags)
		}
		for what, err := range map[string]error{
			"the other type": c.schedule(context.Background(), shutdownStatus{At: c.wall.Add(time.Minute), Type: tc.other}),
			"cancelling":     c.cancel(context.Background()),
		} {
			if err != errGoingDown {
				t.Errorf("%s: %v", what, err)
			}
		}
		c.stop()
		c.expectBye(tc.bye)
		c.shutDownByWindows()
		if tc.bye == "" {
			c.expectBye(byeShutdown)
		} else {
			c.expectBye(tc.bye)
		}
		c.shuttingDown = false

		c.pass(31 * time.Second)
		c.advance()
		c.expect("Windows has given up", "")
		c.expectBye("")
	}
}

func TestShutdownIsRetried(t *testing.T) {
	c, p := newRealClockwork(t, windows.ERROR_NOT_READY, windows.ERROR_NOT_READY, nil)
	c.start(typePowerOff, 5*time.Second)
	c.pass(6 * time.Second)
	for i, want := range []int{1, 1, 2, 2, 3, 3} {
		c.advance()
		c.expect("retrying", typePowerOff)
		if calls := p.shutdownCalls(); len(calls) != want {
			t.Errorf("second %d: %d calls, want %d", i, len(calls), want)
		}
		c.pass(time.Second)
	}
	c.expectBye(byeShutdown)

	c, p = newRealClockwork(t, windows.ERROR_NOT_READY)
	c.start(typePowerOff, 5*time.Second)
	end := c.pending.end
	for c.boot < end+30*time.Second {
		c.expect("retrying", typePowerOff)
		c.pass(100 * time.Millisecond)
		c.advance()
	}
	c.expect("30 seconds later", "")
	c.expectBye("")
	if calls := p.shutdownCalls(); len(calls) != 16 {
		t.Errorf("%d calls", len(calls))
	}

	c, p = newRealClockwork(t, windows.ERROR_NOT_READY)
	c.start(typePowerOff, 5*time.Second)
	c.pass(6 * time.Second)
	c.advance()
	if err := c.cancel(context.Background()); err != nil {
		t.Error(err)
	}
	c.pass(time.Minute)
	c.advance()
	if calls := p.shutdownCalls(); len(calls) != 1 {
		t.Errorf("%d calls after cancelling", len(calls))
	}
}

func TestShutdownFails(t *testing.T) {
	c, p := newRealClockwork(t, windows.ERROR_ACCESS_DENIED)
	c.start(typeReboot, 5*time.Second)
	c.pass(6 * time.Second)
	c.advance()
	c.expect("failed", "")
	c.expectBye("")
	c.advance()
	if calls := p.shutdownCalls(); len(calls) != 1 {
		t.Errorf("%d calls", len(calls))
	}
}

// Whoever comes first at the end of the countdown decides.
func TestNothingBeginsAfterwards(t *testing.T) {
	for name, act := range map[string]func(c *clockwork) error{
		"cancelled": func(c *clockwork) error { return c.cancel(context.Background()) },
		"replaced": func(c *clockwork) error {
			return c.schedule(context.Background(), shutdownStatus{At: c.wall.Add(time.Minute), Type: typeReboot})
		},
		"stopping": func(c *clockwork) error { c.stop(); return nil },
		"sleeping": func(c *clockwork) error {
			done, cancel := context.WithCancel(context.Background())
			cancel() // nobody listens to the signal here
			c.signalSleep(done, true)
			return nil
		},
	} {
		begun := 0
		for range 200 {
			c := newClockwork(t)
			var over atomic.Bool
			c.calls = &windowsCalls{initiateShutdown: func(uint32) error {
				if over.Load() {
					t.Errorf("%s, but it began", name)
				}
				return nil
			}}
			c.start(typePowerOff, 0)
			c.pass(time.Second)
			var both sync.WaitGroup
			both.Add(1)
			go func() {
				defer both.Done()
				c.advance()
			}()
			err := act(c)
			over.Store(true)
			both.Wait()
			down := c.pending != nil && c.pending.down
			if down {
				begun++
			}
			if err != nil && !down || err == nil && down && (name == "cancelled" || name == "replaced") {
				t.Errorf("%s: %v, begun: %t", name, err, down)
			}
		}
		t.Logf("%s: began first %d times", name, begun)
	}
}

func TestDryRunCannotReachTheComputer(t *testing.T) {
	w := newWindowsSystem()
	if w.calls != nil {
		t.Fatal("a system that isn't the service's has the real functions")
	}
	if w.bootVariables() != nil {
		t.Error("it has the UEFI variables")
	}
	if err := w.lockScreen(context.Background(), "1"); err != errOnlyDryRun {
		t.Errorf("lock: %v", err)
	}
	// Windows hasn't started this process as a service.
	if err := RunService(Options{}); err != errOnlyDryRun {
		t.Errorf("service: %v", err)
	}
}

func TestNoCountdownDuringSleep(t *testing.T) {
	c := newClockwork(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	next := shutdownStatus{At: c.wall.Add(time.Minute), Type: typePowerOff}
	c.signalSleep(ctx, true)
	if err := c.schedule(ctx, next); err != errSuspending {
		t.Errorf("got %v", err)
	}
	c.signalSleep(ctx, false)
	if err := c.schedule(ctx, next); err != nil {
		t.Errorf("after waking up: %v", err)
	}
}

func TestWakingUpWithoutSignal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, wake := range map[string]func(c *clockwork){
		"slept":       func(c *clockwork) { c.boot += time.Hour },
		"never slept": func(c *clockwork) { c.pass(time.Minute) },
	} {
		c := newClockwork(t)
		if c.wokeUnannounced() {
			t.Error("before sleep")
		}
		c.signalSleep(ctx, true)
		c.pass(10 * time.Second)
		if c.wokeUnannounced() || c.advance() != time.Second {
			t.Errorf("%s: too early", name)
		}
		wake(c)
		if !c.wokeUnannounced() || c.wokeUnannounced() {
			t.Errorf("%s: not told exactly once", name)
		}
	}
}

func TestSessions(t *testing.T) {
	const lock, unlock, unknown = 0, 1, 0xffffffff
	const user = "S-1-5-21-1-2-3-1001"
	for name, tc := range map[string]struct {
		session windowsSession
		want    screen
	}{
		"used":         {windowsSession{1, true, windows.WTSActive, unlock, true, user}, screen{"1", user, true, false}},
		"locked":       {windowsSession{1, true, windows.WTSActive, lock, true, user}, screen{"1", user, true, true}},
		"unknown":      {windowsSession{1, true, windows.WTSActive, unknown, true, user}, screen{"1", user, true, false}},
		"switched":     {windowsSession{2, false, windows.WTSDisconnected, unlock, true, ""}, screen{"2", "", false, true}},
		"disconnected": {windowsSession{1, true, windows.WTSDisconnected, unlock, true, ""}, screen{"1", "", false, true}},
		"remote":       {windowsSession{3, false, windows.WTSActive, unlock, true, ""}, screen{}},
		"login screen": {windowsSession{4, true, windows.WTSActive, unlock, false, ""}, screen{}},
		"connected":    {windowsSession{4, true, windows.WTSConnected, unlock, false, ""}, screen{}},
		"services":     {windowsSession{0, false, windows.WTSDisconnected, unknown, false, ""}, screen{}},
	} {
		if got, ok := tc.session.screen(); got != tc.want || ok != (tc.want.id != "") {
			t.Errorf("%s: %+v, %t", name, got, ok)
		}
	}
}

func TestReadSessions(t *testing.T) {
	sessions, err := readSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) == 0 {
		t.Error("not even the session of the services")
	}
	for _, s := range sessions {
		t.Logf("session %d: console %t, state %d, flags %#x, user logged in %t, identified %t", s.id, s.console, s.state, s.flags, s.loggedIn, s.user != "")
	}
}

// startService starts all but the connection to the service control manager.
func startService(t *testing.T, ha *homeAssistant) (*service, *pretender, *haConnection) {
	t.Helper()
	p := &pretender{
		sessions: []windowsSession{{id: 1, console: true, state: windows.WTSActive, flags: 1, loggedIn: true, user: ownUser()}},
		firmware: newFakeVariables(),
	}
	w := newWindowsSystem()
	w.calls = p.calls()
	d, err := newDaemon(Options{Version: "test", StateDir: t.TempDir()}, w)
	if err != nil {
		t.Fatal(err)
	}
	d.config.HomeAssistant = &pairing{ha.address(), testKey, d.agentID}
	d.config.ShutdownDelaySeconds = 1
	d.extra.RestartDelaySeconds = 1
	d.extra.RestartIntoDelaySeconds = 1
	d.choices = choices{linuxID: entryID(t, 1)}
	s := newService(w)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		w.watch(s.ctx, d)
		w.finish(d)
		d.stop()
	}()
	t.Cleanup(func() {
		s.cancel()
		<-stopped
	})
	d.relink("", 0, func() error { return nil })
	c := ha.connection()
	c.receive("status")
	c.send(helloMessage)
	return s, p, c
}

func (s *service) signal(t *testing.T, control, event uintptr) {
	t.Helper()
	start := time.Now()
	if code := s.control(control, event, 0, 0); code != windows.NO_ERROR {
		t.Errorf("control %d: %d", control, code)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("control %d took %s", control, took)
	}
}

func (c *haConnection) expectBye(reason string) {
	c.t.Helper()
	if bye := c.receive("bye"); bye["reason"] != reason {
		c.t.Errorf("%v, want %q", bye, reason)
	}
	c.waitClosed(1000)
}

func TestServiceControls(t *testing.T) {
	ha := newHomeAssistant(t)
	s, _, c := startService(t, ha)
	s.signal(t, windows.SERVICE_CONTROL_INTERROGATE, 0)
	if code := s.control(windows.SERVICE_CONTROL_PAUSE, 0, 0, 0); code != uintptr(windows.ERROR_CALL_NOT_IMPLEMENTED) {
		t.Errorf("pause: %d", code)
	}

	c.send(`{"type": "command", "id": 1, "action": "restart"}`)
	c.receive("status")
	c.result(1, nil)
	s.signal(t, windows.SERVICE_CONTROL_POWEREVENT, pbtAPMSuspend)
	// The dropped countdown may or may not be reported before.
	if message := <-c.messages; message["type"] == "status" && message["shutdown"] == nil {
		c.expectBye(byeSleep)
	} else if message["reason"] != byeSleep {
		t.Errorf("%v", message)
	}
	s.signal(t, windows.SERVICE_CONTROL_POWEREVENT, pbtAPMResumeAutomatic)
	c = ha.connection()
	if status := c.receive("status"); status["shutdown"] != nil {
		t.Errorf("%v", status)
	}
	c.send(helloMessage)

	s.signal(t, windows.SERVICE_CONTROL_STOP, 0)
	c.waitClosed(1001)
}

func TestServiceStopsForShutdown(t *testing.T) {
	ha := newHomeAssistant(t)
	s, p, c := startService(t, ha)
	s.signal(t, windows.SERVICE_CONTROL_PRESHUTDOWN, 0)
	c.expectBye(byeShutdown)
	if calls := p.shutdownCalls(); len(calls) != 0 {
		t.Errorf("calls %#x", calls)
	}

	for _, control := range []uintptr{windows.SERVICE_CONTROL_PRESHUTDOWN, windows.SERVICE_CONTROL_STOP} {
		s, p, c = startService(t, ha)
		c.send(`{"type": "command", "id": 1, "action": "restart"}`)
		c.receive("status")
		c.result(1, nil)
		for start := time.Now(); len(p.shutdownCalls()) == 0; time.Sleep(10 * time.Millisecond) {
			if time.Since(start) > patience {
				t.Fatal("the countdown doesn't end")
			}
		}
		for i, tc := range []struct {
			action string
			code   any
		}{{"restart", nil}, {"shutdown", "internal"}, {"cancel_shutdown", "internal"}} {
			c.send(fmt.Sprintf(`{"type": "command", "id": %d, "action": %q}`, i+2, tc.action))
			c.result(i+2, tc.code)
		}
		s.signal(t, control, 0)
		c.expectBye(byeRestart)
		if calls := p.shutdownCalls(); !slices.Equal(calls, []uint32{restartFlags}) {
			t.Errorf("calls %#x", calls)
		}
	}
}

// breakPipe makes the local API fail at the next client, because it can't add an instance any more.
func breakPipe(t *testing.T, name string) {
	t.Helper()
	path := windows.StringToUTF16Ptr(name)
	open := func(rights uint32) (windows.Handle, error) {
		for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
			pipe, err := windows.CreateFile(path, rights, 0, nil, windows.OPEN_EXISTING, 0, 0)
			if err != windows.ERROR_PIPE_BUSY || time.Since(start) > patience {
				return pipe, err
			}
		}
	}
	pipe, err := open(windows.GENERIC_READ | windows.GENERIC_WRITE | windows.WRITE_DAC)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(pipe)
	descriptor, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;%#x;;;WD)", uint32(clientRights)))
	if err != nil {
		t.Fatal(err)
	}
	list, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetSecurityInfo(pipe, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, list, nil); err != nil {
		t.Fatal(err)
	}
	next, err := open(windows.GENERIC_READ | windows.GENERIC_WRITE)
	if err == windows.ERROR_FILE_NOT_FOUND {
		return // the pipe was changed before the API added an instance for this client, so it has already failed
	}
	if err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(next)
}

func TestFailureDropsTheCountdown(t *testing.T) {
	ha := newHomeAssistant(t)
	id, err := agentID()
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Version: "test", StateDir: t.TempDir(), Socket: testPipeName()}
	paired := config{HomeAssistant: &pairing{ha.address(), testKey, id}}
	paired.ShutdownDelaySeconds = 60
	if err := paired.save(filepath.Join(opts.StateDir, "config.json")); err != nil {
		t.Fatal(err)
	}
	p := &pretender{}
	w := newWindowsSystem()
	w.calls = p.calls()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- w.serve(ctx, opts, func() {}) }()
	c := ha.connection()
	c.receive("status")
	c.send(helloMessage)
	c.send(`{"type": "command", "id": 1, "action": "shutdown"}`)
	c.receive("status")
	c.result(1, nil)

	breakPipe(t, opts.Socket)
	if status := c.receive("status"); status["shutdown"] != nil {
		t.Errorf("%v", status)
	}
	c.waitClosed(1001)
	select {
	case err := <-ended:
		if err == nil {
			t.Error("ended without an error")
		}
	case <-time.After(patience):
		t.Fatal("still running")
	}
	if err := w.schedule(ctx, shutdownStatus{At: time.Now(), Type: typePowerOff}); err != errStopping {
		t.Errorf("a new countdown: %v", err)
	}
	if calls := p.shutdownCalls(); len(calls) != 0 {
		t.Errorf("calls %#x", calls)
	}
}

func TestServiceLocks(t *testing.T) {
	ha := newHomeAssistant(t)
	s, p, c := startService(t, ha)
	c.send(`{"type": "command", "id": 1, "action": "lock"}`)
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		var locks []uint32
		p.set(func() { locks = slices.Clone(p.locks) })
		if slices.Equal(locks, []uint32{1}) {
			break
		}
		if len(locks) > 0 || time.Since(start) > patience {
			t.Fatalf("locked sessions %v", locks)
		}
	}
	p.set(func() { p.sessions[0].flags = 0 })
	s.signal(t, windows.SERVICE_CONTROL_SESSIONCHANGE, windows.WTS_SESSION_LOCK)
	if status := c.receive("status"); status["locked"] != true {
		t.Errorf("%v", status)
	}
	c.result(1, nil)
	c.send(`{"type": "command", "id": 2, "action": "unlock"}`)
	c.result(2, "unlock_not_allowed")

	p.set(func() { p.sessions = nil })
	s.signal(t, windows.SERVICE_CONTROL_SESSIONCHANGE, windows.WTS_SESSION_LOGOFF)
	if status := c.receive("status"); status["locked"] != nil {
		t.Errorf("%v", status)
	}
	c.send(`{"type": "command", "id": 3, "action": "lock"}`)
	c.result(3, "no_session")
	c.send(notify(4, ""))
	c.result(4, "not_shown")
}

func TestServiceWakesWithoutSignal(t *testing.T) {
	ha := newHomeAssistant(t)
	s, _, c := startService(t, ha)
	s.signal(t, windows.SERVICE_CONTROL_POWEREVENT, pbtAPMSuspend)
	c.expectBye(byeSleep)
	s.system.mu.Lock()
	s.system.suspendedBoot -= time.Hour // as if the computer had slept
	s.system.mu.Unlock()
	ha.connection().receive("status")
}

// privileges returns those of this process and whether they are on.
func privileges(t *testing.T) map[string]bool {
	t.Helper()
	token := windows.GetCurrentProcessToken()
	var size uint32
	windows.GetTokenInformation(token, windows.TokenPrivileges, nil, 0, &size)
	buffer := make([]uint64, size/8+1) // aligned
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, (*byte)(unsafe.Pointer(&buffer[0])), size, &size); err != nil {
		t.Fatal(err)
	}
	lookup := windows.NewLazySystemDLL("advapi32.dll").NewProc("LookupPrivilegeNameW")
	found := make(map[string]bool)
	for _, p := range (*windows.Tokenprivileges)(unsafe.Pointer(&buffer[0])).AllPrivileges() {
		var name [64]uint16
		length := uint32(len(name))
		if ok, _, err := lookup.Call(0, uintptr(unsafe.Pointer(&p.Luid)), uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&length))); ok == 0 {
			t.Fatal(err)
		}
		found[windows.UTF16ToString(name[:])] = p.Attributes&windows.SE_PRIVILEGE_ENABLED != 0
	}
	return found
}

// beService makes this process, started by the service control manager, a running service until the
// test ends.
func beService(t *testing.T) {
	t.Helper()
	running, ending, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	name := windows.StringToUTF16Ptr("ha-computer-link-test")
	table := [2]windows.SERVICE_TABLE_ENTRY{{ServiceName: name, ServiceProc: windows.NewCallback(func(uint32, **uint16) uintptr {
		s := newService(newWindowsSystem())
		var err error
		if s.handle, err = windows.RegisterServiceCtrlHandlerEx(name, windows.NewCallback(s.control), 0); err != nil {
			t.Error(err)
		}
		s.report(windows.SERVICE_RUNNING, nil)
		close(running)
		<-ending
		s.report(windows.SERVICE_STOPPED, nil)
		return 0
	})}}
	go func() { ended <- windows.StartServiceCtrlDispatcher(&table[0]) }()
	select {
	case <-running:
	case err := <-ended:
		t.Fatalf("not started as a service: %v", err)
	}
	t.Cleanup(func() {
		close(ending)
		<-ended
	})
}

// CI runs it as LocalSystem with only the required privileges of the service, while a user is
// logged in at the console. It starts a harmless program instead of locking.
func TestAsLocalSystem(t *testing.T) {
	dir := os.Getenv(localSystemTest) // the user can write there
	if dir == "" {
		t.Skip("only for CI")
	}
	if ownUser() != superuser {
		t.Fatalf("running as %s", ownUser())
	}
	beService(t)
	for _, name := range []string{"SeShutdownPrivilege", "SeSystemEnvironmentPrivilege"} {
		if err := enablePrivilege(name); err != nil {
			t.Error(err)
		}
	}
	have := privileges(t)
	t.Logf("privileges: %v", have)
	delete(have, "SeChangeNotifyPrivilege") // Windows always leaves it
	if on, listed := have["SeSystemEnvironmentPrivilege"]; listed && !on {
		t.Error("no right to use the UEFI variables")
	}
	delete(have, "SeSystemEnvironmentPrivilege") // the workflow may not list it yet
	if len(have) != 5 || !have["SeShutdownPrivilege"] {
		t.Error("not the other five of the service, or no right to shut down")
	}

	sessions, err := readSessions()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(sessions, func(s windowsSession) bool { return s.console && s.loggedIn })
	if i < 0 {
		t.Fatalf("no user at the console: %+v", sessions)
	}
	if used, ok := sessions[i].screen(); !ok || !used.active || used.locked || used.user == "" || used.user == superuser {
		t.Fatalf("%+v", used)
	}
	output := filepath.Join(dir, "user.txt")
	if err := startInSession(sessions[i].id, filepath.Join(os.Getenv("SystemRoot"), `System32\cmd.exe`), "/c", "whoami", "/user", ">", output); err != nil {
		t.Fatal(err)
	}
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		text, _ := os.ReadFile(output)
		if strings.Contains(string(text), sessions[i].user) {
			break
		}
		if time.Since(start) > patience {
			t.Fatalf("the program of the user wrote %q", text)
		}
	}
}
