//go:build windows

package downloader

import (
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

// decodeHostBytes decodes subprocess stdout/stderr on Windows.
// yt-dlp emits bytes in the host's active ANSI code page (e.g. cp936/GBK on a
// stock Chinese Windows console) unless UTF-8 mode is active. Converting non-UTF-8
// bytes via MultiByteToWideChar(CP_ACP) yields the exact Unicode filename that
// yt-dlp wrote via Win32 UTF-16 APIs, keeping os.Stat(outPath) reliable for CJK titles.
func decodeHostBytes(b []byte) string {
	if len(b) == 0 || utf8.Valid(b) {
		return string(b)
	}
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	mbToWC := kernel32.NewProc("MultiByteToWideChar")
	const cpACP = 0
	n, _, _ := mbToWC.Call(
		cpACP,
		0,
		uintptr(unsafe.Pointer(&b[0])),
		uintptr(len(b)),
		0,
		0,
	)
	if n == 0 {
		return string(b)
	}
	buf := make([]uint16, n)
	ret, _, _ := mbToWC.Call(
		cpACP,
		0,
		uintptr(unsafe.Pointer(&b[0])),
		uintptr(len(b)),
		uintptr(unsafe.Pointer(&buf[0])),
		n,
	)
	if ret == 0 {
		return string(b)
	}
	return string(utf16.Decode(buf[:ret]))
}
