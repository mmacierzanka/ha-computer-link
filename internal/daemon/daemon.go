// Package daemon implements the API described in docs/api.md.
package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

// The network port is checked this often for a renewed, expired or repaired
// certificate and for a port that has become free.
const listenerCheckInterval = 30 * time.Second

type Options struct {
	Version  string
	StateDir string
	Socket   string
	Port     int // 0 means the one from the configuration
	DryRun   bool
}

type daemon struct {
	version    string
	configPath string
	port       int
	ownUID     uint32
	system     system
	failed     chan error

	shutdownMu sync.Mutex // makes "read the pending time, then schedule" atomic

	mu            sync.Mutex // guards the fields below
	config        config
	listenerError *problem
	lastContact   *time.Time
	lastInterface string
	changed       chan struct{} // closed and replaced on every change

	listenerMu  sync.Mutex // guards the fields below
	server      *http.Server
	serverHTTPS bool

	certificate atomic.Pointer[tls.Certificate]
}

func newDaemon(opts Options, sys system) (*daemon, error) {
	d := &daemon{
		version:    opts.Version,
		configPath: filepath.Join(opts.StateDir, "config.json"),
		port:       opts.Port,
		ownUID:     uint32(os.Getuid()),
		system:     sys,
		failed:     make(chan error, 3),
		changed:    make(chan struct{}),
	}
	var err error
	if d.config, err = loadConfig(d.configPath); err != nil {
		return nil, err
	}
	if d.port == 0 {
		d.port = d.config.Port
	}
	return d, nil
}

// Run serves the API until ctx is done. A pending shutdown survives, logind owns it.
func Run(ctx context.Context, opts Options) error {
	if err := os.MkdirAll(opts.StateDir, 0o700); err != nil {
		return err
	}
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("system bus: %w", err)
	}
	defer conn.Close()
	bus := &systemBus{conn: conn, dryRun: opts.DryRun}
	d, err := newDaemon(opts, bus)
	if err != nil {
		return err
	}
	go func() { d.failed <- bus.watch(d.notify) }()

	socket, err := listenLocal(opts.Socket)
	if err != nil {
		return err
	}
	local := &http.Server{
		Handler:           d.handler(false),
		ConnContext:       withConn,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No read or write timeout: they would cut the event stream and the password prompt.
	}
	defer local.Close()
	go func() { d.failed <- local.Serve(socket) }()

	d.syncListener()
	defer d.stopListener()
	log.Printf("ha-computer-linkd %s started, socket %s, port %d, dry run: %t", d.version, opts.Socket, d.port, opts.DryRun)

	ticker := time.NewTicker(listenerCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-d.failed:
			return err
		case <-ticker.C:
			d.syncListener()
		}
	}
}

func listenLocal(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode().Type() == fs.ModeSocket {
		if conn, err := net.Dial("unix", path); err == nil {
			conn.Close()
			return nil, fmt.Errorf("another instance is listening on %s", path)
		}
		os.Remove(path)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o666); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// syncListener brings the network port in line with the settings and the
// certificate files. It never falls back to HTTP.
func (d *daemon) syncListener() {
	d.listenerMu.Lock()
	defer d.listenerMu.Unlock()
	d.mu.Lock()
	https := d.config.HTTPS
	d.mu.Unlock()

	var failure *problem
	if https.Enabled {
		var cert *tls.Certificate
		if cert, failure = loadCertificate(https, time.Now()); failure == nil {
			d.certificate.Store(cert)
		}
	}
	if d.server != nil && (failure != nil || d.serverHTTPS != https.Enabled) {
		d.stopServer()
	}
	if d.server == nil && failure == nil {
		if err := d.startServer(https.Enabled); err != nil {
			failure = &problem{"listen_failed", err.Error()}
		}
	}

	d.mu.Lock()
	previous := d.listenerError
	d.listenerError = failure
	d.mu.Unlock()
	if failure != nil && (previous == nil || *previous != *failure) {
		log.Printf("network port %d is closed: %s: %s", d.port, failure.Code, failure.Message)
	} else if failure == nil && previous != nil {
		log.Printf("network port %d is open again", d.port)
	}
	d.notify()
}

func (d *daemon) startServer(https bool) error {
	l, err := net.Listen("tcp", ":"+strconv.Itoa(d.port))
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           d.handler(true),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		TLSConfig: &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return d.certificate.Load(), nil
		}},
	}
	d.server, d.serverHTTPS = server, https
	go func() {
		var err error
		if https {
			err = server.ServeTLS(l, "", "")
		} else {
			err = server.Serve(l)
		}
		if !errors.Is(err, http.ErrServerClosed) {
			d.failed <- err
		}
	}()
	return nil
}

func (d *daemon) stopServer() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if d.server.Shutdown(ctx) != nil {
		d.server.Close()
	}
	d.server = nil
}

func (d *daemon) stopListener() {
	d.listenerMu.Lock()
	defer d.listenerMu.Unlock()
	if d.server != nil {
		d.stopServer()
	}
}

// notify wakes every event stream; each one sends the status only if it differs.
func (d *daemon) notify() {
	d.mu.Lock()
	defer d.mu.Unlock()
	close(d.changed)
	d.changed = make(chan struct{})
}
