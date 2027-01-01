//go:build windows

package main

import "os"

// On Windows the program is only used by the launcher to find a highlight,
// never for the scan, so there is nothing to lock.
func lockFile(*os.File) bool { return true }
