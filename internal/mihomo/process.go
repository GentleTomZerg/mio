package mihomo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/GentleTomZerg/mio/internal/platform"
)

// LaunchOptions controls process privilege for one launch.
type LaunchOptions struct {
	Elevated bool
}

// Process validates, launches, checks, and stops the owned mihomo process.
type Process struct {
	Binary    string
	Home      string
	LogsDir   string
	Elevation platform.Elevation
}

// NewProcess constructs the concrete process adapter.
func NewProcess(binary, home, logsDir string) *Process {
	return &Process{Binary: binary, Home: home, LogsDir: logsDir, Elevation: platform.NewSudo()}
}

// Authenticate ensures privileged operations can run when elevation is needed.
func (p *Process) Authenticate(ctx context.Context) error {
	if platform.RunningAsRoot() {
		return nil
	}
	if p.Elevation == nil {
		return fmt.Errorf("%w: no privilege adapter configured", platform.ErrElevationUnavailable)
	}
	return p.Elevation.Authenticate(ctx)
}

// ResolveBinary resolves the configured executable to an absolute path.
func (p *Process) ResolveBinary() (string, error) {
	return ResolveBinaryPath(p.Binary)
}

// ResolveBinaryPath resolves an executable name or path to an absolute,
// executable, symlink-resolved path.
func ResolveBinaryPath(binary string) (string, error) {
	if strings.TrimSpace(binary) == "" {
		return "", fmt.Errorf("mihomo binary is not configured")
	}
	var path string
	if strings.ContainsRune(binary, os.PathSeparator) {
		absolute, err := filepath.Abs(binary)
		if err != nil {
			return "", fmt.Errorf("resolve mihomo binary %q: %w", binary, err)
		}
		path = absolute
	} else {
		found, err := exec.LookPath(binary)
		if err != nil {
			return "", fmt.Errorf("find mihomo binary %q on PATH: %w", binary, err)
		}
		path = found
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("inspect mihomo binary %s: %w", path, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("mihomo binary %s is a directory", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("mihomo binary %s is not executable", path)
	}
	return path, nil
}

// Validate runs mihomo's offline config validation against the candidate.
func (p *Process) Validate(ctx context.Context, runtimePath string) error {
	binary, err := p.ResolveBinary()
	if err != nil {
		return err
	}
	if p.Home == "" {
		return fmt.Errorf("mihomo home directory is not configured")
	}
	validateCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(validateCtx, binary, "-t", "-d", p.Home, "-f", runtimePath)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		if validateCtx.Err() != nil {
			return fmt.Errorf("mihomo validation failed: %w", validateCtx.Err())
		}
		return fmt.Errorf("mihomo validation failed: %w", err)
	}
	return nil
}

// Launch starts mihomo detached from the CLI context and captures identity.
func (p *Process) Launch(ctx context.Context, runtimePath string, opts LaunchOptions) (Instance, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Instance{}, fmt.Errorf("launch mihomo: %w", err)
	}
	binary, err := p.ResolveBinary()
	if err != nil {
		return Instance{}, err
	}
	if p.Home == "" {
		return Instance{}, fmt.Errorf("mihomo home directory is not configured")
	}
	elevated := opts.Elevated && !platform.RunningAsRoot()
	if elevated {
		if err := p.Authenticate(ctx); err != nil {
			return Instance{}, fmt.Errorf("authenticate elevation: %w", err)
		}
	}
	if err := ensureUserOwnedDir(p.Home, "upstream home"); err != nil {
		return Instance{}, fmt.Errorf("prepare mihomo home: %w", err)
	}
	if err := ensureUserOwnedDir(filepath.Join(p.Home, "proxy_providers"), "provider cache directory"); err != nil {
		return Instance{}, fmt.Errorf("prepare mihomo home: %w", err)
	}

	stdin, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		return Instance{}, fmt.Errorf("open null stdin: %w", err)
	}
	var output *os.File
	if p.LogsDir != "" {
		if err := ensurePrivateDir(p.LogsDir); err != nil {
			_ = stdin.Close()
			return Instance{}, fmt.Errorf("prepare runtime logs directory: %w", err)
		}
		logPath := filepath.Join(p.LogsDir, "mihomo.log")
		if err := rotateRuntimeLog(logPath); err != nil {
			_ = stdin.Close()
			return Instance{}, err
		}
		output, err = os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			_ = stdin.Close()
			return Instance{}, fmt.Errorf("open runtime log %s: %w", logPath, err)
		}
		_ = output.Chmod(0o600)
	} else {
		output, err = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			_ = stdin.Close()
			return Instance{}, fmt.Errorf("open null stdout: %w", err)
		}
	}

	var cmd *exec.Cmd
	if elevated {
		cmd, err = p.Elevation.Command(binary, "-d", p.Home, "-f", runtimePath)
		if err != nil {
			_ = stdin.Close()
			_ = output.Close()
			return Instance{}, fmt.Errorf("prepare elevated mihomo launch: %w", err)
		}
	} else {
		cmd = exec.Command(binary, "-d", p.Home, "-f", runtimePath)
	}
	cmd.Stdin = stdin
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.Dir = p.Home
	if elevated {
		// Keep the controlling terminal and parent PID so sudo reuses the
		// credential timestamp from Authenticate, while a separate process
		// group keeps terminal signals away from the child.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = output.Close()
		return Instance{}, fmt.Errorf("launch mihomo: %w", err)
	}
	_ = stdin.Close()
	_ = output.Close()

	pid := cmd.Process.Pid
	if !elevated {
		go func() {
			_ = cmd.Wait()
		}()
		identity, err := inspectProcess(pid)
		if err != nil {
			if !errors.Is(err, platform.ErrProcessNotFound) {
				_ = platform.Terminate(pid)
			}
			return Instance{}, fmt.Errorf("inspect launched mihomo pid %d: %w", pid, err)
		}
		return FromIdentity(identity), nil
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	identity, err := p.waitElevatedIdentity(ctx, pid, binary, runtimePath, waitCh)
	if err != nil {
		return Instance{}, err
	}
	return FromIdentity(identity), nil
}

func (p *Process) waitElevatedIdentity(ctx context.Context, launcherPID int, binary, runtimePath string, waitCh <-chan error) (platform.ProcessIdentity, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case err := <-waitCh:
			if err != nil {
				return platform.ProcessIdentity{}, fmt.Errorf("launch mihomo with sudo: %w", err)
			}
			return platform.ProcessIdentity{}, fmt.Errorf("elevated launcher exited before mihomo started")
		default:
		}
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return platform.ProcessIdentity{}, fmt.Errorf("launch mihomo with sudo: %w", err)
			}
		}
		candidates := []int{launcherPID}
		if descendants, err := descendantPIDs(launcherPID); err == nil {
			candidates = append(candidates, descendants...)
		}
		for _, candidate := range candidates {
			identity, err := inspectProcess(candidate)
			if err != nil {
				continue
			}
			if identity.UID != 0 || !matchesLaunch(identity, binary, p.Home, runtimePath) {
				continue
			}
			return identity, nil
		}
		if time.Now().After(deadline) {
			return platform.ProcessIdentity{}, fmt.Errorf("timed out waiting for elevated mihomo process to start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Check verifies that inst still identifies the live owned process.
func (p *Process) Check(inst Instance) (platform.ProcessIdentity, error) {
	return inst.Verify()
}

// LocateAll finds live owned mihomo processes for several runtime paths with
// one process-table scan. The result is keyed by the cleaned runtime path.
func (p *Process) LocateAll(ctx context.Context, runtimePaths []string) (map[string][]Instance, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	result := make(map[string][]Instance)
	if len(runtimePaths) == 0 {
		return result, nil
	}
	binary, err := p.ResolveBinary()
	if err != nil {
		return nil, err
	}
	want := make(map[string]string, len(runtimePaths))
	for _, path := range runtimePaths {
		if path == "" {
			return nil, fmt.Errorf("locate mihomo process: runtime path is empty")
		}
		clean := filepath.Clean(path)
		want[clean] = clean
		result[clean] = nil
	}
	wantHome := ""
	if p.Home != "" {
		wantHome = filepath.Clean(p.Home)
	}
	lines, err := commandLines()
	if err != nil {
		return nil, err
	}
	for pid, args := range lines {
		runtimeArg := argValue(args, "-f")
		if runtimeArg == "" {
			continue
		}
		clean := filepath.Clean(runtimeArg)
		if _, ok := want[clean]; !ok {
			continue
		}
		identity, err := inspectProcess(pid)
		if err != nil {
			continue
		}
		if identity.UID != os.Getuid() && identity.UID != 0 {
			continue
		}
		if !matchesLaunch(identity, binary, wantHome, clean) {
			continue
		}
		result[clean] = append(result[clean], FromIdentity(identity))
	}
	return result, nil
}

// Locate finds live owned mihomo processes launched with runtimePath. It is
// used to discover an interrupted launch whose identity was not yet persisted.
func (p *Process) Locate(ctx context.Context, runtimePath string) ([]Instance, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if runtimePath == "" {
		return nil, fmt.Errorf("locate mihomo process: runtime path is empty")
	}
	binary, err := p.ResolveBinary()
	if err != nil {
		return nil, err
	}
	identities, err := listProcesses()
	if err != nil {
		return nil, err
	}
	wantPath := filepath.Clean(runtimePath)
	wantHome := ""
	if p.Home != "" {
		wantHome = filepath.Clean(p.Home)
	}
	matches := make([]Instance, 0, 1)
	for _, identity := range identities {
		if identity.UID != os.Getuid() && identity.UID != 0 {
			continue
		}
		if !matchesLaunch(identity, binary, wantHome, wantPath) {
			continue
		}
		matches = append(matches, FromIdentity(identity))
	}
	return matches, nil
}

func matchesLaunch(identity platform.ProcessIdentity, binary, home, runtimePath string) bool {
	matchesBinary := sameExecutable(binary, identity.Executable)
	if !matchesBinary {
		// Script or wrapper binaries may report the interpreter as executable
		// with the configured target in the following argument.
		for i := 0; i < len(identity.Arguments) && i < 2; i++ {
			if sameExecutable(binary, identity.Arguments[i]) {
				matchesBinary = true
				break
			}
		}
	}
	if !matchesBinary {
		return false
	}
	gotRuntime := argValue(identity.Arguments, "-f")
	if gotRuntime == "" || filepath.Clean(gotRuntime) != filepath.Clean(runtimePath) {
		return false
	}
	if home != "" {
		gotHome := argValue(identity.Arguments, "-d")
		if gotHome == "" || filepath.Clean(gotHome) != filepath.Clean(home) {
			return false
		}
	}
	return true
}

func argValue(arguments []string, flag string) string {
	for i := 0; i+1 < len(arguments); i++ {
		if arguments[i] == flag {
			return arguments[i+1]
		}
	}
	return ""
}

// Stop signals only the verified owned instance, waits for exit, and escalates
// to SIGKILL after a bounded wait. Already-exited or reused PIDs succeed.
func (p *Process) Stop(ctx context.Context, inst Instance) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := inst.Verify(); err != nil {
		if errors.Is(err, ErrProcessExited) {
			return nil
		}
		return err
	}
	if err := p.signal(ctx, inst, syscall.SIGTERM); err != nil {
		if errors.Is(err, platform.ErrProcessNotFound) {
			return nil
		}
		return fmt.Errorf("terminate owned process %d: %w", inst.PID, err)
	}

	deadline := time.Now().Add(5 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	for time.Now().Before(deadline) {
		if exited, err := processExitedOrReused(inst); err != nil {
			return err
		} else if exited {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for owned process %d exit: %w", inst.PID, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if exited, err := processExitedOrReused(inst); err != nil {
		return err
	} else if exited {
		return nil
	}

	if err := p.signal(ctx, inst, syscall.SIGKILL); err != nil {
		if errors.Is(err, platform.ErrProcessNotFound) {
			return nil
		}
		return fmt.Errorf("kill owned process %d: %w", inst.PID, err)
	}
	killDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(killDeadline) {
		if exited, err := processExitedOrReused(inst); err != nil {
			return err
		} else if exited {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	if exited, err := processExitedOrReused(inst); err != nil {
		return err
	} else if exited {
		return nil
	}
	return fmt.Errorf("owned process %d did not exit after SIGKILL", inst.PID)
}

func (p *Process) signal(ctx context.Context, inst Instance, sig syscall.Signal) error {
	if platform.NeedsElevation(inst.UID) {
		if p.Elevation == nil {
			return fmt.Errorf("%w: no privilege adapter configured", platform.ErrElevationUnavailable)
		}
		return p.Elevation.Signal(ctx, inst.PID, sig)
	}
	if sig == syscall.SIGTERM {
		return platform.Terminate(inst.PID)
	}
	return platform.Kill(inst.PID)
}

func processExitedOrReused(inst Instance) (bool, error) {
	_, err := inst.Verify()
	if err == nil {
		return false, nil
	}
	if errors.Is(err, ErrProcessExited) || errors.Is(err, ErrIdentityMismatch) {
		return true, nil
	}
	return false, err
}

const (
	maxRuntimeLogBytes = 8 << 20
	maxRuntimeLogFiles = 2
)

func rotateRuntimeLog(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("inspect runtime log %s: %w", path, err)
	}
	if info.Size() < maxRuntimeLogBytes {
		return nil
	}
	for i := maxRuntimeLogFiles - 1; i >= 1; i-- {
		oldPath := fmt.Sprintf("%s.%d", path, i)
		nextPath := fmt.Sprintf("%s.%d", path, i+1)
		if i == maxRuntimeLogFiles-1 {
			_ = os.Remove(oldPath)
			continue
		}
		if err := os.Rename(oldPath, nextPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("rotate runtime log %s: %w", oldPath, err)
		}
	}
	if err := os.Rename(path, path+".1"); err != nil {
		return fmt.Errorf("rotate runtime log %s: %w", path, err)
	}
	return nil
}

func ensurePrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	return os.Chmod(path, 0o700)
}

func ensureUserOwnedDir(path, label string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("%s %s is not writable by the invoking user: run 'sudo chown -R %d:%d %s' once to repair root-owned legacy files", label, path, os.Getuid(), os.Getgid(), path)
		}
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s %s is not a directory", label, path)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && !platform.RunningAsRoot() && int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("%s %s is owned by uid %d, not the invoking user %d: run 'sudo chown -R %d:%d %s' once to repair root-owned legacy files", label, path, stat.Uid, os.Getuid(), os.Getuid(), os.Getgid(), path)
	}
	return nil
}
