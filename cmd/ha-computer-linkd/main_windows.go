package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

const defaultSocket = daemon.DefaultSocket

var (
	defaultStateDir = daemon.DefaultStateDir()
	adminRequest    = flag.Bool("admin-request", false, "pass one request of the settings window, only for ha-computer-link-tray")
)

func run(opts daemon.Options, args []string) error {
	if *adminRequest {
		if flag.NFlag() != 1 || len(args) != 2 {
			return errArguments
		}
		return daemon.AdminRequest(args[0], args[1])
	}
	if len(args) > 0 {
		return errArguments
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, opts)
}
