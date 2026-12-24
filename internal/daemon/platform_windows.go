package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"time"
)

var errUnsupported = errors.New("ha-computer-linkd is not supported on Windows yet")

// Run does nothing yet, so the program never reaches the rest of this file.
func Run(context.Context, Options) error { return errUnsupported }

const superuser = "S-1-5-18" // LocalSystem

// The tests, which run on Windows too, replace these.
var (
	machineID = func() ([]byte, error) { return nil, errUnsupported }
	clocks    = func() (boot, monotonic time.Duration) { panic(errUnsupported) }
	ownUser   = func() string { panic(errUnsupported) }
	peerUser  = func(net.Conn) (string, error) { return "", errUnsupported }
)

func listenLocal(string) (net.Listener, error) { return nil, errUnsupported }

func osName() string { return "Windows" }

func interfaceDetails(*net.Interface) (kind, wakeOnLAN string) { return "other", "unknown" }

// unlockSettings is empty, because the service can't unlock the screen.
type unlockSettings struct{}

func (unlockSettings) unlockAllowed() bool { return false }

func createPrivate(path string) (*os.File, error) { return os.Create(path) }

// shortcut: a power loss may undo the move, make it durable before Run uses it.
func replaceFile(tmp, path string) error { return os.Rename(tmp, path) }
