package main

import (
	"context"
	"os/signal"
	"syscall"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

const (
	defaultStateDir = "/var/lib/ha-computer-link"
	defaultSocket   = "/run/ha-computer-link/agent.sock"
)

func run(opts daemon.Options, args []string) error {
	if len(args) > 0 {
		return errArguments
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, opts)
}
