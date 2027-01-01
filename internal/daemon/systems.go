package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"time"
)

const (
	maxSystems        = 32
	maxRestartTargets = 64              // Home Assistant closes the connection for more
	bootEntriesAge    = 5 * time.Second // of an answer to GET /v1/systems
	systemsFileName   = "systems.json"
)

// idPattern matches the ID of a system and that of a boot entry.
var idPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// otherSystem is one of the systems of this computer that Home Assistant knows. In daemon.systems
// it can also be this one, see withOwnSystem.
type otherSystem struct {
	agentID   string
	name      string
	bootEntry string // that it was started from, "" when not known
}

// parseSystems returns nil when an older integration doesn't send the systems.
func parseSystems(message map[string]json.RawMessage, ownID string) ([]otherSystem, error) {
	if _, ok := message["systems"]; !ok {
		return nil, nil
	}
	list, err := field[[]map[string]json.RawMessage](message, "systems")
	if err != nil {
		return nil, err
	}
	if len(list) > maxSystems {
		return nil, protocolError("More than %d systems", maxSystems)
	}
	systems := []otherSystem{}
	for _, fields := range list {
		id, err := field[string](fields, "agent_id")
		if err != nil {
			return nil, err
		}
		name, err := field[string](fields, "name")
		if err != nil {
			return nil, err
		}
		if !idPattern.MatchString(id) || id == ownID ||
			slices.ContainsFunc(systems, func(s otherSystem) bool { return s.agentID == id }) {
			continue
		}
		bootEntry, _ := field[string](fields, "boot_entry")
		if !idPattern.MatchString(bootEntry) {
			bootEntry = ""
		}
		systems = append(systems, otherSystem{id, cleanName(name), bootEntry})
	}
	return systems, nil
}

// withOwnSystem adds this system to the others, so that a restart can also come back to it. A
// computer without others needs no choice.
func (d *daemon) withOwnSystem(systems []otherSystem) []otherSystem {
	if len(systems) == 0 {
		return systems
	}
	own := otherSystem{agentID: d.agentID, name: d.os}
	if d.bootEntry != nil {
		own.bootEntry = *d.bootEntry
	}
	return append(systems, own)
}

// findSystem must be called with d.mu held.
func (d *daemon) findSystem(agentID string) (otherSystem, bool) {
	i := slices.IndexFunc(d.systems, func(s otherSystem) bool { return s.agentID == agentID })
	if i < 0 {
		return otherSystem{}, false
	}
	return d.systems[i], true
}

// choices has the ID of the boot entry chosen for a system, by its agent ID. It is replaced as a
// whole, never changed.
type choices map[string]string

type systemsFile struct {
	BootEntries choices `json:"boot_entries"`
}

// loadChoices returns no choices when there are none that can be trusted.
func loadChoices(path string) choices {
	file, err := readSystemsFile(path)
	if err != nil {
		log.Printf("no boot entry counts as chosen: %v", err)
	}
	if err != nil || file.BootEntries == nil {
		return choices{}
	}
	return file.BootEntries
}

func readSystemsFile(path string) (file systemsFile, err error) {
	var data []byte
	if err = checkExtraFile(path); err == nil {
		data, err = os.ReadFile(path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return file, nil
	}
	if err != nil {
		return file, err
	}
	if err := decodeStrict(data, &file); err != nil {
		return file, fmt.Errorf("%s is corrupt: %w", path, err)
	}
	for agentID, id := range file.BootEntries {
		if !idPattern.MatchString(agentID) || !idPattern.MatchString(id) {
			return file, fmt.Errorf("%s is corrupt: boot_entries has a wrong ID", path)
		}
	}
	return file, nil
}

// checkChoices accepts a new choice only for a known system and of a known boot entry. d.mu must be held.
func (d *daemon) checkChoices(next choices) error {
	for agentID, id := range next {
		if stored, ok := d.choices[agentID]; ok && stored == id {
			continue
		}
		if _, ok := d.findSystem(agentID); !ok || !hasBootEntry(d.bootEntries, id) {
			return fail(http.StatusUnprocessableEntity, "invalid_boot_entry",
				"boot_entries has a new choice for an unknown system or of an unknown boot entry")
		}
	}
	return nil
}

// restartTargets returns the systems whose chosen boot entry still exists. Choices from earlier
// pairings stay, so there can be too many. d.mu must be held.
func (d *daemon) restartTargets() []string {
	targets := []string{}
	for agentID, id := range d.choices {
		if hasBootEntry(d.bootEntries, id) {
			targets = append(targets, agentID)
		}
	}
	slices.Sort(targets)
	return targets[:min(len(targets), maxRestartTargets)]
}

// suggestion returns the entry that only this system was started from. d.mu must be held.
func (d *daemon) suggestion(system otherSystem) *string {
	id := system.bootEntry
	if !hasBootEntry(d.bootEntries, id) ||
		slices.ContainsFunc(d.systems, func(s otherSystem) bool { return s.agentID != system.agentID && s.bootEntry == id }) {
		return nil
	}
	return &id
}

func (d *daemon) getSystems(w http.ResponseWriter, r *http.Request, _ []byte) error {
	type system struct {
		AgentID   string  `json:"agent_id"`
		Name      string  `json:"name"`
		Current   bool    `json:"current"`
		Suggested *string `json:"suggested_boot_entry"`
	}
	var answer struct {
		Systems     []system    `json:"systems"`
		BootEntries []bootEntry `json:"boot_entries"`
	}
	if _, err := d.refreshBootEntries(r.Context(), bootEntriesAge); err != nil {
		return err
	}
	d.mu.Lock()
	answer.BootEntries = d.bootEntries
	if d.systems != nil {
		answer.Systems = []system{}
	}
	for _, s := range d.systems {
		answer.Systems = append(answer.Systems, system{s.agentID, s.name, s.agentID == d.agentID, d.suggestion(s)})
	}
	d.mu.Unlock()
	return writeJSON(w, http.StatusOK, answer)
}

// refreshBootEntries reads the entries again unless the last result is younger than maxAge.
// Calls at the same time wait for each other.
func (d *daemon) refreshBootEntries(ctx context.Context, maxAge time.Duration) ([]bootEntry, error) {
	if err := d.reading.acquire(ctx); err != nil {
		return nil, err
	}
	defer d.reading.release()
	var entries []bootEntry
	boot, _ := d.clocks()
	fresh := boot-d.entriesRead < maxAge
	if !fresh && d.variables != nil {
		var err error
		if entries, err = readBootEntries(d.variables); err != nil && d.entriesRead == 0 {
			log.Printf("restarting into another system isn't available: %v", err)
		}
		d.entriesRead = boot
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if fresh {
		return d.bootEntries, nil
	}
	if (entries == nil) != (d.bootEntries == nil) || !slices.Equal(entries, d.bootEntries) {
		d.bootEntries = entries
		d.announce()
	}
	return entries, nil
}
