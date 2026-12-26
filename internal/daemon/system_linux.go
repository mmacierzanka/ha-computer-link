package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	logindName    = "org.freedesktop.login1"
	logindPath    = dbus.ObjectPath("/org/freedesktop/login1")
	logindManager = "org.freedesktop.login1.Manager"
	logindSession = "org.freedesktop.login1.Session"
	logindTimeout = 5 * time.Second

	polkitAuthority                 = "org.freedesktop.PolicyKit1.Authority"
	polkitAction                    = "io.github.mmacierzanka.ha-computer-link.configure"
	polkitPairAction                = "io.github.mmacierzanka.ha-computer-link.pair"
	polkitCancelAction              = "io.github.mmacierzanka.ha-computer-link.cancel-shutdown"
	polkitRestartIntoAction         = "io.github.mmacierzanka.ha-computer-link.restart-into"
	polkitRestartIntoMultipleAction = "io.github.mmacierzanka.ha-computer-link.restart-into-multiple-sessions"
	allowUserPrompt                 = uint32(1)
)

// Run keeps the connection to Home Assistant and serves the local API until ctx is done.
// A pending shutdown survives, logind owns it.
func Run(ctx context.Context, opts Options) error {
	if err := os.MkdirAll(opts.StateDir, 0o700); err != nil {
		return err
	}
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("system bus: %w", err)
	}
	defer conn.Close()
	bus := newSystemBus(conn.Object(logindName, logindPath).CallWithContext, opts.DryRun)
	bus.conn = conn
	return serve(ctx, opts, bus, bus.watch, bus.finish)
}

type systemBus struct {
	conn         *dbus.Conn
	call         func(ctx context.Context, method string, flags dbus.Flags, args ...any) *dbus.Call // of the manager in logind
	sessionProps func(ctx context.Context, path dbus.ObjectPath) (map[string]dbus.Variant, error)
	polkitCheck  func(ctx context.Context, uid uint32, pidfd int, action string, flags uint32) (bool, error)
	bootNext     func(id string) (undo func(), err error) // never called in a dry run
	dryRun       bool
	polkitCalls  atomic.Uint64

	ending  context.Context // done when the service is stopping
	end     context.CancelFunc
	endings lock // held by restartAtEnd while it runs

	countdown lock           // held while asking logind about it
	own       shutdownStatus // as this process has last scheduled it, empty once it is gone
	begun     bool           // Reboot of logind has been called for own
}

func newSystemBus(call func(context.Context, string, dbus.Flags, ...any) *dbus.Call, dryRun bool) *systemBus {
	b := &systemBus{call: call, dryRun: dryRun, endings: newLock(), countdown: newLock()}
	b.sessionProps = b.session
	b.polkitCheck = b.checkPolkit
	b.bootNext = func(id string) (func(), error) { return askHelper(bootNextSocket, id) }
	b.ending, b.end = context.WithCancel(context.Background())
	return b
}

func (b *systemBus) bootVariables() bootVariables { return efivarsDir }

// watch tells the daemon what happens in logind, and returns when the bus connection is lost.
func (b *systemBus) watch(d *daemon) error {
	go b.restartAtEnd(d)
	signals := make(chan *dbus.Signal, 64)
	b.conn.Signal(signals)
	manager := []dbus.MatchOption{dbus.WithMatchSender(logindName), dbus.WithMatchObjectPath(logindPath)}
	err := errors.Join(
		b.conn.AddMatchSignal(append(manager,
			dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
			dbus.WithMatchMember("PropertiesChanged"),
			dbus.WithMatchArg(0, logindManager))...),
		b.conn.AddMatchSignal(
			dbus.WithMatchSender(logindName),
			dbus.WithMatchPathNamespace(logindPath),
			dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
			dbus.WithMatchMember("PropertiesChanged"),
			dbus.WithMatchArg(0, logindSession)),
		b.conn.AddMatchSignal(append(manager, dbus.WithMatchInterface(logindManager), dbus.WithMatchMember("SessionNew"))...),
		b.conn.AddMatchSignal(append(manager, dbus.WithMatchInterface(logindManager), dbus.WithMatchMember("SessionRemoved"))...),
		b.conn.AddMatchSignal(append(manager, dbus.WithMatchInterface(logindManager), dbus.WithMatchMember("PrepareForSleep"))...),
		b.conn.AddMatchSignal(append(manager, dbus.WithMatchInterface(logindManager), dbus.WithMatchMember("PrepareForShutdown"))...),
		b.conn.AddMatchSignal(
			dbus.WithMatchSender("org.freedesktop.DBus"),
			dbus.WithMatchMember("NameOwnerChanged"),
			dbus.WithMatchArg(0, logindName)))
	if err != nil {
		return err
	}
	var logind string
	if err := b.conn.BusObject().Call("org.freedesktop.DBus.GetNameOwner", 0, logindName).Store(&logind); err != nil {
		log.Printf("logind isn't running: %v", err)
	}
	d.syncSystem()
	b.follow(d, logind, signals)
	return errors.New("lost the connection to the system bus")
}

// follow handles the signals of the system bus. logind is its unique name there.
func (b *systemBus) follow(d *daemon, logind string, signals <-chan *dbus.Signal) {
	for signal := range signals {
		// Any local user can send this service a signal with any name, but not with any sender.
		if signal.Name == "org.freedesktop.DBus.NameOwnerChanged" && signal.Sender == "org.freedesktop.DBus" &&
			len(signal.Body) == 3 && signal.Body[0] == logindName {
			if logind, _ = signal.Body[2].(string); logind != "" {
				b.scheduleAgain(d)
				d.syncSystem()
			}
		}
		if signal.Sender == logind && signal.Path == logindPath && signal.Name == "org.freedesktop.DBus.Properties.PropertiesChanged" {
			// When a shutdown is cancelled in its last seconds, logind announces only that ScheduledShutdown has changed.
			if _, reason, err := b.preparing(context.Background()); err == nil {
				d.prepareForShutdown(reason)
			}
		}
		if signal.Sender == logind && len(signal.Body) == 1 {
			active, _ := signal.Body[0].(bool)
			switch signal.Name {
			case logindManager + ".PrepareForSleep":
				d.prepareForSleep(active)
			case logindManager + ".PrepareForShutdown":
				reason := ""
				if active {
					reason = b.shutdownReason()
				}
				d.prepareForShutdown(reason)
			}
		}
		d.notify()
	}
}

func (b *systemBus) preparing(ctx context.Context) (sleep bool, shutdown string, err error) {
	active, kind, err := b.shutdownInProgress(ctx)
	if active {
		shutdown = byeReason(kind)
	}
	return sleep, shutdown, errors.Join(b.property(ctx, "PreparingForSleep", &sleep), err)
}

// shutdownInProgress returns the type that logind has begun, e.g. "reboot".
func (b *systemBus) shutdownInProgress(ctx context.Context) (active bool, kind any, err error) {
	var metadata map[string]dbus.Variant
	err = b.property(ctx, "PreparingForShutdownWithMetadata", &metadata)
	return metadata["preparing"].Value() == true, metadata["type"].Value(), err
}

// shutdownReason is for the moment when logind has just announced a shutdown.
func (b *systemBus) shutdownReason() string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, reason, err := b.preparing(ctx); err != nil {
		log.Printf("Home Assistant won't be told about a restart: %v", err)
	} else if reason != "" {
		return reason
	}
	return byeShutdown
}

func byeReason(kind any) string {
	switch kind {
	case "reboot", "kexec", "soft-reboot":
		return byeRestart
	}
	return byeShutdown
}

func (b *systemBus) delaySleep(ctx context.Context) (io.Closer, error) {
	var fd dbus.UnixFD
	err := b.logind(ctx, logindManager+".Inhibit", "sleep", "HA Computer Link", "Telling Home Assistant about it", "delay").Store(&fd)
	if err != nil {
		return nil, fmt.Errorf("logind: %w", err)
	}
	return os.NewFile(uintptr(fd), "sleep inhibitor"), nil
}

func (b *systemBus) logind(ctx context.Context, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(ctx, logindTimeout)
	defer cancel()
	return b.call(ctx, method, 0, args...)
}

func (b *systemBus) property(ctx context.Context, name string, value any) error {
	var variant dbus.Variant
	if err := b.logind(ctx, "org.freedesktop.DBus.Properties.Get", logindManager, name).Store(&variant); err != nil {
		return fmt.Errorf("logind: %w", err)
	}
	return variant.Store(value)
}

func (b *systemBus) scheduled(ctx context.Context) (*shutdownStatus, error) {
	if err := b.countdown.acquire(ctx); err != nil {
		return nil, err
	}
	defer b.countdown.release()
	var shutdown struct {
		Type string
		Usec uint64
	}
	if err := b.property(ctx, "ScheduledShutdown", &shutdown); err != nil {
		return nil, err
	}
	switch shutdown.Type {
	case "suspend", "hibernate", "hybrid-sleep", "suspend-then-hibernate", "sleep":
		// While the computer is going to sleep, logind shows that instead of the countdown. A program that
		// asks for sleep drops the countdown, and logind then shows the sleep for good. After others,
		// e.g. a closed lid, the countdown is there again.
		var sleep bool
		if err := b.property(ctx, "PreparingForSleep", &sleep); err != nil {
			return nil, err
		}
		if own := b.own; sleep && own.agentID != "" {
			return &own, nil
		}
		if sleep {
			return nil, nil
		}
		// It may have woken up between the two reads.
		if err := b.property(ctx, "ScheduledShutdown", &shutdown); err != nil {
			return nil, err
		}
	}
	return b.withOwn(pendingShutdown(shutdown.Type, shutdown.Usec)), nil
}

// withOwn returns the countdown of this process as it was scheduled, because logind doesn't know
// the system that a restart goes into. b.countdown must be held.
func (b *systemBus) withOwn(pending *shutdownStatus) *shutdownStatus {
	own := b.own
	if pending != nil && pending.Type == own.Type && pending.At.Equal(own.At) {
		return &own
	}
	if b.begun && pending != nil && pending.Type == typeReboot {
		return &own // logind has another time after Reboot, also when that has failed
	}
	if own.agentID != "" && pending == nil && !time.Now().Before(own.At) {
		return &own // until restartAtEnd has finished with it, so that its end isn't seen without the reason
	}
	// It has ended, or someone has cancelled or replaced it.
	b.own, b.begun = shutdownStatus{}, false
	return pending
}

// pendingShutdown returns nil for anything but a power-off or a restart, e.g. a scheduled halt.
func pendingShutdown(kind string, usec uint64) *shutdownStatus {
	// logind reports dry runs without "dry-".
	switch kind {
	case typePowerOff:
	case typeReboot, "kexec", "soft-reboot":
		kind = typeReboot
	default:
		return nil
	}
	at := time.UnixMicro(int64(usec))
	if at.Year() < 2000 {
		// Already shutting down: logind then reports a monotonic or infinite time.
		return &shutdownStatus{At: time.Now(), Type: kind}
	}
	return &shutdownStatus{At: at, Type: kind, orphan: kind == typeReboot}
}

func (b *systemBus) schedule(ctx context.Context, next shutdownStatus) error {
	if err := b.countdown.acquire(ctx); err != nil {
		return err
	}
	defer b.countdown.release()
	if next.agentID != "" && b.ending.Err() != nil {
		return errStopping
	}
	if err := b.ask(ctx, next); err != nil {
		return err
	}
	b.own, b.begun = next, false
	return nil
}

// ask gives a countdown to logind. b.countdown must be held.
func (b *systemBus) ask(ctx context.Context, next shutdownStatus) error {
	kind := next.Type
	if b.dryRun || next.agentID != "" { // logind would restart into the default system
		kind = "dry-" + kind
	}
	if err := b.logind(ctx, logindManager+".ScheduleShutdown", kind, uint64(next.At.UnixMicro())).Err; err != nil {
		return b.refusal(ctx, err)
	}
	return nil
}

// refusal finds out why logind hasn't carried out a shutdown or a restart. It answers with the same
// error for an inhibitor and for a missing polkit rule.
func (b *systemBus) refusal(ctx context.Context, err error) error {
	for _, name := range []string{"BlockInhibited", "BlockWeakInhibited"} {
		var what string
		if b.property(ctx, name, &what) == nil && strings.Contains(":"+what+":", ":shutdown:") {
			return errBlocked
		}
	}
	return fmt.Errorf("logind: %w", err)
}

func (b *systemBus) cancel(ctx context.Context) error {
	if err := b.countdown.acquire(ctx); err != nil {
		return err
	}
	defer b.countdown.release()
	if err := b.logind(ctx, logindManager+".CancelScheduledShutdown").Err; err != nil {
		return fmt.Errorf("logind: %w", err)
	}
	b.own, b.begun = shutdownStatus{}, false
	return nil
}

type logindSessionInfo struct {
	ID   string
	UID  uint32
	User string
	Seat string
	Path dbus.ObjectPath
}

func (b *systemBus) listSessions(ctx context.Context) ([]logindSessionInfo, error) {
	var sessions []logindSessionInfo
	if err := b.logind(ctx, logindManager+".ListSessions").Store(&sessions); err != nil {
		return nil, fmt.Errorf("logind: %w", err)
	}
	return sessions, nil
}

func (b *systemBus) screens(ctx context.Context) ([]screen, error) {
	sessions, err := b.listSessions(ctx)
	if err != nil {
		return nil, err
	}
	var screens []screen
	for _, s := range sessions {
		if s.Seat == "" {
			continue
		}
		properties, err := b.sessionProps(ctx, s.Path)
		if sessionGone(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("logind: %w", err)
		}
		if isScreen(properties) {
			locked, _ := properties["LockedHint"].Value().(bool)
			screens = append(screens, screen{s.ID, userOf(s.UID), properties["Active"].Value() == true, locked})
		}
	}
	return screens, nil
}

// otherUserSessions tells whether another user has a login session in logind, matching logind's
// own multiple-sessions check (Class == "user", excluding greeter, background, manager and closing).
func (b *systemBus) otherUserSessions(ctx context.Context, uid uint32) (bool, error) {
	sessions, err := b.listSessions(ctx)
	if err != nil {
		return false, err
	}
	for _, s := range sessions {
		if s.UID == uid {
			continue
		}
		properties, err := b.sessionProps(ctx, s.Path)
		if sessionGone(err) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("logind: %w", err)
		}
		if properties["Class"].Value() == "user" && properties["State"].Value() != "closing" {
			return true, nil
		}
	}
	return false, nil
}

func (b *systemBus) session(ctx context.Context, path dbus.ObjectPath) (properties map[string]dbus.Variant, err error) {
	ctx, cancel := context.WithTimeout(ctx, logindTimeout)
	defer cancel()
	err = b.conn.Object(logindName, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, logindSession).Store(&properties)
	return properties, err
}

// isScreen leaves out text terminals, the login screen, remote sessions and those being closed.
func isScreen(session map[string]dbus.Variant) bool {
	switch session["Type"].Value() {
	case "x11", "wayland", "mir":
		return session["CanLock"].Value() == true && session["Remote"].Value() == false && session["State"].Value() != "closing"
	}
	return false
}

// sessionGone tells whether the session ended after it had been listed.
func sessionGone(err error) bool {
	var failure dbus.Error
	return errors.As(err, &failure) &&
		(failure.Name == "org.freedesktop.DBus.Error.UnknownObject" || failure.Name == "org.freedesktop.login1.NoSuchSession")
}

func (b *systemBus) lockScreen(ctx context.Context, id string) error {
	return b.askSession(ctx, "LockSession", id)
}

func (b *systemBus) unlockScreen(ctx context.Context, id string) error {
	return b.askSession(ctx, "UnlockSession", id)
}

func (b *systemBus) askSession(ctx context.Context, method, id string) error {
	if err := b.logind(ctx, logindManager+"."+method, id).Err; err != nil && !sessionGone(err) {
		return fmt.Errorf("logind: %w", err)
	}
	return nil
}

func (b *systemBus) authorize(ctx context.Context, conn net.Conn, to access) (bool, error) {
	uid, pidfd, err := peerProcess(conn)
	if err != nil {
		return false, err
	}
	defer syscall.Close(pidfd)
	action, flags := polkitAction, allowUserPrompt
	switch to {
	case pairingAdministrator:
		action = polkitPairAction
	case localCancel:
		action, flags = polkitCancelAction, 0
	case localRestart:
		other, err := b.otherUserSessions(ctx, uid)
		if err != nil {
			return false, err
		}
		action, flags = polkitRestartIntoAction, 0
		if other {
			action = polkitRestartIntoMultipleAction
		}
	}
	return b.polkitCheck(ctx, uid, pidfd, action, flags)
}

func (b *systemBus) checkPolkit(ctx context.Context, uid uint32, pidfd int, action string, flags uint32) (bool, error) {
	authority := b.conn.Object("org.freedesktop.PolicyKit1", "/org/freedesktop/PolicyKit1/Authority")
	subject := struct {
		Kind    string
		Details map[string]dbus.Variant
	}{"unix-process", map[string]dbus.Variant{
		"pidfd": dbus.MakeVariant(dbus.UnixFD(pidfd)),
		"uid":   dbus.MakeVariant(int32(uid)),
	}}
	cancellationID := strconv.FormatUint(b.polkitCalls.Add(1), 10)

	var result struct {
		Authorized, Challenge bool
		Details               map[string]string
	}
	err := authority.CallWithContext(ctx, polkitAuthority+".CheckAuthorization", 0,
		subject, action, map[string]string{}, flags, cancellationID).Store(&result)
	if ctx.Err() != nil {
		if flags&allowUserPrompt != 0 {
			// The client is gone, so take its password prompt away.
			authority.Call(polkitAuthority+".CancelCheckAuthorization", dbus.FlagNoReplyExpected, cancellationID)
		}
		return false, ctx.Err()
	}
	if err != nil {
		return false, fmt.Errorf("polkit: %w", err)
	}
	return result.Authorized, nil
}
