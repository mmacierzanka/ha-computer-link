package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// Flags of InitiateShutdown. Without SHUTDOWN_HYBRID it is never fast startup.
	shutdownForceOthers   = 0x1
	shutdownForceSelf     = 0x2
	shutdownRestart       = 0x4
	shutdownPowerOff      = 0x8
	shutdownGraceOverride = 0x20

	notReadyRetry = 2 * time.Second
	notReadyLimit = 30 * time.Second
	// Windows doesn't tell when it gives up a shutdown that has begun.
	shutdownLimit = 2 * time.Minute
	// How long the computer may go on after the signal for sleep before the signal counts as wrong.
	sleepLimit = time.Minute
)

var (
	errOnlyDryRun = errors.New("only the Windows service can shut down or lock the computer, otherwise use --dry-run")
	errStopping   = errors.New("the service is stopping")
	errSuspending = errors.New("the computer is going to sleep")
	errGoingDown  = errors.New("the computer is already shutting down or restarting")
)

func osName() string { return "Windows" }

// Run keeps the connection to Home Assistant and serves the local API until ctx is done.
// That also ends a countdown.
func Run(ctx context.Context, opts Options) error {
	if !opts.DryRun {
		return errOnlyDryRun
	}
	return newWindowsSystem().serve(ctx, opts, func() {})
}

// serve calls started when the local API works.
func (w *windowsSystem) serve(ctx context.Context, opts Options, started func()) error {
	if err := prepareStateDir(opts.StateDir, opts.StateDir != DefaultStateDir()); err != nil {
		return err
	}
	// watch ends serve, so that finish always comes before the end of the connection.
	return serve(context.WithoutCancel(ctx), opts, w, func(d *daemon) error {
		started()
		return w.watch(ctx, d)
	}, w.finish)
}

// finish drops the countdown for good and tells Home Assistant.
func (w *windowsSystem) finish(d *daemon) {
	w.stop()
	d.reportStatus()
}

// countdown is a power-off or a restart, also for a while after it has begun.
type countdown struct {
	shutdownStatus
	end    time.Duration // by the clock that runs during sleep
	next   time.Duration // when advance has something to do, by the same clock
	asleep time.Duration // time spent asleep since the boot, when it began
	down   bool          // the computer is going down
	bye    string        // the reason for the bye once Windows has accepted this very shutdown
}

// windowsCalls is what only the real service does to the computer or can read from it. Nothing
// but serviceMain may fill it with the real functions.
type windowsCalls struct {
	initiateShutdown func(flags uint32) error
	lockSession      func(id uint32) error // only starts the locking
	sessions         func() ([]windowsSession, error)
}

// sleepSignal is what Windows says about sleep.
type sleepSignal struct {
	asleep  bool
	handled chan struct{} // closed when Home Assistant knows
}

// windowsSystem holds the countdown itself, because Windows has no way to read a pending one.
type windowsSystem struct {
	clocks  func() (boot, monotonic time.Duration)
	now     func() time.Time
	changed chan struct{} // gets a value when the status may have changed
	signals chan sleepSignal
	calls   *windowsCalls // nil in a dry run

	mu           sync.Mutex // also held while calling InitiateShutdown, so that nothing cancels in between
	pending      *countdown
	stopping     bool // nothing would carry out a new countdown
	shuttingDown bool // Windows has told the service about a shutdown
	// Between the signals for sleep and for waking up.
	suspending                        bool
	suspendedBoot, suspendedMonotonic time.Duration
}

// bootVariables returns nil, because nothing here can restart into another system yet.
func (w *windowsSystem) bootVariables() bootVariables { return nil }

func newWindowsSystem() *windowsSystem {
	return &windowsSystem{clocks: clocks, now: time.Now, changed: make(chan struct{}, 1), signals: make(chan sleepSignal)}
}

// watch carries out the countdown until ctx is done.
func (w *windowsSystem) watch(ctx context.Context, d *daemon) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-w.changed:
			d.notify()
		case signal := <-w.signals:
			d.prepareForSleep(signal.asleep)
			close(signal.handled)
		case <-time.After(w.advance()):
		}
		if w.wokeUnannounced() {
			d.prepareForSleep(false)
		}
	}
}

// advance does what is due, and returns when to look again.
func (w *windowsSystem) advance() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	boot := w.dropAfterSleep()
	p := w.pending
	if p == nil {
		if w.suspending {
			return time.Second // to notice waking up without a signal
		}
		return time.Hour // until something changes
	}
	if left := p.next - boot; left > 0 {
		return min(left, time.Second) // to notice sleep soon after waking up
	}
	if p.down {
		log.Printf("the %s hasn't happened, giving it up", p.Type)
		w.replace(nil)
		return 0
	}
	if w.calls == nil {
		log.Printf("dry run: %s would begin now", p.describe())
		w.replace(nil)
		return 0
	}
	switch err := w.calls.initiateShutdown(shutdownFlags(p.Type)); {
	case err == nil:
		log.Printf("%s begins", p.Type)
		p.down, p.next, p.bye = true, boot+shutdownLimit, byeShutdown
		if p.Type == typeReboot {
			p.bye = byeRestart
		}
	case errors.Is(err, windows.ERROR_SHUTDOWN_IN_PROGRESS):
		log.Print("the computer is already shutting down or restarting")
		p.down, p.next = true, boot+shutdownLimit
	case errors.Is(err, windows.ERROR_NOT_READY) && boot+notReadyRetry-p.end <= notReadyLimit:
		log.Printf("Windows isn't ready for the %s yet, trying again", p.Type)
		p.next = boot + notReadyRetry
	default:
		log.Printf("the %s failed, the computer stays on: %v", p.Type, err)
		w.replace(nil)
	}
	return 0
}

func shutdownFlags(kind string) uint32 {
	flags := uint32(shutdownForceOthers | shutdownForceSelf | shutdownGraceOverride)
	if kind == typeReboot {
		return flags | shutdownRestart
	}
	return flags | shutdownPowerOff
}

// dropAfterSleep keeps the computer from turning off right after waking up. w.mu must be held.
func (w *windowsSystem) dropAfterSleep() (boot time.Duration) {
	boot, monotonic := w.clocks()
	if w.pending != nil && boot-monotonic-w.pending.asleep > time.Second {
		w.dropCountdown("the computer was asleep")
	}
	return boot
}

// stop drops the countdown and refuses new ones. What has already begun stays, for the bye.
func (w *windowsSystem) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopping = true
	w.dropCountdown("the service is stopping")
}

// dropCountdown must be called with w.mu held.
func (w *windowsSystem) dropCountdown(reason string) {
	if w.pending != nil && !w.pending.down {
		log.Printf("%s dropped, because %s", w.pending.describe(), reason)
		w.replace(nil)
	}
}

// shutDownByWindows is for the moment when Windows tells the service about a shutdown.
func (w *windowsSystem) shutDownByWindows() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.shuttingDown = true
}

// signalSleep returns when watch has told Home Assistant, or when ctx is done.
func (w *windowsSystem) signalSleep(ctx context.Context, asleep bool) {
	w.mu.Lock()
	w.suspending = asleep
	w.suspendedBoot, w.suspendedMonotonic = w.clocks()
	if asleep {
		w.dropCountdown("the computer is going to sleep")
	}
	w.mu.Unlock()
	signal := sleepSignal{asleep, make(chan struct{})}
	select {
	case w.signals <- signal:
	case <-ctx.Done():
		return
	}
	select {
	case <-signal.handled:
	case <-ctx.Done():
	}
}

// wokeUnannounced tells once that the computer is on although only sleep was announced. Otherwise
// a missing signal would leave it disconnected for good.
func (w *windowsSystem) wokeUnannounced() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.suspending {
		return false
	}
	boot, monotonic := w.clocks()
	awake := monotonic - w.suspendedMonotonic
	if boot-w.suspendedBoot-awake <= time.Second && awake < sleepLimit {
		return false
	}
	log.Print("the computer is on again, connecting without waiting for the signal from Windows")
	w.suspending = false
	return true
}

// checkAgain makes watch send the status if it has changed.
func (w *windowsSystem) checkAgain() {
	select {
	case w.changed <- struct{}{}:
	default: // watch hasn't got the last one yet
	}
}

// replace must be called with w.mu held.
func (w *windowsSystem) replace(next *countdown) {
	w.pending = next
	w.checkAgain()
}

func (w *windowsSystem) scheduled(context.Context) (*shutdownStatus, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	boot := w.dropAfterSleep()
	if w.pending == nil {
		return nil, nil
	}
	// The countdown ignores a change of the computer's time, so the reported time has to follow it.
	at := w.now().Add(w.pending.end - boot)
	if at.Sub(w.pending.At).Abs() > 2*time.Second {
		w.pending.At = timestamp(at.Add(time.Second - 1))
	}
	status := w.pending.shutdownStatus
	return &status, nil
}

func (w *windowsSystem) schedule(_ context.Context, next shutdownStatus) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping {
		return errStopping
	}
	if w.suspending {
		return errSuspending
	}
	if w.pending != nil && w.pending.down {
		return errGoingDown
	}
	boot, monotonic := w.clocks()
	end := boot + next.At.Sub(w.now())
	w.replace(&countdown{shutdownStatus: next, end: end, next: end, asleep: boot - monotonic})
	return nil
}

func (w *windowsSystem) cancel(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending != nil && w.pending.down {
		return errGoingDown
	}
	w.replace(nil)
	return nil
}

// screens pretends in a dry run that the user of the service sits at an unlocked screen, so that
// locking and notifications can be tried.
func (w *windowsSystem) screens(context.Context) ([]screen, error) {
	if w.calls == nil {
		return []screen{{id: "dry-run", user: ownUser(), active: true}}, nil
	}
	sessions, err := w.calls.sessions()
	if err != nil {
		return nil, err
	}
	var screens []screen
	for _, s := range sessions {
		if s, ok := s.screen(); ok {
			screens = append(screens, s)
		}
	}
	return screens, nil
}

func (w *windowsSystem) lockScreen(_ context.Context, id string) error {
	if w.calls == nil {
		return errOnlyDryRun
	}
	session, err := strconv.ParseUint(id, 10, 32)
	if err != nil {
		return err
	}
	return w.calls.lockSession(uint32(session))
}

func (w *windowsSystem) unlockScreen(context.Context, string) error { return errUnlockNotAllowed }

func (w *windowsSystem) authorize(_ context.Context, conn net.Conn) (bool, error) {
	return peerElevated(conn)
}

func (w *windowsSystem) preparing(context.Context) (sleep bool, shutdown string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.pending != nil && w.pending.bye != "":
		return false, w.pending.bye, nil
	case w.shuttingDown:
		return false, byeShutdown, nil
	}
	return false, "", nil
}

// delaySleep returns nil, because Windows waits for the answer to its signal instead.
func (w *windowsSystem) delaySleep(context.Context) (io.Closer, error) { return nil, nil }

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
