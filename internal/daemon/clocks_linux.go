package daemon

import (
	"time"

	"golang.org/x/sys/unix"
)

// clocks returns CLOCK_BOOTTIME and CLOCK_MONOTONIC. Only the first one runs during sleep.
func clocks() (boot, monotonic time.Duration) {
	read := func(clock int32) time.Duration {
		var ts unix.Timespec
		unix.ClockGettime(clock, &ts) // both exist in every supported kernel
		return time.Duration(ts.Nano())
	}
	return read(unix.CLOCK_BOOTTIME), read(unix.CLOCK_MONOTONIC)
}
