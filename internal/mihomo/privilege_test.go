package mihomo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GentleTomZerg/mio/internal/platform"
)

type fakeElevation struct {
	authCalls    int
	authErr      error
	commandCalls [][]string
	commandHook  func(name string, args ...string) (*exec.Cmd, error)
	signals      []syscall.Signal
	signalPID    int
	signalErr    error
	onSignal     func()
}

func (f *fakeElevation) Authenticate(context.Context) error {
	f.authCalls++
	return f.authErr
}

func (f *fakeElevation) Command(name string, args ...string) (*exec.Cmd, error) {
	call := append([]string{name}, args...)
	f.commandCalls = append(f.commandCalls, call)
	if f.commandHook != nil {
		return f.commandHook(name, args...)
	}
	return exec.Command(name, args...), nil
}

func (f *fakeElevation) Signal(_ context.Context, pid int, sig syscall.Signal) error {
	f.signals = append(f.signals, sig)
	f.signalPID = pid
	if f.onSignal != nil {
		f.onSignal()
	}
	return f.signalErr
}

func TestProcessLaunchElevatedAuthenticatesAndDiscoversRootChild(t *testing.T) {
	binary := writeStubMihomo(t, "trap 'exit 0' TERM\nwhile true; do sleep 0.05; done\n")
	resolvedBinary, err := filepath.EvalSymlinks(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	runtimePath := filepath.Join(root, "runtime.yaml")
	if err := os.WriteFile(runtimePath, []byte("tun:\n  enable: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	elevation := &fakeElevation{}
	process := &Process{Binary: binary, Home: home, LogsDir: filepath.Join(root, "logs"), Elevation: elevation}
	originalInspect := inspectProcess
	originalDescendants := descendantPIDs
	t.Cleanup(func() {
		inspectProcess = originalInspect
		descendantPIDs = originalDescendants
	})
	now := time.Unix(1700000000, 0).UTC()
	inspectProcess = func(pid int) (platform.ProcessIdentity, error) {
		return platform.ProcessIdentity{
			PID:        pid,
			StartedAt:  now,
			StartToken: "root-token",
			Executable: resolvedBinary,
			Arguments:  []string{resolvedBinary, "-d", home, "-f", runtimePath},
			UID:        0,
		}, nil
	}
	descendantPIDs = func(int) ([]int, error) { return nil, nil }

	inst, err := process.Launch(context.Background(), runtimePath, LaunchOptions{Elevated: true})
	if err != nil {
		t.Fatalf("Launch(elevated) error = %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-inst.PID, syscall.SIGKILL)
	})
	if elevation.authCalls != 1 {
		t.Errorf("authenticate calls = %d, want 1", elevation.authCalls)
	}
	if len(elevation.commandCalls) != 1 {
		t.Fatalf("elevation command calls = %#v, want 1", elevation.commandCalls)
	}
	call := elevation.commandCalls[0]
	want := []string{resolvedBinary, "-d", home, "-f", runtimePath}
	if len(call) != len(want) {
		t.Fatalf("elevation command = %#v, want %#v", call, want)
	}
	for i := range want {
		if call[i] != want[i] {
			t.Errorf("command arg[%d] = %q, want %q", i, call[i], want[i])
		}
	}
	if inst.PID <= 0 || inst.UID != 0 || inst.StartToken != "root-token" {
		t.Errorf("instance = %#v, want root identity", inst)
	}
	if info, err := os.Stat(filepath.Join(home, "proxy_providers")); err != nil || !info.IsDir() {
		t.Errorf("proxy_providers dir = %v, err=%v", info, err)
	}
}

func TestProcessLaunchElevatedAuthenticationFailureDoesNotStart(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	binary := writeStubMihomo(t, "touch "+marker+"\nexit 0\n")
	root := t.TempDir()
	home := filepath.Join(root, "home")
	runtimePath := filepath.Join(root, "runtime.yaml")
	if err := os.WriteFile(runtimePath, []byte("tun:\n  enable: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	elevation := &fakeElevation{authErr: errors.New("authorization cancelled")}
	process := &Process{Binary: binary, Home: home, LogsDir: filepath.Join(root, "logs"), Elevation: elevation}
	_, err := process.Launch(context.Background(), runtimePath, LaunchOptions{Elevated: true})
	if err == nil || !strings.Contains(err.Error(), "authorization cancelled") {
		t.Fatalf("Launch(elevated) error = %v, want authorization cancelled", err)
	}
	if elevation.authCalls != 1 {
		t.Errorf("authenticate calls = %d, want 1", elevation.authCalls)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Errorf("launch started process after auth failure: err=%v", statErr)
	}
	if _, statErr := os.Stat(home); !os.IsNotExist(statErr) {
		t.Errorf("launch prepared home after auth failure: err=%v", statErr)
	}
}

func TestProcessStopPrivilegedUsesElevationSignal(t *testing.T) {
	signaled := false
	elevation := &fakeElevation{onSignal: func() { signaled = true }}
	process := &Process{Binary: "/stub/mihomo", Home: "/home", Elevation: elevation}
	inst := Instance{
		PID:        5555,
		StartToken: "root-token",
		Executable: "/stub/mihomo",
		Arguments:  []string{"-d", "/home", "-f", "/runtime.yaml"},
		UID:        0,
	}
	originalInspect := inspectProcess
	t.Cleanup(func() { inspectProcess = originalInspect })
	inspectProcess = func(pid int) (platform.ProcessIdentity, error) {
		if signaled {
			return platform.ProcessIdentity{}, platform.ErrProcessNotFound
		}
		return platform.ProcessIdentity{
			PID:        pid,
			StartToken: inst.StartToken,
			Executable: inst.Executable,
			Arguments:  inst.Arguments,
			UID:        0,
		}, nil
	}
	if err := process.Stop(context.Background(), inst); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if elevation.signalPID != inst.PID || len(elevation.signals) != 1 || elevation.signals[0] != syscall.SIGTERM {
		t.Errorf("signals = %#v pid=%d, want SIGTERM for %d", elevation.signals, elevation.signalPID, inst.PID)
	}
}

func TestProcessLocateIncludesRootOwnedRuntimeProcess(t *testing.T) {
	binary := writeStubMihomo(t, "exit 0\n")
	resolvedBinary, err := filepath.EvalSymlinks(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	runtimePath := filepath.Join(root, "runtime.yaml")
	if err := os.WriteFile(runtimePath, []byte("tun:\n  enable: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	process := &Process{Binary: binary, Home: home, LogsDir: filepath.Join(root, "logs")}
	originalList := listProcesses
	t.Cleanup(func() { listProcesses = originalList })
	listProcesses = func() ([]platform.ProcessIdentity, error) {
		matching := platform.ProcessIdentity{
			PID:        6001,
			StartToken: "root-token",
			Executable: resolvedBinary,
			Arguments:  []string{resolvedBinary, "-d", home, "-f", runtimePath},
			UID:        0,
		}
		foreign := platform.ProcessIdentity{
			PID:        6002,
			StartToken: "other-token",
			Executable: resolvedBinary,
			Arguments:  []string{resolvedBinary, "-d", home, "-f", filepath.Join(root, "other-runtime.yaml")},
			UID:        0,
		}
		return []platform.ProcessIdentity{matching, foreign}, nil
	}
	matches, err := process.Locate(context.Background(), runtimePath)
	if err != nil {
		t.Fatalf("Locate() error = %v", err)
	}
	if len(matches) != 1 || matches[0].PID != 6001 || matches[0].UID != 0 {
		t.Errorf("Locate() = %#v, want root match pid 6001", matches)
	}
}
