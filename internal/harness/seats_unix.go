//go:build unix

package harness

import (
	"os"
	"syscall"
)

// lockSeat takes the file's lock without waiting, and reports whether it did.
func lockSeat(file *os.File) bool {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

// lockFile takes the file's lock, waiting for whoever holds it.
func lockFile(file *os.File) error {
	for {
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != syscall.EINTR {
			return err
		}
	}
}

func unlockSeat(file *os.File) { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }
