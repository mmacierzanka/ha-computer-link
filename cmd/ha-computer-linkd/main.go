// Command ha-computer-linkd connects this computer to Home Assistant, which can control it from there.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"

	"github.com/mmacierzanka/ha-computer-link/internal/daemon"
)

var version = "dev"

var errArguments = errors.New("invalid arguments, see --help")

func main() {
	log.SetFlags(0) // the journal adds the time
	opts := daemon.Options{Version: version}
	flag.BoolVar(&opts.DryRun, "dry-run", false, "count down, but don't power off or restart, and don't lock or unlock the screen")
	flag.StringVar(&opts.StateDir, "state-dir", defaultStateDir, "directory of config.json, settings.json and systems.json")
	flag.StringVar(&opts.Socket, "socket", defaultSocket, "path of the local API socket, on Windows the name of its pipe")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("ha-computer-linkd", version)
		return
	}
	if err := run(opts, flag.Args()); err != nil {
		log.Fatal(err)
	}
}
