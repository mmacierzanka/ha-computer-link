package main

import (
	"context"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

// Not decided here yet, because daemon.Run refuses to start.
const (
	defaultStateDir = ""
	defaultSocket   = ""
)

func run(opts daemon.Options) error { return daemon.Run(context.Background(), opts) }
