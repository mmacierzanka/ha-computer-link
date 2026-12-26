package daemon

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	efivarsDir     = efivarfs("/sys/firmware/efi/efivars")
	bootVendor     = "8be4df61-93ca-11d2-aa0d-00e098032b8c"
	bootNextSocket = "/run/ha-computer-link-boot-next.sock"
	undoBootNext   = "undo\n"
	helperTimeout  = 5 * time.Second // how long each side waits for the other one

	// non-volatile, and accessible to the boot services and to the operating system
	bootNextAttributes = 0x7
)

// efivarfs is the directory where the kernel shows the UEFI variables as files.
type efivarfs string

func (dir efivarfs) path(name string) string {
	return filepath.Join(string(dir), name+"-"+bootVendor)
}

func (dir efivarfs) read(name string) ([]byte, error) {
	file, err := os.Open(dir.path(name))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	// One read returns the whole variable. The kernel limits how many a user may do.
	content := make([]byte, 4+maxBootEntrySize+1)
	n, err := file.Read(content)
	if err == io.EOF { // the file is there, but the firmware has no such variable
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	if n < 4 {
		return nil, fmt.Errorf("%s has no attributes", name)
	}
	return content[4:n], nil
}

func (dir efivarfs) write(name string, content []byte) error {
	if len(content) == 0 {
		if err := os.Remove(dir.path(name)); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	file, err := os.OpenFile(dir.path(name), os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(append(binary.LittleEndian.AppendUint32(nil, bootNextAttributes), content...))
	return errors.Join(err, file.Close())
}

// bootNextAnswer is what the helper says after it has got the ID of an entry.
type bootNextAnswer struct {
	OK    bool     `json:"ok"`
	Error *problem `json:"error,omitempty"`
}

// askHelper does the same as setBootNext in the helper that listens on socket. The helper also puts
// the earlier value back when this process ends before the restart has begun.
func askHelper(socket, id string) (undo func(), err error) {
	conn, err := net.DialTimeout("unix", socket, helperTimeout)
	if err != nil {
		return nil, fmt.Errorf("the helper that writes BootNext: %w", err)
	}
	conn.SetDeadline(time.Now().Add(helperTimeout))
	var answer bootNextAnswer
	if _, err = io.WriteString(conn, id+"\n"); err == nil {
		err = json.NewDecoder(conn).Decode(&answer)
	}
	if err == nil && !answer.OK {
		err = errors.New("no reason given")
		if answer.Error != nil {
			err = answer.Error
		}
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("the helper that writes BootNext: %w", err)
	}
	return func() {
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(helperTimeout))
		_, err := io.WriteString(conn, undoBootNext)
		if err == nil {
			_, err = io.Copy(io.Discard, conn) // until the helper has finished
		}
		if err != nil {
			log.Printf("the helper may not have put BootNext back: %v", err)
		}
	}, nil
}

// HelpWithBootNext is the only part that runs as root. systemd starts it for each connection of the
// service, which is its standard input and output.
func HelpWithBootNext() error {
	// Only the end of the connection tells whether the restart has begun. Without ignoring SIGPIPE a
	// lost service would end this process before it has put BootNext back.
	signal.Ignore(syscall.SIGTERM, syscall.SIGPIPE)
	conn, err := net.FileConn(os.Stdin)
	if err != nil {
		return fmt.Errorf("only systemd can start this: %w", err)
	}
	defer conn.Close()
	return helpWithBootNext(conn, efivarsDir, helperTimeout, restarting)
}

func helpWithBootNext(conn net.Conn, v bootVariables, timeout time.Duration, restarting func() (bool, error)) error {
	conn.SetReadDeadline(time.Now().Add(timeout))
	lines := bufio.NewReaderSize(conn, 128) // a longer line is an error
	line, err := lines.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("read the ID of the boot entry: %w", err)
	}
	id := strings.TrimSuffix(string(line), "\n")
	if !idPattern.MatchString(id) {
		return errors.New("that isn't the ID of a boot entry")
	}
	undo, err := setBootNext(v, id)
	answer := bootNextAnswer{OK: err == nil}
	if err != nil && !errors.As(err, &answer.Error) {
		answer.Error = &problem{"internal", err.Error()}
	}
	conn.SetWriteDeadline(time.Now().Add(timeout))
	// If the answer doesn't arrive, the connection has ended, which is handled below.
	json.NewEncoder(conn).Encode(answer)
	if err != nil {
		return err
	}
	log.Printf("BootNext is set to the boot entry %s", id)

	conn.SetReadDeadline(time.Time{})
	if line, _ := lines.ReadSlice('\n'); string(line) != undoBootNext {
		begun, err := restarting()
		if err != nil {
			log.Printf("assuming that the computer isn't restarting: %v", err)
		}
		if begun {
			return nil
		}
	}
	log.Print("the computer isn't restarting, putting BootNext back")
	undo()
	return nil
}

// restarting asks logind whether a restart has begun.
func restarting() (bool, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return false, fmt.Errorf("system bus: %w", err)
	}
	defer conn.Close()
	bus := &systemBus{call: conn.Object(logindName, logindPath).CallWithContext}
	active, kind, err := bus.shutdownInProgress(context.Background())
	return active && kind == typeReboot, err
}
