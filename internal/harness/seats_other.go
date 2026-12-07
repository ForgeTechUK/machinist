//go:build !unix

package harness

import "os"

// lockSeat always takes the seat where there is no flock: limits apply only
// on Unix.
func lockSeat(*os.File) bool { return true }

func unlockSeat(*os.File) {}
