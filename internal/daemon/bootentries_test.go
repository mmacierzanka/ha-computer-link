package daemon

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeVariables is the firmware of a computer that lets everything be written.
type fakeVariables struct {
	mu      sync.Mutex
	content map[string][]byte
	reads   int                                  // of BootOrder
	onRead  func(name string) error              // instead of a success
	onWrite func(name string, data []byte) error // instead of writing
}

func (v *fakeVariables) read(name string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if name == "BootOrder" {
		v.reads++
	}
	if v.onRead != nil {
		if err := v.onRead(name); err != nil {
			return nil, err
		}
	}
	return madeUpVariables(v.content).read(name)
}

func (v *fakeVariables) write(name string, data []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.onWrite != nil {
		return v.onWrite(name, data)
	}
	v.store(name, data)
	return nil
}

func (v *fakeVariables) store(name string, data []byte) {
	if len(data) == 0 {
		delete(v.content, name)
	} else {
		v.content[name] = slices.Clone(data)
	}
}

func (v *fakeVariables) readings() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.reads
}

func newFakeVariables() *fakeVariables {
	return &fakeVariables{content: maps.Clone(newMadeUpVariables())}
}

// entryID returns the ID of an entry in the made-up firmware.
func entryID(t *testing.T, number uint16) string {
	t.Helper()
	entry, _, ok := readBootEntry(newMadeUpVariables(), number)
	if !ok {
		t.Fatalf("no entry %d", number)
	}
	return entry.ID
}

func TestParseBootEntry(t *testing.T) {
	// The attributes, 4 bytes of paths, "Linux", the end of the paths and one byte of data.
	const valid = "01000000" + "0400" + "4c0069006e00750078000000" + "7fff0400" + "aa"
	content, _ := hex.DecodeString(valid)
	entry, ok := parseBootEntry("00A1", content)
	// python3 -c 'import hashlib; print(hashlib.sha256(bytes.fromhex("04004c0069006e007500780000007fff0400aa")).hexdigest())'
	want := bootEntry{"5a451a3ba41c0934f809f0afbb3baa9de4f7432a2ad23b0444e3fe217d357235", "00A1", "Linux"}
	if !ok || entry != want {
		t.Errorf("%+v, %t, want %+v", entry, ok, want)
	}
	for name, change := range map[string]func([]byte) []byte{
		"empty":                func([]byte) []byte { return nil },
		"only the attributes":  func(c []byte) []byte { return c[:4] },
		"no name":              func(c []byte) []byte { return c[:6] },
		"unfinished name":      func(c []byte) []byte { return c[:16] },
		"half a character":     func(c []byte) []byte { return c[:17] },
		"unfinished paths":     func(c []byte) []byte { return c[:21] },
		"too long paths":       func(c []byte) []byte { c[5] = 0xff; return c },
		"inactive":             func(c []byte) []byte { c[0] = 0; return c },
		"tool of the firmware": func(c []byte) []byte { c[1] = 1; return c },
		"another category":     func(c []byte) []byte { c[1] = 0x10; return c },
		"too large":            func(c []byte) []byte { return append(c, make([]byte, maxBootEntrySize)...) },
	} {
		if entry, ok := parseBootEntry("0000", change(slices.Clone(content))); ok {
			t.Errorf("%s: %+v", name, entry)
		}
	}
	content[0] = 0x9 // hidden, but active
	if same, ok := parseBootEntry("0002", content); !ok || same.ID != entry.ID || same.Number != "0002" {
		t.Errorf("another number and other attributes: %+v, %t", same, ok)
	}
	for name, want := range map[string]string{
		"":                       "Boot00A1",
		"\r\n\u0085":             "Boot00A1",
		"a\tb\x1b[31m":           "ab[31m",
		strings.Repeat("ż", 101): strings.Repeat("ż", 100),
	} {
		if entry, ok := parseBootEntry("00A1", loadOption(name)); !ok || entry.Name != want {
			t.Errorf("name %q: %+v, %t", name, entry, ok)
		}
	}
	broken := loadOption("ab")
	broken[7] = 0xd8 // half of a surrogate pair
	if entry, ok := parseBootEntry("00A1", broken); !ok || entry.Name != "\ufffdb" {
		t.Errorf("invalid UTF-16: %+v, %t", entry, ok)
	}
}

func TestReadBootEntries(t *testing.T) {
	v := &fakeVariables{content: map[string][]byte{
		"BootOrder": {5, 0, 0xab, 0, 9, 0, 1, 0, 2, 0, 3, 0, 7, 0, 4}, // half a number at the end
		"Boot0005":  loadOption("Five"),
		"Boot00AB":  loadOption("Hexadecimal"),
		"Boot0001":  loadOption("Five"), // the same with another number
		"Boot0002":  {1, 0, 0},
		"Boot0003":  loadOption("Unreadable"),
		"Boot0004":  loadOption("Not in the order"),
	}}
	v.onRead = func(name string) error {
		if name == "Boot0003" {
			return errors.New("input/output error")
		}
		return nil
	}
	entries, err := readBootEntries(v)
	var got []string
	for _, e := range entries {
		got = append(got, e.Number+" "+e.Name)
	}
	if err != nil || !slices.Equal(got, []string{"0005 Five", "00AB Hexadecimal"}) {
		t.Errorf("%q, %v", got, err)
	}

	order := []byte{}
	for number := range 70 {
		order = append(order, byte(number), 0)
		v.content["Boot"+bootNumber(uint16(number))] = loadOption(fmt.Sprint(number))
	}
	v.content["BootOrder"], v.onRead = order, nil
	if entries, err := readBootEntries(v); err != nil || len(entries) != 64 || entries[63].Name != "63" {
		t.Errorf("%d entries, %v", len(entries), err)
	}
	v.content["BootOrder"] = nil
	if entries, err := readBootEntries(v); entries == nil || len(entries) != 0 || err != nil {
		t.Errorf("empty order: %v, %v", entries, err)
	}
	delete(v.content, "BootOrder")
	if entries, err := readBootEntries(v); entries != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no order: %v, %v", entries, err)
	}
}

func TestStartedFrom(t *testing.T) {
	v := newFakeVariables()
	v.content["Boot0002"] = v.content["Boot0001"]
	v.content["Boot0003"] = loadOption("Not in the order")
	v.content["Boot0004"] = append(loadOption("Windows"), utf16Bytes(`\EFI\MICROSOFT\Boot\BootMgFw.efi`)...)
	v.content["BootOrder"] = []byte{0, 0, 1, 0, 4, 0}
	entries, _ := readBootEntries(v)
	for _, tc := range []struct {
		current        []byte
		linux, windows int // the index of the entry, -1 for none
	}{
		{nil, -1, -1}, {[]byte{1}, -1, -1}, {[]byte{1, 0, 0}, -1, -1}, {[]byte{9, 0}, -1, -1}, {[]byte{3, 0}, -1, -1},
		{[]byte{1, 0}, 1, -1}, {[]byte{2, 0}, 1, -1}, {[]byte{4, 0}, 2, 2},
	} {
		v.store("BootCurrent", tc.current)
		for isWindows, want := range map[bool]int{false: tc.linux, true: tc.windows} {
			got := startedFrom(v, entries, isWindows)
			if (got == nil) != (want < 0) || got != nil && *got != entries[want].ID {
				t.Errorf("BootCurrent % x, Windows %t: %v", tc.current, isWindows, got)
			}
		}
	}
}

func TestSetBootNext(t *testing.T) {
	id := entryID(t, 1)
	for _, earlier := range [][]byte{nil, {0, 0}, {1, 0}, {7, 7, 7}} {
		v := newFakeVariables()
		v.store("BootNext", earlier)
		undo, err := setBootNext(v, id)
		if err != nil || !bytes.Equal(v.content["BootNext"], []byte{1, 0}) {
			t.Fatalf("% x, %v", v.content["BootNext"], err)
		}
		undo()
		if got, ok := v.content["BootNext"]; !bytes.Equal(got, earlier) || ok != (earlier != nil) {
			t.Errorf("put back % x, want % x", got, earlier)
		}
	}

	for name, changed := range map[string][]byte{"changed": {5, 0}, "deleted": nil} {
		v := newFakeVariables()
		v.store("BootNext", []byte{3, 0})
		undo, _ := setBootNext(v, id)
		v.store("BootNext", changed)
		undo()
		if got := v.content["BootNext"]; !bytes.Equal(got, changed) {
			t.Errorf("%s by someone else, then % x", name, got)
		}
	}
}

func TestSetBootNextFails(t *testing.T) {
	earlier := []byte{3, 0}
	broken := errors.New("broken")
	for name, tc := range map[string]struct {
		id     string
		change func(v *fakeVariables)
		want   string
	}{
		"unknown entry": {strings.Repeat("0", 64), func(*fakeVariables) {}, "no_boot_entry"},
		"no entries":    {entryID(t, 1), func(v *fakeVariables) { delete(v.content, "BootOrder") }, "no_boot_entry"},
		"unreadable": {entryID(t, 1), func(v *fakeVariables) {
			v.onRead = func(name string) error {
				if name == "BootNext" {
					return broken
				}
				return nil
			}
			v.onWrite = func(string, []byte) error { t.Error("written without knowing the earlier value"); return nil }
		}, "boot_next_failed"},
		"read-only": {entryID(t, 1), func(v *fakeVariables) { v.onWrite = func(string, []byte) error { return broken } }, "boot_next_failed"},
		"ignored":   {entryID(t, 1), func(v *fakeVariables) { v.onWrite = func(string, []byte) error { return nil } }, "boot_next_failed"},
		"another value comes back": {entryID(t, 1), func(v *fakeVariables) {
			v.onWrite = func(name string, _ []byte) error {
				v.store(name, []byte{8, 0})
				v.onWrite = nil
				return nil
			}
		}, "boot_next_failed"},
		"can't be read back": {entryID(t, 1), func(v *fakeVariables) {
			v.onWrite = func(name string, data []byte) error {
				v.store(name, data)
				v.onWrite, v.onRead = nil, func(string) error { return broken }
				return nil
			}
		}, "boot_next_failed"},
	} {
		v := newFakeVariables()
		v.store("BootNext", earlier)
		tc.change(v)
		undo, err := setBootNext(v, tc.id)
		var failure *problem
		if undo != nil || !errors.As(err, &failure) || failure.Code != tc.want {
			t.Errorf("%s: %v", name, err)
		}
		if got := v.content["BootNext"]; !bytes.Equal(got, earlier) {
			t.Errorf("%s: left % x", name, got)
		}
	}
}
