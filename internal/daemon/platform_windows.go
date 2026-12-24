package daemon

import (
	"context"
	"errors"
	"os"
)

var errUnsupported = errors.New("ha-computer-linkd is not supported on Windows yet")

// Run does nothing yet, so the program never reaches the rest of this file.
func Run(context.Context, Options) error { return errUnsupported }

// Moves to the code that protects the configuration.
const (
	administratorsSID = "S-1-5-32-544"
	stateFileAccess   = "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
)

func osName() string { return "Windows" }

// unlockSettings is empty, because the service can't unlock the screen.
type unlockSettings struct{}

func (unlockSettings) unlockAllowed() bool { return false }

func createPrivate(path string) (*os.File, error) { return os.Create(path) }

// shortcut: a power loss may undo the move, make it durable before Run uses it.
func replaceFile(tmp, path string) error { return os.Rename(tmp, path) }
