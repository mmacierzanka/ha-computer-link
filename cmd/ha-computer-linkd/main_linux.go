package main

import (
	"context"
	"flag"
	"os/signal"
	"syscall"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

const (
	defaultStateDir = "/var/lib/ha-computer-link"
	defaultSocket   = "/run/ha-computer-link/agent.sock"
)

var bootNext = flag.Bool("boot-next", false, "write the UEFI variable BootNext for the service, only for systemd")

func run(opts daemon.Options, args []string) error {
	if len(args) > 0 || *bootNext && flag.NFlag() != 1 {
		return errArguments
	}
	if *bootNext {
		return daemon.HelpWithBootNext()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, opts)
}
