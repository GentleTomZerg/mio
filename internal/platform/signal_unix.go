//go:build linux || darwin

package platform

import (
	"errors"
	"fmt"
	"syscall"
)

// Terminate sends SIGTERM to pid.
func Terminate(pid int) error {
	return signal(pid, syscall.SIGTERM)
}

// Kill sends SIGKILL to pid.
func Kill(pid int) error {
	return signal(pid, syscall.SIGKILL)
}

func signal(pid int, sig syscall.Signal) error {
	if err := syscall.Kill(pid, sig); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("%w: pid %d", ErrProcessNotFound, pid)
		}
		return fmt.Errorf("signal pid %d: %w", pid, err)
	}
	return nil
}
