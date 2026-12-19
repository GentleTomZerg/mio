package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
)

func TestDefaultTUNCheckUsesLatestStartupLogBlock(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "mihomo.log")
	requirements := config.RuntimeRequirements{TUN: true}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(`time="1" level=info msg="Start initial configuration in progress"
time="2" level=error msg="Start TUN listening error: configure tun interface: Connect: operation not permitted"
time="3" level=info msg="Start initial configuration in progress"
time="4" level=info msg="[TUN] Tun adapter listening at: 198.18.0.1"
`)
	if err := defaultTUNCheck(context.Background(), requirements, logPath); err != nil {
		t.Fatalf("defaultTUNCheck(success block) error = %v", err)
	}

	write(`time="1" level=info msg="Start initial configuration in progress"
time="2" level=info msg="[TUN] Tun adapter listening at: 198.18.0.1"
time="3" level=info msg="Start initial configuration in progress"
time="4" level=error msg="Start TUN listening error: configure tun interface: Connect: operation not permitted"
`)
	err := defaultTUNCheck(context.Background(), requirements, logPath)
	if err == nil || !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatalf("defaultTUNCheck(failure block) error = %v, want operation not permitted", err)
	}
}

func TestDefaultTUNCheckFallsBackToInterfaceAddress(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "mihomo.log")
	requirements := config.RuntimeRequirements{
		TUN:             true,
		TUNInet4Address: "192.0.2.10",
		TUNInet6Address: "2001:db8::10",
	}
	err := defaultTUNCheck(context.Background(), requirements, logPath)
	if err == nil {
		t.Fatal("defaultTUNCheck(no log, no interface) expected error")
	}
}

func TestTUNCheckResultStatuses(t *testing.T) {
	ok := tunCheckResult(config.RuntimeRequirements{TUN: true}, nil)
	if ok.Name != "tun" || ok.Status != health.StatusPass {
		t.Errorf("pass result = %#v", ok)
	}
	failed := tunCheckResult(config.RuntimeRequirements{TUN: true}, context.DeadlineExceeded)
	if failed.Name != "tun" || failed.Status != health.StatusFail || !strings.Contains(failed.Detail, "deadline") {
		t.Errorf("fail result = %#v", failed)
	}
}
