package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

const defaultSocket = daemon.DefaultSocket

var (
	defaultStateDir = daemon.DefaultStateDir()
	adminRequest    = flag.Bool("admin-request", false, "pass one request of the settings window, only for ha-computer-link-tray")
	serviceControl  = flag.Bool("control-service", false, "enable, disable or restart the service, only for ha-computer-link-tray")
	lockSession     = flag.Bool("lock-session", false, "lock the screen of the user who runs it, only for the service")

	controlService = daemon.ControlService // replaced in tests
)

func run(opts daemon.Options, args []string) error {
	if *adminRequest {
		if flag.NFlag() != 1 || len(args) != 2 {
			return errArguments
		}
		return daemon.AdminRequest(args[0], args[1])
	}
	if *serviceControl {
		if flag.NFlag() != 1 || len(args) != 1 {
			return errArguments
		}
		err := controlService(args[0])
		var code syscall.Errno
		if errors.As(err, &code) { // the first one, for the settings window
			log.Print(err)
			os.Exit(int(code))
		}
		return err
	}
	if len(args) > 0 || *lockSession && flag.NFlag() != 1 {
		return errArguments
	}
	if *lockSession {
		return daemon.LockSession()
	}
	if !opts.DryRun {
		return daemon.RunService(opts)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, opts)
}
