package daemon

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

func TestControlService(t *testing.T) {
	automatic, disabled := fmt.Sprint("start type ", windows.SERVICE_AUTO_START), fmt.Sprint("start type ", windows.SERVICE_DISABLED)
	for _, tc := range []struct {
		operation string
		steps     []string
	}{
		{"enable", []string{automatic, "start"}},
		{"disable", []string{disabled, "stop"}},
		{"restart", []string{"start"}},
		{"", nil},
		{"stop", nil},
		{"Enable", nil},
		{"enable ", nil},
		{"ha-computer-linkd", nil},
	} {
		for _, failure := range []error{nil, windows.ERROR_ACCESS_DENIED} {
			var steps []string
			step := func(name string) error {
				steps = append(steps, name)
				return failure
			}
			err := controlService(tc.operation, serviceCalls{
				setStart: func(startType uint32) error { return step(fmt.Sprint("start type ", startType)) },
				start:    func() error { return step("start") },
				stop:     func() error { return step("stop") },
			})
			if !slices.Equal(steps, tc.steps) {
				t.Errorf("%q with %v: %q, want %q", tc.operation, failure, steps, tc.steps)
			}
			if tc.steps == nil {
				if err == nil {
					t.Errorf("%q is accepted", tc.operation)
				}
			} else if !errors.Is(err, failure) {
				t.Errorf("%q: %v, want %v", tc.operation, err, failure)
			}
		}
	}
}
