// Package daemon implements the protocol and the API described in docs.
package daemon

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type Options struct {
	Version  string
	StateDir string
	Socket   string
	DryRun   bool
}

// lock is a mutex that can be waited for with a time limit.
type lock chan struct{}

func newLock() lock { return make(lock, 1) }

func (l lock) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l lock) release() { <-l }

type daemon struct {
	version      string
	configPath   string
	settingsPath string
	systemsPath  string
	ownUser      string
	agentID      string
	os           string
	bootEntry    *string // that this system was started from, nil when not known
	dryRun       bool
	system       system
	variables    bootVariables // nil when there are none
	timing       timing
	clocks       func() (boot, monotonic time.Duration)

	scheduling  lock          // makes "read the pending time, then schedule" atomic
	reading     lock          // one reading of the boot entries at a time
	entriesRead time.Duration // when they were read, by the clock that runs during sleep. Guarded by reading
	pairing     lock          // one request to pair or to unpair at a time
	linkMu      sync.Mutex    // one relink at a time

	mu            sync.Mutex // guards the fields below
	config        config
	extra         extraSettings
	settingsSaved bool
	changed       chan struct{} // closed and replaced on every change
	link          linkStatus
	run           *run // nil when the computer shouldn't be connected
	held          bool // no new connections while a pairing request is running
	asleep        bool
	shuttingDown  bool
	stopped       bool

	systems        []otherSystem // with this one, nil when not known
	choices        choices
	bootEntries    []bootEntry     // as last read, nil when they can't be read
	restartFailure *restartFailure // of the last countdown to a restart into another system

	notifications []*notification // the last ones, the oldest first
	streams       map[*stream]struct{}
	eventStreams  map[string]int // how many of /v1/events each user has open

	// Used only while handling the events of the system, which come one at a time.
	sleepLock    io.Closer
	disconnected chan struct{} // closed when the connection has been closed for sleep
}

func newDaemon(opts Options, sys system) (*daemon, error) {
	d := &daemon{
		version:      opts.Version,
		configPath:   filepath.Join(opts.StateDir, "config.json"),
		settingsPath: filepath.Join(opts.StateDir, settingsFileName),
		systemsPath:  filepath.Join(opts.StateDir, systemsFileName),
		ownUser:      ownUser(),
		os:           osName(),
		dryRun:       opts.DryRun,
		system:       sys,
		timing:       defaultTiming,
		clocks:       clocks,
		scheduling:   newLock(),
		reading:      newLock(),
		pairing:      newLock(),
		changed:      make(chan struct{}),
		streams:      make(map[*stream]struct{}),
		eventStreams: make(map[string]int),
	}
	var err error
	if d.agentID, err = agentID(); err != nil {
		return nil, err
	}
	if d.config, err = loadConfig(d.configPath); err != nil {
		return nil, err
	}
	if ha := d.config.HomeAssistant; ha != nil && ha.AgentID != d.agentID {
		log.Print("the configuration comes from another computer, forgetting its pairing")
		d.config = d.config.withPairing(nil)
		if err := d.config.save(d.configPath); err != nil {
			return nil, err
		}
	}
	d.extra, d.settingsSaved = loadExtraSettings(d.settingsPath, d.config.ShutdownDelaySeconds)
	d.choices = loadChoices(d.systemsPath)
	if opts.DryRun {
		d.variables = newMadeUpVariables()
	} else {
		d.variables = sys.bootVariables()
	}
	entries, err := d.refreshBootEntries(context.Background(), 0)
	if err != nil {
		return nil, err
	}
	if entries != nil {
		d.bootEntry = startedFrom(d.variables, entries, runtime.GOOS == "windows")
	}
	d.resetLink()
	return d, nil
}

// serve is the part of Run that all systems share. watch tells the daemon what happens in sys
// and returns only when it can't go on. finish runs before the connection is closed, whatever the reason.
func serve(ctx context.Context, opts Options, sys system, watch func(*daemon) error, finish func(*daemon)) error {
	d, err := newDaemon(opts, sys)
	if err != nil {
		return err
	}

	socket, err := listenLocal(opts.Socket)
	if err != nil {
		return err
	}
	local := &http.Server{
		Handler:           d.handler(),
		ConnContext:       withConn,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No read or write timeout: they would cut the event stream and the password prompt.
	}
	defer local.Close()
	failed := make(chan error, 2)
	go func() { failed <- local.Serve(socket) }()

	log.Printf("ha-computer-linkd %s started, socket %s, dry run: %t", d.version, opts.Socket, opts.DryRun)
	d.relink("", 0, func() error { return nil })
	defer d.stop()
	defer finish(d)
	go func() { failed <- watch(d) }()

	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

// stop closes the connection for good.
func (d *daemon) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	bye, code := "", websocket.StatusGoingAway
	if _, shutdown, err := d.system.preparing(ctx); err == nil && shutdown != "" {
		bye, code = shutdown, websocket.StatusNormalClosure
	}
	d.relink(bye, code, func() error {
		d.stopped = true
		return nil
	})
}

// reportStatus gives Home Assistant a second to get the present status.
func (d *daemon) reportStatus() {
	d.mu.Lock()
	var s *session
	if d.run != nil {
		s = d.run.session
	}
	d.mu.Unlock()
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	go func() {
		defer cancel()
		s.sendStatus(ctx)
	}()
	<-ctx.Done()
}

func (d *daemon) changes() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.changed
}

// notify wakes everyone who sends the status; it is sent only if it differs.
func (d *daemon) notify() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.announce()
}

func (d *daemon) announce() {
	close(d.changed)
	d.changed = make(chan struct{})
}

// relink applies a change of whether or where to connect. It closes the present connection,
// with bye if there is a reason, and opens a new one if there should be one.
func (d *daemon) relink(bye string, code websocket.StatusCode, change func() error) error {
	d.linkMu.Lock()
	defer d.linkMu.Unlock()
	d.mu.Lock()
	if err := change(); err != nil {
		d.mu.Unlock()
		return err
	}
	old := d.run
	d.run = nil
	d.resetLink()
	d.announce()
	d.mu.Unlock()

	if old != nil {
		old.stop(bye, code)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.config.HomeAssistant != nil && !d.asleep && !d.shuttingDown && !d.stopped {
		d.run = newRun(d, *d.config.HomeAssistant)
		go d.run.loop()
	}
	return nil
}

// resetLink brings the state in line with the configuration while there is no connection.
func (d *daemon) resetLink() {
	ha := d.config.HomeAssistant
	if ha == nil {
		d.link = linkStatus{State: stateNotPaired}
		return
	}
	next := linkStatus{State: stateConnecting, Since: d.link.Since, URL: &ha.URL, PageURL: d.link.PageURL}
	if d.link.State != stateConnecting {
		since := now()
		next.Since = &since
	}
	if next.PageURL == nil {
		next.PageURL = &ha.URL
	}
	d.link = next
}

// setState does nothing and returns false when r has been stopped. A nil page keeps the last one.
func (d *daemon) setState(r *run, state string, failure *systemProblem, page *string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.run != r {
		return false
	}
	if failure != nil && (d.link.Error == nil || d.link.Error.Code != failure.Code) {
		log.Printf("not connected to %s: %v", r.to.URL, failure)
	}
	if d.link.State != state {
		since := now()
		d.link.State, d.link.Since = state, &since
	}
	d.link.Error = failure
	if page != nil {
		d.link.PageURL = page
	}
	d.announce()
	return true
}

func (d *daemon) hold(held bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.held = held
	if held && d.run != nil && d.run.interrupt != nil {
		d.run.interrupt(errHeld)
	}
	d.announce()
}

func (d *daemon) pair(ctx context.Context, url, code string) error {
	address, ok := parseAddress(url)
	if !ok {
		return &problem{"invalid_url", "The address must be http:// or https:// with a host, without a user name, a query or a fragment"}
	}
	code = strings.NewReplacer(" ", "", "-", "").Replace(code)
	if !codePattern.MatchString(code) {
		return &problem{"invalid_code", "The code has 8 digits"}
	}

	if err := d.pairing.acquire(ctx); err != nil {
		return err
	}
	defer d.pairing.release()
	// Once Home Assistant has the request, giving up would only lose the new key.
	ctx = context.WithoutCancel(ctx)
	d.hold(true)
	defer d.hold(false)

	key, err := d.requestKey(ctx, address, code)
	if err != nil {
		return err
	}
	if err := d.setPairing(&pairing{address, key, d.agentID}); err != nil {
		return err
	}
	log.Printf("paired with %s", address)
	return nil
}

func (d *daemon) unpair(ctx context.Context) error {
	if err := d.pairing.acquire(ctx); err != nil {
		return err
	}
	defer d.pairing.release()
	d.mu.Lock()
	paired := d.config.HomeAssistant != nil
	d.mu.Unlock()
	if !paired {
		return nil
	}
	if err := d.setPairing(nil); err != nil {
		return err
	}
	log.Print("disconnected from Home Assistant")
	return nil
}

func (d *daemon) setPairing(ha *pairing) error {
	return d.relink(byeUnpaired, websocket.StatusNormalClosure, func() error {
		next := d.config.withPairing(ha)
		if err := next.save(d.configPath); err != nil {
			return err
		}
		d.config = next
		d.link.PageURL = nil
		d.systems = nil
		d.forget(func(*notification) bool { return true })
		return nil
	})
}

// syncSystem catches up with the operating system after the start of either side.
func (d *daemon) syncSystem() {
	sleep, shutdown, err := d.system.preparing(context.Background())
	if err != nil {
		log.Print(err)
		return
	}
	d.prepareForShutdown(shutdown)
	d.prepareForSleep(sleep)
}

// prepareForShutdown gets the reason for the bye, or "" when no shutdown is in progress.
func (d *daemon) prepareForShutdown(reason string) {
	active := reason != ""
	d.mu.Lock()
	same := d.shuttingDown == active
	d.mu.Unlock()
	if same {
		return
	}
	d.relink(reason, websocket.StatusNormalClosure, func() error {
		d.shuttingDown = active
		return nil
	})
}

func (d *daemon) prepareForSleep(active bool) {
	if d.disconnected != nil {
		if active {
			return
		}
		<-d.disconnected
		d.disconnected = nil
		d.setAsleep(false)
	} else if active {
		done := make(chan struct{})
		d.disconnected = done
		go func() {
			d.setAsleep(true)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(d.timing.sleep):
		}
		if d.sleepLock != nil {
			d.sleepLock.Close()
			d.sleepLock = nil
		}
		return
	}
	if d.sleepLock == nil {
		var err error
		if d.sleepLock, err = d.system.delaySleep(context.Background()); err != nil {
			d.sleepLock = nil
			log.Printf("Home Assistant won't be told about sleep: %v", err)
		}
	}
}

func (d *daemon) setAsleep(asleep bool) {
	d.relink(byeSleep, websocket.StatusNormalClosure, func() error {
		d.asleep = asleep
		return nil
	})
}

// scheduleShutdown sets the time of next and calls check right before scheduling. An earlier pending
// one of the same type and into the same system stays.
func (d *daemon) scheduleShutdown(ctx context.Context, next shutdownStatus, by string, check func() error) error {
	if err := d.scheduling.acquire(ctx); err != nil {
		return err
	}
	defer d.scheduling.release()
	pending, err := d.system.scheduled(ctx)
	if err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	d.mu.Lock()
	seconds := d.config.ShutdownDelaySeconds
	switch {
	case next.agentID != "":
		seconds = d.extra.RestartIntoDelaySeconds
	case next.Type == typeReboot:
		seconds = d.extra.RestartDelaySeconds
	}
	d.mu.Unlock()
	delay := time.Duration(seconds) * time.Second
	// Whole seconds, rounded up, so that the reported time is the exact one.
	next.At = timestamp(time.Now().Add(delay + time.Second - 1))
	if pending != nil && pending.Type == next.Type && pending.agentID == next.agentID && !pending.At.After(next.At) {
		if !pending.orphan {
			return nil
		}
		next.At = pending.At
	}
	if err := d.system.schedule(ctx, next); err != nil {
		return err
	}
	log.Printf("%s scheduled for %s by %s", next.describe(), next.At.Format(time.RFC3339), by)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.restartFailure = nil
	d.announce()
	return nil
}

func (d *daemon) cancelShutdown(ctx context.Context, by string, check func() error) error {
	if err := d.scheduling.acquire(ctx); err != nil {
		return err
	}
	defer d.scheduling.release()
	// Cancelling blindly would also drop a scheduled halt.
	pending, err := d.system.scheduled(ctx)
	if err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if pending == nil {
		return nil
	}
	if err := d.system.cancel(ctx); err != nil {
		return err
	}
	log.Printf("%s cancelled by %s", pending.describe(), by)
	return nil
}

// allLocked returns nil when there is no screen.
func allLocked(screens []screen) *bool {
	if len(screens) == 0 {
		return nil
	}
	locked := !slices.ContainsFunc(screens, func(s screen) bool { return !s.locked })
	return &locked
}

// lockScreens waits until the desktop confirms the lock.
func (d *daemon) lockScreens(ctx context.Context, check func() error) error {
	changed := d.changes()
	screens, err := d.system.screens(ctx)
	if err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	locked := allLocked(screens)
	if locked == nil {
		return errNoSession
	}
	if *locked {
		return nil
	}
	if d.dryRun {
		log.Print("dry run: the screen would be locked now")
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, d.timing.lock)
	defer cancel()
	for _, s := range screens {
		if !s.locked {
			err = errors.Join(err, d.system.lockScreen(ctx, s.id))
		}
	}
	if err != nil {
		return err
	}
	for {
		select {
		case <-changed:
		case <-ctx.Done():
			return errLockUnconfirmed
		}
		changed = d.changes()
		if screens, err = d.system.screens(ctx); err != nil {
			continue // e.g. logind is restarting
		}
		if locked = allLocked(screens); locked == nil {
			return errNoSession
		}
		if *locked {
			log.Print("screen locked by Home Assistant")
			return nil
		}
	}
}

// unlockScreens unlocks the sessions that a seat shows now. It calls check right before.
func (d *daemon) unlockScreens(ctx context.Context, check func() error) error {
	changed := d.changes()
	screens, err := d.system.screens(ctx)
	if err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	screens = slices.DeleteFunc(screens, func(s screen) bool { return !s.active })
	if len(screens) == 0 {
		return errNoActiveSession
	}
	var asked []screen
	for _, s := range screens {
		if !s.locked {
			continue
		}
		if d.dryRun {
			log.Printf("dry run: session %s of user %s would be unlocked now", s.id, s.user)
			continue
		}
		log.Printf("unlocking session %s of user %s for Home Assistant", s.id, s.user)
		if failure := d.system.unlockScreen(ctx, s.id); failure != nil {
			err = errors.Join(err, failure)
		} else {
			asked = append(asked, s)
		}
	}
	// Goes on without the connection, so that the user is told in any case.
	confirmed := make(chan error, 1)
	go func() { confirmed <- d.confirmUnlocked(context.WithoutCancel(ctx), asked, changed) }()
	select {
	case unconfirmed := <-confirmed:
		return cmp.Or(err, unconfirmed)
	case <-ctx.Done():
		return errUnlockUnconfirmed
	}
}

// confirmUnlocked waits until the desktop confirms the unlocking of each session, and tells its user.
func (d *daemon) confirmUnlocked(ctx context.Context, asked []screen, changed <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, d.timing.lock)
	defer cancel()
	var result error
	for len(asked) > 0 {
		select {
		case <-changed:
		case <-ctx.Done():
			return errUnlockUnconfirmed
		}
		changed = d.changes()
		screens, err := d.system.screens(ctx)
		if err != nil {
			continue // e.g. logind is restarting
		}
		asked = slices.DeleteFunc(asked, func(s screen) bool {
			i := slices.IndexFunc(screens, func(now screen) bool { return now.id == s.id })
			if i < 0 {
				result = errNoActiveSession // the user has logged out
				return true
			}
			if screens[i].locked {
				return false
			}
			log.Printf("session %s of user %s unlocked by Home Assistant", s.id, s.user)
			d.mu.Lock()
			defer d.mu.Unlock()
			d.publish([]string{s.user}, newEvent("unlocked", struct{}{}))
			return true
		})
	}
	return result
}
