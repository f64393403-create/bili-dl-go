//go:build windows

package ui

import (
	"syscall"
	"unsafe"
)

const (
	stdErrorHandle                  = ^uintptr(12 - 1) // DWORD(-12) = STD_ERROR_HANDLE
	enableVirtualTerminalProcessing = 0x0004
)

func enableWindowsVT() bool {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getStdHandle := kernel32.NewProc("GetStdHandle")
	getConsoleMode := kernel32.NewProc("GetConsoleMode")
	setConsoleMode := kernel32.NewProc("SetConsoleMode")

	handle, _, _ := getStdHandle.Call(stdErrorHandle)
	if handle == 0 || handle == ^uintptr(0) {
		return false
	}
	var mode uint32
	ret, _, _ := getConsoleMode.Call(handle, uintptr(unsafe.Pointer(&mode)))
	if ret == 0 {
		return false
	}
	ret, _, _ = setConsoleMode.Call(handle, uintptr(mode|enableVirtualTerminalProcessing))
	return ret != 0
}
