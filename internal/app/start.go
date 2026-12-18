package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
	"github.com/GentleTomZerg/mio/internal/mihomo"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

// StartResult describes the outcome of a start operation.
type StartResult struct {
	Noop       bool
	Provider   string
	Generation string
	Instance   mihomo.Instance
	Checks     []health.CheckResult
	Warnings   []string
}

// Start ensures the requested deployment is running and healthy.
func (a *App) Start(ctx context.Context, opts StartOptions) error {
	_, err := a.StartDetailed(ctx, opts)
	return err
}

// StartDetailed performs Start and returns terminal summary data.
func (a *App) StartDetailed(ctx context.Context, opts StartOptions) (StartResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lock, err := state.AcquireLock(a.Paths.StateDir, "start")
	if err != nil {
		return StartResult{}, err
	}
	defer lock.Release()

	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return StartResult{}, err
	}
	pending, pendingExists, err := state.LoadPending(a.Paths.StateDir)
	if err != nil {
		return StartResult{}, err
	}
	if pendingExists {
		return StartResult{}, fmt.Errorf("unresolved pending operation %q requires recovery", pending.Operation)
	}

	if record.Instance != nil {
		inst := instanceFromState(record.Instance)
		_, checkErr := a.Process.Check(inst)
		switch {
		case checkErr == nil:
			runningProvider := ""
			if record.Deployment != nil {
				runningProvider = record.Deployment.Provider
			}
			if opts.Provider != "" && opts.Provider != runningProvider {
				return StartResult{}, fmt.Errorf("provider conflict: %s is running; use 'mio restart --provider %s' or 'mio provider switch %s'", displayProvider(runningProvider), opts.Provider, opts.Provider)
			}
			healthChecks, running, err := a.liveDeploymentChecks(ctx, record, inst, statusTimeout(a.Preferences))
			if err != nil {
				return StartResult{}, err
			}
			checks := append([]health.CheckResult{}, healthChecks...)
			checks = append(checks,
				a.cacheCheckForProvider(runningProvider, a.now()),
				a.dnsCheck(ctx, true),
			)
			if !running || hasFailure(checks) {
				return StartResult{}, fmt.Errorf("running deployment is unhealthy: %s", describeFailures(checks))
			}
			generation := ""
			if record.Deployment != nil {
				generation = record.Deployment.Generation
			}
			return StartResult{
				Noop:       true,
				Provider:   runningProvider,
				Generation: generation,
				Instance:   inst,
				Checks:     checks,
				Warnings:   warningsFromChecks(checks),
			}, nil
		case errors.Is(checkErr, mihomo.ErrProcessExited):
			record.Instance = nil
			if err := state.Save(a.Paths.StateDir, record); err != nil {
				return StartResult{}, fmt.Errorf("reconcile exited instance: %w", err)
			}
		case errors.Is(checkErr, mihomo.ErrIdentityMismatch):
			return StartResult{}, fmt.Errorf("process conflict: recorded pid %d does not match owned instance identity; refusing to adopt or signal it", record.Instance.PID)
		default:
			return StartResult{}, fmt.Errorf("inspect recorded instance: %w", checkErr)
		}
	}

	resolution, err := config.ResolveProvider(config.ResolveInput{
		Catalog:     a.Catalog,
		Preferences: a.Preferences,
		Persisted:   record.SelectedProvider,
		Explicit:    opts.Provider,
	})
	if err != nil {
		return StartResult{}, err
	}
	provider, ok := a.Catalog.Find(resolution.Name)
	if !ok {
		return StartResult{}, fmt.Errorf("%w: provider %q does not exist", config.ErrProviderNotFound, resolution.Name)
	}
	base, err := config.LoadBase(filepath.Join(a.Paths.ConfigDir, "base.yaml"))
	if err != nil {
		return StartResult{}, err
	}
	snapshot, err := a.ensureSubscription(ctx, provider)
	if err != nil {
		return StartResult{}, err
	}
	built, err := config.Build(config.BuildInput{
		Base:         base,
		Subscription: snapshot.Node,
		Provider:     provider,
	})
	if err != nil {
		return StartResult{}, err
	}
	preparationWarnings := snapshotWarnings(snapshot)
	preparationWarnings = append(preparationWarnings, built.ImportWarnings()...)
	endpoints, err := config.DeriveEndpoints(built.Runtime)
	if err != nil {
		return StartResult{}, err
	}

	generation, runtimePath, err := state.AllocateGeneration(a.Paths.StateDir, built.Runtime)
	if err != nil {
		return StartResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = state.RemoveGeneration(a.Paths.StateDir, generation)
		}
	}()

	previousGeneration := ""
	previousProvider := ""
	if record.Deployment != nil {
		previousGeneration = record.Deployment.Generation
		previousProvider = record.Deployment.Provider
	}
	pendingRecord := state.Pending{
		Version:           state.Version,
		Operation:         "start",
		Phase:             "preparing",
		WasRunning:        false,
		Previous:          previousGeneration,
		PreviousProvider:  previousProvider,
		PreviousSelection: record.SelectedProvider,
		Candidate:         generation,
		CandidateProvider: resolution.Name,
		IntendedSelection: record.SelectedProvider,
	}
	if err := state.SavePending(a.Paths.StateDir, pendingRecord); err != nil {
		return StartResult{}, err
	}
	clearPending := func() {
		_ = state.ClearPending(a.Paths.StateDir)
	}

	reconcileDNS := func() ([]string, error) {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return a.reconcileRecordedDNS(cleanupCtx)
	}
	fail := func(primary, stopErr error) error {
		clearPending()
		warnings, dnsErr := reconcileDNS()
		primary = appendDNSWarnings(combineErrors(primary, stopErr), warnings)
		if dnsErr != nil {
			return fmt.Errorf("%w; DNS reconciliation failed: %v", primary, dnsErr)
		}
		return primary
	}

	if err := a.Process.Validate(ctx, runtimePath); err != nil {
		return StartResult{}, fail(fmt.Errorf("prepare provider %s: %w", resolution.Name, err), nil)
	}
	pendingRecord.Phase = "launching"
	if err := state.SavePending(a.Paths.StateDir, pendingRecord); err != nil {
		return StartResult{}, fail(err, nil)
	}

	inst, err := a.Process.Launch(ctx, runtimePath)
	if err != nil {
		return StartResult{}, fail(fmt.Errorf("launch provider %s: %w", resolution.Name, err), nil)
	}
	childStopped := false
	stopChild := func() error {
		if childStopped {
			return nil
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopErr := a.Process.Stop(cleanupCtx, inst)
		if stopErr == nil || errors.Is(stopErr, mihomo.ErrProcessExited) {
			childStopped = true
			return nil
		}
		return stopErr
	}

	pendingRecord.Phase = "activating"
	pendingRecord.Instance = instanceToState(inst)
	if err := state.SavePending(a.Paths.StateDir, pendingRecord); err != nil {
		return StartResult{}, fail(err, stopChild())
	}

	startupTimeout := a.Preferences.Health.StartupTimeout
	deadline := a.healthDeadline(ctx, startupTimeout)
	target := health.Target{
		ControllerURL:    endpoints.ControllerURL(),
		ControllerSecret: endpoints.ControllerSecret,
		Provider:         resolution.Name,
		ProxyURL:         endpoints.ProxyURL(),
		Probes:           a.Preferences.Health.Probes,
		ProbeTimeout:     a.Preferences.Health.ProbeTimeout,
		Deadline:         deadline,
		Dashboard:        endpoints.Dashboard,
		ProcessCheck: func(checkCtx context.Context) error {
			_, checkErr := a.Process.Check(inst)
			return checkErr
		},
	}
	result := a.runHealth(ctx, target)
	checks := append([]health.CheckResult{}, result.Checks...)
	checks = append(checks,
		buildCacheCheck(resolution.Name, provider, true, snapshot, nil, a.now()),
	)
	warnings := warningsFromChecks(checks)
	warnings = append(warnings, preparationWarnings...)

	_, preCheckErr := a.Process.Check(inst)
	dnsOwnershipChanged := false
	dnsApplyErr := error(nil)
	if result.Healthy() && preCheckErr == nil {
		dnsWarnings, ownershipChanged, err := a.applyManagedDNS(ctx)
		dnsOwnershipChanged = ownershipChanged
		dnsApplyErr = err
		warnings = append(warnings, dnsWarnings...)
		if err != nil {
			checks = append(checks, health.CheckResult{Name: "dns", Status: health.StatusFail, Detail: err.Error()})
		} else {
			checks = append(checks, a.dnsCheck(ctx, true))
		}
	} else {
		checks = append(checks, health.CheckResult{Name: "dns", Status: health.StatusInfo, Detail: "not checked (startup checks unavailable)"})
	}

	rollbackDNS := func() ([]string, error) {
		if !dnsOwnershipChanged && dnsApplyErr != nil {
			return nil, nil
		}
		return reconcileDNS()
	}

	_, finalCheckErr := a.Process.Check(inst)
	if !result.Healthy() || finalCheckErr != nil || hasFailure(checks) || dnsApplyErr != nil {
		stopErr := stopChild()
		dnsWarnings, restoreErr := rollbackDNS()
		clearPending()
		var readinessErr error
		if dnsApplyErr != nil {
			readinessErr = fmt.Errorf("startup readiness failed for provider %s: %v", resolution.Name, dnsApplyErr)
		} else if finalCheckErr != nil && !hasFailure(checks) {
			readinessErr = fmt.Errorf("startup readiness failed for provider %s: process: %v", resolution.Name, finalCheckErr)
		} else if finalCheckErr != nil {
			readinessErr = fmt.Errorf("startup readiness failed for provider %s: %s; process: %v", resolution.Name, describeFailures(checks), finalCheckErr)
		} else {
			readinessErr = fmt.Errorf("startup readiness failed for provider %s: %s", resolution.Name, describeFailures(checks))
		}
		if restoreErr != nil {
			return StartResult{}, fmt.Errorf("%w; DNS rollback failed: %v (recovery evidence retained)", readinessErr, restoreErr)
		}
		if len(dnsWarnings) > 0 {
			readinessErr = fmt.Errorf("%w; %s", readinessErr, strings.Join(dnsWarnings, "; "))
		}
		if stopErr != nil {
			return StartResult{}, fmt.Errorf("%w; cleanup failed: %v", readinessErr, stopErr)
		}
		return StartResult{}, fmt.Errorf("%w; candidate stopped, previous deployment unchanged", readinessErr)
	}

	newRecord := record
	if newRecord.Version == 0 {
		newRecord.Version = state.Version
	}
	newRecord.Deployment = &state.Deployment{Provider: resolution.Name, Generation: generation}
	newRecord.PreviousGeneration = previousGeneration
	newRecord.Instance = instanceToState(inst)
	if err := state.Save(a.Paths.StateDir, newRecord); err != nil {
		stopErr := stopChild()
		warnings, restoreErr := rollbackDNS()
		clearPending()
		primary := appendDNSWarnings(fmt.Errorf("commit deployment state: %w", err), warnings)
		if restoreErr != nil {
			return StartResult{}, fmt.Errorf("%w; DNS rollback failed: %v (recovery evidence retained)", primary, restoreErr)
		}
		return StartResult{}, combineErrors(primary, stopErr)
	}
	committed = true
	if err := state.ClearPending(a.Paths.StateDir); err != nil {
		return StartResult{}, fmt.Errorf("clear pending state after commit: %w", err)
	}
	keep := []string{generation}
	if previousGeneration != "" && previousGeneration != generation {
		keep = append(keep, previousGeneration)
	}
	_ = state.PruneGenerations(a.Paths.StateDir, keep...)

	return StartResult{
		Provider:   resolution.Name,
		Generation: generation,
		Instance:   inst,
		Checks:     checks,
		Warnings:   warnings,
	}, nil
}

func (a *App) ensureSubscription(ctx context.Context, provider config.Provider) (subscription.Snapshot, error) {
	if a.Subscriptions != nil {
		return a.Subscriptions.Ensure(ctx, provider)
	}
	return subscription.LoadSnapshot(provider, a.Preferences.Mihomo.Home)
}

func snapshotWarnings(snapshot subscription.Snapshot) []string {
	if snapshot.Warning == "" {
		return nil
	}
	return []string{"preparation: " + snapshot.Warning}
}

func displayProvider(name string) string {
	if name == "" {
		return "an unknown provider"
	}
	return name
}

func appendDNSWarnings(err error, warnings []string) error {
	if len(warnings) == 0 {
		return err
	}
	return fmt.Errorf("%w; %s", err, strings.Join(warnings, "; "))
}

func combineErrors(primary, secondary error) error {
	if secondary == nil {
		return primary
	}
	if primary == nil {
		return secondary
	}
	return fmt.Errorf("%w; cleanup failed: %v", primary, secondary)
}

func (a *App) liveDeploymentChecks(ctx context.Context, record state.Record, inst mihomo.Instance, timeout time.Duration) ([]health.CheckResult, bool, error) {
	if record.Deployment == nil || record.Deployment.Generation == "" {
		return nil, false, fmt.Errorf("running deployment has no committed generation")
	}
	runtimeData, err := state.ReadRuntime(a.Paths.StateDir, record.Deployment.Generation)
	if err != nil {
		return nil, false, fmt.Errorf("read deployed runtime: %w", err)
	}
	endpoints, err := config.DeriveEndpoints(runtimeData)
	if err != nil {
		return nil, false, fmt.Errorf("derive deployed endpoints: %w", err)
	}
	deadline := a.healthDeadline(ctx, timeout)
	target := health.Target{
		ControllerURL:    endpoints.ControllerURL(),
		ControllerSecret: endpoints.ControllerSecret,
		Provider:         record.Deployment.Provider,
		ProxyURL:         endpoints.ProxyURL(),
		Probes:           a.Preferences.Health.Probes,
		ProbeTimeout:     a.Preferences.Health.ProbeTimeout,
		Deadline:         deadline,
		Dashboard:        endpoints.Dashboard,
		ProcessCheck: func(checkCtx context.Context) error {
			_, checkErr := a.Process.Check(inst)
			return checkErr
		},
	}
	result := a.runHealth(ctx, target)
	checks := append([]health.CheckResult{}, result.Checks...)
	running := true
	if len(checks) > 0 && checks[0].Name == "process" && checks[0].Status == health.StatusFail {
		running = false
	}
	return checks, running, nil
}

// RunningProvider reports the verified live deployed provider when different
// from committed state or selection is needed by provider current.
func (a *App) RunningProvider(record state.Record) (string, bool, error) {
	if record.Instance == nil || record.Deployment == nil || record.Deployment.Provider == "" {
		return "", false, nil
	}
	inst := instanceFromState(record.Instance)
	if _, err := a.Process.Check(inst); err != nil {
		if errors.Is(err, mihomo.ErrProcessExited) {
			return "", false, nil
		}
		if errors.Is(err, mihomo.ErrIdentityMismatch) {
			return "", false, fmt.Errorf("process conflict: recorded pid %d does not match owned instance identity", inst.PID)
		}
		return "", false, err
	}
	return record.Deployment.Provider, true, nil
}
