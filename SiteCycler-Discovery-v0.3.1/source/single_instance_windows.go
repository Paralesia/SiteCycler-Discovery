//go:build windows

package main

import (
	"crypto/sha256"
	"fmt"
	"syscall"
	"unsafe"
)

// Prevent new Site Cycler versions from silently accumulating and competing
// for the same Chrome profile and observation database.
var singletonHandle uintptr

func guardSingleInstance(path string) error {
	dll := syscall.NewLazyDLL("kernel32.dll")
	create := dll.NewProc("CreateMutexW")
	hash := sha256.Sum256([]byte(path))
	name, _ := syscall.UTF16PtrFromString(fmt.Sprintf("Local\\SiteCyclerDiscovery_%x", hash[:8]))
	handle, _, last := create.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if handle == 0 {
		return fmt.Errorf("unable to create Site Cycler instance mutex: %v", last)
	}
	singletonHandle = handle
	if last == syscall.ERROR_ALREADY_EXISTS {
		return fmt.Errorf("Site Cycler is already running. Please use or exit the existing window before launching another copy")
	}
	return nil
}
