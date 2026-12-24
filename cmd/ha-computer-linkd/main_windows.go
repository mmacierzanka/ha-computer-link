package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

const defaultSocket = daemon.DefaultSocket

var defaultStateDir = daemon.DefaultStateDir()

func run(opts daemon.Options) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, opts)
}
