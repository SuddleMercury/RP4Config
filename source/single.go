package main

import (
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procFindWindowW         = user32.NewProc("FindWindowW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procIsWindowVisible     = user32.NewProc("IsWindowVisible")
)

const windowTitle = "Honeywell RP4 Configurator"

// ensureSingleInstance makes sure only one copy talks to the printer. If another copy has a
// visible window it is brought to the front and this copy exits. Copies with no window
// (left running in the background) are closed, because two programs reading the same USB
// pipe each receive only part of the printer's replies.
func ensureSingleInstance(log func(string, string)) bool {
	name, _ := windows.UTF16PtrFromString("Local\\RP4ConfiguratorSingleInstance")
	_, err := windows.CreateMutex(nil, false, name)
	if err != windows.ERROR_ALREADY_EXISTS {
		return true
	}
	t, _ := windows.UTF16PtrFromString(windowTitle)
	if hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(t))); hwnd != 0 {
		if v, _, _ := procIsWindowVisible.Call(hwnd); v != 0 {
			procShowWindow.Call(hwnd, 9) // SW_RESTORE
			procSetForegroundWindow.Call(hwnd)
			return false
		}
	}
	killOtherCopies(log)
	return true
}

func killOtherCopies(log func(string, string)) {
	self, _ := os.Executable()
	base := strings.ToLower(filepath.Base(self))
	me := uint32(os.Getpid())
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		if pe.ProcessID == me || strings.ToLower(windows.UTF16ToString(pe.ExeFile[:])) != base {
			continue
		}
		if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pe.ProcessID); err == nil {
			windows.TerminateProcess(h, 0)
			windows.CloseHandle(h)
			log("info", "Closed a leftover background copy of the program")
		}
	}
}
