package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

const (
	maxBootEntries   = 64 // the first ones in BootOrder
	maxBootEntrySize = 16 << 10
	maxName          = 100

	loadOptionActive   = 0x1
	loadOptionCategory = 0x1f00

	bootNextName       = "BootNext"
	windowsBootManager = `\efi\microsoft\boot\bootmgfw.efi`
)

var errNoBootEntry = &problem{"no_boot_entry", "No existing boot entry is chosen on the computer for this system"}

// bootVariables gives access to the UEFI variables of the boot manager. The content never
// includes the attributes of the variable itself.
type bootVariables interface {
	// read returns an error that is fs.ErrNotExist when there is no such variable.
	read(name string) ([]byte, error)
	// write deletes the variable when content is empty.
	write(name string, content []byte) error
}

// bootEntry is one that an administrator can choose.
type bootEntry struct {
	ID     string `json:"id"`
	Number string `json:"number"`
	Name   string `json:"name"`
}

func hasBootEntry(entries []bootEntry, id string) bool {
	return slices.ContainsFunc(entries, func(e bootEntry) bool { return e.ID == id })
}

func bootNumber(number uint16) string { return fmt.Sprintf("%04X", number) }

// readBootEntries leaves out what isn't a system. The result is nil only together with an error.
func readBootEntries(v bootVariables) ([]bootEntry, error) {
	order, err := v.read("BootOrder")
	if err != nil {
		return nil, fmt.Errorf("read BootOrder: %w", err)
	}
	entries := []bootEntry{}
	for number := range slices.Chunk(order[:min(len(order)/2, maxBootEntries)*2], 2) {
		entry, _, ok := readBootEntry(v, binary.LittleEndian.Uint16(number))
		if ok && !hasBootEntry(entries, entry.ID) {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func readBootEntry(v bootVariables, number uint16) (entry bootEntry, content []byte, ok bool) {
	content, err := v.read("Boot" + bootNumber(number))
	if err != nil {
		return entry, nil, false
	}
	entry, ok = parseBootEntry(bootNumber(number), content)
	return entry, content, ok
}

// parseBootEntry reads an EFI_LOAD_OPTION: the attributes, the size of the device paths, the name
// that ends with a NUL, the device paths, and data for the program.
func parseBootEntry(number string, content []byte) (bootEntry, bool) {
	if len(content) < 6 || len(content) > maxBootEntrySize {
		return bootEntry{}, false
	}
	attributes := binary.LittleEndian.Uint32(content)
	if attributes&loadOptionActive == 0 || attributes&loadOptionCategory != 0 {
		return bootEntry{}, false
	}
	pathsSize := int(binary.LittleEndian.Uint16(content[4:]))
	var name []uint16
	rest := content[6:]
	for {
		if len(rest) < 2 {
			return bootEntry{}, false
		}
		unit := binary.LittleEndian.Uint16(rest)
		rest = rest[2:]
		if unit == 0 {
			break
		}
		name = append(name, unit)
	}
	if len(rest) < pathsSize {
		return bootEntry{}, false
	}
	id := sha256.Sum256(content[4:])
	entry := bootEntry{hex.EncodeToString(id[:]), number, cleanName(string(utf16.Decode(name)))}
	if entry.Name == "" {
		entry.Name = "Boot" + number
	}
	return entry, true
}

// cleanName removes control characters and cuts a name from outside.
func cleanName(name string) string {
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name))
	return string(runes[:min(len(runes), maxName)])
}

// startedFrom returns the ID of the entry that this system was started from, nil when it isn't
// known. Windows may have been started by the boot loader in that entry.
func startedFrom(v bootVariables, entries []bootEntry, isWindows bool) *string {
	current, err := v.read("BootCurrent")
	if err != nil || len(current) != 2 {
		return nil
	}
	entry, content, ok := readBootEntry(v, binary.LittleEndian.Uint16(current))
	if !ok || !hasBootEntry(entries, entry.ID) ||
		isWindows && !bytes.Contains(bytes.ToLower(content), utf16Bytes(windowsBootManager)) {
		return nil
	}
	return &entry.ID
}

func utf16Bytes(text string) (data []byte) {
	for _, unit := range utf16.Encode([]rune(text)) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return data
}

// setBootNext makes the next start of the computer use the entry with this ID. The returned
// function puts the earlier value back, unless someone else has changed it since. After an error
// it is already back.
func setBootNext(v bootVariables, id string) (undo func(), err error) {
	entries, err := readBootEntries(v)
	i := slices.IndexFunc(entries, func(e bootEntry) bool { return e.ID == id })
	if err != nil || i < 0 {
		return nil, errNoBootEntry
	}
	earlier, err := readBootNext(v)
	if err != nil {
		return nil, bootNextFailed(err)
	}
	number, _ := strconv.ParseUint(entries[i].Number, 16, 16)
	wanted := binary.LittleEndian.AppendUint16(nil, uint16(number))
	restore := func() {
		if now, err := readBootNext(v); err == nil && bytes.Equal(now, earlier) {
			return
		}
		if err := v.write(bootNextName, earlier); err != nil {
			log.Printf("BootNext couldn't be put back: %v", err)
		}
	}
	if err := v.write(bootNextName, wanted); err != nil {
		restore()
		return nil, bootNextFailed(err)
	}
	written, err := readBootNext(v)
	if err == nil && !bytes.Equal(written, wanted) {
		err = fmt.Errorf("the firmware returned % x instead of % x", written, wanted)
	}
	if err != nil {
		restore()
		return nil, bootNextFailed(err)
	}
	return func() {
		if now, err := readBootNext(v); err != nil || bytes.Equal(now, wanted) {
			restore()
		}
	}, nil
}

// readBootNext returns nil when there is no BootNext.
func readBootNext(v bootVariables) ([]byte, error) {
	content, err := v.read(bootNextName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return content, err
}

func bootNextFailed(err error) *problem {
	return &problem{"boot_next_failed", "BootNext couldn't be written: " + err.Error()}
}

// madeUpVariables stands for the firmware in a dry run.
type madeUpVariables map[string][]byte

func newMadeUpVariables() madeUpVariables {
	return madeUpVariables{
		"BootOrder": {0, 0, 1, 0},
		"Boot0000":  loadOption("Made-up Windows"),
		"Boot0001":  loadOption("Made-up Linux"),
	}
}

func loadOption(name string) []byte {
	endOfPaths := []byte{0x7f, 0xff, 4, 0}
	content := []byte{loadOptionActive, 0, 0, 0, byte(len(endOfPaths)), 0}
	return append(append(content, utf16Bytes(name+"\x00")...), endOfPaths...)
}

func (v madeUpVariables) read(name string) ([]byte, error) {
	content, ok := v[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return content, nil
}

func (madeUpVariables) write(string, []byte) error {
	return errors.New("a dry run writes no UEFI variable")
}
