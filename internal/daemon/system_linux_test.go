package daemon

import (
	"context"
	"errors"
	"math"
	"net"
	"os"
	"strings"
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

func TestAuthorizeRestartLinux(t *testing.T) {
	ownUID := uint32(os.Getuid())
	otherUID := ownUID + 1
	l, dial := listenTest(t)
	defer l.Close()

	makePair := func(t *testing.T) (net.Conn, net.Conn) {
		t.Helper()
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := l.Accept()
			if err == nil {
				accepted <- c
			}
		}()
		client, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		return <-accepted, client
	}

	for name, tc := range map[string]struct {
		sessions     []logindSessionInfo
		props        map[dbus.ObjectPath]map[string]dbus.Variant
		propErr      map[dbus.ObjectPath]error
		listErr      error
		polkitAllow  bool
		polkitErr    error
		wantAction   string
		wantOK       bool
		wantErr      bool
		expectPolkit bool
	}{
		"single user": {
			sessions: []logindSessionInfo{
				{ID: "1", UID: ownUID, Seat: "seat0", Path: "/s/1"},
				{ID: "2", UID: ownUID, Seat: "", Path: "/s/2"},
			},
			polkitAllow:  true,
			wantAction:   polkitRestartIntoAction,
			wantOK:       true,
			expectPolkit: true,
		},
		"greeter and background and closing of other users ignored": {
			sessions: []logindSessionInfo{
				{ID: "1", UID: ownUID, Seat: "seat0", Path: "/s/1"},
				{ID: "2", UID: otherUID, Seat: "seat0", Path: "/s/2"},
				{ID: "3", UID: otherUID + 1, Seat: "", Path: "/s/3"},
				{ID: "4", UID: otherUID + 2, Seat: "seat0", Path: "/s/4"},
				{ID: "5", UID: otherUID + 3, Seat: "", Path: "/s/5"},
			},
			props: map[dbus.ObjectPath]map[string]dbus.Variant{
				"/s/2": {"Class": dbus.MakeVariant("greeter"), "State": dbus.MakeVariant("active")},
				"/s/3": {"Class": dbus.MakeVariant("background"), "State": dbus.MakeVariant("active")},
				"/s/4": {"Class": dbus.MakeVariant("user"), "State": dbus.MakeVariant("closing")},
			},
			propErr: map[dbus.ObjectPath]error{
				"/s/5": dbus.Error{Name: "org.freedesktop.login1.NoSuchSession"},
			},
			polkitAllow:  true,
			wantAction:   polkitRestartIntoAction,
			wantOK:       true,
			expectPolkit: true,
		},
		"other user desktop session": {
			sessions: []logindSessionInfo{
				{ID: "1", UID: ownUID, Seat: "seat0", Path: "/s/1"},
				{ID: "2", UID: otherUID, Seat: "seat0", Path: "/s/2"},
			},
			props: map[dbus.ObjectPath]map[string]dbus.Variant{
				"/s/2": {"Class": dbus.MakeVariant("user"), "State": dbus.MakeVariant("online")},
			},
			polkitAllow:  false,
			wantAction:   polkitRestartIntoMultipleAction,
			wantOK:       false,
			expectPolkit: true,
		},
		"other user ssh session without seat": {
			sessions: []logindSessionInfo{
				{ID: "1", UID: ownUID, Seat: "seat0", Path: "/s/1"},
				{ID: "2", UID: otherUID, Seat: "", Path: "/s/2"},
			},
			props: map[dbus.ObjectPath]map[string]dbus.Variant{
				"/s/2": {"Class": dbus.MakeVariant("user"), "State": dbus.MakeVariant("active")},
			},
			polkitAllow:  false,
			wantAction:   polkitRestartIntoMultipleAction,
			wantOK:       false,
			expectPolkit: true,
		},
		"polkit refused single user": {
			sessions:     []logindSessionInfo{{ID: "1", UID: ownUID, Seat: "", Path: "/s/1"}},
			polkitAllow:  false,
			wantAction:   polkitRestartIntoAction,
			wantOK:       false,
			expectPolkit: true,
		},
		"polkit error": {
			sessions:     []logindSessionInfo{{ID: "1", UID: ownUID, Seat: "seat0", Path: "/s/1"}},
			polkitErr:    errors.New("polkit down"),
			wantAction:   polkitRestartIntoAction,
			wantErr:      true,
			expectPolkit: true,
		},
		"logind error": {
			listErr:      errors.New("logind down"),
			wantErr:      true,
			expectPolkit: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, cli := makePair(t)
			defer srv.Close()
			defer cli.Close()
			b := newSystemBus(func(_ context.Context, method string, _ dbus.Flags, _ ...any) *dbus.Call {
				if method != logindManager+".ListSessions" {
					t.Fatalf("unexpected method %s", method)
				}
				if tc.listErr != nil {
					return &dbus.Call{Err: tc.listErr}
				}
				return &dbus.Call{Body: []any{tc.sessions}}
			}, false)
			b.sessionProps = func(_ context.Context, path dbus.ObjectPath) (map[string]dbus.Variant, error) {
				if err := tc.propErr[path]; err != nil {
					return nil, err
				}
				return tc.props[path], nil
			}
			var gotAction string
			var gotFlags uint32
			polkitCalled := false
			b.polkitCheck = func(_ context.Context, uid uint32, pidfd int, action string, flags uint32) (bool, error) {
				polkitCalled = true
				if uid != ownUID || pidfd < 0 {
					t.Errorf("bad peer uid=%d pidfd=%d", uid, pidfd)
				}
				gotAction, gotFlags = action, flags
				return tc.polkitAllow, tc.polkitErr
			}

			ok, err := b.authorize(context.Background(), srv, localRestart)
			if (err != nil) != tc.wantErr || ok != tc.wantOK {
				t.Errorf("got (%t, %v), want (%t, err=%t)", ok, err, tc.wantOK, tc.wantErr)
			}
			if polkitCalled != tc.expectPolkit {
				t.Errorf("polkitCalled=%t, want %t", polkitCalled, tc.expectPolkit)
			}
			if polkitCalled && (gotAction != tc.wantAction || gotFlags != 0) {
				t.Errorf("polkit(%q, %d), want (%q, 0)", gotAction, gotFlags, tc.wantAction)
			}
		})
	}
}

func TestPolkitActions(t *testing.T) {
	policy, err := os.ReadFile("../../packaging/polkit/io.github.mmacierzanka.ha-computer-link.policy")
	if err != nil {
		t.Fatal(err)
	}
	l, dial := listenTest(t)
	defer l.Close()
	client, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	caller, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer caller.Close()
	for to, want := range map[access]struct {
		action   string
		flags    uint32
		defaults [3]string // any, inactive, active
	}{
		administrator:        {polkitAction, allowUserPrompt, [3]string{"auth_admin", "auth_admin", "auth_admin_keep"}},
		pairingAdministrator: {polkitPairAction, allowUserPrompt, [3]string{"auth_admin", "auth_admin", "auth_admin_keep"}},
		// The sessions of other users don't matter, so logind isn't even asked.
		localCancel: {polkitCancelAction, 0, [3]string{"no", "no", "yes"}},
	} {
		b := newSystemBus(func(_ context.Context, method string, _ dbus.Flags, _ ...any) *dbus.Call {
			t.Errorf("%s: called %s", want.action, method)
			return &dbus.Call{Err: errors.New("unexpected")}
		}, false)
		for _, allowed := range []bool{true, false} {
			b.polkitCheck = func(_ context.Context, _ uint32, _ int, action string, flags uint32) (bool, error) {
				if action != want.action || flags != want.flags {
					t.Errorf("polkit(%q, %d), want (%q, %d)", action, flags, want.action, want.flags)
				}
				return allowed, nil
			}
			if ok, err := b.authorize(context.Background(), caller, to); err != nil || ok != allowed {
				t.Errorf("%s: %t, %v", want.action, ok, err)
			}
		}
		_, action, _ := strings.Cut(string(policy), `<action id="`+want.action+`">`)
		action, _, _ = strings.Cut(action, "</action>")
		for i, name := range []string{"any", "inactive", "active"} {
			if line := "<allow_" + name + ">" + want.defaults[i] + "</allow_" + name + ">"; !strings.Contains(action, line) {
				t.Errorf("%s: no %s in the policy", want.action, line)
			}
		}
	}
}
