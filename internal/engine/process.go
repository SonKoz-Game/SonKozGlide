package engine

import (
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// legacyProcesses did the packet work in older releases. Left running, one
// would change the same connections a second time.
var legacyProcesses = []string{"winws.exe", "sk_broker.exe"}

var legacyComponents = []string{"winws.exe", "sk_broker.exe", "cygwin1.dll", "WinDivert.dll", "list.txt"}

const processExitWait = 2 * time.Second

func CleanOldServices() {
	if terminateProcessesByName(legacyProcesses, processExitWait) {
		return
	}
	for _, name := range legacyProcesses {
		runHidden(3*time.Second, "taskkill", "/F", "/IM", name, "/T")
	}
}

func terminateProcessesByName(names []string, wait time.Duration) bool {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(snapshot)

	ok := true
	var handles []windows.Handle
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if !imageNameMatches(windows.UTF16ToString(entry.ExeFile[:]), names) {
			continue
		}

		handle, openErr := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, entry.ProcessID)
		if openErr != nil {
			ok = false
			continue
		}
		_ = windows.TerminateProcess(handle, 1)
		handles = append(handles, handle)
	}

	deadline := time.Now().Add(wait)
	for _, handle := range handles {
		remaining := time.Until(deadline)
		if remaining < 0 {
			remaining = 0
		}
		event, waitErr := windows.WaitForSingleObject(handle, uint32(remaining.Milliseconds()))
		if waitErr != nil || event != windows.WAIT_OBJECT_0 {
			ok = false
		}
		_ = windows.CloseHandle(handle)
	}
	return ok
}

func imageNameMatches(image string, names []string) bool {
	for _, name := range names {
		if strings.EqualFold(image, name) {
			return true
		}
	}
	return false
}

func processUptime() time.Duration {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exit, &kernel, &user); err != nil {
		return 0
	}
	return time.Since(time.Unix(0, creation.Nanoseconds()))
}
