package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

const (
	superuser   = "0"
	soPeerPIDFD = 0x4d // SO_PEERPIDFD, missing from package syscall
)

// userOf returns the form in which the daemon compares users.
func userOf(uid uint32) string { return strconv.FormatUint(uint64(uid), 10) }

func ownUser() string { return userOf(uint32(os.Getuid())) }

func listenLocal(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode().Type() == fs.ModeSocket {
		if conn, err := net.Dial("unix", path); err == nil {
			conn.Close()
			return nil, fmt.Errorf("another instance is listening on %s", path)
		}
		os.Remove(path)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o666); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// onSocket runs f with the socket of the caller.
func onSocket(conn net.Conn, f func(fd int) error) error {
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return err
	}
	var failure error
	err = raw.Control(func(fd uintptr) { failure = f(int(fd)) })
	return errors.Join(err, failure)
}

func peerUID(conn net.Conn) (uid uint32, err error) {
	err = onSocket(conn, func(fd int) error {
		peer, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err == nil {
			uid = peer.Uid
		}
		return err
	})
	return uid, err
}

// peerUser returns the user of the program at the other end of conn.
func peerUser(conn net.Conn) (string, error) {
	uid, err := peerUID(conn)
	if err != nil {
		return "", err
	}
	return userOf(uid), nil
}

// peerProcess identifies the program at the other end of conn. The caller closes pidfd.
func peerProcess(conn net.Conn) (uid uint32, pidfd int, err error) {
	if uid, err = peerUID(conn); err != nil {
		return 0, -1, err
	}
	err = onSocket(conn, func(fd int) (err error) {
		// Unlike a PID, a pidfd can't end up pointing at another process.
		pidfd, err = syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, soPeerPIDFD)
		return err
	})
	if err != nil {
		return 0, -1, fmt.Errorf("identify the calling process: %w", err)
	}
	return uid, pidfd, nil
}
