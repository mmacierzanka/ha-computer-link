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
	errBlocked         = &problem{"blocked", "Another program is blocking shutdown"}
	errNoSession       = &problem{"no_session", "There is no graphical session to lock"}
	errLockUnconfirmed = &problem{"lock_unconfirmed", "The desktop didn't confirm that the screen is locked"}
)

// screen is a graphical session of a user on this computer.
type screen struct {
	id     string
	locked bool
}

// system is what the daemon needs from logind and polkit.
type system interface {
	// scheduled returns the time of the pending power-off, zero when there is none.
	scheduled(ctx context.Context) (time.Time, error)
	// schedule returns errBlocked when an inhibitor blocks shutdown.
	schedule(ctx context.Context, at time.Time) error
	cancel(ctx context.Context) error
	screens(ctx context.Context) ([]screen, error)
	// lockScreen only asks the desktop to lock, which then reports it as locked.
	lockScreen(ctx context.Context, id string) error
	// authorize blocks while the user behind the process types the password.
	authorize(ctx context.Context, uid uint32, pidfd int) (bool, error)
	// preparing tells whether the computer is going to sleep and whether it is shutting down.
	preparing(ctx context.Context) (sleep, shutdown bool, err error)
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
				d.prepareForShutdown(active)
			}
		}
		d.notify()
	}
	return errors.New("lost the connection to the system bus")
}

func (b *systemBus) preparing(ctx context.Context) (sleep, shutdown bool, err error) {
	err = errors.Join(b.property(ctx, "PreparingForSleep", &sleep), b.property(ctx, "PreparingForShutdown", &shutdown))
	return sleep, shutdown, err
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

func (b *systemBus) scheduled(ctx context.Context) (time.Time, error) {
	var shutdown struct {
		Type string
		Usec uint64
	}
	if err := b.property(ctx, "ScheduledShutdown", &shutdown); err != nil {
		return time.Time{}, err
	}
	return powerOffTime(shutdown.Type, shutdown.Usec), nil
}

// powerOffTime returns zero for anything but a power-off, e.g. a scheduled reboot.
func powerOffTime(kind string, usec uint64) time.Time {
	// logind reports dry runs as "poweroff" too.
	if kind != "poweroff" {
		return time.Time{}
	}
	at := time.UnixMicro(int64(usec))
	if at.Year() < 2000 {
		// Already powering off: logind then reports a monotonic or infinite time.
		return time.Now()
	}
	return at
}

func (b *systemBus) schedule(ctx context.Context, at time.Time) error {
	kind := "poweroff"
	if b.dryRun {
		kind = "dry-poweroff"
	}
	err := b.logind(ctx, logindManager+".ScheduleShutdown", kind, uint64(at.UnixMicro())).Err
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
			screens = append(screens, screen{s.ID, locked})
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
	if err := b.logind(ctx, logindManager+".LockSession", id).Err; err != nil && !sessionGone(err) {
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
