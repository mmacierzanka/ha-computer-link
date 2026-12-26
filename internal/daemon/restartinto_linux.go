package daemon

import (
	"context"
	"errors"
	"log"
	"time"
)

const (
	bootNextLead = 3 * time.Second // before the end of the countdown BootNext is written
	restartLead  = time.Second     // and the computer restarts
)

var (
	errStopping = errors.New("the service is stopping")
	errReplaced = errors.New("the countdown was cancelled or replaced")
	errMissed   = errors.New("the end of the countdown was missed, e.g. because the computer was asleep")
)

// restartAtEnd carries out each countdown to a restart into another system, which does nothing in
// logind, until the service is stopping.
func (b *systemBus) restartAtEnd(d *daemon) {
	if b.endings.acquire(b.ending) != nil {
		return
	}
	defer b.endings.release()
	for b.ending.Err() == nil {
		changed := d.changes()
		if next := b.target(); next.agentID != "" {
			b.carryOut(d, next)
			continue
		}
		select {
		case <-changed:
		case <-b.ending.Done():
		}
	}
}

// target returns the countdown to a restart into another system that still has to be carried out,
// an empty one when there is none.
func (b *systemBus) target() shutdownStatus {
	b.countdown.acquire(context.Background())
	defer b.countdown.release()
	if b.own.agentID == "" || b.begun {
		return shutdownStatus{}
	}
	return b.own
}

// forget does nothing when next has been replaced.
func (b *systemBus) forget(d *daemon, next shutdownStatus) {
	b.countdown.acquire(context.Background())
	if b.own == next {
		b.own, b.begun = shutdownStatus{}, false
	}
	b.countdown.release()
	d.notify()
}

// carryOut returns when next is over or the service is stopping.
func (b *systemBus) carryOut(d *daemon, next shutdownStatus) {
	if b.dryRun {
		b.giveUp(d, next, b.wait(d, next, 0))
		return
	}
	err := b.wait(d, next, bootNextLead)
	var undo func()
	if err == nil {
		undo, err = d.restartInto(b.ending, next.agentID, b.bootNext, func() error { return b.restart(d, next) })
	}
	if err != nil {
		b.giveUp(d, next, err)
		return
	}
	log.Printf("%s begins", next.describe())
	for {
		changed := d.changes()
		_, reason, err := b.preparing(b.ending)
		if b.ending.Err() != nil {
			return // the end of this process ends the connection to the helper, which looks itself whether the restart goes on
		}
		if err == nil && reason != byeRestart {
			break
		}
		select {
		case <-changed:
		case <-b.ending.Done():
		}
	}
	log.Printf("%s was cancelled in its last seconds", next.describe())
	undo()
	b.giveUp(d, next, nil)
}

// wait returns nil at the given time before the end of next, by the clock of the computer like
// logind, if it is still the countdown in logind.
func (b *systemBus) wait(d *daemon, next shutdownStatus, lead time.Duration) error {
	for {
		changed := d.changes()
		pending, err := b.scheduled(b.ending)
		left := time.Until(next.At)
		switch {
		case b.ending.Err() != nil:
			return errStopping
		case err == nil && (pending == nil || *pending != next):
			return errReplaced
		case left <= 0:
			return errMissed
		case err == nil && left <= lead:
			if sleep, _, err := b.preparing(b.ending); err == nil && !sleep {
				return nil
			}
		}
		select {
		case <-changed:
		case <-time.After(min(max(left-lead, 50*time.Millisecond), time.Second)): // the clock may be changed meanwhile
		case <-b.ending.Done():
		}
	}
}

// restart is the last step. Nothing of this process can cancel or replace next between the check and the call.
func (b *systemBus) restart(d *daemon, next shutdownStatus) error {
	if err := b.wait(d, next, restartLead); err != nil {
		return err
	}
	if err := d.scheduling.acquire(b.ending); err != nil {
		return errStopping
	}
	defer d.scheduling.release()
	if err := b.wait(d, next, restartLead); err != nil {
		return err
	}
	if !b.owns(next, true) {
		return errReplaced
	}
	// Without a time limit: as long as there is no answer, the computer may still restart, so BootNext has to stay.
	if err := b.call(context.Background(), logindManager+".Reboot", 0, false).Err; err != nil {
		return b.refusal(context.Background(), err)
	}
	return nil
}

// owns tells whether next is still the countdown of this process, and notes whether Reboot is called for it.
func (b *systemBus) owns(next shutdownStatus, begins bool) bool {
	b.countdown.acquire(context.Background())
	defer b.countdown.release()
	if b.own != next {
		return false
	}
	b.begun = b.begun || begins
	return true
}

// giveUp ends next and tells the reason, if there is one, unless someone has cancelled or replaced it.
func (b *systemBus) giveUp(d *daemon, next shutdownStatus, reason error) {
	ctx := context.Background()
	d.scheduling.acquire(ctx)
	defer d.scheduling.release()
	b.scheduled(ctx) // forgets what is gone
	if !b.owns(next, false) {
		return
	}
	switch {
	case reason == nil:
	case b.ending.Err() != nil:
		log.Printf("%s cancelled, because the service is stopping", next.describe())
	case b.dryRun:
		log.Printf("dry run: %s would begin now", next.describe())
	default:
		d.restartFailed(next, reason)
	}
	b.drop(d, next)
}

// drop cancels next in logind, which may have dropped it already. d.scheduling must be held.
func (b *systemBus) drop(d *daemon, next shutdownStatus) {
	ctx := context.Background()
	// Cancelling would also stop a sleep or somebody else's shutdown that has just begun, and logind
	// does nothing at the end of next anyway.
	if sleep, shutdown, err := b.preparing(ctx); err == nil && !sleep && shutdown == "" {
		if err := b.cancel(ctx); err != nil {
			log.Print(err)
		}
	}
	b.forget(d, next)
}

// scheduleAgain is for a logind that has been restarted. It has read its countdown from a file, but
// forgotten that it was only a dry run.
func (b *systemBus) scheduleAgain(d *daemon) {
	ctx := context.Background()
	_, err := b.scheduled(ctx) // forgets what is gone
	b.countdown.acquire(ctx)
	defer b.countdown.release()
	own := b.own
	if own.Type == "" || b.begun || !b.dryRun && own.agentID == "" {
		return
	}
	if err == nil {
		err = b.ask(ctx, own)
	}
	if err == nil {
		return
	}
	log.Printf("%s can't be scheduled again after a restart of logind, cancelling it: %v", own.describe(), err)
	if own.agentID != "" {
		d.restartFailed(own, err)
	}
	if err := b.logind(ctx, logindManager+".CancelScheduledShutdown").Err; err != nil {
		log.Printf("logind: %v", err)
	}
	b.own = shutdownStatus{}
}

// finish cancels a countdown that nobody would carry out any more. One whose restart has begun stays.
func (b *systemBus) finish(d *daemon) {
	next := b.target()
	b.end()
	ctx := context.Background()
	b.endings.acquire(ctx)                      // waits for an answer to Reboot and until BootNext is put back
	if left := b.target(); left.agentID != "" { // too new for restartAtEnd
		next = left
		b.giveUp(d, next, errStopping)
	}
	if next.agentID != "" {
		d.reportStatus()
	}
}
