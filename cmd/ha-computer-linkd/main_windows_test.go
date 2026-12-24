package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

const asProgram = "HA_COMPUTER_LINK_TEST_AS_PROGRAM"

// TestMain lets the tests start this program with other arguments, but without the real operations.
func TestMain(m *testing.M) {
	if os.Getenv(asProgram) == "" {
		os.Exit(m.Run())
	}
	controlService = func(operation string) error {
		fmt.Println("operation:", operation)
		if operation == "disable" {
			return errors.Join(fmt.Errorf("first: %w", syscall.ERROR_ACCESS_DENIED), syscall.ERROR_FILE_NOT_FOUND)
		}
		return nil
	}
	main()
}

func TestControlServiceArguments(t *testing.T) {
	for _, tc := range []struct {
		args     string
		accepted bool
	}{
		{"--control-service enable", true},
		{"--control-service", false},
		{"--control-service enable other", false},
		{"--control-service enable --dry-run", false},
		{"--control-service=false enable", false},
		{"--control-service --dry-run enable", false},
		{`--control-service --state-dir C:\other enable`, false},
		{`--control-service --socket \\.\pipe\other enable`, false},
		{"--control-service --lock-session enable", false},
		{"--control-service --admin-request enable", false},
		{"--control-service --admin-request 0 S-1-5-18", false},
	} {
		program := exec.Command(os.Args[0], strings.Fields(tc.args)...)
		program.Env = append(os.Environ(), asProgram+"=1")
		output, err := program.CombinedOutput()
		want := errArguments.Error()
		if tc.accepted {
			want = "operation: enable"
		}
		if got := strings.TrimSpace(string(output)); got != want || (err == nil) != tc.accepted {
			t.Errorf("%s: %q, %v", tc.args, got, err)
		}
	}
}

func TestControlServiceExitCode(t *testing.T) {
	program := exec.Command(os.Args[0], "--control-service", "disable")
	program.Env = append(os.Environ(), asProgram+"=1")
	var exit *exec.ExitError
	if err := program.Run(); !errors.As(err, &exit) || exit.ExitCode() != int(syscall.ERROR_ACCESS_DENIED) {
		t.Errorf("got %v, want the code of the first error", err)
	}
}
