package daemon

import (
	"context"
	"errors"
)

var errUnsupported = errors.New("ha-computer-linkd is not supported on Windows yet")

// Run does nothing yet, so the program never reaches the rest of this file.
func Run(context.Context, Options) error { return errUnsupported }

func osName() string { return "Windows" }
