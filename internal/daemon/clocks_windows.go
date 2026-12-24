package daemon

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	queryInterruptTime         = windows.NewLazySystemDLL("kernelbase.dll").NewProc("QueryInterruptTime")
	queryUnbiasedInterruptTime = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryUnbiasedInterruptTime")
)

// clocks returns the interrupt time with and without the time spent asleep.
func clocks() (boot, monotonic time.Duration) {
	read := func(clock *windows.LazyProc) time.Duration {
		var units uint64 // of 100 ns
		clock.Call(uintptr(unsafe.Pointer(&units)))
		return time.Duration(units) * 100
	}
	return read(queryInterruptTime), read(queryUnbiasedInterruptTime)
}
