package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func restartInto(agentID string) string {
	return fmt.Sprintf(`{"type": "command", "id": 1, "action": "restart_into", "agent_id": %q}`, agentID)
}

func (f *fixture) shutdownSystem() any {
	f.t.Helper()
	_, body := f.local("GET", "/v1/status", "")
	shutdown, _ := body["shutdown"].(map[string]any)
	return shutdown["system"]
}

func TestRestartInto(t *testing.T) {
	f, c, v := chosenFixture(t)
	for name, agentID := range map[string]string{"empty": "", "nothing chosen": linuxID, "unknown": unknownID, "this one": f.agentID} {
		c.send(restartInto(agentID))
		if c.result(1, "no_boot_entry"); !f.system.pending().IsZero() {
			t.Errorf("%s: scheduled", name)
		}
	}
	countdown := func(what string, want any) time.Time {
		t.Helper()
		shutdown, _ := c.receive("status")["shutdown"].(map[string]any)
		c.result(1, nil)
		at := f.system.pending()
		// Home Assistant doesn't need the system here.
		if !maps.Equal(shutdown, map[string]any{"type": "reboot", "at": at.Format(time.RFC3339)}) || f.shutdownSystem() != want {
			t.Errorf("%s: %v into %v, want %v", what, shutdown, f.shutdownSystem(), want)
		}
		return at
	}
	const restart = `{"type": "command", "id": 1, "action": "restart"}`
	c.send(restart)
	countdown("a plain restart", nil)
	earlier := time.Now().Add(3 * time.Second).Truncate(time.Second)
	f.system.set(func() { f.system.at = earlier })
	f.notify()
	c.receive("status")
	c.send(restartInto(windowsID))
	if at := countdown("instead of a plain restart", "Windows"); !at.After(earlier) {
		t.Error("the countdown didn't start again")
	}
	c.send(restartInto(windowsID))
	c.result(1, nil) // nothing has changed
	c.send(restartInto(linuxID))
	c.result(1, "no_boot_entry")
	if got := f.shutdownSystem(); got != "Windows" {
		t.Errorf("a refused command changed the countdown to %v", got)
	}

	f.local("PATCH", "/v1/settings", fmt.Sprintf(`{"boot_entries": {%q: %q, %q: %q}}`, windowsID, entryID(t, 1), linuxID, entryID(t, 0)))
	c.receive("status")
	f.system.set(func() { f.system.at = earlier })
	f.notify()
	c.receive("status")
	c.send(restartInto(linuxID))
	countdown("into another system", "Linux")
	f.system.set(func() { f.system.at = earlier })
	f.notify()
	c.receive("status")
	c.send(restart)
	countdown("a plain restart again", nil)
	c.send(`{"type": "command", "id": 1, "action": "cancel_shutdown"}`)
	c.receive("status")
	c.result(1, nil)

	// The entry disappears without the agent noticing.
	v.write("Boot0001", nil)
	c.send(restartInto(windowsID))
	if s := c.receive("status"); s["shutdown"] != nil || !reflect.DeepEqual(s["restart_targets"], []any{linuxID}) {
		t.Errorf("without the entry: %v", s)
	}
	c.result(1, "no_boot_entry")
	v.write("Boot0001", newMadeUpVariables()["Boot0001"])
	c.send(helloWith(`[]`))
	if s := c.receive("status"); len(s["restart_targets"].([]any)) != 2 {
		t.Errorf("the entry is back, noticed at hello: %v", s)
	}
	c.send(restartInto(windowsID)) // no longer in the systems
	c.result(1, "no_boot_entry")

	c.send(helloWith("[" + systemJSON(windowsID, "", "null") + "]"))
	c.send(restartInto(windowsID))
	countdown("a system without a name isn't a plain restart", "")
}

func TestRestartWithoutCertainEndIsScheduledAgain(t *testing.T) {
	f := newFixture(t)
	at := time.Now().Add(5 * time.Second)
	f.system.at, f.system.kind, f.system.into = at, typeReboot, shutdownStatus{orphan: true}
	if err := f.scheduleShutdown(context.Background(), shutdownStatus{Type: typeReboot}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if f.system.into.orphan || !f.system.at.Equal(at) {
		t.Errorf("scheduled %+v, want the same time %s", f.system.into, at)
	}
}

func TestEndOfCountdown(t *testing.T) {
	refused := &problem{"blocked", "Refused"}
	for name, tc := range map[string]struct {
		change  func(f *fixture, v *fakeVariables)
		restart error
		want    error
		calls   int
	}{
		"success":     {func(*fixture, *fakeVariables) {}, nil, nil, 1},
		"refused":     {func(*fixture, *fakeVariables) {}, refused, refused, 1},
		"entry gone":  {func(_ *fixture, v *fakeVariables) { v.store("Boot0001", nil) }, nil, errNoBootEntry, 0},
		"choice gone": {func(f *fixture, _ *fakeVariables) { f.choices = choices{} }, nil, errNoBootEntry, 0},
		"no UEFI":     {func(f *fixture, _ *fakeVariables) { f.variables = nil }, nil, errNoBootEntry, 0},
	} {
		f := newFixture(t)
		v := f.withBootEntries()
		v.store("BootNext", []byte{9, 0})
		f.choices = choices{windowsID: entryID(t, 1)}
		tc.change(f, v)
		calls := 0
		undo, err := f.restartInto(context.Background(), windowsID,
			func(id string) (func(), error) { return setBootNext(v, id) },
			func() error {
				calls++
				if got := v.content["BootNext"]; !slices.Equal(got, []byte{1, 0}) {
					t.Errorf("%s: restarted with % x", name, got)
				}
				return tc.restart
			})
		if err != tc.want || calls != tc.calls || (undo == nil) != (err != nil) {
			t.Errorf("%s: %v after %d calls, want %v after %d", name, err, calls, tc.want, tc.calls)
		}
		if undo != nil {
			undo() // the restart hasn't come
		}
		if got := v.content["BootNext"]; !slices.Equal(got, []byte{9, 0}) {
			t.Errorf("%s: left % x", name, got)
		}
	}

	// The present choice counts, and a failure to write stops everything.
	f := newFixture(t)
	f.withBootEntries()
	f.choices = choices{windowsID: entryID(t, 0)}
	broken := errors.New("broken")
	_, err := f.restartInto(context.Background(), windowsID, func(id string) (func(), error) {
		if id != entryID(t, 0) {
			t.Errorf("entry %s", id)
		}
		return nil, broken
	}, func() error { t.Error("restarted"); return nil })
	if err != broken {
		t.Error(err)
	}
}

func TestRestartFailureIsReported(t *testing.T) {
	f, c, _ := chosenFixture(t)
	end := func(err error, code, message string) {
		t.Helper()
		c.send(restartInto(windowsID))
		if s := c.receive("status"); s["shutdown"] == nil || s["restart_into_error"] != nil {
			t.Errorf("scheduled: %v", s)
		}
		c.result(1, nil)
		f.system.set(func() {
			next := f.system.into
			f.restartFailed(next, err)
			f.system.at = time.Time{}
		})
		f.notify()
		s := c.receive("status")
		if s["shutdown"] != nil { // seen before the countdown has disappeared
			s = c.receive("status")
		}
		if want := map[string]any{"agent_id": windowsID, "code": code, "message": message}; s["shutdown"] != nil || !reflect.DeepEqual(s["restart_into_error"], want) {
			t.Errorf("%v, want %v", s, want)
		}
		_, body := f.local("GET", "/v1/status", "")
		if want := map[string]any{"system": "Windows", "code": code, "message": message}; !reflect.DeepEqual(body["restart_into_error"], want) {
			t.Errorf("%v, want %v", body, want)
		}
	}
	end(bootNextFailed(errors.New("read-only")), "boot_next_failed", "BootNext couldn't be written: read-only")
	end(errors.New("two\nlines "+strings.Repeat("x", 300)), "internal", "two lines "+strings.Repeat("x", 190))

	f.system.set(func() { f.system.blocked = true })
	c.send(`{"type": "command", "id": 1, "action": "shutdown"}`)
	c.result(1, "blocked") // nothing scheduled, so the reason stays
	f.system.set(func() { f.system.blocked = false })
	c.send(`{"type": "command", "id": 1, "action": "shutdown"}`)
	if s := c.receive("status"); s["restart_into_error"] != nil {
		t.Errorf("after another countdown: %v", s)
	}
}
