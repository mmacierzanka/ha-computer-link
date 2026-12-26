package daemon

import (
	"math"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestPendingShutdown(t *testing.T) {
	at := time.Date(2026, 12, 22, 20, 15, 30, 0, time.UTC)
	for kind, want := range map[string]string{
		"poweroff": typePowerOff, "reboot": typeReboot, "kexec": typeReboot, "soft-reboot": typeReboot,
	} {
		if got := pendingShutdown(kind, uint64(at.UnixMicro())); got == nil || !got.At.Equal(at) || got.Type != want {
			t.Errorf("%s: %+v", kind, got)
		}
	}
	for _, kind := range []string{"", "halt", "suspend"} {
		if got := pendingShutdown(kind, uint64(at.UnixMicro())); got != nil {
			t.Errorf("%q: %+v", kind, got)
		}
	}
	for _, usec := range []uint64{0, 5_000_000, math.MaxUint64} {
		if got := pendingShutdown("reboot", usec); time.Since(got.At).Abs() > time.Minute || got.orphan {
			t.Errorf("restarting with time %d: %+v", usec, got)
		}
	}
	if !pendingShutdown("reboot", uint64(at.UnixMicro())).orphan || pendingShutdown("poweroff", uint64(at.UnixMicro())).orphan {
		t.Error("only a restart may be left by a crash")
	}
}

func TestByeReason(t *testing.T) {
	for kind, want := range map[any]string{
		"reboot": byeRestart, "kexec": byeRestart, "soft-reboot": byeRestart,
		"poweroff": byeShutdown, "halt": byeShutdown, "": byeShutdown, nil: byeShutdown,
	} {
		if got := byeReason(kind); got != want {
			t.Errorf("%v: %q", kind, got)
		}
	}
}

func TestIsScreen(t *testing.T) {
	for name, tc := range map[string]struct {
		change map[string]any
		want   bool
	}{
		"wayland":             {nil, true},
		"x11, in background":  {map[string]any{"Type": "x11", "State": "online"}, true},
		"text terminal":       {map[string]any{"Type": "tty"}, false},
		"login screen":        {map[string]any{"CanLock": false}, false},
		"remote":              {map[string]any{"Remote": true}, false},
		"after logging out":   {map[string]any{"State": "closing"}, false},
		"unexpected property": {map[string]any{"CanLock": "yes"}, false},
	} {
		session := map[string]dbus.Variant{
			"Type": dbus.MakeVariant("wayland"), "State": dbus.MakeVariant("active"),
			"CanLock": dbus.MakeVariant(true), "Remote": dbus.MakeVariant(false),
		}
		for property, value := range tc.change {
			session[property] = dbus.MakeVariant(value)
		}
		if got := isScreen(session); got != tc.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

func TestRestartIntoKeepsItsSystem(t *testing.T) {
	at := time.Now().Add(time.Minute).Truncate(time.Second)
	name := "Windows"
	next := shutdownStatus{At: at, Type: typeReboot, System: &name, agentID: windowsID}
	for name, tc := range map[string]struct {
		pending *shutdownStatus
		same    bool
	}{
		"the same":     {&shutdownStatus{At: at.UTC(), Type: typeReboot}, true},
		"another time": {&shutdownStatus{At: at.Add(time.Second), Type: typeReboot}, false},
		"another type": {&shutdownStatus{At: at, Type: typePowerOff}, false},
		"cancelled":    {nil, false},
	} {
		b := &systemBus{own: next}
		if got := b.withOwn(tc.pending); tc.same && (got == nil || *got != next) || !tc.same && got != tc.pending {
			t.Errorf("%s: %+v", name, got)
		}
		if forgotten := b.own == (shutdownStatus{}); forgotten == tc.same {
			t.Errorf("%s: still known %+v", name, b.own)
		}
	}
}
