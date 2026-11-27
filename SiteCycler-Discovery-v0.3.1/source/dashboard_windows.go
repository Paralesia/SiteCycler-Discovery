//go:build windows

package main

import (
	"strings"
	"syscall"
	"unsafe"
)

// Chrome --app windows are not guaranteed to allow JavaScript window.close().
// Close only windows bearing our dashboard's exact title prefix. This does
// not close ordinary Chrome windows or the user's regular tabs.
func closeDashboardWindows() {
	dll := syscall.NewLazyDLL("user32.dll")
	enum := dll.NewProc("EnumWindows")
	getLen := dll.NewProc("GetWindowTextLengthW")
	getText := dll.NewProc("GetWindowTextW")
	post := dll.NewProc("PostMessageW")
	callback := syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		n, _, _ := getLen.Call(hwnd)
		if n == 0 || n > 1024 {
			return 1
		}
		buf := make([]uint16, n+1)
		got, _, _ := getText.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if got == 0 {
			return 1
		}
		title := syscall.UTF16ToString(buf)
		if strings.HasPrefix(title, "Site Cycler — Discovery Sweep") {
			const wmClose = 0x0010
			post.Call(hwnd, wmClose, 0, 0)
		}
		return 1
	})
	enum.Call(callback, 0)
}
