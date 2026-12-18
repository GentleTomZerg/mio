// Package platform provides OS-specific process identity and signaling.
package platform

import (
	"errors"
	"time"
)

// ErrProcessNotFound reports that no live process exists for the PID.
var ErrProcessNotFound = errors.New("process not found")

// ProcessIdentity is the launch identity evidence captured for one process.
type ProcessIdentity struct {
	PID        int
	StartToken string
	StartedAt  time.Time
	Executable string
	Arguments  []string
	UID        int
	PPID       int
}
