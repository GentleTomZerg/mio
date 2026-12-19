package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/state"
)

// Status is the read-only runtime report returned by Status.
type Status struct {
	Running          bool                 `json:"running"`
	Healthy          bool                 `json:"healthy"`
	SelectedProvider string               `json:"selected_provider"`
	DeployedProvider string               `json:"deployed_provider"`
	Generation       string               `json:"generation"`
	PID              int                  `json:"pid,omitempty"`
	StartedAt        string               `json:"started_at,omitempty"`
	UptimeSeconds    *int64               `json:"uptime_seconds,omitempty"`
	Checks           []health.CheckResult `json:"checks"`
	Warnings         []string             `json:"warnings"`
	RecoveryNeeded   bool                 `json:"recovery_needed"`
	Recovery         []string             `json:"recovery"`
}

// Status inspects committed state and live process facts without mutating.
func (a *App) Status(ctx context.Context) (Status, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return Status{}, err
	}
	pending, pendingExists, err := state.LoadPending(a.Paths.StateDir)
	if err != nil {
		return Status{}, err
	}
	now := a.now()
	status := Status{
		SelectedProvider: "",
		DeployedProvider: "",
		Generation:       "",
		Checks:           make([]health.CheckResult, 0, 9),
		Warnings:         make([]string, 0),
		Recovery:         make([]string, 0),
	}
	if record.Deployment != nil {
		status.DeployedProvider = record.Deployment.Provider
		status.Generation = record.Deployment.Generation
	}

	var selectionErr error
	resolution, err := config.ResolveProvider(config.ResolveInput{
		Catalog:     a.Catalog,
		Preferences: a.Preferences,
		Persisted:   record.SelectedProvider,
	})
	if err != nil {
		selectionErr = err
	} else {
		status.SelectedProvider = resolution.Name
	}

	recoveryReasons := make([]string, 0)
	if pendingExists {
		recoveryReasons = append(recoveryReasons, fmt.Sprintf("pending %s operation requires recovery", pending.Operation))
	}

	processCheck := health.CheckResult{Name: "process", Status: health.StatusFail, Detail: "no managed instance"}
	var liveInst *mihomo.Instance
	running := false
	if record.Instance != nil {
		inst := instanceFromState(record.Instance)
		identity, checkErr := a.Process.Check(inst)
		switch {
		case checkErr == nil:
			running = true
			liveInst = &inst
			processCheck = health.CheckResult{Name: "process", Status: health.StatusPass, Detail: fmt.Sprintf("owned process alive (pid %d)", inst.PID)}
			status.PID = identity.PID
			startedAt := identity.StartedAt
			if startedAt.IsZero() {
				startedAt = inst.StartedAt
			}
			if !startedAt.IsZero() {
				status.StartedAt = startedAt.UTC().Format(time.RFC3339)
				uptime := int64(now.Sub(startedAt) / time.Second)
				if uptime < 0 {
					uptime = 0
				}
				status.UptimeSeconds = &uptime
			}
		case errors.Is(checkErr, mihomo.ErrProcessExited):
			processCheck = health.CheckResult{Name: "process", Status: health.StatusFail, Detail: fmt.Sprintf("owned process is not running (stale instance record for pid %d)", inst.PID)}
			recoveryReasons = append(recoveryReasons, "stale instance record; run 'mio stop' to reconcile")
		case errors.Is(checkErr, mihomo.ErrIdentityMismatch):
			processCheck = health.CheckResult{Name: "process", Status: health.StatusFail, Detail: fmt.Sprintf("recorded pid %d does not match owned instance identity (foreign process left untouched)", inst.PID)}
			recoveryReasons = append(recoveryReasons, "unverified process identity; reconcile ownership before stopping")
		default:
			processCheck = health.CheckResult{Name: "process", Status: health.StatusFail, Detail: checkErr.Error()}
			recoveryReasons = append(recoveryReasons, "process inspection failed")
		}
	}

	checks := make([]health.CheckResult, 0, 10)
	if running && liveInst != nil {
		if record.Deployment == nil || record.Deployment.Generation == "" {
			checks = append(checks, processCheck,
				health.CheckResult{Name: "runtime", Status: health.StatusFail, Detail: "no committed generation"},
				health.CheckResult{Name: "controller", Status: health.StatusInfo, Detail: "not checked (no committed generation)"},
				health.CheckResult{Name: "provider", Status: health.StatusInfo, Detail: "not checked (no committed generation)"},
				health.CheckResult{Name: "proxy", Status: health.StatusInfo, Detail: "not checked (no committed generation)"},
				health.CheckResult{Name: "dashboard", Status: health.StatusInfo, Detail: "not checked (no committed generation)"},
			)
			recoveryReasons = append(recoveryReasons, "deployment runtime is unavailable")
		} else {
			liveChecks, liveRunning, err := a.liveDeploymentChecks(ctx, record, *liveInst, statusTimeout(a.Preferences))
			if err != nil {
				checks = append(checks, processCheck,
					health.CheckResult{Name: "runtime", Status: health.StatusFail, Detail: "deployment runtime is unavailable"},
					health.CheckResult{Name: "controller", Status: health.StatusInfo, Detail: "not checked (runtime unavailable)"},
					health.CheckResult{Name: "provider", Status: health.StatusInfo, Detail: "not checked (runtime unavailable)"},
					health.CheckResult{Name: "proxy", Status: health.StatusInfo, Detail: "not checked (runtime unavailable)"},
					health.CheckResult{Name: "dashboard", Status: health.StatusInfo, Detail: "not checked (runtime unavailable)"},
				)
				recoveryReasons = append(recoveryReasons, "deployment runtime is unavailable")
			} else {
				checks = append(checks, liveChecks...)
				if !liveRunning {
					running = false
					recoveryReasons = append(recoveryReasons, "owned process exited during status check; run 'mio stop' to reconcile")
				}
			}
		}
	} else {
		checks = append(checks, processCheck,
			health.CheckResult{Name: "controller", Status: health.StatusInfo, Detail: "not checked (not running)"},
			health.CheckResult{Name: "provider", Status: health.StatusInfo, Detail: "not checked (not running)"},
			health.CheckResult{Name: "proxy", Status: health.StatusInfo, Detail: "not checked (not running)"},
			health.CheckResult{Name: "dashboard", Status: health.StatusInfo, Detail: "not checked (not running)"},
		)
		if record.Deployment != nil && record.Deployment.Generation != "" {
			if runtimeData, readErr := state.ReadRuntime(a.Paths.StateDir, record.Deployment.Generation); readErr == nil {
				if requirements, reqErr := config.DeriveRequirements(runtimeData); reqErr == nil && requirements.TUN {
					checks = append(checks, health.CheckResult{Name: "tun", Status: health.StatusInfo, Detail: "not checked (not running)"})
				}
			}
		}
	}

	providerName := status.DeployedProvider
	if providerName == "" {
		providerName = status.SelectedProvider
	}
	checks = append(checks,
		a.cacheCheckForProvider(providerName, now),
		a.dnsCheck(ctx, running),
		buildRecoveryCheck(recoveryReasons),
	)
	if selectionErr != nil {
		checks = append(checks, health.CheckResult{Name: "selection", Status: health.StatusWarning, Detail: selectionErr.Error()})
	}

	status.Running = running
	if !running {
		status.PID = 0
		status.StartedAt = ""
		status.UptimeSeconds = nil
	}
	status.Checks = checks
	status.Warnings = warningsFromChecks(checks)
	status.RecoveryNeeded = len(recoveryReasons) > 0
	status.Recovery = recoveryReasons
	status.Healthy = running && !hasFailure(checks)
	return status, nil
}
