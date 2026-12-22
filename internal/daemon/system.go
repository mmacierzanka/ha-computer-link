package daemon

import (
	"context"
	"errors"
	"fmt"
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
	logindTimeout = 5 * time.Second

	polkitAuthority = "org.freedesktop.PolicyKit1.Authority"
	polkitAction    = "io.github.mmacierzanka.ha-computer-link.configure"
	allowUserPrompt = uint32(1)
)

var errBlocked = errors.New("another program is blocking shutdown")

// system is what the daemon needs from logind and polkit.
type system interface {
	// scheduled returns the time of the pending power-off, zero when there is none.
	scheduled(ctx context.Context) (time.Time, error)
	// schedule returns errBlocked when an inhibitor blocks shutdown.
	schedule(ctx context.Context, at time.Time) error
	cancel(ctx context.Context) error
	// authorize blocks while the user behind the process types the password.
	authorize(ctx context.Context, uid uint32, pidfd int) (bool, error)
}

type systemBus struct {
	conn        *dbus.Conn
	dryRun      bool
	polkitCalls atomic.Uint64
}

// watch calls changed whenever the scheduled shutdown may have changed, and
// returns when the bus connection is lost.
func (b *systemBus) watch(changed func()) error {
	signals := make(chan *dbus.Signal, 16)
	b.conn.Signal(signals)
	err := errors.Join(
		b.conn.AddMatchSignal(
			dbus.WithMatchSender(logindName),
			dbus.WithMatchObjectPath(logindPath),
			dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
			dbus.WithMatchMember("PropertiesChanged"),
			dbus.WithMatchArg(0, logindManager)),
		b.conn.AddMatchSignal(
			dbus.WithMatchSender("org.freedesktop.DBus"),
			dbus.WithMatchMember("NameOwnerChanged"),
			dbus.WithMatchArg(0, logindName)))
	if err != nil {
		return err
	}
	for range signals {
		changed()
	}
	return errors.New("lost the connection to the system bus")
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
