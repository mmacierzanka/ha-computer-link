package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const everyoneSID = "S-1-1-0"

// connectedPipe returns both ends after the server has read something, without which Windows
// identifies no one.
func connectedPipe(t *testing.T, dial func(name string) (net.Conn, error)) (server, client net.Conn) {
	t.Helper()
	name := testPipeName()
	l, err := listenLocal(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	if client, err = dial(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	if server, err = l.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(server, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	return server, client
}

func dialOwn(name string) (net.Conn, error) {
	return dialPipe(context.Background(), name, ownUser())
}

func TestPipeIsTakenOnce(t *testing.T) {
	name := testPipeName()
	l, err := listenLocal(name)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := listenLocal(name); err == nil {
		second.Close()
		t.Error("a second instance started")
	}
	l.Close()
	if l, err = listenLocal(name); err != nil {
		t.Fatalf("after closing: %v", err)
	}
	accepted := make(chan error)
	go func() {
		_, err := l.Accept()
		accepted <- err
	}()
	time.Sleep(20 * time.Millisecond)
	l.Close()
	select {
	case err := <-accepted:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("closed while waiting: %v", err)
		}
	case <-time.After(patience):
		t.Fatal("closing doesn't end the wait")
	}
	if err := l.Close(); err != net.ErrClosed {
		t.Errorf("closed twice: %v", err)
	}
}

func TestPipeRights(t *testing.T) {
	name := testPipeName()
	l, err := listenLocal(name)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	addInstance := func() error {
		pipe, err := (&pipeListener{path: windows.StringToUTF16Ptr(name)}).create(0)
		if err == nil {
			windows.CloseHandle(pipe)
		}
		return err
	}
	if err := addInstance(); err != nil {
		t.Errorf("the owner: %v", err)
	}
	// Has only what everyone has, like another user.
	asRestricted(t, "", everyoneSID, func() {
		if err := addInstance(); err != windows.ERROR_ACCESS_DENIED {
			t.Errorf("another user adds an instance: %v", err)
		}
		conn, err := dialOwn(name) // reads and writes
		if err != nil {
			t.Fatalf("another user connects: %v", err)
		}
		conn.Close()
	})
}

func TestPipeOfSomeoneElse(t *testing.T) {
	name := testPipeName()
	l, err := listenLocal(name)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := dialPipe(context.Background(), name, superuser); err != errForeignPipe {
		t.Errorf("got %v", err)
	}
}

func TestPipeRejectsOtherComputers(t *testing.T) {
	l, err := listenLocal(testPipeName())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	host, _ := os.Hostname()
	remote := strings.Replace(l.Addr().String(), `\\.\`, `\\`+host+`\`, 1)
	if conn, err := dialOwn(remote); err == nil {
		conn.Close()
		t.Error("connected over the network")
	} else {
		t.Logf("over the network: %v", err)
	}
}

func TestPipeDeadlineAndEnd(t *testing.T) {
	server, client := connectedPipe(t, dialOwn)
	server.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	_, err := server.Read(make([]byte, 1))
	if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Errorf("deadline: %v", err)
	}
	server.SetReadDeadline(time.Time{})

	server.Write([]byte("last"))
	server.Close()
	if data, err := io.ReadAll(client); string(data) != "last" || err != nil {
		t.Errorf("after closing: %q, %v", data, err)
	}
}

func TestCaller(t *testing.T) {
	elevated := windows.GetCurrentProcessToken().IsElevated()
	t.Logf("elevated: %t", elevated)
	check := func(server net.Conn, want bool) {
		t.Helper()
		if user, err := peerUser(server); err != nil || user != ownUser() {
			t.Errorf("user %s, %v", user, err)
		}
		if got, err := peerElevated(server); err != nil || got != want {
			t.Errorf("administrator: %t, %v, want %t", got, err, want)
		}
		var session uint32
		windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session)
		if info, err := peerInfo(server); err != nil || info.elevated != want || info.sessionID != session {
			t.Errorf("%+v, %v, want session %d", info, err, session)
		}
	}
	server, _ := connectedPipe(t, dialOwn)
	check(server, elevated)

	// Like a program of an administrator that isn't elevated: the group is there, but only for denying.
	server, _ = connectedPipe(t, func(name string) (conn net.Conn, err error) {
		asRestricted(t, administratorsSID, "", func() { conn, err = dialOwn(name) })
		return conn, err
	})
	check(server, false)
}

func TestAnonymousCallerIsRefused(t *testing.T) {
	server, _ := connectedPipe(t, func(name string) (net.Conn, error) {
		pipe, err := windows.CreateFile(windows.StringToUTF16Ptr(name), windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
			windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_ANONYMOUS, 0)
		return newPipeConn(pipe, name), err
	})
	if user, err := peerUser(server); err == nil {
		t.Errorf("identified as %s", user)
	}
	if ok, err := peerElevated(server); ok || err == nil {
		t.Errorf("administrator: %t, %v", ok, err)
	}
	server.Close()
	if user, err := peerUser(server); err == nil {
		t.Errorf("closed, but identified as %s", user)
	}
}
