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

func interfaceDetails(string) (kind, wakeOnLAN string) { return "other", "unknown" }

// shortcut: a power loss may undo the move, make it durable before Run uses it.
func replaceFile(tmp, path string) error { return os.Rename(tmp, path) }
