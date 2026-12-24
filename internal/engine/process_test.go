package engine

import (
	"os/exec"
	"time"

	"golang.org/x/sys/windows"
)

func waitForProcessStable(cmd *exec.Cmd, window time.Duration) bool {
	if cmd == nil || cmd.Process == nil {
		return false
	}

	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)

	event, err := windows.WaitForSingleObject(handle, uint32(window.Milliseconds()))
	if err != nil {
		return isProcessAlive(cmd)
	}
	return event == uint32(windows.WAIT_TIMEOUT)
}

func isProcessAlive(cmd *exec.Cmd) bool {
	if cmd == nil || cmd.Process == nil || cmd.ProcessState != nil {
		return false
	}

	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)

	status, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return true
	}

	return status == uint32(windows.WAIT_TIMEOUT)
}
