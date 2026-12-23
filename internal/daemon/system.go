package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	logindName    = "org.freedesktop.login1"
	logindPath    = dbus.ObjectPath("/org/freedesktop/login1")
	logindManager = "org.freedesktop.login1.Manager"
	logindSession = "org.freedesktop.login1.Session"
	logindTimeout = 5 * time.Second

	polkitAuthority = "org.freedesktop.PolicyKit1.Authority"
	polkitAction    = "io.github.mmacierzanka.ha-computer-link.configure"
	allowUserPrompt = uint32(1)
)

var (
	errBlocked           = &problem{"blocked", "Another program is blocking shutdown and restart"}
	errNoSession         = &problem{"no_session", "There is no graphical session to lock"}
	errLockUnconfirmed   = &problem{"lock_unconfirmed", "The desktop didn't confirm that the screen is locked"}
	errUnlockNotAllowed  = &problem{"unlock_not_allowed", "Unlocking isn't turned on on this computer, or the connection isn't encrypted"}
	errNoActiveSession   = &problem{"no_session", "The screen shows no graphical session of a user"}
	errUnlockUnconfirmed = &problem{"unlock_unconfirmed", "The desktop didn't confirm that the screen is unlocked"}
)

// screen is a graphical session of a user on this computer.
type screen struct {
	id     string
	uid    uint32
	active bool // the one that its seat shows
	locked bool
}

// system is what the daemon needs from logind and polkit.
type system interface {
	// scheduled returns the pending power-off or restart, nil when there is none.
	scheduled(ctx context.Context) (*shutdownStatus, error)
	// schedule replaces what is pending. It returns errBlocked when an inhibitor blocks shutdown.
	schedule(ctx context.Context, next shutdownStatus) error
	cancel(ctx context.Context) error
	screens(ctx context.Context) ([]screen, error)
	// lockScreen only asks the desktop to lock, which then reports it as locked.
	lockScreen(ctx context.Context, id string) error
	// unlockScreen is the same for unlocking.
	unlockScreen(ctx context.Context, id string) error
	// authorize blocks while the user behind the process types the password.
	authorize(ctx context.Context, uid uint32, pidfd int) (bool, error)
	// preparing tells whether the computer is going to sleep, and the reason for the bye
	// when it is shutting down.
	preparing(ctx context.Context) (sleep bool, shutdown string, err error)
	// delaySleep makes sleep wait until the returned lock is closed.
	delaySleep(ctx context.Context) (io.Closer, error)
}

type systemBus struct {
	conn        *dbus.Conn
	dryRun      bool
	polkitCalls atomic.Uint64
}

// watch tells the daemon what happens in logind, and returns when the bus connection is lost.
func (b *systemBus) watch(d *daemon) error {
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
	d.syncLogind()
	for signal := range signals {
		// Any local user can send this service a signal with any name, but not with any sender.
		if signal.Name == "org.freedesktop.DBus.NameOwnerChanged" && signal.Sender == "org.freedesktop.DBus" &&
			len(signal.Body) == 3 && signal.Body[0] == logindName {
			if logind, _ = signal.Body[2].(string); logind != "" {
				d.syncLogind()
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
	return errors.New("lost the connection to the system bus")
}

func (b *systemBus) preparing(ctx context.Context) (sleep bool, shutdown string, err error) {
	var metadata map[string]dbus.Variant
	err = errors.Join(b.property(ctx, "PreparingForSleep", &sleep), b.property(ctx, "PreparingForShutdownWithMetadata", &metadata))
	if metadata["preparing"].Value() == true {
		shutdown = byeReason(metadata["type"].Value())
	}
	return sleep, shutdown, err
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
	return b.conn.Object(logindName, logindPath).CallWithContext(ctx, method, 0, args...)
}

func (b *systemBus) property(ctx context.Context, name string, value any) error {
	var variant dbus.Variant
	if err := b.logind(ctx, "org.freedesktop.DBus.Properties.Get", logindManager, name).Store(&variant); err != nil {
		return fmt.Errorf("logind: %w", err)
	}
	return variant.Store(value)
}

func (b *systemBus) scheduled(ctx context.Context) (*shutdownStatus, error) {
	var shutdown struct {
		Type string
		Usec uint64
	}
	if err := b.property(ctx, "ScheduledShutdown", &shutdown); err != nil {
		return nil, err
	}
	return pendingShutdown(shutdown.Type, shutdown.Usec), nil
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
		at = time.Now()
	}
	return &shutdownStatus{at, kind}
}

func (b *systemBus) schedule(ctx context.Context, next shutdownStatus) error {
	kind := next.Type
	if b.dryRun {
		kind = "dry-" + kind
	}
	err := b.logind(ctx, logindManager+".ScheduleShutdown", kind, uint64(next.At.UnixMicro())).Err
	if err == nil {
		return nil
	}
	// logind answers with the same error for an inhibitor and for a missing polkit rule.
	for _, name := range []string{"BlockInhibited", "BlockWeakInhibited"} {
		var what string
		if b.property(ctx, name, &what) == nil && strings.Contains(":"+what+":", ":shutdown:") {
			return errBlocked
		}
	}
	return fmt.Errorf("logind: %w", err)
}

func (b *systemBus) cancel(ctx context.Context) error {
	if err := b.logind(ctx, logindManager+".CancelScheduledShutdown").Err; err != nil {
		return fmt.Errorf("logind: %w", err)
	}
	return nil
}

func (b *systemBus) screens(ctx context.Context) ([]screen, error) {
	var sessions []struct {
		ID   string
		UID  uint32
		User string
		Seat string
		Path dbus.ObjectPath
	}
	if err := b.logind(ctx, logindManager+".ListSessions").Store(&sessions); err != nil {
		return nil, fmt.Errorf("logind: %w", err)
	}
	var screens []screen
	for _, s := range sessions {
		if s.Seat == "" {
			continue
		}
		properties, err := b.session(ctx, s.Path)
		if sessionGone(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("logind: %w", err)
		}
		if isScreen(properties) {
			locked, _ := properties["LockedHint"].Value().(bool)
			screens = append(screens, screen{s.ID, s.UID, properties["Active"].Value() == true, locked})
		}
	}
	return screens, nil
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

func (b *systemBus) authorize(ctx context.Context, uid uint32, pidfd int) (bool, error) {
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
		subject, polkitAction, map[string]string{}, allowUserPrompt, cancellationID).Store(&result)
	if ctx.Err() != nil {
		// The client is gone, so take its password prompt away.
		authority.Call(polkitAuthority+".CancelCheckAuthorization", dbus.FlagNoReplyExpected, cancellationID)
		return false, ctx.Err()
	}
	if err != nil {
		return false, fmt.Errorf("polkit: %w", err)
	}
	return result.Authorized, nil
}
