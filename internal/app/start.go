package app

import (
	"context"
	"errors"
	"fmt"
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
	lock, err := state.AcquireLock(a.Paths.StateDir, operationStart)
	if err != nil {
		return StartResult{}, err
	}
	defer lock.Release()

	if _, err := a.reconcilePendingLocked(ctx); err != nil {
		return StartResult{}, err
	}

	record, err := state.Load(a.Paths.StateDir)
	if err != nil {
		return StartResult{}, err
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
			if err := a.saveState(record); err != nil {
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

	previousGeneration := ""
	previousProvider := ""
	if record.Deployment != nil {
		previousGeneration = record.Deployment.Generation
		previousProvider = record.Deployment.Provider
	}
	activated, err := a.activate(ctx, activationRequest{
		Operation:         operationStart,
		Provider:          provider,
		IntendedSelection: record.SelectedProvider,
		CommitSelection:   false,
		Launch:            true,
		Replace:           false,
		Previous: activationPrevious{
			Record:     record,
			Generation: previousGeneration,
			Provider:   previousProvider,
			Selection:  record.SelectedProvider,
			Running:    false,
		},
	})
	if err != nil {
		return StartResult{}, err
	}
	return StartResult{
		Provider:   activated.Provider,
		Generation: activated.Generation,
		Instance:   activated.Instance,
		Checks:     activated.Checks,
		Warnings:   activated.Warnings,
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
	requirements, err := config.DeriveRequirements(runtimeData)
	if err != nil {
		return nil, false, fmt.Errorf("derive deployed requirements: %w", err)
	}
	target := a.healthTarget(ctx, endpoints, record.Deployment.Provider, inst, timeout)
	result := a.runHealth(ctx, target)
	checks := append([]health.CheckResult{}, result.Checks...)
	if requirements.TUN {
		checks = append(checks, a.tunCheck(ctx, requirements))
	}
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
