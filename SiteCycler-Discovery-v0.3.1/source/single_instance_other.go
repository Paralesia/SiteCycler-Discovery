//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var instanceLock *os.File

func guardSingleInstance(path string) error {
	f, e := os.OpenFile(filepath.Join(path, ".site-cycler.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return fmt.Errorf("Site Cycler is already running: %w", e)
	}
	instanceLock = f
	return nil
}
