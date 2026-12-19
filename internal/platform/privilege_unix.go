//go:build linux || darwin

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ErrElevationUnavailable reports that a privileged operation could not run.
var ErrElevationUnavailable = errors.New("privilege elevation unavailable")

// Elevation runs privileged process operations and signals.
type Elevation interface {
	Authenticate(ctx context.Context) error
	Command(name string, args ...string) (*exec.Cmd, error)
	Signal(ctx context.Context, pid int, sig syscall.Signal) error
}

// Sudo elevates commands through the system sudo binary.
type Sudo struct {
	// Binary overrides the resolved sudo executable (used by tests).
	Binary string
}

// NewSudo constructs the system sudo adapter.
func NewSudo() *Sudo {
	return &Sudo{}
}

// RunningAsRoot reports whether the current process already runs as root.
func RunningAsRoot() bool {
	return os.Geteuid() == 0
}

// NeedsElevation reports whether signaling uid requires sudo elevation.
func NeedsElevation(uid int) bool {
	return uid == 0 && !RunningAsRoot()
}

func (s *Sudo) binary() (string, error) {
	path := "/usr/bin/sudo"
	if s != nil && strings.TrimSpace(s.Binary) != "" {
		path = s.Binary
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: sudo path %q is not absolute", ErrElevationUnavailable, path)
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%w: sudo executable %s is unavailable", ErrElevationUnavailable, path)
	}
	return path, nil
}

// Authenticate verifies or obtains sudo authorization, using cached or
// NOPASSWD credentials first and the invoking terminal second.
func (s *Sudo) Authenticate(ctx context.Context) error {
	if os.Geteuid() == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("authenticate sudo: %w", err)
	}
	path, err := s.binary()
	if err != nil {
		return err
	}
	if _, err := runSudoAuthentication(ctx, path, "-n", "-v"); err == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("authenticate sudo: %w", err)
	}
	if _, err := runSudoAuthentication(ctx, path, "-v"); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("authenticate sudo: %w", ctxErr)
		}
		detail := strings.TrimSpace(err.Error())
		if detail == "" {
			return fmt.Errorf("%w: sudo authentication failed; run in an interactive terminal or configure NOPASSWD sudo for mihomo", ErrElevationUnavailable)
		}
		return fmt.Errorf("%w: sudo authentication failed: %s; run in an interactive terminal or configure NOPASSWD sudo for mihomo", ErrElevationUnavailable, detail)
	}
	return nil
}

func runSudoAuthentication(ctx context.Context, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail == "" {
			detail = err.Error()
		}
		return "", errors.New(sanitizeCommandError(detail))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func sanitizeCommandError(detail string) string {
	detail = strings.Join(strings.Fields(detail), " ")
	if len(detail) > 240 {
		detail = detail[:237] + "..."
	}
	return detail
}

// Command constructs a non-interactive sudo command. Authenticate must succeed
// before the command is started.
func (s *Sudo) Command(name string, args ...string) (*exec.Cmd, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("elevated command name is empty")
	}
	if !filepath.IsAbs(name) {
		return nil, fmt.Errorf("elevated command path %q is not absolute", name)
	}
	path, err := s.binary()
	if err != nil {
		return nil, err
	}
	argv := make([]string, 0, 4+len(args))
	argv = append(argv, "-n", "--", name)
	argv = append(argv, args...)
	return exec.Command(path, argv...), nil
}

// Signal sends a signal to pid through sudo after verifying authentication.
func (s *Sudo) Signal(ctx context.Context, pid int, sig syscall.Signal) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if pid <= 0 {
		return fmt.Errorf("%w: invalid pid %d", ErrProcessNotFound, pid)
	}
	if err := s.Authenticate(ctx); err != nil {
		return err
	}
	killPath, err := killBinary()
	if err != nil {
		return err
	}
	cmd, err := s.Command(killPath, signalArgument(sig), strconv.Itoa(pid))
	if err != nil {
		return err
	}
	cmd.Stdin = nil
	var stderr bytes.Buffer
	cmd.Stdout = nil
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("signal pid %d with sudo: %w", pid, ctxErr)
		}
		if _, inspectErr := Inspect(pid); errors.Is(inspectErr, ErrProcessNotFound) {
			return fmt.Errorf("%w: pid %d", ErrProcessNotFound, pid)
		}
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return fmt.Errorf("signal pid %d with sudo: %w: %s", pid, err, sanitizeCommandError(strings.TrimSpace(stderr.String())))
		}
		return fmt.Errorf("signal pid %d with sudo: %w", pid, err)
	}
	return nil
}

func signalArgument(sig syscall.Signal) string {
	switch sig {
	case syscall.SIGTERM:
		return "-TERM"
	case syscall.SIGKILL:
		return "-KILL"
	case syscall.SIGHUP:
		return "-HUP"
	case syscall.SIGINT:
		return "-INT"
	default:
		return "-" + strconv.Itoa(int(sig))
	}
}

func killBinary() (string, error) {
	for _, candidate := range []string{"/bin/kill", "/usr/bin/kill"} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: kill executable not found", ErrElevationUnavailable)
}
