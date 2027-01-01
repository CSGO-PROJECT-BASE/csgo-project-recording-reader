//go:build !windows

package main

import (
	"os"
	"syscall"
)

// lockFile takes the "only one copy at a time" lock; false when another copy
// already holds it.
func lockFile(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}
