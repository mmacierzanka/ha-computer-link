package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	windowsID = strings.Repeat("a", 64)
	linuxID   = strings.Repeat("b", 64)
	unknownID = strings.Repeat("c", 64)
)

func helloWith(systems string) string {
	return `{"type": "hello", "version": "0.6.0", "device_path": null, "systems": ` + systems + `}`
}

// systemJSON takes bootEntry as JSON.
func systemJSON(agentID, name, bootEntry string) string {
	return fmt.Sprintf(`{"agent_id": %q, "name": %q, "boot_entry": %s}`, agentID, name, bootEntry)
}

func parseHello(t *testing.T, text string) ([]otherSystem, error) {
	t.Helper()
	var message map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &message); err != nil {
		t.Fatal(err)
	}
	return parseSystems(message, unknownID)
}

func TestParseSystems(t *testing.T) {
	if systems, err := parseHello(t, helloMessage); systems != nil || err != nil {
		t.Errorf("an older integration: %v, %v", systems, err)
	}
	if systems, err := parseHello(t, helloWith(`[]`)); systems == nil || len(systems) != 0 || err != nil {
		t.Errorf("no other system: %v, %v", systems, err)
	}
	entry := strings.Repeat("1", 64)
	systems, err := parseHello(t, helloWith("["+strings.Join([]string{
		systemJSON(windowsID, "Windows"+strings.Repeat("ż", 200), `"`+entry+`"`),
		systemJSON(strings.ToUpper(windowsID), "Upper case", "null"),
		systemJSON("../../etc", "A path", "null"),
		systemJSON("", "Empty", "null"),
		systemJSON(unknownID, "This one", "null"),
		systemJSON(windowsID, "Again", "null"),
		systemJSON(linuxID, "Linux", `"`+entry[1:]+`g"`),
	}, ",")+"]"))
	want := []otherSystem{{windowsID, "Windows" + strings.Repeat("ż", 93), entry}, {linuxID, "Linux", ""}}
	if err != nil || !slices.Equal(systems, want) {
		t.Errorf("%q, %v", systems, err)
	}
	systems, err = parseHello(t, helloWith(`[{"agent_id": "`+windowsID+`", "name": "a\u0000\nb\u009f\u2028"}, {"agent_id": "`+linuxID+`", "name": "", "boot_entry": 7}]`))
	if err != nil || !slices.Equal(systems, []otherSystem{{windowsID, "ab\u2028", ""}, {linuxID, "", ""}}) {
		t.Errorf("%q, %v", systems, err)
	}
	many := slices.Repeat([]string{systemJSON(windowsID, "a", "null")}, maxSystems+1)
	if _, err := parseHello(t, helloWith("["+strings.Join(many[1:], ",")+"]")); err != nil {
		t.Error(err)
	}
	for _, systems := range []string{
		`null`, `{}`, `"x"`, `[null]`, `[1]`, `[{}]`, `[{"agent_id": "` + windowsID + `"}]`,
		`[{"agent_id": 1, "name": "a"}]`, `[{"agent_id": "` + windowsID + `", "name": null}]`,
		"[" + strings.Join(many, ",") + "]",
	} {
		if got, err := parseHello(t, helloWith(systems)); err == nil {
			t.Errorf("%.80s: %v", systems, got)
		}
	}
}

func (f *fixture) systems() map[string]any {
	f.t.Helper()
	code, body := f.local("GET", "/v1/systems", "")
	if code != 200 {
		f.t.Fatalf("%d %v", code, body)
	}
	return body
}

// withBootEntries gives the computer the made-up entries, of which the first one has started this system.
func (f *fixture) withBootEntries() *fakeVariables {
	f.t.Helper()
	v := newFakeVariables()
	f.variables = v
	if _, err := f.refreshBootEntries(context.Background(), 0); err != nil {
		f.t.Fatal(err)
	}
	started := entryID(f.t, 0)
	f.bootEntry = &started
	return v
}

func TestGetSystems(t *testing.T) {
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	if body := f.systems(); !reflect.DeepEqual(body, map[string]any{"systems": nil, "boot_entries": nil}) {
		t.Errorf("nothing is known: %v", body)
	}
	f.withBootEntries()
	f.start()
	c := ha.connection()
	if s := c.receive("status"); s["boot_entry"] != entryID(t, 0) {
		t.Errorf("status %v", s)
	}
	own, other := entryID(t, 0), entryID(t, 1)
	quoted := func(id string) string { return `"` + id + `"` }
	for name, tc := range map[string]struct{ systems, suggestions []string }{
		"one":                    {[]string{quoted(other)}, []string{other, own}},
		"started by this entry":  {[]string{quoted(own)}, []string{"", ""}},
		"the same for both":      {[]string{quoted(other), quoted(other)}, []string{"", "", own}},
		"unknown entry":          {[]string{quoted(unknownID)}, []string{"", own}},
		"one of two isn't known": {[]string{"null", quoted(other)}, []string{"", other, own}},
		"none":                   {nil, nil},
	} {
		var hello []string
		want := []any{}
		for i, bootEntry := range tc.systems {
			hello = append(hello, systemJSON([]string{linuxID, windowsID}[i], name, bootEntry))
		}
		for i, suggestion := range tc.suggestions {
			system := map[string]any{"agent_id": f.agentID, "name": f.os, "current": true, "suggested_boot_entry": nil}
			if i < len(tc.systems) {
				system = map[string]any{"agent_id": []string{linuxID, windowsID}[i], "name": name, "current": false, "suggested_boot_entry": nil}
			}
			if suggestion != "" {
				system["suggested_boot_entry"] = suggestion
			}
			want = append(want, system)
		}
		c.send(helloWith("[" + strings.Join(hello, ",") + "]"))
		c.send(`{"type": "command", "id": 1, "action": "cancel_shutdown"}`)
		c.result(1, nil) // so the hello has been handled too
		body := f.systems()
		if !reflect.DeepEqual(body["systems"], want) {
			t.Errorf("%s: %v, want %v", name, body["systems"], want)
		}
		entries, _ := body["boot_entries"].([]any)
		if len(entries) != 2 || !maps.Equal(entries[1].(map[string]any), map[string]any{"id": other, "number": "0001", "name": "Made-up Linux"}) {
			t.Errorf("entries %v", entries)
		}
	}

	c.send(helloWith("[" + systemJSON(windowsID, "Windows", "null") + "]"))
	c.send(`{"type": "command", "id": 1, "action": "cancel_shutdown"}`)
	c.result(1, nil)
	f.prepareForShutdown(byeShutdown)
	if body := f.systems(); len(body["systems"].([]any)) != 2 {
		t.Errorf("without a connection: %v", body)
	}
	f.local("DELETE", "/v1/pairing", "")
	if body := f.systems(); body["systems"] != nil {
		t.Errorf("not paired: %v", body)
	}
}

func choice(agentID, id string) string {
	return fmt.Sprintf(`{"boot_entries": {%q: %q}}`, agentID, id)
}

func TestChooseBootEntry(t *testing.T) {
	f := newFixture(t)
	v := f.withBootEntries()
	f.daemon.systems = []otherSystem{{agentID: windowsID, name: "Windows"}, {agentID: linuxID, name: "Linux"}}
	entry := entryID(t, 1)
	chosen := func(what string, want map[string]any) {
		t.Helper()
		if _, body := f.local("GET", "/v1/settings", ""); !reflect.DeepEqual(body["boot_entries"], want) {
			t.Errorf("%s: %v, want %v", what, body, want)
		}
		if saved := loadChoices(f.systemsPath); len(saved) != len(want) || len(want) > 0 && saved[windowsID] != want[windowsID] {
			t.Errorf("%s: saved %v, want %v", what, saved, want)
		}
	}
	none := map[string]any{}
	chosen("by default", none)
	for body, want := range map[string]string{
		choice(unknownID, entry):     "invalid_boot_entry",
		choice(windowsID, unknownID): "invalid_boot_entry",
		choice(windowsID, ""):        "invalid_boot_entry",
		choice("", entry):            "invalid_boot_entry",
		`{"boot_entries": {"` + windowsID + `": "` + entry + `"}, "shutdown_delay_seconds": 1}`:      "invalid_delay",
		`{"boot_entries": {"` + windowsID + `": "` + unknownID + `"}, "shutdown_delay_seconds": 60}`: "invalid_boot_entry",
		`{"boot_entries": null}`:                        "invalid_request",
		`{"boot_entries": []}`:                          "invalid_request",
		`{"boot_entries": {"` + windowsID + `": null}}`: "invalid_request",
		`{"boot_entries": {"` + windowsID + `": 1}}`:    "invalid_request",
		`{"systems": {}}`:                               "invalid_request",
	} {
		if code, answer := f.local("PATCH", "/v1/settings", body); errorCode(answer) != want || (code == 400) != (want == "invalid_request") {
			t.Errorf("%s: %d %v, want %s", body, code, answer, want)
		}
	}
	chosen("after wrong ones", none)
	if f.config.ShutdownDelaySeconds != defaultDelay {
		t.Error("another setting of a rejected request was saved")
	}

	windows := map[string]any{windowsID: entry}
	if code, body := f.local("PATCH", "/v1/settings", choice(windowsID, entry)); code != 200 || !reflect.DeepEqual(body["boot_entries"], windows) {
		t.Errorf("%d %v", code, body)
	}
	chosen("chosen", windows)
	checkPrivate(t, f.systemsPath)
	if data, _ := os.ReadFile(f.configPath); strings.Contains(string(data), "boot_entries") {
		t.Errorf("older versions don't start with config.json %s", data)
	}
	f.local("PATCH", "/v1/settings", `{"shutdown_delay_seconds": 60}`)
	chosen("another setting", windows)

	// What is stored stays valid, also when the system and the entry are gone.
	f.daemon.systems = nil
	v.store("Boot0001", nil)
	if code, body := f.local("PATCH", "/v1/settings", choice(windowsID, entry)); code != 200 {
		t.Errorf("already stored: %d %v", code, body)
	}
	chosen("already stored", windows)
	if targets := f.restartTargets(); len(targets) != 0 {
		t.Errorf("the entry is gone: %v", targets)
	}
	if code, _ := f.local("PATCH", "/v1/settings", `{"boot_entries": {}}`); code != 200 {
		t.Errorf("deleted: %d", code)
	}
	chosen("deleted", none)
}

func TestRestartTargets(t *testing.T) {
	f := newFixture(t)
	f.withBootEntries()
	entry := entryID(t, 1)
	f.choices = choices{linuxID: entry, windowsID: entry, f.agentID: entry, unknownID: unknownID}
	want := []string{windowsID, linuxID, f.agentID}
	slices.Sort(want)
	if got := f.restartTargets(); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	for i := range maxRestartTargets {
		f.choices[fmt.Sprintf("%064x", i)] = entry
	}
	if got := f.restartTargets(); len(got) != maxRestartTargets {
		t.Errorf("%d targets", len(got))
	}
}

func TestBadSystemsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), systemsFileName)
	stored := `"` + windowsID + `": "` + unknownID + `"`
	for content, want := range map[string]int{
		`{"boot_entries": {` + stored + `}}`:   1,
		`{"boot_entries": {}}`:                 0,
		`{}`:                                   0,
		``:                                     0,
		`{`:                                    0,
		`null`:                                 0,
		`[]`:                                   0,
		`{"boot_entries": null}`:               0,
		`{"boot_entries": {` + stored + `}} x`: 0,
		`{"boot_entries": {` + stored + `}, "other": 1}`:               0,
		`{"boot_entries": {` + stored + `, "x": "` + unknownID + `"}}`: 0,
		`{"boot_entries": {` + stored + `, "` + linuxID + `": "x"}}`:   0,
	} {
		os.WriteFile(path, []byte(content), 0o600)
		d, err := newDaemon(Options{StateDir: filepath.Dir(path)}, &fakeSystem{})
		if err != nil || d.choices == nil || len(d.choices) != want {
			t.Errorf("%s: %v, %v", content, d.choices, err)
		}
	}
	os.Remove(path)
	os.Mkdir(path, 0o700)
	if d, err := newDaemon(Options{StateDir: filepath.Dir(path)}, &fakeSystem{}); err != nil || d.choices == nil {
		t.Errorf("unreadable: %v", err)
	}
}

// chosenFixture is connected and has chosen the second made-up entry for Windows.
func chosenFixture(t *testing.T) (*fixture, *haConnection, *fakeVariables) {
	t.Helper()
	ha := newHomeAssistant(t)
	f := pairedFixture(t, ha)
	v := f.withBootEntries()
	f.start()
	c := ha.connection()
	if s := c.receive("status"); !reflect.DeepEqual(s["restart_targets"], []any{}) || s["restart_into_error"] != nil {
		t.Errorf("status %v", s)
	}
	c.send(helloWith("[" + systemJSON(windowsID, "Windows", "null") + "," + systemJSON(linuxID, "Linux", "null") + "]"))
	f.waitState(stateConnected, "")
	if code, body := f.local("PATCH", "/v1/settings", choice(windowsID, entryID(t, 1))); code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if s := c.receive("status"); !reflect.DeepEqual(s["restart_targets"], []any{windowsID}) {
		t.Errorf("chosen: %v", s)
	}
	return f, c, v
}

func TestReplacedByAnotherSystem(t *testing.T) {
	for reason, want := range map[string]any{
		"replaced":                  nil,
		"":                          nil,
		"replaced " + windowsID:     "Windows",
		"replaced " + unknownID:     "",
		"replaced " + windowsID[1:]: nil,
		"replaced\n" + windowsID:    nil,
	} {
		ha := newHomeAssistant(t)
		f := pairedFixture(t, ha)
		f.start()
		c := ha.connection()
		c.receive("status")
		c.send(helloWith("[" + systemJSON(windowsID, "Windows", "null") + "]"))
		f.waitState(stateConnected, "")
		c.ws.Close(closeReplaced, reason)
		f.waitState(stateConnecting, "replaced")
		_, body := f.local("GET", "/v1/status", "")
		failure := body["home_assistant"].(map[string]any)["error"].(map[string]any)
		if system, ok := failure["system"]; system != want || ok != (want != nil) {
			t.Errorf("%q: %v", reason, failure)
		}
		f.stop()
	}
}

func TestReadingsAreShared(t *testing.T) {
	f := newFixture(t)
	v := newFakeVariables()
	f.variables = v
	var boot time.Duration
	f.clocks = func() (time.Duration, time.Duration) { return boot, boot }
	read := func(maxAge time.Duration, want int) {
		t.Helper()
		if _, err := f.refreshBootEntries(context.Background(), maxAge); err != nil || v.readings() != want {
			t.Errorf("%d readings, %v, want %d", v.readings(), err, want)
		}
	}
	boot = time.Hour
	var requests sync.WaitGroup
	for range 4 {
		requests.Add(1)
		go func() {
			defer requests.Done()
			f.refreshBootEntries(context.Background(), bootEntriesAge)
		}()
	}
	requests.Wait()
	boot += bootEntriesAge - 1
	read(bootEntriesAge, 1)
	read(0, 2)
	boot += bootEntriesAge
	read(bootEntriesAge, 3)

	f.reading.acquire(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.refreshBootEntries(ctx, 0); err != context.Canceled {
		t.Errorf("the client is gone: %v", err)
	}
	f.reading.release()
}

func TestDryRunHasMadeUpBootEntries(t *testing.T) {
	real := newFakeVariables()
	real.onRead = func(name string) error { t.Errorf("read %s", name); return nil }
	d, err := newDaemon(Options{StateDir: t.TempDir(), DryRun: true}, &fakeSystem{variables: real})
	if err != nil || len(d.bootEntries) != 2 || d.bootEntry != nil {
		t.Errorf("%v, entries %v, started from %v", err, d.bootEntries, d.bootEntry)
	}
	if d.variables.write("BootNext", []byte{1, 0}) == nil {
		t.Error("written in a dry run")
	}
}
