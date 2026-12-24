package daemon

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// serviceCalls is what ControlService does to the service.
type serviceCalls struct {
	setStart    func(startType uint32) error
	start, stop func() error
}

// ControlService enables, disables or restarts the service, see "Controlling the service on
// Windows" in docs/api.md. An error contains the one of Windows. No test may call it.
func ControlService(operation string) error {
	if err := windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32); err != nil {
		return err
	}
	return controlService(operation, serviceCalls{setServiceStart, requestStart, requestStop})
}

// controlService does the second step also when the first one has failed.
func controlService(operation string, calls serviceCalls) error {
	switch operation {
	case "enable":
		return errors.Join(calls.setStart(windows.SERVICE_AUTO_START), calls.start())
	case "disable":
		return errors.Join(calls.setStart(windows.SERVICE_DISABLED), calls.stop())
	case "restart":
		return calls.start()
	}
	return errors.New("invalid arguments")
}

func setServiceStart(startType uint32) error {
	return withService(windows.SERVICE_CHANGE_CONFIG, func(service windows.Handle) error {
		const same = windows.SERVICE_NO_CHANGE
		if err := windows.ChangeServiceConfig(service, same, startType, same, nil, nil, nil, nil, nil, nil, nil); err != nil {
			return fmt.Errorf("change the start of the service: %w", err)
		}
		return nil
	})
}

func requestStart() error {
	return withService(windows.SERVICE_START, func(service windows.Handle) error {
		if err := windows.StartService(service, 0, nil); err != nil && err != windows.ERROR_SERVICE_ALREADY_RUNNING {
			return fmt.Errorf("start the service: %w", err)
		}
		return nil
	})
}

func requestStop() error {
	return withService(windows.SERVICE_STOP, func(service windows.Handle) error {
		var status windows.SERVICE_STATUS
		if err := windows.ControlService(service, windows.SERVICE_CONTROL_STOP, &status); err != nil && err != windows.ERROR_SERVICE_NOT_ACTIVE {
			return fmt.Errorf("stop the service: %w", err)
		}
		return nil
	})
}

func withService(access uint32, do func(service windows.Handle) error) error {
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return fmt.Errorf("open the service control manager: %w", err)
	}
	defer windows.CloseServiceHandle(manager)
	service, err := windows.OpenService(manager, windows.StringToUTF16Ptr(serviceName), access)
	if err != nil {
		return fmt.Errorf("open the service: %w", err)
	}
	defer windows.CloseServiceHandle(service)
	return do(service)
}
