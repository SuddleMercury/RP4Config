package main

import "golang.org/x/sys/windows"

var (
	user32                        = windows.NewLazySystemDLL("user32.dll")
	procSetProcessDpiAwarenessCtx = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetDpiForSystem           = user32.NewProc("GetDpiForSystem")
	procGetSystemMetrics          = user32.NewProc("GetSystemMetrics")
)

// enableDPI makes the window crisp on high-DPI screens and returns the scale factor.
func enableDPI() float64 {
	if procSetProcessDpiAwarenessCtx.Find() == nil {
		procSetProcessDpiAwarenessCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	}
	scale := 1.0
	if procGetDpiForSystem.Find() == nil {
		if d, _, _ := procGetDpiForSystem.Call(); d > 0 {
			scale = float64(d) / 96.0
		}
	}
	return scale
}

func screenSize() (int, int) {
	w, _, _ := procGetSystemMetrics.Call(0)
	h, _, _ := procGetSystemMetrics.Call(1)
	return int(w), int(h)
}

func windowSize(scale float64) (uint, uint) {
	w, h := int(1280*scale), int(860*scale)
	sw, sh := screenSize()
	if sw > 0 && w > sw*92/100 {
		w = sw * 92 / 100
	}
	if sh > 0 && h > sh*88/100 {
		h = sh * 88 / 100
	}
	return uint(w), uint(h)
}
