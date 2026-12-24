//go:build go1.25

// Since Go 1.25 package os does the overlapped I/O of a pipe, with deadlines and closing.

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const pipeBuffer = 4096

var errForeignPipe = errors.New("the pipe belongs to someone else")

type pipeAddr string

func (pipeAddr) Network() string  { return "pipe" }
func (a pipeAddr) String() string { return string(a) }

// pipeConn is one end of a named pipe. The race detector reports reading and writing at the same
// time, because os.File counts an offset then. Windows ignores the offset of a pipe.
type pipeConn struct{ *os.File }

func newPipeConn(pipe windows.Handle, name string) *pipeConn {
	return &pipeConn{os.NewFile(uintptr(pipe), name)}
}

func (c *pipeConn) LocalAddr() net.Addr  { return pipeAddr(c.Name()) }
func (c *pipeConn) RemoteAddr() net.Addr { return pipeAddr(c.Name()) }

func (c *pipeConn) Read(b []byte) (int, error) {
	n, err := c.File.Read(b)
	return n, withoutPath(err)
}

func (c *pipeConn) Write(b []byte) (int, error) {
	n, err := c.File.Write(b)
	return n, withoutPath(err)
}

// withoutPath leaves a net.Error, by which net/http recognizes a deadline that has passed.
func withoutPath(err error) error {
	var wrapped *fs.PathError
	if errors.As(err, &wrapped) {
		return wrapped.Err
	}
	return err
}

type pipeListener struct {
	name     string
	path     *uint16
	security *windows.SecurityAttributes
	closing  windows.Handle // an event
	close    sync.Once

	mu   sync.Mutex     // held while waiting for a client
	next windows.Handle // the instance for the next client, 0 after closing or a failure
}

// listenPipe fails when the pipe already exists.
func listenPipe(name, security string) (net.Listener, error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	attributes, err := securityAttributes(security)
	if err != nil {
		return nil, err
	}
	l := &pipeListener{name: name, path: path, security: attributes}
	if l.next, err = l.create(windows.FILE_FLAG_FIRST_PIPE_INSTANCE); err != nil {
		return nil, fmt.Errorf("create the pipe %s, which another instance may have: %w", name, err)
	}
	if l.closing, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		windows.CloseHandle(l.next)
		return nil, err
	}
	return l, nil
}

func securityAttributes(description string) (*windows.SecurityAttributes, error) {
	descriptor, err := windows.SecurityDescriptorFromString(description)
	if err != nil {
		return nil, err
	}
	attributes := &windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(*attributes))
	return attributes, nil
}

func (l *pipeListener) create(flags uint32) (windows.Handle, error) {
	pipe, err := windows.CreateNamedPipe(l.path, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|flags,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, pipeBuffer, pipeBuffer, 0, l.security)
	if err != nil {
		return 0, err
	}
	return pipe, nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr(l.name) }

func (l *pipeListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		if l.next == 0 {
			return nil, net.ErrClosed
		}
		err := l.wait()
		gone := errors.Is(err, windows.ERROR_NO_DATA) // the client has already closed its end
		if err != nil && !gone {
			return nil, err
		}
		connected := l.next
		// Before anything closes the connected one: the name must not become free.
		if l.next, err = l.create(0); err != nil {
			windows.CloseHandle(connected)
			return nil, err
		}
		if !gone {
			return newPipeConn(connected, l.name), nil
		}
		windows.CloseHandle(connected)
	}
}

// wait returns when a client has connected to l.next.
func (l *pipeListener) wait() error {
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(event)
	operation := &windows.Overlapped{HEvent: event}
	var pin runtime.Pinner // the system writes to it until the operation has ended
	pin.Pin(operation)
	defer pin.Unpin()
	switch err := windows.ConnectNamedPipe(l.next, operation); err {
	case nil, windows.ERROR_PIPE_CONNECTED:
		return nil
	case windows.ERROR_IO_PENDING:
	default:
		return err
	}
	var transferred uint32
	signalled, err := windows.WaitForMultipleObjects([]windows.Handle{l.closing, event}, false, windows.INFINITE)
	if err == nil && signalled == windows.WAIT_OBJECT_0+1 {
		return windows.GetOverlappedResult(l.next, operation, &transferred, false)
	}
	windows.CancelIoEx(l.next, operation)
	windows.GetOverlappedResult(l.next, operation, &transferred, true)
	if err != nil {
		return err
	}
	return net.ErrClosed
}

func (l *pipeListener) Close() error {
	err := net.ErrClosed
	l.close.Do(func() {
		windows.SetEvent(l.closing) // before the lock, which Accept holds
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.next != 0 {
			windows.CloseHandle(l.next)
			l.next = 0
		}
		windows.CloseHandle(l.closing)
		err = nil
	})
	return err
}

// dialPipe connects to a pipe that belongs to owner. The other end can only identify the user.
func dialPipe(ctx context.Context, name, owner string) (net.Conn, error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	for {
		pipe, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == windows.ERROR_PIPE_BUSY {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		found, err := ownerOf(pipe, windows.SE_KERNEL_OBJECT)
		if err == nil && found != owner {
			err = errForeignPipe
		}
		if err != nil {
			windows.CloseHandle(pipe)
			return nil, err
		}
		return newPipeConn(pipe, name), nil
	}
}

func ownerOf(object windows.Handle, kind windows.SE_OBJECT_TYPE) (string, error) {
	descriptor, err := windows.GetSecurityInfo(object, kind, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return "", err
	}
	return owner.String(), nil
}
