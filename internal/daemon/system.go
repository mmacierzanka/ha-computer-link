package daemon

import (
	"context"
	"io"
	"net"
)

var (
	errBlocked           = &problem{"blocked", "Another program is blocking shutdown and restart"}
	errNoSession         = &problem{"no_session", "There is no graphical session to lock"}
	errLockUnconfirmed   = &problem{"lock_unconfirmed", "The desktop didn't confirm that the screen is locked"}
	errUnlockNotAllowed  = &problem{"unlock_not_allowed", "Unlocking isn't turned on on this computer, or the connection isn't encrypted"}
	errNoActiveSession   = &problem{"no_session", "The screen shows no graphical session of a user"}
	errUnlockUnconfirmed = &problem{"unlock_unconfirmed", "The desktop didn't confirm that the screen is unlocked"}
)

// screen is a graphical session of a user on this computer.
type screen struct {
	id     string
	user   string
	active bool // the one that its seat shows
	locked bool
}

// system is what the daemon needs from the operating system.
type system interface {
	// scheduled returns the pending power-off or restart, nil when there is none. A restart into
	// another system is returned as it was given to schedule.
	scheduled(ctx context.Context) (*shutdownStatus, error)
	// schedule replaces what is pending. It returns errBlocked when an inhibitor blocks shutdown.
	schedule(ctx context.Context, next shutdownStatus) error
	cancel(ctx context.Context) error
	screens(ctx context.Context) ([]screen, error)
	// lockScreen only asks the desktop to lock, which then reports it as locked.
	lockScreen(ctx context.Context, id string) error
	// unlockScreen is the same for unlocking.
	unlockScreen(ctx context.Context, id string) error
	// authorize tells whether the program at the other end of conn may act as an administrator.
	// It may block while the user types the password.
	authorize(ctx context.Context, conn net.Conn) (bool, error)
	// authorizeRestart tells non-interactively whether the program at the other end of conn
	// may restart the computer into another system. It never shows a prompt.
	authorizeRestart(ctx context.Context, conn net.Conn) (bool, error)
	// preparing tells whether the computer is going to sleep, and the reason for the bye
	// when it is shutting down.
	preparing(ctx context.Context) (sleep bool, shutdown string, err error)
	// delaySleep makes sleep wait until the returned lock is closed.
	delaySleep(ctx context.Context) (io.Closer, error)
	// bootVariables returns nil when the system can't restart into another one. A dry run never calls it.
	bootVariables() bootVariables
}
