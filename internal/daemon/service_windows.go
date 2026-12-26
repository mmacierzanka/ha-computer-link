package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/eventlog"
)

const (
	// serviceName is also the source of its events.
	serviceName = "ha-computer-linkd"

	acceptedControls = windows.SERVICE_ACCEPT_STOP | windows.SERVICE_ACCEPT_PRESHUTDOWN |
		windows.SERVICE_ACCEPT_SESSIONCHANGE | windows.SERVICE_ACCEPT_POWEREVENT

	pbtAPMSuspend         = 0x4
	pbtAPMResumeAutomatic = 0x12
)

var (
	errNotLocalSystem = errors.New("the service must run as LocalSystem")

	initiateShutdownW = windows.NewLazySystemDLL("advapi32.dll").NewProc("InitiateShutdownW")
)

// service is this process under the service control manager. x/sys/windows/svc isn't used, because
// its control handler returns at once, and Windows puts the computer to sleep right after that.
type service struct {
	system *windowsSystem
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex // guards the fields below
	handle windows.Handle
	ended  bool
}

func newService(w *windowsSystem) *service {
	s := &service{system: w}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// RunService returns when the service has stopped, or at once when Windows hasn't started this
// process as a service.
func RunService(opts Options) error {
	table := [2]windows.SERVICE_TABLE_ENTRY{{
		ServiceName: windows.StringToUTF16Ptr(serviceName),
		ServiceProc: windows.NewCallback(func(uint32, **uint16) uintptr {
			serviceMain(opts)
			return 0
		}),
	}}
	err := windows.StartServiceCtrlDispatcher(&table[0])
	if err == windows.ERROR_FAILED_SERVICE_CONTROLLER_CONNECT {
		return errOnlyDryRun
	}
	return err
}

// serviceMain is the only place that lets the daemon really shut down or lock the computer, or use
// its UEFI variables. Only the service control manager can start it.
func serviceMain(opts Options) {
	if events, err := eventlog.Open(serviceName); err == nil {
		log.SetOutput(eventWriter{events})
	}
	w := newWindowsSystem()
	w.calls = &windowsCalls{initiateShutdown, startLocking, readSessions, getVariable, setVariable}
	if err := enablePrivilege("SeSystemEnvironmentPrivilege"); err != nil {
		log.Printf("the UEFI variables can't be used: %v", err)
	}
	s := newService(w)
	defer s.cancel()
	handle, err := windows.RegisterServiceCtrlHandlerEx(windows.StringToUTF16Ptr(serviceName), windows.NewCallback(s.control), 0)
	if err != nil {
		log.Printf("register the service: %v", err)
		return
	}
	s.handle = handle
	s.report(windows.SERVICE_START_PENDING, nil)
	if ownUser() != superuser {
		err = errNotLocalSystem
	} else {
		err = w.serve(s.ctx, opts, func() { s.report(windows.SERVICE_RUNNING, nil) })
	}
	if err != nil {
		log.Printf("stopped because of an error: %v", err)
	} else {
		log.Print("stopped")
	}
	s.report(windows.SERVICE_STOPPED, err)
}

// report tells the service control manager the state. A failure makes it start the service again.
func (s *service) report(state uint32, failure error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = state == windows.SERVICE_STOPPED
	status := windows.SERVICE_STATUS{ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, CurrentState: state}
	switch state {
	case windows.SERVICE_RUNNING:
		status.ControlsAccepted = acceptedControls
	case windows.SERVICE_START_PENDING, windows.SERVICE_STOP_PENDING:
		status.WaitHint = 10_000 // milliseconds
	}
	if failure != nil {
		status.Win32ExitCode, status.ServiceSpecificExitCode = uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR), 1
	}
	if err := windows.SetServiceStatus(s.handle, &status); err != nil {
		log.Printf("report the state of the service: %v", err)
	}
}

// control handles the signals of Windows, which come one at a time.
func (s *service) control(control, event, _, _ uintptr) uintptr {
	switch control {
	case windows.SERVICE_CONTROL_INTERROGATE:
	case windows.SERVICE_CONTROL_PRESHUTDOWN:
		s.system.shutDownByWindows()
		s.stop()
	case windows.SERVICE_CONTROL_STOP:
		s.stop()
	case windows.SERVICE_CONTROL_SESSIONCHANGE:
		s.system.checkAgain()
		// Nothing promises that WTSINFOEX already has the new state.
		time.AfterFunc(time.Second, s.system.checkAgain)
	case windows.SERVICE_CONTROL_POWEREVENT:
		switch event {
		case pbtAPMSuspend, pbtAPMResumeAutomatic:
			// Windows waits up to 2 seconds for it to return before it sleeps.
			s.system.signalSleep(s.ctx, event == pbtAPMSuspend)
		}
	default:
		return uintptr(windows.ERROR_CALL_NOT_IMPLEMENTED)
	}
	return windows.NO_ERROR
}

func (s *service) stop() {
	s.report(windows.SERVICE_STOP_PENDING, nil)
	s.system.stop() // before watch notices, so that no shutdown begins any more
	s.cancel()
}

// eventWriter writes each message of package log to the event log.
type eventWriter struct{ log *eventlog.Log }

func (w eventWriter) Write(line []byte) (int, error) {
	// eventlog panics on a NUL.
	text := strings.ReplaceAll(strings.TrimRight(string(line), "\n"), "\x00", "")
	return len(line), w.log.Info(1, text)
}

// initiateShutdown must only be called through windowsCalls.
func initiateShutdown(flags uint32) error {
	if err := enablePrivilege("SeShutdownPrivilege"); err != nil {
		return err
	}
	const noGracePeriod = 0
	code, _, _ := initiateShutdownW.Call(0, 0, noGracePeriod, uintptr(flags), windows.SHTDN_REASON_FLAG_PLANNED)
	if code != 0 {
		return fmt.Errorf("InitiateShutdown: %w", windows.Errno(code))
	}
	return nil
}

// enablePrivilege turns on a privilege that this process has, but that is off by default.
func enablePrivilege(name string) error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	privileges := windows.Tokenprivileges{PrivilegeCount: 1}
	privileges.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr(name), &privileges.Privileges[0].Luid); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil)
}
