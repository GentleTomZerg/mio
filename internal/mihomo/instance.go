// Package mihomo controls the owned mihomo process and controller API.
package mihomo

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/GentleTomZerg/mio/internal/platform"
)

// ErrProcessExited reports that the recorded owned process no longer exists.
var ErrProcessExited = errors.New("owned process exited")

// ErrIdentityMismatch reports that the PID does not match stored identity.
var ErrIdentityMismatch = errors.New("process identity mismatch")

var (
	inspectProcess = platform.Inspect
	listProcesses  = platform.List
	commandLines   = platform.ListCommandLines
	descendantPIDs = platform.DescendantPIDs
)

// Instance is the captured identity of a launched mihomo process.
type Instance struct {
	PID        int
	StartedAt  time.Time
	StartToken string
	Executable string
	Arguments  []string
	UID        int
}

// FromIdentity converts a platform observation into a managed instance.
func FromIdentity(identity platform.ProcessIdentity) Instance {
	return Instance{
		PID:        identity.PID,
		StartedAt:  identity.StartedAt.UTC(),
		StartToken: identity.StartToken,
		Executable: identity.Executable,
		Arguments:  append([]string(nil), identity.Arguments...),
		UID:        identity.UID,
	}
}

// Verify rechecks the live process against all stored identity evidence.
func (i Instance) Verify() (platform.ProcessIdentity, error) {
	current, err := inspectProcess(i.PID)
	if err != nil {
		if errors.Is(err, platform.ErrProcessNotFound) {
			return current, fmt.Errorf("%w: pid %d", ErrProcessExited, i.PID)
		}
		return current, fmt.Errorf("inspect owned pid %d: %w", i.PID, err)
	}
	if i.PID <= 0 || i.StartToken == "" || current.StartToken == "" || i.StartToken != current.StartToken {
		return current, fmt.Errorf("%w: launch identity for pid %d does not match", ErrIdentityMismatch, i.PID)
	}
	if i.Executable == "" || current.Executable == "" || !sameExecutable(i.Executable, current.Executable) {
		return current, fmt.Errorf("%w: executable for pid %d does not match", ErrIdentityMismatch, i.PID)
	}
	if len(i.Arguments) == 0 || !equalStrings(i.Arguments, current.Arguments) {
		return current, fmt.Errorf("%w: arguments for pid %d do not match", ErrIdentityMismatch, i.PID)
	}
	if i.UID != current.UID {
		return current, fmt.Errorf("%w: uid for pid %d does not match", ErrIdentityMismatch, i.PID)
	}
	return current, nil
}

func sameExecutable(a, b string) bool {
	return canonicalExecutable(a) == canonicalExecutable(b)
}

func canonicalExecutable(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
