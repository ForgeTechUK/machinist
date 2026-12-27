//go:build !unix

package harness

import "os"

// lockSeat always takes the seat where there is no flock: limits apply only
// on Unix.
func lockSeat(*os.File) bool { return true }

// lockFile takes no lock where there is no flock.
func lockFile(*os.File) error { return nil }

func unlockSeat(*os.File) {}
