//go:build !windows

package updater

import (
	"errors"
	"os"
	"syscall"
)

func lockProgramFile(file *os.File) error {
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return ErrProgramUpdateBusy
		}
		return err
	}
	return nil
}

func unlockProgramFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}
