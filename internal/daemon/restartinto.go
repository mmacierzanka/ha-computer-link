package daemon

import (
	"context"
	"errors"
	"log"
)

// restartTarget returns the start of a countdown to a restart into another system.
func (d *daemon) restartTarget(ctx context.Context, agentID string) (shutdownStatus, error) {
	d.mu.Lock()
	system, ok := d.findSystem(agentID)
	d.mu.Unlock()
	if !ok {
		return shutdownStatus{}, errNoBootEntry
	}
	_, err := d.chosenBootEntry(ctx, agentID)
	return shutdownStatus{Type: typeReboot, System: &system.name, agentID: agentID}, err
}

// chosenBootEntry returns the ID of the entry for a system, or errNoBootEntry when none is
// chosen or it doesn't exist now.
func (d *daemon) chosenBootEntry(ctx context.Context, agentID string) (string, error) {
	entries, err := d.refreshBootEntries(ctx, 0)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if id := d.choices[agentID]; hasBootEntry(entries, id) {
		return id, nil
	}
	return "", errNoBootEntry
}

// restartInto does the last steps of a countdown to a restart into another system, in the order of
// docs/protocol.md. bootNext is setBootNext or does the same in another process. restart is called
// only with the right BootNext, and returns an error when the computer doesn't restart, also
// because the countdown was cancelled or replaced meanwhile. After an error BootNext is as before,
// and the caller decides whether to report it with restartFailed. After a success undo is for a
// restart that doesn't come.
func (d *daemon) restartInto(ctx context.Context, agentID string,
	bootNext func(id string) (undo func(), err error), restart func() error) (undo func(), err error) {
	id, err := d.chosenBootEntry(ctx, agentID)
	if err != nil {
		return nil, err
	}
	undo, err = bootNext(id)
	if err != nil {
		return nil, err
	}
	if err := restart(); err != nil {
		undo()
		return nil, err
	}
	return undo, nil
}

// restartFailure is why a countdown ended without its restart into another system.
type restartFailure struct {
	agentID string
	system  *string
	problem
}

// restartFailed tells Home Assistant and the local programs why the restart of the countdown next
// didn't come. Call it before the countdown disappears, so that nobody sees that without the reason,
// and hold d.scheduling or the lock of system.schedule during both, so that no new countdown gets it.
func (d *daemon) restartFailed(next shutdownStatus, err error) {
	failure := &restartFailure{next.agentID, next.System, problem{"internal", foreignText(err.Error(), "")}}
	var known *problem
	if errors.As(err, &known) {
		failure.problem = problem{known.Code, foreignText(known.Message, "")}
	}
	log.Printf("%s failed, the computer stays on: %v", next.describe(), &failure.problem)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.restartFailure = failure
	d.announce()
}
