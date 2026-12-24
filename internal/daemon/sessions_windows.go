package daemon

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wtsSessionInfoEx    = 25 // WTSSessionInfoEx of WTS_INFO_CLASS
	wtsSessionStateLock = 0  // WTS_SESSIONSTATE_LOCK
)

var (
	wtsQuerySessionInformation = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")
	lockWorkStation            = windows.NewLazySystemDLL("user32.dll").NewProc("LockWorkStation")
)

// windowsSession is what matters of a session to docs/protocol.md.
type windowsSession struct {
	id       uint32
	console  bool
	state    uint32 // WTSActive…
	flags    uint32 // WTS_SESSIONSTATE_…
	loggedIn bool
	user     string // only of the console session, "" when it isn't known
}

// screen returns false for a session that doesn't count for the lock.
func (s windowsSession) screen() (screen, bool) {
	active := s.console && s.state == windows.WTSActive
	if !s.loggedIn || !active && s.state != windows.WTSDisconnected {
		return screen{}, false
	}
	// Returning to a disconnected session needs signing in.
	return screen{strconv.FormatUint(uint64(s.id), 10), s.user, active, !active || s.flags == wtsSessionStateLock}, true
}

// wtsInfoEx is the beginning of WTSINFOEXW with WTSINFOEX_LEVEL1_W.
type wtsInfoEx struct {
	level          uint32
	_              uint32 // the union has 64-bit fields
	sessionID      uint32
	sessionState   uint32
	sessionFlags   uint32
	winStationName [33]uint16
	userName       [21]uint16
}

func readSessions() ([]windowsSession, error) {
	var first *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &first, &count); err != nil {
		return nil, fmt.Errorf("list the sessions: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(first)))
	console := windows.WTSGetActiveConsoleSessionId()
	var sessions []windowsSession
	for _, listed := range unsafe.Slice(first, count) {
		if listed.State != windows.WTSActive && listed.State != windows.WTSDisconnected {
			continue
		}
		s, err := readSession(listed.SessionID)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_CTX_WINSTATION_NOT_FOUND) {
			continue // it has ended meanwhile
		}
		if err != nil {
			return nil, fmt.Errorf("read session %d: %w", listed.SessionID, err)
		}
		if s.id == console {
			s.console = true
			if s.loggedIn && s.state == windows.WTSActive {
				// The lock doesn't depend on it, so a failure must not hide that.
				if s.user, err = userOfSession(s.id); err != nil {
					log.Printf("the user of session %d gets no notifications: %v", s.id, err)
				}
			}
		}
		sessions = append(sessions, s)
	}
	return sessions, nil
}

func readSession(id uint32) (windowsSession, error) {
	var info *wtsInfoEx
	var size uint32
	ok, _, err := wtsQuerySessionInformation.Call(0, uintptr(id), wtsSessionInfoEx, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return windowsSession{}, err
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(info)))
	if size < uint32(unsafe.Sizeof(*info)) || info.level != 1 {
		return windowsSession{}, errors.New("unexpected answer")
	}
	return windowsSession{id: id, state: info.sessionState, flags: info.sessionFlags, loggedIn: info.userName[0] != 0}, nil
}

func userOfSession(id uint32) (string, error) {
	var token windows.Token
	if err := windows.WTSQueryUserToken(id, &token); err != nil {
		return "", err
	}
	defer token.Close()
	return userOfToken(token)
}

// startLocking starts this program as the user of the session to call LockSession, because
// LockWorkStation works only from the desktop that it locks.
func startLocking(id uint32) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	return startInSession(id, program, "--lock-session")
}

// startInSession starts a program as the user of the session, with the environment of the service.
func startInSession(id uint32, program string, args ...string) error {
	var token windows.Token
	if err := windows.WTSQueryUserToken(id, &token); err != nil {
		return fmt.Errorf("the user of session %d: %w", id, err)
	}
	defer token.Close()
	name, err := windows.UTF16PtrFromString(program)
	if err != nil {
		return err
	}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{program}, args...)))
	if err != nil {
		return err
	}
	startup := &windows.StartupInfo{Desktop: windows.StringToUTF16Ptr(`winsta0\default`)}
	startup.Cb = uint32(unsafe.Sizeof(*startup))
	var process windows.ProcessInformation
	if err := windows.CreateProcessAsUser(token, name, command, nil, nil, false, windows.CREATE_NO_WINDOW, nil, nil, startup, &process); err != nil {
		return fmt.Errorf("start a program in session %d: %w", id, err)
	}
	windows.CloseHandle(process.Thread)
	windows.CloseHandle(process.Process)
	return nil
}

// LockSession locks the screen of the user who runs this process. No test may call it.
func LockSession() error {
	if ok, _, err := lockWorkStation.Call(); ok == 0 {
		return fmt.Errorf("lock the screen: %w", err)
	}
	return nil
}
