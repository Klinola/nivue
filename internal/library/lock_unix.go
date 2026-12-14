//go:build !windows

package library

import (
	"os"

	"golang.org/x/sys/unix"
)

// lock takes an exclusive advisory lock that the OS releases if the process
// dies, so a crash never leaves the library locked.
func lock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
