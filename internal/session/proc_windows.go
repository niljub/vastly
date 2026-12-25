//go:build windows

package session

import (
	"os"

	"golang.org/x/sys/windows"
)

func notifySignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

func processAlive(pid int) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

func interruptUp(pid int) error {
	// Windows cannot deliver os.Interrupt to another process. Ask up to stop
	// through the watched stop file so it still destroys the rental itself.
	_ = pid
	return requestStop()
}
