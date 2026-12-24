package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

var errOnlyDryRun = errors.New("ha-computer-linkd can't shut down or lock a computer with Windows yet, so it only starts with --dry-run")

var errStopping = errors.New("the service is stopping")

func osName() string { return "Windows" }

// Run keeps the connection to Home Assistant and serves the local API until ctx is done.
// That also ends a countdown.
func Run(ctx context.Context, opts Options) error {
	if !opts.DryRun {
		return errOnlyDryRun
	}
	if err := prepareStateDir(opts.StateDir, opts.StateDir != DefaultStateDir()); err != nil {
		return err
	}
	w := newWindowsSystem()
	// watch ends serve, because Home Assistant is told about the end of the countdown first.
	return serve(context.WithoutCancel(ctx), opts, w, func(d *daemon) error { return w.watch(ctx, d) })
}

// countdown is a power-off or a restart that hasn't begun yet.
type countdown struct {
	shutdownStatus
	end    time.Duration // by the clock that runs during sleep
	asleep time.Duration // time spent asleep since the boot, when it began
}

// windowsSystem holds the countdown itself, because Windows has no way to read a pending one.
type windowsSystem struct {
	clocks  func() (boot, monotonic time.Duration)
	now     func() time.Time
	changed chan struct{} // gets a value after every change of pending

	mu       sync.Mutex
	pending  *countdown
	stopping bool // nothing would carry out a new countdown
}

func newWindowsSystem() *windowsSystem {
	return &windowsSystem{clocks: clocks, now: time.Now, changed: make(chan struct{}, 1)}
}

// watch carries out the countdown until ctx is done.
func (w *windowsSystem) watch(ctx context.Context, d *daemon) error {
	for {
		select {
		case <-ctx.Done():
			w.stop()
			d.reportStatus()
			return nil
		case <-w.changed:
			d.notify()
		case <-time.After(w.advance()):
		}
	}
}

// advance ends a countdown that is over, and returns when to look again.
func (w *windowsSystem) advance() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	boot := w.dropAfterSleep()
	if w.pending == nil {
		return time.Hour // until something changes
	}
	left := w.pending.end - boot
	if left > 0 {
		return min(left, time.Second) // to notice sleep soon after waking up
	}
	log.Printf("dry run: %s would begin now", w.pending.Type)
	w.replace(nil)
	return 0
}

// dropAfterSleep keeps the computer from turning off right after waking up. w.mu must be held.
func (w *windowsSystem) dropAfterSleep() (boot time.Duration) {
	boot, monotonic := w.clocks()
	if w.pending != nil && boot-monotonic-w.pending.asleep > time.Second {
		log.Printf("%s dropped, because the computer was asleep", w.pending.Type)
		w.replace(nil)
	}
	return boot
}

// stop drops the countdown and refuses new ones.
func (w *windowsSystem) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopping = true
	w.replace(nil)
}

// replace must be called with w.mu held.
func (w *windowsSystem) replace(next *countdown) {
	w.pending = next
	select {
	case w.changed <- struct{}{}:
	default: // watch hasn't got the last one yet
	}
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
	boot, monotonic := w.clocks()
	w.replace(&countdown{next, boot + next.At.Sub(w.now()), boot - monotonic})
	return nil
}

func (w *windowsSystem) cancel(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.replace(nil)
	return nil
}

// screens pretends that the user of the service sits at an unlocked screen, so that locking and
// notifications can be tried in a dry run. The real sessions aren't read yet.
func (w *windowsSystem) screens(context.Context) ([]screen, error) {
	return []screen{{id: "dry-run", user: ownUser(), active: true}}, nil
}

func (w *windowsSystem) lockScreen(context.Context, string) error { return errOnlyDryRun }

func (w *windowsSystem) unlockScreen(context.Context, string) error { return errUnlockNotAllowed }

func (w *windowsSystem) authorize(_ context.Context, conn net.Conn) (bool, error) {
	return peerElevated(conn)
}

func (w *windowsSystem) preparing(context.Context) (sleep bool, shutdown string, err error) {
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
