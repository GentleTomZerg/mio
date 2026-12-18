package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

func (a *App) healthDeadline(ctx context.Context, timeout time.Duration) time.Time {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	deadline := a.now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	return deadline
}

func statusTimeout(prefs config.Preferences) time.Duration {
	timeout := 2 * time.Second
	if prefs.Health.StartupTimeout > 0 && prefs.Health.StartupTimeout < timeout {
		timeout = prefs.Health.StartupTimeout
	}
	return timeout
}

func buildCacheCheck(providerName string, provider config.Provider, found bool, snapshot subscription.Snapshot, snapshotErr error, now time.Time) health.CheckResult {
	if providerName == "" {
		return health.CheckResult{Name: "cache", Status: health.StatusInfo, Detail: "no provider configured"}
	}
	if !found {
		return health.CheckResult{Name: "cache", Status: health.StatusWarning, Detail: "deployed provider is not defined in providers.yaml"}
	}
	if snapshotErr != nil {
		return health.CheckResult{Name: "cache", Status: health.StatusWarning, Detail: "cache unavailable"}
	}
	if snapshot.Path == "" {
		return health.CheckResult{Name: "cache", Status: health.StatusInfo, Detail: "no cache path configured"}
	}
	if !snapshot.Exists {
		return health.CheckResult{Name: "cache", Status: health.StatusWarning, Detail: fmt.Sprintf("missing at %s", snapshot.Path)}
	}
	age := now.Sub(snapshot.ModTime)
	if age < 0 {
		age = 0
	}
	if interval, ok := provider.Interval(); ok && age > interval {
		return health.CheckResult{
			Name:   "cache",
			Status: health.StatusWarning,
			Detail: fmt.Sprintf("stale (%s old, interval %s)", age.Round(time.Second), interval),
		}
	}
	return health.CheckResult{Name: "cache", Status: health.StatusPass, Detail: fmt.Sprintf("fresh (%s old)", age.Round(time.Second))}
}

func buildDNSCheck(prefs config.Preferences) health.CheckResult {
	if prefs.DNS.Manage {
		return health.CheckResult{
			Name:   "dns",
			Status: health.StatusWarning,
			Detail: "managed system DNS is not applied in this runtime slice; system DNS left unchanged",
		}
	}
	return health.CheckResult{Name: "dns", Status: health.StatusInfo, Detail: "managed system DNS disabled"}
}

func buildRecoveryCheck(reasons []string) health.CheckResult {
	if len(reasons) == 0 {
		return health.CheckResult{Name: "recovery", Status: health.StatusPass, Detail: "none"}
	}
	return health.CheckResult{Name: "recovery", Status: health.StatusWarning, Detail: strings.Join(reasons, "; ")}
}

func warningsFromChecks(checks []health.CheckResult) []string {
	warnings := make([]string, 0)
	for _, check := range checks {
		if check.Status != health.StatusWarning {
			continue
		}
		if check.Detail != "" {
			warnings = append(warnings, check.Name+": "+check.Detail)
		} else {
			warnings = append(warnings, check.Name)
		}
	}
	return warnings
}

func describeFailures(checks []health.CheckResult) string {
	parts := make([]string, 0)
	for _, check := range checks {
		if check.Status != health.StatusFail {
			continue
		}
		if check.Detail != "" {
			parts = append(parts, check.Name+": "+check.Detail)
		} else {
			parts = append(parts, check.Name)
		}
	}
	if len(parts) == 0 {
		return "critical check failed"
	}
	return strings.Join(parts, "; ")
}

func hasFailure(checks []health.CheckResult) bool {
	for _, check := range checks {
		if check.Status == health.StatusFail {
			return true
		}
	}
	return false
}

func (a *App) cacheCheckForProvider(providerName string, now time.Time) health.CheckResult {
	provider, found := a.Catalog.Find(providerName)
	var snapshot subscription.Snapshot
	var snapshotErr error
	if found {
		snapshot, snapshotErr = subscription.LoadSnapshot(provider, a.Preferences.Mihomo.Home)
	}
	return buildCacheCheck(providerName, provider, found, snapshot, snapshotErr, now)
}
