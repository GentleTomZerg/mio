//go:build linux || darwin

package platform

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
)

func writeFakeSudo(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sudo")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readCalls(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func TestSudoCommandConstruction(t *testing.T) {
	sudoPath := writeFakeSudo(t, "exit 0\n")
	sudo := &Sudo{Binary: sudoPath}
	cmd, err := sudo.Command("/opt/mihomo", "-d", "/home", "-f", "/runtime")
	if err != nil {
		t.Fatalf("Command() error = %v", err)
	}
	if _, err := sudo.Command("mihomo"); err == nil {
		t.Fatal("Command(relative) expected error")
	}
	want := []string{sudoPath, "-n", "--", "/opt/mihomo", "-d", "/home", "-f", "/runtime"}
	if len(cmd.Args) != len(want) {
		t.Fatalf("Command().Args = %#v, want %#v", cmd.Args, want)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Errorf("Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
}

func TestSudoAuthenticateUsesCachedCredentials(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FAKE_SUDO_CALLS", calls)
	sudo := &Sudo{Binary: writeFakeSudo(t, `
printf '%s\n' "$*" >> "$FAKE_SUDO_CALLS"
exit 0
`)}
	if err := sudo.Authenticate(context.Background()); err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	got := readCalls(t, calls)
	if len(got) != 1 || got[0] != "-n -v" {
		t.Fatalf("sudo calls = %#v, want only cached check", got)
	}
}

func TestSudoAuthenticateFallsBackToInteractive(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FAKE_SUDO_CALLS", calls)
	sudo := &Sudo{Binary: writeFakeSudo(t, `
printf '%s\n' "$*" >> "$FAKE_SUDO_CALLS"
if [ "$1" = "-n" ]; then
  echo "sudo: a password is required" >&2
  exit 1
fi
exit 0
`)}
	if err := sudo.Authenticate(context.Background()); err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	got := readCalls(t, calls)
	want := []string{"-n -v", "-v"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("sudo calls = %#v, want %#v", got, want)
	}
}

func TestSudoAuthenticateNoTerminalFailsActionably(t *testing.T) {
	sudo := &Sudo{Binary: writeFakeSudo(t, `
echo "sudo: a terminal is required to read the password; either use the -S option to read from standard input or configure an askpass helper" >&2
exit 1
`)}
	err := sudo.Authenticate(context.Background())
	if err == nil {
		t.Fatal("Authenticate() expected error")
	}
	if !errors.Is(err, ErrElevationUnavailable) {
		t.Errorf("error = %v, want ErrElevationUnavailable", err)
	}
	for _, want := range []string{"interactive terminal", "terminal is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
}

func TestSudoSignalUsesKillAfterAuthentication(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FAKE_SUDO_CALLS", calls)
	sudo := &Sudo{Binary: writeFakeSudo(t, `
printf '%s\n' "$*" >> "$FAKE_SUDO_CALLS"
exit 0
`)}
	if err := sudo.Signal(context.Background(), 4242, syscall.SIGTERM); err != nil {
		t.Fatalf("Signal() error = %v", err)
	}
	got := readCalls(t, calls)
	if len(got) != 2 {
		t.Fatalf("sudo calls = %#v, want auth + kill", got)
	}
	if got[0] != "-n -v" {
		t.Errorf("auth call = %q, want -n -v", got[0])
	}
	kill := got[1]
	if !strings.HasPrefix(kill, "-n -- ") || !strings.Contains(kill, "-TERM 4242") {
		t.Errorf("kill call = %q, want sudo kill -TERM 4242", kill)
	}
	if !strings.HasSuffix(kill, " 4242") {
		t.Errorf("kill call = %q, want pid suffix", kill)
	}
}

func TestSudoSignalReportsMissingProcess(t *testing.T) {
	sudo := &Sudo{Binary: writeFakeSudo(t, `
if [ "$1" = "-n" ] && [ "$2" = "-v" ]; then exit 0; fi
echo "No such process" >&2
exit 1
`)}
	err := sudo.Signal(context.Background(), 99999999, syscall.SIGTERM)
	if !errors.Is(err, ErrProcessNotFound) {
		t.Fatalf("Signal(missing) error = %v, want ErrProcessNotFound", err)
	}
}

func TestDescendantPIDsFindsChild(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	deadline := time.Now().Add(2 * time.Second)
	for {
		pids, err := DescendantPIDs(os.Getpid())
		if err != nil {
			t.Fatalf("DescendantPIDs() error = %v", err)
		}
		found := false
		for _, pid := range pids {
			if pid == cmd.Process.Pid {
				found = true
				break
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("DescendantPIDs(%d) = %v, missing child %d", os.Getpid(), pids, cmd.Process.Pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
