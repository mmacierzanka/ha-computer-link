package daemon

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestEfivarfs(t *testing.T) {
	dir := efivarfs(t.TempDir())
	path := filepath.Join(string(dir), "BootNext-8be4df61-93ca-11d2-aa0d-00e098032b8c")
	if _, err := dir.read("BootNext"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if err := dir.write("BootNext", nil); err != nil {
		t.Errorf("delete a missing one: %v", err)
	}
	if err := dir.write("BootNext", []byte{0xab, 0}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); !bytes.Equal(data, []byte{7, 0, 0, 0, 0xab, 0}) {
		t.Errorf("wrote % x", data)
	}
	if content, err := dir.read("BootNext"); err != nil || !bytes.Equal(content, []byte{0xab, 0}) {
		t.Errorf("read % x, %v", content, err)
	}
	if err := dir.write("BootNext", nil); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("not deleted: %v", err)
	}

	os.WriteFile(path, nil, 0o600)
	if _, err := dir.read("BootNext"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("empty file: %v", err)
	}
	os.WriteFile(path, []byte{7, 0, 0}, 0o600)
	if content, err := dir.read("BootNext"); err == nil {
		t.Errorf("part of the attributes: % x", content)
	}
	os.WriteFile(path, make([]byte, 40<<10), 0o600)
	if content, err := dir.read("BootNext"); err != nil || len(content) <= maxBootEntrySize {
		t.Errorf("a large one must be recognized as too large: %d, %v", len(content), err)
	}
	if err := efivarfs(filepath.Join(string(dir), "missing")).write("BootNext", []byte{1, 0}); err == nil {
		t.Error("written without efivarfs")
	}
}

// helper is the process that runs as root.
type helper struct {
	socket     string
	firmware   *fakeVariables
	restarting func() (bool, error)
	ended      chan error // gets the result for each connection
}

func newHelper(t *testing.T) *helper {
	t.Helper()
	h := &helper{
		socket:     filepath.Join(t.TempDir(), "boot-next.sock"),
		firmware:   newFakeVariables(),
		restarting: func() (bool, error) { return false, nil },
		ended:      make(chan error, 9),
	}
	h.firmware.store("BootNext", []byte{9, 0})
	return h
}

// start must come after the fields are set.
func (h *helper) start(t *testing.T) *helper {
	t.Helper()
	l, err := net.Listen("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for { // one after the other, as with MaxConnections=1
			conn, err := l.Accept()
			if err != nil {
				return
			}
			err = helpWithBootNext(conn, h.firmware, 300*time.Millisecond, h.restarting)
			conn.Close()
			h.ended <- err
		}
	}()
	return h
}

func (h *helper) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.ended:
		return err
	case <-time.After(patience):
		t.Fatal("the helper is still running")
		return nil
	}
}

func (h *helper) bootNext() []byte {
	content, _ := h.firmware.read("BootNext")
	return content
}

func TestHelperRefusesInput(t *testing.T) {
	valid := entryID(t, 1)
	for name, line := range map[string]string{
		"nothing":           "",
		"empty":             "\n",
		"no end of line":    valid,
		"upper case":        strings.ToUpper(valid) + "\n",
		"short":             valid[1:] + "\n",
		"long":              valid + "0\n",
		"much too long":     strings.Repeat(valid, 1000) + "\n",
		"a path":            "../../../../etc/passwd\n",
		"a number":          "0001\n",
		"a carriage return": valid + "\r\n",
		"NUL":               valid[1:] + "\x00\n",
		"JSON":              `{"id": "` + valid + "\"}\n",
		"undo":              "undo\n",
	} {
		h := newHelper(t)
		h.firmware.onWrite = func(string, []byte) error { t.Errorf("%s: written", name); return nil }
		h.start(t)
		conn, err := net.Dial("unix", h.socket)
		if err != nil {
			t.Fatal(err)
		}
		go io.WriteString(conn, line)
		if err := h.wait(t); err == nil {
			t.Errorf("%s: accepted", name)
		}
		conn.SetReadDeadline(time.Now().Add(patience))
		if answer, _ := io.ReadAll(conn); len(answer) > 0 {
			t.Errorf("%s: answered %q", name, answer)
		}
		conn.Close()
	}
}

func TestHelper(t *testing.T) {
	id := entryID(t, 1)
	for name, tc := range map[string]struct {
		send  string // after the answer, before the connection ends
		begun bool   // the restart
		err   error  // of asking about it
		want  []byte
	}{
		"undo":                       {"undo\n", false, nil, []byte{9, 0}},
		"undo during a restart":      {"undo\n", true, nil, []byte{9, 0}},
		"the service ends":           {"", false, nil, []byte{9, 0}},
		"the restart ends it":        {"", true, nil, []byte{1, 0}},
		"logind doesn't answer":      {"", false, errors.New("no logind"), []byte{9, 0}},
		"half of undo":               {"und", true, nil, []byte{1, 0}},
		"something else":             {strings.Repeat("x", 9999) + "\n", false, nil, []byte{9, 0}},
		"another ID in the same one": {entryID(t, 0) + "\n", false, nil, []byte{9, 0}},
	} {
		h := newHelper(t)
		h.restarting = func() (bool, error) { return tc.begun, tc.err }
		h.start(t)
		conn, err := net.Dial("unix", h.socket)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, id+"\n")
		if answer, err := bufio.NewReader(conn).ReadString('\n'); answer != "{\"ok\":true}\n" {
			t.Errorf("%s: %q, %v", name, answer, err)
		}
		if got := h.bootNext(); !bytes.Equal(got, []byte{1, 0}) {
			t.Errorf("%s: BootNext is % x", name, got)
		}
		select {
		case err := <-h.ended:
			t.Errorf("%s: ended before the connection: %v", name, err)
		case <-time.After(10 * time.Millisecond):
		}
		io.WriteString(conn, tc.send)
		conn.Close()
		if err := h.wait(t); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := h.bootNext(); !bytes.Equal(got, tc.want) {
			t.Errorf("%s: left % x, want % x", name, got, tc.want)
		}
	}
}

// The service may end before it has got the answer.
func TestHelperWithoutReader(t *testing.T) {
	h := newHelper(t).start(t)
	conn, err := net.Dial("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	h.firmware.mu.Lock() // keeps the helper from writing
	io.WriteString(conn, entryID(t, 1)+"\n")
	conn.Close()
	h.firmware.mu.Unlock()
	if err := h.wait(t); err != nil || !bytes.Equal(h.bootNext(), []byte{9, 0}) {
		t.Errorf("%v, left % x", err, h.bootNext())
	}
}

func TestAskHelper(t *testing.T) {
	h := newHelper(t).start(t)
	undo, err := askHelper(h.socket, entryID(t, 1))
	if err != nil || !bytes.Equal(h.bootNext(), []byte{1, 0}) {
		t.Fatalf("%v, BootNext is % x", err, h.bootNext())
	}
	undo()
	if got := h.bootNext(); !bytes.Equal(got, []byte{9, 0}) { // already when undo returns
		t.Errorf("left % x", got)
	}
	h.wait(t)

	h = newHelper(t)
	h.firmware.onWrite = func(string, []byte) error { return fs.ErrPermission }
	h.start(t)
	for id, want := range map[string]string{strings.Repeat("0", 64): "no_boot_entry", entryID(t, 1): "boot_next_failed"} {
		_, err := askHelper(h.socket, id)
		var failure *problem
		if !errors.As(err, &failure) || failure.Code != want {
			t.Errorf("%v, want %s", err, want)
		}
		h.wait(t)
	}

	for name, answer := range map[string]string{"nothing": "", "not JSON": "yes\n", "no reason": "{\"ok\": false}\n"} {
		socket := filepath.Join(t.TempDir(), "boot-next.sock")
		l, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			if conn, err := l.Accept(); err == nil {
				bufio.NewReader(conn).ReadString('\n')
				io.WriteString(conn, answer)
				conn.Close()
			}
		}()
		_, err = askHelper(socket, entryID(t, 1))
		var failure *problem
		if err == nil || errors.As(err, &failure) {
			t.Errorf("%s: %v", name, err)
		}
		l.Close()
	}
	if _, err := askHelper(filepath.Join(t.TempDir(), "missing"), entryID(t, 1)); err == nil {
		t.Error("no helper, but no error")
	}
}

func TestHelperKeepsChangeOfOthers(t *testing.T) {
	h := newHelper(t).start(t)
	undo, err := askHelper(h.socket, entryID(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	h.firmware.write("BootNext", []byte{5, 0})
	undo()
	if got := h.bootNext(); !slices.Equal(got, []byte{5, 0}) {
		t.Errorf("left % x", got)
	}
}
