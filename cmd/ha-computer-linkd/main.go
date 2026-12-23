// Command ha-computer-linkd connects this computer to Home Assistant, which can control it from there.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os/signal"
	"syscall"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

var version = "dev"

func main() {
	log.SetFlags(0) // the journal adds the time
	opts := daemon.Options{Version: version}
	flag.BoolVar(&opts.DryRun, "dry-run", false, "count down, but don't power off or restart, and don't lock or unlock the screen")
	flag.StringVar(&opts.StateDir, "state-dir", "/var/lib/ha-computer-link", "directory of config.json")
	flag.StringVar(&opts.Socket, "socket", "/run/ha-computer-link/agent.sock", "path of the local API socket")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("ha-computer-linkd", version)
		return
	}
	if flag.NArg() > 0 {
		log.Fatal("invalid arguments, see --help")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := daemon.Run(ctx, opts); err != nil {
		log.Fatal(err)
	}
}
