package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/platform"
	"github.com/GentleTomZerg/mio/internal/state"
)

func (a *App) dnsManager() DNSManager {
	if a.DNS != nil {
		return a.DNS
	}
	return platform.NewDNS()
}

func desiredDNSConfig(prefs config.Preferences) platform.DNSConfig {
	return platform.ExplicitDNS(strings.TrimSpace(prefs.DNS.Server))
}

func stateDNSValue(config platform.DNSConfig) state.DNSValue {
	return state.DNSValue{
		Mode:    string(config.Mode),
		Servers: append([]string(nil), config.Servers...),
	}
}

func platformDNSConfig(value state.DNSValue) platform.DNSConfig {
	return platform.DNSConfig{
		Mode:    platform.DNSMode(value.Mode),
		Servers: append([]string(nil), value.Servers...),
	}
}

// applyManagedDNS captures and persists ownership before applying the managed
// resolver value, then verifies the value matches the record.
func (a *App) applyManagedDNS(ctx context.Context) (warnings []string, ownershipChanged bool, err error) {
	if !a.Preferences.DNS.Manage {
		return nil, false, nil
	}
	manager := a.dnsManager()
	if !manager.Supported() {
		return nil, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	target, err := manager.ResolveService(ctx, a.Preferences.DNS.NetworkService)
	if err != nil {
		return nil, false, fmt.Errorf("resolve managed DNS service: %w", err)
	}
	desired := desiredDNSConfig(a.Preferences)

	record, exists, err := state.LoadDNS(a.Paths.StateDir)
	if err != nil {
		return nil, false, err
	}
	warnings = make([]string, 0)
	if exists && record.Service != target {
		reconcileWarnings, reconcileErr := a.reconcileDNSRecord(ctx, record)
		if reconcileErr != nil {
			return warnings, false, fmt.Errorf("reconcile previous DNS ownership for service %q: %w", record.Service, reconcileErr)
		}
		warnings = append(warnings, reconcileWarnings...)
		exists = false
	}

	if exists {
		current, err := manager.Read(ctx, target)
		if err != nil {
			return warnings, false, fmt.Errorf("inspect existing DNS ownership for service %q: %w", target, err)
		}
		oldApplied := platformDNSConfig(record.Applied)
		original := platformDNSConfig(record.Original)
		if current.Equal(oldApplied) && oldApplied.Equal(desired) {
			return warnings, false, nil
		}
		switch {
		case current.Equal(oldApplied):
			// Apply the new configured server while retaining the original snapshot.
		case current.Equal(original):
			// Resume ownership from a recorded but already-restored value.
		default:
			warnings = append(warnings, fmt.Sprintf("DNS for service %q changed externally; preserved the newer value as the restoration target", target))
			record.Original = stateDNSValue(current)
		}
		record.Applied = stateDNSValue(desired)
		if err := state.SaveDNS(a.Paths.StateDir, record); err != nil {
			return warnings, false, err
		}
		if current.Equal(desired) {
			return warnings, true, nil
		}
		if err := manager.Write(ctx, target, desired); err != nil {
			return warnings, true, fmt.Errorf("apply managed DNS for service %q: %w", target, err)
		}
		if err := a.verifyDNS(ctx, manager, target, desired); err != nil {
			return warnings, true, err
		}
		return warnings, true, nil
	}

	current, err := manager.Read(ctx, target)
	if err != nil {
		return warnings, false, fmt.Errorf("capture original DNS for service %q: %w", target, err)
	}
	record = state.DNSRecord{
		Version:  state.Version,
		Service:  target,
		Original: stateDNSValue(current),
		Applied:  stateDNSValue(desired),
	}
	if err := state.SaveDNS(a.Paths.StateDir, record); err != nil {
		return warnings, false, err
	}
	ownershipChanged = true
	if current.Equal(desired) {
		return warnings, true, nil
	}
	if err := manager.Write(ctx, target, desired); err != nil {
		return warnings, true, fmt.Errorf("apply managed DNS for service %q: %w", target, err)
	}
	if err := a.verifyDNS(ctx, manager, target, desired); err != nil {
		return warnings, true, err
	}
	return warnings, true, nil
}

func (a *App) verifyDNS(ctx context.Context, manager DNSManager, service string, expected platform.DNSConfig) error {
	current, err := manager.Read(ctx, service)
	if err != nil {
		return fmt.Errorf("verify managed DNS for service %q: %w", service, err)
	}
	if !current.Equal(expected) {
		return fmt.Errorf("managed DNS verification failed for service %q: got %s, want %s", service, current, expected)
	}
	return nil
}

// reconcileRecordedDNS restores or releases any persisted DNS ownership.
func (a *App) reconcileRecordedDNS(ctx context.Context) ([]string, error) {
	record, exists, err := state.LoadDNS(a.Paths.StateDir)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	return a.reconcileDNSRecord(ctx, record)
}

func (a *App) reconcileDNSRecord(ctx context.Context, record state.DNSRecord) ([]string, error) {
	manager := a.dnsManager()
	if !manager.Supported() {
		return nil, fmt.Errorf("%w; DNS ownership evidence for service %q retained", platform.ErrDNSUnsupported, record.Service)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	current, err := manager.Read(ctx, record.Service)
	if err != nil {
		return nil, fmt.Errorf("inspect DNS for service %q: %w; ownership evidence retained", record.Service, err)
	}
	original := platformDNSConfig(record.Original)
	applied := platformDNSConfig(record.Applied)
	switch {
	case current.Equal(applied):
		if err := manager.Write(ctx, record.Service, original); err != nil {
			return nil, fmt.Errorf("restore DNS for service %q: %w; ownership evidence retained", record.Service, err)
		}
		restored, err := manager.Read(ctx, record.Service)
		if err != nil {
			return nil, fmt.Errorf("verify restored DNS for service %q: %w; ownership evidence retained", record.Service, err)
		}
		if !restored.Equal(original) {
			return nil, fmt.Errorf("restored DNS verification failed for service %q: got %s, want %s; ownership evidence retained", record.Service, restored, original)
		}
		if err := state.ClearDNS(a.Paths.StateDir); err != nil {
			return nil, err
		}
		return nil, nil
	case current.Equal(original):
		if err := state.ClearDNS(a.Paths.StateDir); err != nil {
			return nil, err
		}
		return nil, nil
	default:
		if err := state.ClearDNS(a.Paths.StateDir); err != nil {
			return nil, err
		}
		warning := fmt.Sprintf("DNS for service %q was changed externally; preserved current setting (%s)", record.Service, current)
		return []string{warning}, nil
	}
}

// dnsCheck reports ownership consistency without mutating the system.
func (a *App) dnsCheck(ctx context.Context, running bool) health.CheckResult {
	if !a.Preferences.DNS.Manage {
		record, exists, err := state.LoadDNS(a.Paths.StateDir)
		if err != nil {
			return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: "DNS ownership record is unreadable: " + err.Error()}
		}
		if exists {
			return health.CheckResult{Name: "dns", Status: health.StatusWarning, Detail: fmt.Sprintf("managed system DNS is disabled but ownership evidence for service %q remains; run 'mio stop' to restore", record.Service)}
		}
		return health.CheckResult{Name: "dns", Status: health.StatusInfo, Detail: "managed system DNS disabled"}
	}
	manager := a.dnsManager()
	if !manager.Supported() {
		return health.CheckResult{Name: "dns", Status: health.StatusInfo, Detail: "managed system DNS is not supported on this platform; system DNS left unchanged"}
	}
	record, exists, err := state.LoadDNS(a.Paths.StateDir)
	if err != nil {
		return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: "DNS ownership record is unreadable: " + err.Error()}
	}
	if !exists {
		if running {
			return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: "no managed DNS ownership record"}
		}
		return health.CheckResult{Name: "dns", Status: health.StatusInfo, Detail: "no managed DNS ownership record"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	checkCtx, cancel := context.WithTimeout(ctx, statusTimeout(a.Preferences))
	defer cancel()
	target, err := manager.ResolveService(checkCtx, a.Preferences.DNS.NetworkService)
	if err != nil {
		return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: fmt.Sprintf("resolve managed DNS service: %v", err)}
	}
	if target != record.Service {
		return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: fmt.Sprintf("configured DNS service %q does not match recorded service %q", target, record.Service)}
	}
	desired := desiredDNSConfig(a.Preferences)
	recorded := platformDNSConfig(record.Applied)
	if !recorded.Equal(desired) {
		return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: fmt.Sprintf("recorded applied DNS %s does not match configured server %s", recorded, desired)}
	}
	current, err := manager.Read(checkCtx, record.Service)
	if err != nil {
		return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: fmt.Sprintf("inspect managed DNS for service %q: %v", record.Service, err)}
	}
	if !current.Equal(recorded) {
		return health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: fmt.Sprintf("managed DNS for service %q is %s, want %s", record.Service, current, recorded)}
	}
	return health.CheckResult{Name: "dns", Status: health.StatusPass, Detail: fmt.Sprintf("service %q uses managed server %s", record.Service, strings.Join(recorded.Servers, ", "))}
}
