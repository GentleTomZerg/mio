package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/platform"
)

// TUNCheckFunc verifies that TUN came up for the active process. The logPath
// identifies the runtime log, and tests may inject a replacement.
type TUNCheckFunc func(ctx context.Context, requirements config.RuntimeRequirements, logPath string) error

func (a *App) tunLogPath() string {
	return filepath.Join(a.Paths.StateDir, "logs", "mihomo.log")
}

func (a *App) checkTUN(ctx context.Context, requirements config.RuntimeRequirements) error {
	if !requirements.TUN {
		return nil
	}
	check := a.TUNCheck
	if check == nil {
		check = defaultTUNCheck
	}
	return check(ctx, requirements, a.tunLogPath())
}

func (a *App) tunCheck(ctx context.Context, requirements config.RuntimeRequirements) health.CheckResult {
	if !requirements.TUN {
		return health.CheckResult{Name: "tun", Status: health.StatusInfo, Detail: "not enabled"}
	}
	return tunCheckResult(requirements, a.checkTUN(ctx, requirements))
}

func tunCheckResult(_ config.RuntimeRequirements, err error) health.CheckResult {
	if err == nil {
		return health.CheckResult{Name: "tun", Status: health.StatusPass, Detail: "TUN interface active"}
	}
	detail := strings.Join(strings.Fields(err.Error()), " ")
	if len(detail) > 240 {
		detail = detail[:237] + "..."
	}
	return health.CheckResult{Name: "tun", Status: health.StatusFail, Detail: detail}
}

func defaultTUNCheck(ctx context.Context, requirements config.RuntimeRequirements, logPath string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	status, detail := tunLogStatus(logPath)
	switch status {
	case tunLogSuccess:
		return nil
	case tunLogFailure:
		if detail == "" {
			detail = "mihomo reported a TUN startup failure"
		}
		return fmt.Errorf("TUN startup failed: %s", detail)
	}
	addresses := make([]string, 0, 2)
	if requirements.TUNInet4Address != "" {
		addresses = append(addresses, requirements.TUNInet4Address)
	}
	if requirements.TUNInet6Address != "" {
		addresses = append(addresses, requirements.TUNInet6Address)
	}
	active, err := platform.TUNInterfaceActive(requirements.TUNInterfaceName, addresses)
	if err != nil {
		return fmt.Errorf("inspect TUN interface: %w", err)
	}
	if active {
		return nil
	}
	return fmt.Errorf("TUN interface is not active")
}

type tunLogState int

const (
	tunLogUnknown tunLogState = iota
	tunLogSuccess
	tunLogFailure
)

func tunLogStatus(path string) (tunLogState, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tunLogUnknown, ""
	}
	state := tunLogUnknown
	detail := ""
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		if strings.Contains(line, "Start initial configuration in progress") {
			state = tunLogUnknown
			detail = ""
			continue
		}
		if strings.Contains(line, "Start TUN listening error:") {
			state = tunLogFailure
			detail = tunLogMessage(line)
			continue
		}
		if strings.Contains(line, "Tun adapter listening at:") {
			state = tunLogSuccess
			detail = ""
		}
	}
	return state, detail
}

func tunLogMessage(line string) string {
	if index := strings.Index(line, "msg="); index >= 0 {
		line = line[index+len("msg="):]
	}
	line = strings.TrimSpace(line)
	line = strings.Trim(line, `"`)
	line = strings.Join(strings.Fields(line), " ")
	if len(line) > 200 {
		line = line[:197] + "..."
	}
	return line
}
