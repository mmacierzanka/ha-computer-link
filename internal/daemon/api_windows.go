package daemon

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// DefaultSocket is a name that only administrators and services can create.
	DefaultSocket = `\\.\pipe\ProtectedPrefix\Administrators\ha-computer-link`

	superuser = "S-1-5-18" // LocalSystem

	// clientRights doesn't include FILE_CREATE_PIPE_INSTANCE, which is the same bit as FILE_APPEND_DATA.
	// Windows leaves it out too when a client asks for GENERIC_WRITE.
	clientRights = (windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE) &^ windows.FILE_APPEND_DATA
)

var impersonateNamedPipeClient = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

func userOfToken(token windows.Token) (string, error) {
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

func ownUser() string {
	user, err := userOfToken(windows.GetCurrentProcessToken())
	if err != nil {
		panic(err) // every process may read its own token
	}
	return user
}

func listenLocal(name string) (net.Listener, error) {
	return listenPipe(name, fmt.Sprintf("O:%[1]sD:P(A;;FA;;;%[1]s)(A;;%#[2]x;;;WD)", ownUser(), uint32(clientRights)))
}

// callerToken returns the token of the program at the other end of conn. The caller closes it.
func callerToken(conn net.Conn) (windows.Token, error) {
	raw, err := conn.(*pipeConn).SyscallConn()
	if err != nil {
		return 0, err
	}
	var token windows.Token
	var failure, revertFailure error
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		err = raw.Control(func(pipe uintptr) {
			if ok, _, err := impersonateNamedPipeClient.Call(pipe); ok == 0 {
				failure = err
				return
			}
			failure = windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token)
			revertFailure = windows.RevertToSelf()
		})
		// Go ends a thread that is still locked, so nothing else runs as the client.
		if revertFailure == nil {
			runtime.UnlockOSThread()
		}
	}()
	<-done
	if err := errors.Join(err, failure, revertFailure); err != nil {
		if token != 0 {
			token.Close()
		}
		return 0, fmt.Errorf("identify the caller: %w", err)
	}
	return token, nil
}

// peerUser returns the user of the program at the other end of conn.
func peerUser(conn net.Conn) (string, error) {
	token, err := callerToken(conn)
	if err != nil {
		return "", err
	}
	defer token.Close()
	return userOfToken(token)
}

func tokenElevated(token windows.Token) (bool, error) {
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false, err
	}
	return token.IsMember(administrators)
}

// peerElevated tells whether the program at the other end of conn has the group Administrators enabled.
func peerElevated(conn net.Conn) (bool, error) {
	token, err := callerToken(conn)
	if err != nil {
		return false, err
	}
	defer token.Close()
	return tokenElevated(token)
}

// tokenHasPrivilege tells whether privilege name is present in token (enabled or disabled).
func tokenHasPrivilege(token windows.Token, name string) (bool, error) {
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr(name), &luid); err != nil {
		return false, err
	}
	var size uint32
	err := windows.GetTokenInformation(token, windows.TokenPrivileges, nil, 0, &size)
	if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return false, err
	}
	buf := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, &buf[0], size, &size); err != nil {
		return false, err
	}
	tp := (*windows.Tokenprivileges)(unsafe.Pointer(&buf[0]))
	if tp.PrivilegeCount == 0 {
		return false, nil
	}
	for _, p := range unsafe.Slice(&tp.Privileges[0], tp.PrivilegeCount) {
		if p.Luid == luid {
			return true, nil
		}
	}
	return false, nil
}

func tokenSessionID(token windows.Token) (uint32, error) {
	var sessionID, size uint32
	if err := windows.GetTokenInformation(token, windows.TokenSessionId, (*byte)(unsafe.Pointer(&sessionID)), uint32(unsafe.Sizeof(sessionID)), &size); err != nil {
		return 0, err
	}
	return sessionID, nil
}

type callerRestartInfo struct {
	elevated  bool
	shutdown  bool // token holds SeShutdownPrivilege
	sessionID uint32
}

func peerRestartInfo(conn net.Conn) (callerRestartInfo, error) {
	token, err := callerToken(conn)
	if err != nil {
		return callerRestartInfo{}, err
	}
	defer token.Close()
	elevated, err := tokenElevated(token)
	if err != nil || elevated {
		return callerRestartInfo{elevated: elevated}, err
	}
	shutdown, err := tokenHasPrivilege(token, "SeShutdownPrivilege")
	if err != nil || !shutdown {
		return callerRestartInfo{shutdown: shutdown}, err
	}
	sessionID, err := tokenSessionID(token)
	if err != nil {
		return callerRestartInfo{}, err
	}
	return callerRestartInfo{shutdown: true, sessionID: sessionID}, nil
}
